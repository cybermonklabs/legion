//go:build cgo

package claimwalk

import (
	"errors"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"github.com/pganalyze/pg_query_go/v6/parser"

	"github.com/sjawhar/legion/daemon/internal/libpgquery"
)

// The walk's calls of libpg_query stand in this file because pg_query_go
// defines Scan, Parse and parser.Error only where cgo builds libpg_query. The
// walk runs only where cgo is on; relation_nocgo.go lets the package compile
// where it is off, as in the cross builds of CI's vet of the darwin build.

// libpgQuery makes the walk's calls of libpg_query one at a time, with every
// other package's (libpgquery.Lock): pg_query_scan and pg_query_parse each
// point the process's standard error at a pipe of their own until they
// return, so two calls at once can leave it at a pipe one of them has closed.
var libpgQuery = &libpgquery.Lock

// libpgQueryMissing is nil: this build has libpg_query, so the walk can read
// SQL.
func libpgQueryMissing() error {
	return nil
}

// scan gives the tokens PostgreSQL's scanner reads in reading.
func scan(reading string) ([]*pg_query.ScanToken, error) {
	libpgQuery.Lock()
	defer libpgQuery.Unlock()
	result, err := pg_query.Scan(reading)
	if err != nil {
		return nil, err
	}
	return result.GetTokens(), nil
}

// parse gives the parse tree PostgreSQL's parser reads in reading.
func parse(reading string) (*pg_query.ParseResult, error) {
	libpgQuery.Lock()
	defer libpgQuery.Unlock()
	return pg_query.Parse(reading)
}

// refusalCursor gives the place at which err, a refusal of libpg_query's,
// places the refusal: the count of characters before it, plus one. It gives
// false where err is no refusal of libpg_query's.
func refusalCursor(err error) (int, bool) {
	var refusal *parser.Error
	if !errors.As(err, &refusal) {
		return 0, false
	}
	return refusal.Cursorpos, true
}
