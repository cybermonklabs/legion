//go:build !cgo

package sqlcheck

import "errors"

var errNoParser = errors.New("sqlcheck classes SQL with PostgreSQL's parser (libpg_query through pg_query_go), which needs cgo (CGO_ENABLED=1), and this build has cgo off")

func parseJSON(string) (string, error) {
	return "", errNoParser
}
