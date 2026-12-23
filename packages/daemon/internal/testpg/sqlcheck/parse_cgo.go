//go:build cgo

package sqlcheck

import (
	"sync"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// parseMu serializes the SQL and PL/pgSQL calls into libpg_query.
var parseMu sync.Mutex

// parseJSON returns the parse tree of text. pg_query_go defines ParseToJSON only where cgo
// builds libpg_query; parse_nocgo.go lets the package compile where it is off.
func parseJSON(text string) (string, error) {
	parseMu.Lock()
	defer parseMu.Unlock()
	return pg_query.ParseToJSON(text)
}
