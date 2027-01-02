//go:build cgo

package waysback

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// scanned is a top-level statement as PostgreSQL's own scanner reads it: the offset of its first
// token that is no comment, and the offset of its terminating semicolon, or -1 at the end of the text.
type scanned struct{ start, semicolon int }

func scannedStatements(text string) ([]scanned, error) {
	result, err := pgquery.Scan(text)
	if err != nil {
		return nil, err
	}
	var statements []scanned
	start := -1
	for _, token := range result.Tokens {
		switch token.Token {
		case pgquery.Token_SQL_COMMENT, pgquery.Token_C_COMMENT:
		case pgquery.Token_ASCII_59:
			if start >= 0 {
				statements = append(statements, scanned{start, int(token.Start)})
			}
			start = -1
		default:
			if start < 0 {
				start = int(token.Start)
			}
		}
	}
	if start >= 0 {
		statements = append(statements, scanned{start, -1})
	}
	return statements, nil
}

func splitStatements(text string) ([]scanned, error) {
	statements, err := split(text)
	if err != nil {
		return nil, err
	}
	var got []scanned
	for _, s := range statements {
		semicolon := -1
		if s.end > 0 && text[s.end-1] == ';' {
			semicolon = s.end - 1
		}
		got = append(got, scanned{s.start, semicolon})
	}
	return got, nil
}

// legiond builds with CGO_ENABLED=0, so the runner cannot link PostgreSQL's parser; its split must
// read each statement where PostgreSQL's scanner reads it.
func TestTheSplitReadsEachStatementWherePostgreSQLsScannerDoes(t *testing.T) {
	t.Parallel()
	inputs := map[string]string{
		"a comment that a carriage return ends":   "insert into notes values (2); -- a comment\rCOMMIT;\rselect 2;",
		"a dollar quote whose tag is not ASCII":   "DO $é$ BEGIN RAISE NOTICE 'first; second'; END $é$;",
		"an identifier with a dollar":             "select é$x$, a$b, c$1 from notes; select $1;",
		"an identifier with two dollars in a row": "select a$$b$ from notes; commit; select c$b$ from notes;",
		"nested block comments":                   "/* outer /* inner; */ still; */ select 1; /* ; */ select 2",
		"an escape string":                        "select E'it\\'s; here'; select e'\\\\'; select 'plain''s;';",
		"a quoted identifier":                     `select "semi;colon"""; select 1`,
		"a Unicode string":                        "select U&'d\\0061t;a'; select 1;",
		"a dollar quote inside a dollar quote":    "do $outer$ begin execute $inner$select 1; select 2$inner$; end $outer$; select 3;",
		"empty statements":                        ";; select 1;;",
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if block, err := migrations.WayBackOf(migration); err == nil {
			inputs["the way back of "+migration.Name] = block
		}
	}
	for name, text := range store.SQLFiles() {
		inputs["the store's "+name] = text
	}
	if len(inputs) < 20 {
		t.Fatalf("UNKNOWN: the test holds %d inputs, so it compared almost nothing", len(inputs))
	}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		text := inputs[name]
		want, err := scannedStatements(text)
		if err != nil {
			t.Errorf("%s: PostgreSQL's scanner refuses it: %v", name, err)
			continue
		}
		got, err := splitStatements(text)
		if err != nil {
			t.Errorf("%s: the split refuses what PostgreSQL's scanner reads: %v", name, err)
			continue
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the split reads the statements %s, PostgreSQL's scanner %s", name, fmt.Sprint(got), fmt.Sprint(want))
		}
	}
}
