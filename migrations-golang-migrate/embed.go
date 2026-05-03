// Package legacymigrations holds the historical golang-migrate migration set.
// New migrations should NOT be added here — write them as goose files in the
// sibling migrations/ directory.
package legacymigrations

import "embed"

//go:embed *.sql
var FS embed.FS
