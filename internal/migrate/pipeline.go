package migrate

import (
	"context"
	"database/sql"
	"fmt"
)

// Pipeline runs the full migration pipeline: golang-migrate (legacy set)
// first, then goose (modern set). This is what production code should call
// at startup during the coexistence window.
//
// The two tools track state in different tables (schema_migrations vs.
// goose_db_version) so they coexist without interference. Once the legacy
// set is frozen and every environment has applied it, you can remove the
// LegacyUp call here and eventually delete migrations-golang-migrate/
// entirely.
func Pipeline(ctx context.Context, db *sql.DB) error {
	if err := LegacyUp(ctx, db); err != nil {
		return fmt.Errorf("pipeline legacy step: %w", err)
	}
	if err := Up(ctx, db); err != nil {
		return fmt.Errorf("pipeline goose step: %w", err)
	}
	return nil
}
