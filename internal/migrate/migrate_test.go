// Tests use package migrate (not migrate_test) so they can reach the
// unexported helpers used to inject synthetic migration sets for the
// dirty-state and out-of-order scenarios.
package migrate

import (
	"context"
	"database/sql"
	"testing"
	"testing/fstest"
	"time"

	gomigrate "github.com/golang-migrate/migrate/v4"
	migratepg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Versions of the migrations in this repo. Keep in sync with files on disk
// — the tests reference them by name so a future reader can see which
// scenario each version is exercising.
const (
	// Head of the legacy (golang-migrate) set. Versions 1, 2, 3 exist on
	// disk but only the head is referenced by tests.
	vLegacyHead uint = 3

	// Goose versions. Timestamp-based.
	vAddOrdersStatus int64 = 20260101000004
	vNoopNeutralized int64 = 20260101000005
	vGooseHead       int64 = vNoopNeutralized
)

// startPG boots a fresh Postgres container and returns an *sql.DB connected
// to it. The container is torn down via t.Cleanup, so each test is hermetic.
func startPG(t *testing.T) *sql.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	ctr, err := tcpostgres.Run(ctx,
		"postgres:16-alpine",
		tcpostgres.WithDatabase("app"),
		tcpostgres.WithUsername("app"),
		tcpostgres.WithPassword("app"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })

	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	require.NoError(t, db.PingContext(ctx))
	return db
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var exists bool
	err := db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = 'public' AND table_name = $1
		)`, name).Scan(&exists)
	require.NoError(t, err)
	return exists
}

func columnExists(t *testing.T, db *sql.DB, table, col string) bool {
	t.Helper()
	var exists bool
	err := db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
		)`, table, col).Scan(&exists)
	require.NoError(t, err)
	return exists
}

func indexExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var exists bool
	err := db.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = $1
		)`, name).Scan(&exists)
	require.NoError(t, err)
	return exists
}

func userTableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`
		SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public'
		ORDER BY table_name`)
	require.NoError(t, err)
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		names = append(names, n)
	}
	require.NoError(t, rows.Err())
	return names
}

// ---------------------------------------------------------------------------
// Pipeline / coexistence scenarios
// ---------------------------------------------------------------------------

// TestLegacyOnly: applying just the legacy set (golang-migrate) on a fresh
// DB. Mirrors the state of any existing deployment that hasn't seen a goose
// migration yet — the starting point of a cutover.
func TestLegacyOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	require.NoError(t, LegacyUp(ctx, db))

	require.True(t, tableExists(t, db, "users"))
	require.True(t, tableExists(t, db, "orders"))
	require.True(t, indexExists(t, db, "users_email_uniq"))
	require.False(t, columnExists(t, db, "orders", "status"),
		"status column comes from goose, must not exist after legacy-only run")
	require.True(t, tableExists(t, db, "schema_migrations"))
	require.False(t, tableExists(t, db, "goose_db_version"))

	v, dirty, err := LegacyVersion(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vLegacyHead, v)
	require.False(t, dirty)
}

// TestPipelineFromScratch: the green-field deploy. Pipeline runs both
// runners; legacy creates the base schema, goose adds post-cutover changes.
func TestPipelineFromScratch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	require.NoError(t, Pipeline(ctx, db))

	require.True(t, tableExists(t, db, "users"))
	require.True(t, tableExists(t, db, "orders"))
	require.True(t, columnExists(t, db, "orders", "status"))
	require.True(t, tableExists(t, db, "schema_migrations"))
	require.True(t, tableExists(t, db, "goose_db_version"))

	gv, err := Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vGooseHead, gv)

	lv, _, err := LegacyVersion(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vLegacyHead, lv)
}

// TestPipelineOnExistingLegacyDB: the realistic cutover. A DB has been
// running golang-migrate for a while and has user data. We deploy code that
// uses the pipeline; legacy is a no-op (already applied), goose applies its
// new migrations, user data survives.
func TestPipelineOnExistingLegacyDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	// Simulate "the world before goose": legacy applied, real user data.
	require.NoError(t, LegacyUp(ctx, db))
	_, err := db.ExecContext(ctx,
		`INSERT INTO users (email) VALUES ('alice@example.com')`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx,
		`INSERT INTO orders (user_id, amount_cents) VALUES (1, 999)`)
	require.NoError(t, err)

	// Cut over: deploy pipeline-aware code.
	require.NoError(t, Pipeline(ctx, db))

	// User data must survive the cutover.
	requireRowCount(t, db, "users", 1)
	requireRowCount(t, db, "orders", 1)

	// goose-owned column is now present.
	require.True(t, columnExists(t, db, "orders", "status"))

	// Existing orders rows received the default value.
	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM orders LIMIT 1`).Scan(&status))
	require.Equal(t, "pending", status)
}

// TestPipelineIdempotent: running the pipeline twice in a row has no effect
// the second time. This is what application startup looks like in practice.
func TestPipelineIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	require.NoError(t, Pipeline(ctx, db))
	require.NoError(t, Pipeline(ctx, db))

	v, err := Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vGooseHead, v)
}

// ---------------------------------------------------------------------------
// Goose lifecycle (up/down/redo) — operates on the goose-owned subset only
// ---------------------------------------------------------------------------

// TestGooseFullDown: applying everything then rolling back the goose set
// reverts goose-owned schema only. Legacy-owned tables (users, orders) stay,
// because the legacy runner is frozen and we don't roll it back. This is the
// intended boundary: goose's down migrations affect goose's territory.
func TestGooseFullDown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	require.NoError(t, Pipeline(ctx, db))
	require.True(t, columnExists(t, db, "orders", "status"))

	require.NoError(t, DownTo(ctx, db, 0))

	// goose-owned: gone.
	require.False(t, columnExists(t, db, "orders", "status"))
	// legacy-owned: still there.
	require.True(t, tableExists(t, db, "users"))
	require.True(t, tableExists(t, db, "orders"))
}

// TestRedoGooseHead: down→up of the head goose migration converges back to
// the same state. Catches non-idempotent down/up pairs in goose migrations.
func TestRedoGooseHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	require.NoError(t, Pipeline(ctx, db))
	require.NoError(t, Redo(ctx, db))

	v, err := Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vGooseHead, v)
}

// TestPRWorkflow: the realistic PR review scenario for a goose migration.
//   1. Simulate "main": pipeline up to the version *before* the PR's
//      addition. Seed representative data.
//   2. Apply the PR's migration. Data survives.
//   3. Roll the PR back. Data still there; PR's schema gone.
//   4. Re-apply. Replay-safe.
//
// Here the "PR" is migration 5 (the no-op example), and "main" is everything
// up through migration 4.
func TestPRWorkflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	// Step 1: legacy + goose up to vAddOrdersStatus (everything except the PR).
	require.NoError(t, LegacyUp(ctx, db))
	require.NoError(t, UpTo(ctx, db, vAddOrdersStatus))
	_, err := db.ExecContext(ctx,
		`INSERT INTO users (email) VALUES ('alice@example.com')`)
	require.NoError(t, err)

	// Step 2: apply the PR (one more migration).
	require.NoError(t, Up(ctx, db))
	v, err := Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vGooseHead, v)
	requireRowCount(t, db, "users", 1)

	// Step 3: roll back the PR.
	require.NoError(t, DownTo(ctx, db, vAddOrdersStatus))
	v, err = Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vAddOrdersStatus, v)
	requireRowCount(t, db, "users", 1)

	// Step 4: re-apply.
	require.NoError(t, Up(ctx, db))
	v, err = Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vGooseHead, v)
	requireRowCount(t, db, "users", 1)
}

// ---------------------------------------------------------------------------
// Recovery scenarios — dirty state and out-of-order
// ---------------------------------------------------------------------------

// TestLegacyDirtyRecovery: a legacy migration fails partway through. The
// schema is left half-applied and schema_migrations.dirty = true. We fix the
// schema by hand, run `legacy-force <version>` to clear the dirty flag, then
// successfully apply the corrected migration set.
func TestLegacyDirtyRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	// Synthetic "broken" migration set: v1 succeeds, v2 references a
	// non-existent column, leaving the DB dirty at v2.
	broken := fstest.MapFS{
		"1_create_widgets.up.sql": &fstest.MapFile{Data: []byte(
			`CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);`)},
		"1_create_widgets.down.sql": &fstest.MapFile{Data: []byte(
			`DROP TABLE widgets;`)},
		"2_broken.up.sql": &fstest.MapFile{Data: []byte(
			`ALTER TABLE widgets ADD COLUMN price BIGINT NOT NULL;
             SELECT this_column_does_not_exist FROM widgets;`)},
		"2_broken.down.sql": &fstest.MapFile{Data: []byte(
			`ALTER TABLE widgets DROP COLUMN price;`)},
	}

	mBroken, err := buildLegacyForTest(db, broken)
	require.NoError(t, err)
	upErr := mBroken.Up()
	require.Error(t, upErr, "broken migration must fail")

	// schema_migrations should now be (version=2, dirty=true).
	v, dirty, err := LegacyVersion(ctx, db)
	require.NoError(t, err)
	require.Equal(t, uint(2), v)
	require.True(t, dirty, "dirty flag must be set after partial failure")

	// Manual recovery: drop the partial column, then force the version
	// back to 1 to clear the dirty flag.
	_, err = db.ExecContext(ctx, `ALTER TABLE widgets DROP COLUMN IF EXISTS price`)
	require.NoError(t, err)
	require.NoError(t, mBroken.Force(1))

	// Re-check: dirty cleared, version is 1.
	v, dirty, err = LegacyVersion(ctx, db)
	require.NoError(t, err)
	require.Equal(t, uint(1), v)
	require.False(t, dirty)

	// Apply a corrected migration set on top.
	fixed := fstest.MapFS{
		"1_create_widgets.up.sql":   broken["1_create_widgets.up.sql"],
		"1_create_widgets.down.sql": broken["1_create_widgets.down.sql"],
		"2_add_price.up.sql": &fstest.MapFile{Data: []byte(
			`ALTER TABLE widgets ADD COLUMN price BIGINT NOT NULL DEFAULT 0;`)},
		"2_add_price.down.sql": &fstest.MapFile{Data: []byte(
			`ALTER TABLE widgets DROP COLUMN price;`)},
	}
	mFixed, err := buildLegacyForTest(db, fixed)
	require.NoError(t, err)
	require.NoError(t, mFixed.Up())

	v, dirty, err = LegacyVersion(ctx, db)
	require.NoError(t, err)
	require.Equal(t, uint(2), v)
	require.False(t, dirty)
	require.True(t, columnExists(t, db, "widgets", "price"))
}

// TestGooseOutOfOrder: goose v3.3+ supports applying "missing" (older-than-
// HEAD) migrations via WithAllowMissing. A common cause is feature branches
// that timestamp a migration earlier than what's already on main; without
// allow-missing goose refuses to apply such a migration.
//
// This test mutates goose's global SetBaseFS to point at a synthetic
// migration set, so it cannot run in parallel with tests that use the real
// embedded set. Go's testing runtime runs all serial tests to completion
// before any t.Parallel test starts, so dropping t.Parallel here is enough
// to avoid racing with the parallel pipeline tests above.
func TestGooseOutOfOrder(t *testing.T) {
	ctx := context.Background()
	db := startPG(t)

	// Phase 1: only versions 1 and 3 exist on disk; both are applied.
	phase1 := fstest.MapFS{
		"00001_t1.sql": &fstest.MapFile{Data: []byte(
			"-- +goose Up\nCREATE TABLE t1(id INT);\n-- +goose Down\nDROP TABLE t1;\n")},
		"00003_t3.sql": &fstest.MapFile{Data: []byte(
			"-- +goose Up\nCREATE TABLE t3(id INT);\n-- +goose Down\nDROP TABLE t3;\n")},
	}
	require.NoError(t, runGooseUpFromFS(ctx, db, phase1))
	require.True(t, tableExists(t, db, "t1"))
	require.True(t, tableExists(t, db, "t3"))

	// Phase 2: a feature branch lands a migration timestamped *2*, between
	// the two we already applied.
	phase2 := fstest.MapFS{
		"00001_t1.sql": phase1["00001_t1.sql"],
		"00002_t2.sql": &fstest.MapFile{Data: []byte(
			"-- +goose Up\nCREATE TABLE t2(id INT);\n-- +goose Down\nDROP TABLE t2;\n")},
		"00003_t3.sql": phase1["00003_t3.sql"],
	}

	// Without allow-missing, goose refuses.
	err := runGooseUpFromFS(ctx, db, phase2)
	require.Error(t, err, "goose must reject out-of-order without allow-missing")
	require.False(t, tableExists(t, db, "t2"))

	// With allow-missing, version 2 gets applied retroactively.
	require.NoError(t, runGooseUpFromFSAllowMissing(ctx, db, phase2))
	require.True(t, tableExists(t, db, "t2"))
}

// TestNoopMigrationApplied: the neutralized-migration pattern. A file with
// just `SELECT 1` is recorded as applied without modifying schema. This is
// what you do when a real migration shipped broken DDL and you cannot delete
// the file (other environments already recorded the version).
//
// The property under test is "applying the no-op migration does not change
// the schema". So we snapshot just before applying it and just after,
// and compare.
func TestNoopMigrationApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := startPG(t)

	// Bring the DB up to the version *before* the no-op.
	require.NoError(t, LegacyUp(ctx, db))
	require.NoError(t, UpTo(ctx, db, vAddOrdersStatus))
	tablesBefore := userTableNames(t, db)

	// Apply the no-op migration.
	require.NoError(t, Up(ctx, db))

	// Schema unchanged…
	tablesAfter := userTableNames(t, db)
	require.Equal(t, tablesBefore, tablesAfter,
		"no-op migration must not change schema")

	// …but goose recorded the version as applied.
	v, err := Version(ctx, db)
	require.NoError(t, err)
	require.Equal(t, vNoopNeutralized, v)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func requireRowCount(t *testing.T, db *sql.DB, table string, want int) {
	t.Helper()
	var got int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM `+table).Scan(&got))
	require.Equal(t, want, got, "row count for %s", table)
}

// buildLegacyForTest constructs a *gomigrate.Migrate against an arbitrary
// in-memory file set. Used by recovery tests that need to inject broken
// migrations without touching the real legacy files.
func buildLegacyForTest(db *sql.DB, fsys fstest.MapFS) (*gomigrate.Migrate, error) {
	src, err := iofs.New(fsys, ".")
	if err != nil {
		return nil, err
	}
	drv, err := migratepg.WithInstance(db, &migratepg.Config{})
	if err != nil {
		return nil, err
	}
	return gomigrate.NewWithInstance("iofs", src, "postgres", drv)
}

// runGooseUpFromFS runs goose Up against an in-memory FS. It mutates goose's
// global SetBaseFS, so call sites that mix synthetic-FS tests with the
// embedded production set in the same goroutine must call gooseMu.Lock and
// be careful about ordering. In this file each synthetic test uses its own
// fresh DB, so the only contention is the global FS pointer — restoring it
// to the production set on return is sufficient.
func runGooseUpFromFS(ctx context.Context, db *sql.DB, fsys fstest.MapFS) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	ensureInit()
	goose.SetBaseFS(fsys)
	defer goose.SetBaseFS(migrationsFS())
	return goose.UpContext(ctx, db, ".")
}

func runGooseUpFromFSAllowMissing(ctx context.Context, db *sql.DB, fsys fstest.MapFS) error {
	gooseMu.Lock()
	defer gooseMu.Unlock()
	ensureInit()
	goose.SetBaseFS(fsys)
	defer goose.SetBaseFS(migrationsFS())
	return goose.UpContext(ctx, db, ".", goose.WithAllowMissing())
}
