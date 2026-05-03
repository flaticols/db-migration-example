-- ============================================================================
-- NEUTRALIZED MIGRATION
--
-- This file occupies a version slot that USED to contain broken DDL. The
-- broken DDL was deployed to staging, partially applied, rolled back by
-- hand, and would have stayed in goose_db_version on those environments.
--
-- We cannot delete the file: production environments that *did* successfully
-- apply the broken DDL still have version 20260101000005 recorded, and
-- removing the file would make goose treat their state as "ahead of HEAD"
-- — every status command would warn forever.
--
-- Instead we replace the contents with a no-op. Fresh databases run a
-- harmless `SELECT 1` and record the version; existing databases are
-- already at this version and skip the file entirely.
--
-- The actual fix lives in a *follow-up* migration with a new version
-- (here, the next file you add). Document the incident in the commit that
-- introduced this neutralization.
--
-- Both golang-migrate and goose accept files with no statements on most
-- drivers, but `SELECT 1` is the portable belt-and-braces option:
--   - golang-migrate's MariaDB driver returns "Query was empty" on empty
--     migrations (golang-migrate#244). Postgres/pgx tolerate it.
--   - goose's parser is fine with an annotation-only file but flags it as
--     "no SQL statements" in some versions; an explicit no-op silences it.
-- ============================================================================

-- +goose Up
SELECT 1;

-- +goose Down
SELECT 1;
