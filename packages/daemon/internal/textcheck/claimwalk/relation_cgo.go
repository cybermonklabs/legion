//go:build cgo

package claimwalk

import (
	"errors"
	"sync"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"github.com/pganalyze/pg_query_go/v6/parser"
)

// The package's calls of libpg_query stand in this file because pg_query_go
// defines Scan, Parse, ParseToJSON and parser.Error only where cgo builds
// libpg_query. The walk runs only where cgo is on; relation_nocgo.go lets the
// package compile where it is off, as in the cross builds of CI's vet of the
// darwin build.

// libpgQuery makes the package's calls of libpg_query one at a time:
// pg_query_scan and pg_query_parse each point the process's standard error
// at a pipe of their own until they return, so two calls at once can leave
// it at a pipe one of them has closed. ParseJSON takes it too, so a reading
// of SQL outside the walk waits for the walk's calls in the same process.
var libpgQuery sync.Mutex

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

// ParseJSON gives the parse tree PostgreSQL's parser reads in reading, as
// pg_query_go's JSON, one call at a time with the walk's (libpgQuery). Code
// outside the walk that parses SQL with libpg_query calls it, such as the
// read fence's test that classes the statements the walk lists.
func ParseJSON(reading string) (string, error) {
	libpgQuery.Lock()
	defer libpgQuery.Unlock()
	return pg_query.ParseToJSON(reading)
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
