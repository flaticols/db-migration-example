// Package migrate is a thin wrapper over goose v3 so the CLI and tests share
// one entry point and one source of truth for the embedded migration set.
package migrate

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"sync"

	"github.com/pressly/goose/v3"

	"go.flaticols.dev/db-migration-example/migrations"
)

const dialect = "postgres"

var (
	initOnce sync.Once

	// gooseMu serializes operations that mutate goose's package-global
	// state (SetBaseFS, SetDialect). Tests that swap in a synthetic FS
	// take this lock to avoid racing with each other.
	gooseMu sync.Mutex
)

func ensureInit() {
	initOnce.Do(func() {
		goose.SetBaseFS(migrations.FS)
		// SetDialect can fail only with an unknown dialect, which is a
		// programming error, so panic is appropriate here.
		if err := goose.SetDialect(dialect); err != nil {
			panic(fmt.Errorf("goose.SetDialect(%q): %w", dialect, err))
		}
	})
}

// migrationsFS returns the embedded production migrations FS so tests can
// restore goose's global FS pointer after running with a synthetic one.
func migrationsFS() embed.FS { return migrations.FS }

// Up applies every pending migration.
func Up(ctx context.Context, db *sql.DB) error {
	ensureInit()
	return goose.UpContext(ctx, db, ".")
}

// UpAllowMissing applies every pending migration including any that are
// older than the current head ("missing" / out-of-order migrations). This is
// the goose equivalent of "merge a PR whose timestamp predates HEAD" — by
// default goose refuses, treating it as drift; with the WithAllowMissing
// option it applies the older migration first, then the newer ones.
//
// Final apply order when versions [1,3] are already applied and [2,6] are
// new: 1, 3, 2, 6 — missing first, then new.
func UpAllowMissing(ctx context.Context, db *sql.DB) error {
	ensureInit()
	return goose.UpContext(ctx, db, ".", goose.WithAllowMissing())
}

// UpByOne applies the single next pending migration. Useful for stepping
// through a release in a controlled way.
func UpByOne(ctx context.Context, db *sql.DB) error {
	ensureInit()
	return goose.UpByOneContext(ctx, db, ".")
}

// UpTo applies migrations up to and including version.
func UpTo(ctx context.Context, db *sql.DB, version int64) error {
	ensureInit()
	return goose.UpToContext(ctx, db, ".", version)
}

// DownTo rolls back migrations down to (but not including) version.
// Pass 0 to roll back everything.
func DownTo(ctx context.Context, db *sql.DB, version int64) error {
	ensureInit()
	return goose.DownToContext(ctx, db, ".", version)
}

// Redo rolls back the most recent migration and re-applies it.
func Redo(ctx context.Context, db *sql.DB) error {
	ensureInit()
	return goose.RedoContext(ctx, db, ".")
}

// Status prints migration status to stdout (goose's default sink).
func Status(ctx context.Context, db *sql.DB) error {
	ensureInit()
	return goose.StatusContext(ctx, db, ".")
}

// Version returns the currently applied migration version.
func Version(ctx context.Context, db *sql.DB) (int64, error) {
	ensureInit()
	return goose.GetDBVersionContext(ctx, db)
}
