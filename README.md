# db-migration-example

A worked example of running **golang-migrate** and **goose** side-by-side
during a cutover, with a `testcontainers-go` test harness that exercises
every scenario that matters in PR review: fresh deploys, cutover on a
populated DB, partial-failure recovery, out-of-order migrations, and
neutralizing a broken migration that cannot be deleted.

Runs against PostgreSQL via testcontainers; a [Spanner caveats](#spanner-caveats)
section calls out the differences for teams targeting Cloud Spanner.

## Layout

```
.
├── migrations-golang-migrate/   # legacy runtime — golang-migrate set
├── migrations/                  # post-cutover runtime — goose set
├── internal/migrate/
│   ├── migrate.go               # goose wrappers (Up, DownTo, Redo, …)
│   ├── legacy.go                # golang-migrate wrappers (LegacyUp, LegacyForce, …)
│   ├── pipeline.go              # Pipeline = LegacyUp then Up
│   └── migrate_test.go          # full testcontainers suite
└── cmd/migrate/                 # CLI: up | goose-* | legacy-*
```

The two migration directories are owned by different runners and tracked in
different tables (`schema_migrations` vs. `goose_db_version`), so they
coexist without interference. New migrations go to `migrations/`; the legacy
directory is frozen.

## Quick start

Requires Go 1.22+ and a Docker-compatible runtime (Docker Desktop, Colima,
OrbStack, Rancher Desktop, podman with the docker socket shim) for the tests.

```sh
go mod tidy
go test ./internal/migrate/... -v -count=1
```

Each test boots its own `postgres:16-alpine` container (~5–15s on a warm
image cache) and is fully hermetic.

To run migrations against a real database:

```sh
export DATABASE_URL='postgres://user:pass@localhost:5432/app?sslmode=disable'
go run ./cmd/migrate up           # the production pipeline: legacy then goose
go run ./cmd/migrate goose-status
```

## How coexistence works

The **pipeline** is one function — `migrate.Pipeline(ctx, db)` — that:

1. Runs golang-migrate's `Up` against `migrations-golang-migrate/`.
   No-op if every legacy migration has already been applied.
2. Runs goose's `Up` against `migrations/`.
   Applies anything new since last deploy.

```go
func Pipeline(ctx context.Context, db *sql.DB) error {
    if err := LegacyUp(ctx, db); err != nil { return err }
    if err := Up(ctx, db); err != nil { return err }
    return nil
}
```

Two separate tracking tables, no cross-talk:

| Tracking table         | Owner            | What it tracks               |
|------------------------|------------------|------------------------------|
| `schema_migrations`    | golang-migrate   | versions in `migrations-golang-migrate/` |
| `goose_db_version`     | goose            | versions in `migrations/`    |

Application startup calls `Pipeline` once. On a fresh DB legacy creates the
base schema, then goose applies post-cutover changes. On an existing legacy
DB, legacy is a no-op and goose adds whatever's new.

The legacy runner stays around as long as you have environments that haven't
applied the legacy set in full. Once every environment has caught up, you
can:

1. Stop the legacy runner being called: replace `Pipeline` body with just
   `Up(ctx, db)`.
2. Eventually delete `migrations-golang-migrate/` and `internal/migrate/legacy.go`.
3. Optionally drop `schema_migrations` from each DB once you're sure nothing
   else inspects it (some monitoring/dashboards do).

> [!NOTE]
> There is no need for a "big bang" cutover where rows are copied from
> `schema_migrations` into `goose_db_version` — both tables can live
> forever, each tracking its own subset of the migration history.

## Conversion: golang-migrate → goose syntax

| golang-migrate                              | goose                                        |
|---------------------------------------------|----------------------------------------------|
| `000001_name.up.sql` + `000001_name.down.sql` (paired) | `20260101000001_name.sql` (single file with `-- +goose Up/Down`) |
| Sequential integer versions                 | Timestamp versions (recommended for teams)   |
| Tracking table: `schema_migrations`         | Tracking table: `goose_db_version`           |
| `dirty BOOLEAN` flag on partial failure     | No dirty flag — clean up by hand             |
| Out-of-order: not supported                 | Out-of-order: opt-in via `WithAllowMissing`  |

> [!TIP]
> Use timestamps, not sequence numbers. Two PRs both picking `000004_*` is
> the textbook merge-conflict scenario; `YYYYMMDDHHMMSS` makes it
> impossible.

#### Alternative: sequence numbers + a manifest file

If sequential numbers (`000001`, `000002`, ...) are preferred for
readability or auditability, a manifest file can recreate the
collision-detection property that timestamps give for free. The trick is to
include a *head pointer* line that every PR has to bump — git's 3-way merge
won't silently auto-resolve two PRs setting it to the same value with
different filenames above.

```text
# migrations/MANIFEST
000001_create_users
000002_add_email_unique
000003_create_orders
000004_add_orders_status
000005_noop_neutralized
HEAD: 000005
```

Two PRs that both add `000006_*` will both write `HEAD: 000006` referring to
different files. The second PR to merge gets a conflict on the `HEAD:` line
and on the appended filename — git stops and asks a human.

Tradeoffs vs timestamps:

|                              | Timestamps               | Manifest + sequence numbers           |
|------------------------------|--------------------------|---------------------------------------|
| Filename length              | Long (`20260101000004_…`)| Short (`000004_…`)                    |
| Merge-conflict on collision  | Inherent                 | Only if `HEAD:` line is enforced      |
| Extra file to maintain       | None                     | Yes — easy to forget to update        |
| CI guard required            | No                       | Yes — see below                       |
| Visible audit log of order   | Implicit (filename sort) | Explicit (manifest file)              |

If the manifest pattern is chosen, a CI step is mandatory:

```sh
# Reject PRs where the manifest is out of sync with the filesystem.
diff <(ls migrations/*.sql | xargs -n1 basename | sed 's/\.sql$//' | sort) \
     <(grep -v '^HEAD:\|^#\|^$' migrations/MANIFEST | sort)

# Reject PRs where HEAD doesn't match the highest entry.
[ "$(grep -v '^HEAD:\|^#\|^$' migrations/MANIFEST | sort | tail -1)" \
  = "$(awk -F': ' '/^HEAD:/{print $2}' migrations/MANIFEST)" ]
```

Without the CI guard the manifest drifts within a release or two and the
collision-detection property is lost. This repo uses timestamps for the
zero-maintenance default; pick the manifest pattern if the team has a
strong preference for sequential numbering and is willing to own the CI
infrastructure.

### Same migration, two formats

golang-migrate (paired files):

```sql
-- 000001_create_users.up.sql
CREATE TABLE users (
    id BIGSERIAL PRIMARY KEY,
    email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- 000001_create_users.down.sql
DROP TABLE users;
```

goose (single file with annotations):

```sql
-- +goose Up
CREATE TABLE users (
    id BIGSERIAL PRIMARY KEY,
    email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE users;
```

For a function/trigger body whose semicolons would confuse goose's default
splitter:

```sql
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION foo() RETURNS TRIGGER AS $$
BEGIN
    -- many statements; with semicolons;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
```

For DDL that cannot run inside a transaction (`CREATE INDEX CONCURRENTLY`,
`VACUUM`, some `ALTER TYPE` cases):

```sql
-- +goose NO TRANSACTION

-- +goose Up
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS users_email_uniq ON users(email);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS users_email_uniq;
```

> [!IMPORTANT]
> Migrations with both transactional and non-transactional statements have
> to be split into two files. There is no way to mix them in goose;
> golang-migrate has no notion of transaction-wrapping at all.

## The test suite

| Test                            | Question it answers |
|---------------------------------|---------------------|
| `TestLegacyOnly`                | Does the legacy set still apply cleanly on its own? |
| `TestPipelineFromScratch`       | Does a fresh deploy work end-to-end (legacy then goose)? |
| `TestPipelineOnExistingLegacyDB`| Cutover scenario: legacy already applied with real data, then we deploy pipeline-aware code. Does data survive? |
| `TestPipelineIdempotent`        | Re-running the pipeline is a no-op? (Application startup re-runs it every boot.) |
| `TestGooseFullDown`             | Does goose's down migration revert *only* goose-owned schema, leaving legacy schema alone? |
| `TestRedoGooseHead`             | Is the head goose migration's down→up round-trip stable? |
| `TestPRWorkflow`                | Apply the PR on top of populated main → roll it back → re-apply. Data preserved, migration replays cleanly. |
| `TestLegacyDirtyRecovery`       | A legacy migration fails partway, leaving `dirty=true`. Manual fix + `legacy-force` + retry works. |
| `TestGooseOutOfOrder`           | A feature branch lands a migration timestamped *between* two already-applied versions. Goose rejects by default; succeeds with `WithAllowMissing`. |
| `TestNoopMigrationApplied`      | A `SELECT 1` neutralized migration is recorded as applied without changing schema. |

`TestPRWorkflow` is the realistic one for routine review. The recovery /
out-of-order tests synthesize their own migration sets (via `fstest.MapFS`)
because reproducing a broken DDL or a missing-version scenario in the real
file set would mean shipping intentionally broken files.

## Operational playbooks

### Recovering from a dirty database (legacy)

golang-migrate sets `schema_migrations.dirty = true` before applying a
migration and clears it on success. A failure mid-flight leaves `dirty=true`
and refuses all further migrations until you intervene.

```sh
# 1. Inspect.
go run ./cmd/migrate legacy-version
# version=2 dirty=true

# 2. Decide what state the schema is actually in. Did the failed migration
#    apply nothing, or did it apply some statements before erroring?
psql "$DATABASE_URL" -c '\d widgets'

# 3. Manually undo whatever partially applied. Either drop the half-created
#    objects, or finish them by hand if rolling back is harder than rolling
#    forward.

# 4. Force the version to whatever the schema actually represents. If the
#    failed migration applied nothing, force back to the previous version.
go run ./cmd/migrate legacy-force 1

# 5. Fix the broken migration in the source tree (or replace it with a
#    no-op — see "Neutralizing a broken migration" below) and re-deploy.
go run ./cmd/migrate up
```

`legacy-force -1` is also valid — it tells golang-migrate "the database is
at version nothing", useful for completely resetting state.

### Recovering from a partial-failure goose migration

> [!NOTE]
> goose has no `dirty` flag — that's a deliberate departure from
> golang-migrate. There is no "force" command to clear; recovery is purely
> manual.

If a migration fails partway:

- The version is *not* recorded in `goose_db_version`.
- Any DDL that did execute before the failure is still in the schema.
- The next `up` will retry the failed migration from the top — which usually
  fails again, this time on the half-applied state (`relation already exists`,
  `column already exists`, etc.).

Recipe:

```sh
# 1. Look at goose status.
go run ./cmd/migrate goose-status

# 2. Reverse anything the failing migration partially created.
psql "$DATABASE_URL" -c 'DROP TABLE IF EXISTS the_partial_table;'

# 3. Fix the migration file. Re-run.
go run ./cmd/migrate up
```

Keep migration files small to minimize the size of the partial-failure blast
radius. A migration that does ten things will fail on number 7 and leave the
first six in place; a migration that does one thing either fully applies or
leaves no trace.

### Out-of-order (missing) migrations in goose

A common pattern: feature branch A creates `20260101000004_foo.sql` and
ships. Feature branch B was started earlier with `20260101000003_bar.sql`,
sat in review, and lands later. Production now has 4 applied but 3 is new.

Default goose behavior: refuse to apply 3 because there is a more recent
version already in `goose_db_version`. The CLI prints the missing version
and exits non-zero.

Opt-in to apply it anyway:

```sh
go run ./cmd/migrate goose-up-allow-missing
```

The library equivalent is `migrate.UpAllowMissing(ctx, db)` (which calls
`goose.UpContext(ctx, db, ".", goose.WithAllowMissing())`).

> [!CAUTION]
> Allow-missing is unsafe when the missing migration depends on schema state
> that the newer migration already changed. Example: version 4 dropped a
> column; version 3 references it. Allow-missing applies version 3 against
> a schema where the column no longer exists — it will fail or, worse, half-
> apply. The fix is to renumber the older migration to a higher timestamp
> and rewrite it against the current schema.

Default to refusing missing migrations and only flip the flag after
specifically reviewing the dependency between the missing version and what
came after.

### Neutralizing a broken migration

You shipped a migration with broken DDL. Some environments applied it
successfully; others failed partway and you fixed them by hand. You cannot
delete the file: the environments that successfully applied it have the
version recorded in their tracking table, and removing the file would make
goose treat their state as "ahead of HEAD" and warn forever.

Pattern: replace the file's body with a no-op.

```sql
-- +goose Up
SELECT 1;

-- +goose Down
SELECT 1;
```

`migrations/20260101000005_noop_neutralized.sql` in this repo is an example.
Fresh databases will run the harmless `SELECT 1` and record the version;
existing databases are already at the version and skip the file entirely.

The actual *fix* for the schema lives in a follow-up migration with a new
version. Document the incident in the commit that introduces the
neutralization so future readers understand why this slot is empty.

#### Empty file portability notes

- **golang-migrate**: officially supports empty migration files, but on some
  drivers (notably MariaDB) an empty `.up.sql`/`.down.sql` causes
  `Error 1065: Query was empty` (golang-migrate#244). Postgres/pgx tolerates
  it. The portable choice is a single `SELECT 1;` or a comment with a
  trailing semicolon.
- **goose**: requires the `-- +goose Up` annotation to be present. Files
  with annotations and no statements parse fine, but goose flags them as
  having no SQL on some versions. An explicit `SELECT 1;` keeps every
  version of every parser happy.

> [!TIP]
> Use `SELECT 1;` everywhere as the no-op body — it's the lowest common
> denominator across drivers and parsers.

## PR review checklist

- **`Down` actually undoes `Up`.** `TestGooseFullDown` enforces it for the
  goose set, but skim the file too — a missing `DROP TRIGGER` is easy to
  miss.
- **Replay safety after rollback.** If a migration → roll back → migration
  doesn't work, the rollback is broken. `TestPRWorkflow` is the guard.
- **Concurrent indexes use `IF [NOT] EXISTS`.** Without it, a partial
  failure leaves an `INVALID` index and the next `Up` blows up.
- **Destructive `Down` migrations.** `Down` for a column drop *cannot* truly
  undo the change. Either make it a no-op with a comment, or restore the
  column with `NULL`s and accept that the data is gone.
- **Long-running migrations.** Adding a column with a default on a billion-
  row table will lock the table. Goose has no built-in chunking — you write
  the migration in two phases (`ADD COLUMN NULL` → backfill → `SET NOT
  NULL`) yourself, one phase per file.
- **`-- +goose StatementBegin` whenever a body contains `;`.** Function
  bodies, `DO $$ ... $$`, multi-statement triggers. The default splitter
  treats every `;` as a statement boundary, which silently truncates your
  function definition.
- **`-- +goose NO TRANSACTION` for non-transactional DDL.** `CREATE INDEX
  CONCURRENTLY` inside an implicit transaction errors at runtime, not at
  parse time — easy to miss in local testing if your local DB has the index
  already.
- **No new files in `migrations-golang-migrate/`.** That tree is frozen.
  Every new migration goes to `migrations/`. Enforce this with a CI check
  that errors on changes under `migrations-golang-migrate/`.

## Spanner caveats

The pipeline and review patterns above transfer directly to GCP Spanner.
The *contents* of migrations need adjusting because Spanner's DDL semantics
differ from Postgres in ways that affect data preservation.

> [!WARNING]
> The Spanner emulator diverges meaningfully from production on interleaved
> tables, FK validation timing, some `ALTER TABLE` combinations, and index
> backfill behavior. Use the emulator for application-code tests; use a
> real Spanner instance (in a sandbox project) for migration tests.

### No transactional DDL → keep migrations atomic and idempotent

Every Spanner schema migration is its own implicit batch. A failure leaves
the schema partway updated, and statements cannot be wrapped in `BEGIN/
COMMIT` to undo.

> [!IMPORTANT]
> One DDL operation per migration file. A migration that fails halfway
> through five `ALTER TABLE`s is much harder to recover from than five
> migrations that each do one thing.

- Make every DDL statement guard against partial state: `CREATE TABLE IF
  NOT EXISTS`, `DROP COLUMN IF EXISTS` (Spanner supports these).
- Goose's `-- +goose NO TRANSACTION` is effectively the default.

### Data preservation: stage every change in three migrations

> [!IMPORTANT]
> Because there is no transactional wrap and reverts cannot un-touch data,
> schema changes that affect existing data must be staged across multiple
> migrations. Do not try to add+backfill+constrain in one file.

The canonical pattern for adding a `NOT NULL` column with a backfill:

```sql
-- migration N: add the column nullable
-- +goose Up
ALTER TABLE orders ADD COLUMN status STRING(MAX);

-- migration N+1: backfill (run as DML, not DDL)
-- +goose Up
UPDATE orders SET status = 'pending' WHERE status IS NULL;

-- migration N+2: tighten the constraint
-- +goose Up
ALTER TABLE orders ALTER COLUMN status STRING(MAX) NOT NULL;
```

Three migrations, three deploys (or three steps in one deploy). Each step is
individually safe to retry; nothing rolls back data.

The same pattern applies for:
- **Renaming a column**: add the new column, dual-write from app, backfill,
  switch reads, drop the old column. Five migrations, several deploys.
- **Dropping a column**: stop writing it (deploy), wait, drop. Two
  migrations, one deploy gap.
- **Adding a foreign key**: Spanner validates existing rows when the FK is
  added. Backfill the source column to be valid first; then add the FK in a
  migration that has no other DDL.

### No `CREATE INDEX CONCURRENTLY`

Use plain `CREATE INDEX`; Spanner backfills asynchronously.

> [!WARNING]
> The DDL returning success means *queued*, not *usable*. Application code
> that assumes the index is live will fall back to a full scan until the
> backfill finishes. Poll `INFORMATION_SCHEMA.INDEXES.INDEX_STATE` from a
> separate post-deploy check before relying on the index.

### Data type translation cheat-sheet

| Postgres type            | Spanner equivalent                         |
|--------------------------|--------------------------------------------|
| `BIGSERIAL`              | `INT64` + application-generated UUID/ULID  |
| `TEXT`                   | `STRING(MAX)`                              |
| `TIMESTAMPTZ`            | `TIMESTAMP`                                |
| `BOOLEAN`                | `BOOL`                                     |
| `BYTEA`                  | `BYTES(MAX)`                               |
| `JSONB`                  | `JSON`                                     |
| `UNIQUE INDEX`           | `CREATE UNIQUE INDEX` (no `CONCURRENTLY`)  |
| `FOREIGN KEY`            | Supported, but validates on add — see above |

> [!CAUTION]
> `SERIAL`/`BIGSERIAL` are the biggest catch: Spanner has no auto-
> incrementing integer. Either generate IDs in the application (UUID, ULID,
> snowflake) or use Spanner's `GENERATE_UUID()` default. Migrating an
> existing PG schema to Spanner cannot be a syntactic translation — the
> ID strategy needs to be redesigned at the application layer first.

### Goose's `spanner` dialect is less battle-tested than `postgres`

> [!CAUTION]
> Pin a goose version and read the changelog before bumping. The `spanner`
> dialect has fewer users than `postgres`, so regressions land less often
> but are also caught less often. Run the migration test suite against a
> real Spanner sandbox in CI before any goose version bump.

## Dependencies

- `github.com/pressly/goose/v3` — the new migration runner.
- `github.com/golang-migrate/migrate/v4` — the legacy runner, still in the
  pipeline during cutover.
- `github.com/jackc/pgx/v5/stdlib` — `database/sql` driver.
- `github.com/testcontainers/testcontainers-go` + the postgres module.
- `github.com/stretchr/testify/require`.
