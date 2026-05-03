// Tiny CLI around the internal/migrate package. Reads DATABASE_URL from the
// environment.
//
//	DATABASE_URL=postgres://user:pass@host:5432/db?sslmode=disable \
//	    go run ./cmd/migrate up
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"

	_ "github.com/jackc/pgx/v5/stdlib"

	"go.flaticols.dev/db-migration-example/internal/migrate"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL not set")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer db.Close()

	ctx := context.Background()
	cmd, rest := args[0], args[1:]

	switch cmd {
	// Pipeline (production startup): legacy then goose.
	case "up":
		return migrate.Pipeline(ctx, db)

	// Goose-only commands.
	case "goose-up":
		return migrate.Up(ctx, db)
	case "goose-up-by-one":
		return migrate.UpByOne(ctx, db)
	case "goose-up-to":
		v, err := parseVersion(rest, "goose-up-to")
		if err != nil {
			return err
		}
		return migrate.UpTo(ctx, db, v)
	case "goose-up-allow-missing":
		return migrate.UpAllowMissing(ctx, db)
	case "goose-down-to":
		v, err := parseVersion(rest, "goose-down-to")
		if err != nil {
			return err
		}
		return migrate.DownTo(ctx, db, v)
	case "goose-redo":
		return migrate.Redo(ctx, db)
	case "goose-status":
		return migrate.Status(ctx, db)
	case "goose-version":
		v, err := migrate.Version(ctx, db)
		if err != nil {
			return err
		}
		fmt.Println(v)
		return nil

	// Legacy (golang-migrate) commands.
	case "legacy-up":
		return migrate.LegacyUp(ctx, db)
	case "legacy-force":
		v, err := parseInt(rest, "legacy-force")
		if err != nil {
			return err
		}
		return migrate.LegacyForce(ctx, db, v)
	case "legacy-version":
		v, dirty, err := migrate.LegacyVersion(ctx, db)
		if err != nil {
			return err
		}
		fmt.Printf("version=%d dirty=%t\n", v, dirty)
		return nil

	default:
		return usage()
	}
}

func parseVersion(args []string, cmd string) (int64, error) {
	if len(args) != 1 {
		return 0, fmt.Errorf("%s requires a target version", cmd)
	}
	v, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: parse version: %w", cmd, err)
	}
	return v, nil
}

func parseInt(args []string, cmd string) (int, error) {
	if len(args) != 1 {
		return 0, fmt.Errorf("%s requires a numeric argument", cmd)
	}
	v, err := strconv.Atoi(args[0])
	if err != nil {
		return 0, fmt.Errorf("%s: parse int: %w", cmd, err)
	}
	return v, nil
}

func usage() error {
	return errors.New(`usage: migrate <command>

production:
  up                          run the full pipeline: legacy then goose

goose:
  goose-up                    apply all pending goose migrations
  goose-up-by-one             apply the next single pending goose migration
  goose-up-to <version>       apply goose migrations up to (inclusive)
  goose-up-allow-missing      apply pending including out-of-order migrations
  goose-down-to <version>     roll back goose to (but not including) version
  goose-redo                  roll back and re-apply the last goose migration
  goose-status                show goose migration status
  goose-version               print current goose version

legacy (golang-migrate):
  legacy-up                   apply all pending legacy migrations
  legacy-force <version>      set schema_migrations row to (version, dirty=false)
                              for recovery from a partial-failure dirty state
  legacy-version              print current legacy version and dirty flag

env:
  DATABASE_URL                postgres connection string`)
}
