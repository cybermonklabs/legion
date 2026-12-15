//go:build cgo

package sqlcheck

import pg_query "github.com/pganalyze/pg_query_go/v6"

// parseJSON is the parse tree PostgreSQL's parser reads in text, as pg_query_go's JSON. Its caller
// holds libpgQuery. pg_query_go defines ParseToJSON only where cgo builds libpg_query;
// parse_nocgo.go lets the package compile where it is off.
func parseJSON(text string) (string, error) {
	return pg_query.ParseToJSON(text)
}
