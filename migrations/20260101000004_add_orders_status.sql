-- The first goose migration written *after* the cutover from golang-migrate.
-- This is the typical post-cutover migration pattern: small, additive, and
-- written so it can be safely re-run on databases that already have the
-- legacy set applied.

-- +goose Up
ALTER TABLE orders ADD COLUMN status TEXT NOT NULL DEFAULT 'pending';

-- +goose Down
ALTER TABLE orders DROP COLUMN status;
