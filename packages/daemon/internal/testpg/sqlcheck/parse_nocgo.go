//go:build !cgo

package sqlcheck

import "errors"

// errNoParser refuses every text in a build without cgo: pg_query_go builds libpg_query only with
// cgo, so such a build cannot class a statement, and every statement sent under a tree scope is
// reported as not classed rather than passed.
var errNoParser = errors.New("sqlcheck classes SQL with PostgreSQL's parser (libpg_query through pg_query_go), which needs cgo (CGO_ENABLED=1), and this build has cgo off")

// parseJSON refuses text: this build has no PostgreSQL parser.
func parseJSON(string) (string, error) {
	return "", errNoParser
}
