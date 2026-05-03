package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	migratepg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"

	legacymigrations "go.flaticols.dev/db-migration-example/migrations-golang-migrate"
)

// newLegacy builds a *migrate.Migrate against the embedded legacy file set.
//
// We deliberately never call m.Close() on the returned value: the postgres
// database driver's Close() closes the underlying *sql.DB, but that DB is
// owned by the caller and will be reused (e.g. for the goose pipeline that
// runs after legacy). The iofs source holds no resources worth releasing,
// so letting the value go to GC is fine.
func newLegacy(db *sql.DB) (*migrate.Migrate, error) {
	src, err := iofs.New(legacymigrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("legacy iofs source: %w", err)
	}
	drv, err := migratepg.WithInstance(db, &migratepg.Config{})
	if err != nil {
		return nil, fmt.Errorf("legacy postgres driver: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "postgres", drv)
	if err != nil {
		return nil, fmt.Errorf("legacy migrate.NewWithInstance: %w", err)
	}
	return m, nil
}

// LegacyUp applies any unapplied golang-migrate migrations. ErrNoChange is
// treated as success — that's the steady state once the legacy set is fully
// applied and we've stopped adding to it.
func LegacyUp(_ context.Context, db *sql.DB) error {
	m, err := newLegacy(db)
	if err != nil {
		return err
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("legacy up: %w", err)
	}
	return nil
}

// LegacyForce manually sets the schema_migrations row to (version, dirty=false).
// This is the recovery path when a golang-migrate migration partially applied
// and left the dirty flag set: you fix the schema by hand, decide what
// version the DB is actually at, then call Force to clear the flag and let
// subsequent migrations resume.
//
// Use -1 to mark the database as "before any migration" (a clean slate from
// golang-migrate's perspective; the schema itself is untouched).
func LegacyForce(_ context.Context, db *sql.DB, version int) error {
	m, err := newLegacy(db)
	if err != nil {
		return err
	}
	if err := m.Force(version); err != nil {
		return fmt.Errorf("legacy force(%d): %w", version, err)
	}
	return nil
}

// LegacyVersion returns the current legacy migration version and dirty flag.
// (0, false, migrate.ErrNilVersion) means the schema_migrations table either
// doesn't exist yet or has no rows.
func LegacyVersion(_ context.Context, db *sql.DB) (version uint, dirty bool, err error) {
	m, err := newLegacy(db)
	if err != nil {
		return 0, false, err
	}
	defer closeSourceOnly(m)
	v, d, err := m.Version()
	if err != nil && !errors.Is(err, migrate.ErrNilVersion) {
		return 0, false, fmt.Errorf("legacy version: %w", err)
	}
	return v, d, err
}

// closeSourceOnly closes the embedded source but leaves the *sql.DB alone —
// the DB is owned by the caller and will be reused by the goose runner.
// migrate.Migrate.Close() would close both; we only want the source half.
func closeSourceOnly(m *migrate.Migrate) {
	srcErr, _ := m.Close()
	_ = srcErr
}
