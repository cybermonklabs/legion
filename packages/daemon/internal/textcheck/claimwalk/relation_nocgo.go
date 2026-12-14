//go:build !cgo

package claimwalk

import (
	"errors"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// This file gives relation_cgo.go's names where cgo is off, as in the cross
// builds of CI's vet of the darwin build, so that the package and the tests
// that import it compile there. pg_query_go builds libpg_query only with cgo,
// and without it the walk cannot read SQL: it refuses before it loads any
// source (libpgQueryMissing), and scan, parse and ParseJSON refuse every
// reading rather than misread it. The walk runs only where cgo is on.

// errNoLibpgQuery refuses every reading of SQL in a build without cgo.
var errNoLibpgQuery = errors.New("the claims walk reads SQL with PostgreSQL's parser (libpg_query through pg_query_go), which needs cgo (CGO_ENABLED=1), and this build has cgo off")

// libpgQueryMissing is errNoLibpgQuery: this build has no libpg_query.
func libpgQueryMissing() error {
	return errNoLibpgQuery
}

// scan refuses reading: this build has no PostgreSQL scanner.
func scan(string) ([]*pg_query.ScanToken, error) {
	return nil, errNoLibpgQuery
}

// parse refuses reading: this build has no PostgreSQL parser.
func parse(string) (*pg_query.ParseResult, error) {
	return nil, errNoLibpgQuery
}

// ParseJSON refuses reading: this build has no PostgreSQL parser.
func ParseJSON(string) (string, error) {
	return "", errNoLibpgQuery
}

// refusalCursor gives no place: no refusal of this build's comes from
// libpg_query.
func refusalCursor(error) (int, bool) {
	return 0, false
}
