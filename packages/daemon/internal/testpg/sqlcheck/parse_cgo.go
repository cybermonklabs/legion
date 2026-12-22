//go:build cgo

package sqlcheck

import (
	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/libpgquery"
)

// parseJSON is the parse tree PostgreSQL's parser reads in text, as pg_query_go's JSON, one call of
// libpg_query at a time with every other package's (libpgquery.Lock). pg_query_go defines
// ParseToJSON only where cgo builds libpg_query; parse_nocgo.go lets the package compile where it
// is off.
func parseJSON(text string) (string, error) {
	libpgquery.Lock.Lock()
	defer libpgquery.Lock.Unlock()
	return pg_query.ParseToJSON(text)
}
