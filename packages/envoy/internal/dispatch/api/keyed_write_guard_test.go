//go:build !race

// The test is static: it reads the store's migrations as text, so the race detector adds nothing
// to it.

package api

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// moduleRoot is the envoy module's root, from this package.
const moduleRoot = "../../.."

// sqlWhitespace collapses the whitespace of a statement, so a clause written across several
// lines of a raw string reads as one line.
var sqlWhitespace = regexp.MustCompile(`\s+`)

// sqlFunctionDefinition is the head of a create function in a migration: its name, after the
// schema that qualifies it where one does (public.), up to the parenthesis that opens its argument
// list. readSQLFunctions reads the list to the parenthesis that balances it, and the body after it.
// The name is the bare one, which a call matches (writingCallOf) with or without its schema.
var sqlFunctionDefinition = regexp.MustCompile(
	`(?i)create\s+(?:or\s+replace\s+)?function\s+(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)\s*\(`)

// sqlFunctionBodyStart opens a create function's body in one of the two forms the migrations
// write: a dollar quote, its tag empty or a name ($$, $guard$), or the SQL standard's begin atomic.
var sqlFunctionBodyStart = regexp.MustCompile(`(?i)\$(?:[a-z_][a-z0-9_]*)?\$|\bbegin\s+atomic\b`)

// sqlAtomicToken is, in a begin atomic body, a comment, a string or a quoted name, each read whole
// so that no word in it counts, or a case or an end keyword: the end that closes no case closes
// the body.
var sqlAtomicToken = regexp.MustCompile(
	`(?is)--[^\n]*|/\*.*?\*/|\be'(?:[^'\\]|\\.|'')*'|'(?:[^']|'')*'|"(?:[^"]|"")*"|\b(case|end)\b`)

// sqlFunction is one overload of a SQL function a migration creates: its name, and its argument
// list lower-cased with its whitespace collapsed and trimmed. Postgres tells a name's overloads
// apart by their argument types, so `create or replace function` with the list of an overload
// replaces that overload alone, and a list of other types adds another beside it. The same types
// spelt otherwise read here as another overload, which keeps the earlier body: that can add a name
// to writingFunctions, never drop one.
type sqlFunction struct{ name, arguments string }

// readSQLFunctions sets, in the order sql defines them, the body of each create function in sql
// (sqlFunctionDefinition) by its overload, lower-cased with its whitespace collapsed. A head in a
// comment (pgmigrate.WithoutComments) defines nothing. A definition runs at most to the next head,
// or to the end of sql, and its argument list and its body are read there alone, so a body is never
// taken from a later definition. A definition whose argument list does not close there, or whose
// body is in no form sqlFunctionBodyOf reads, is an error that names the function.
func readSQLFunctions(sql string, bodies map[sqlFunction]string) error {
	blanked := pgmigrate.WithoutComments(sql)
	heads := sqlFunctionDefinition.FindAllStringSubmatchIndex(blanked, -1)
	for n, head := range heads {
		definition := sql
		if n+1 < len(heads) {
			definition = sql[:heads[n+1][0]]
		}
		name, end := strings.ToLower(definition[head[2]:head[3]]), -1
		for i, depth := head[1], 1; i < len(definition) && end < 0; i++ {
			switch definition[i] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					end = i
				}
			}
		}
		if end < 0 {
			return fmt.Errorf("the argument list of %s has no closing parenthesis before the next definition", name)
		}
		body, err := sqlFunctionBodyOf(definition[end:])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		arguments := strings.TrimSpace(sqlWhitespace.ReplaceAllString(strings.ToLower(definition[head[1]:end]), " "))
		bodies[sqlFunction{name, arguments}] = sqlWhitespace.ReplaceAllString(strings.ToLower(body), " ")
	}
	return nil
}

func TestReadSQLFunctionsKeepsHeadsOutsideComments(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{
		`select '/*';`,
		`select '--' as x; `,
		`/* /* */ create function hidden() returns void as $$ select 1 $$; */`,
	} {
		bodies := map[sqlFunction]string{}
		sql := prefix + "\ncreate function visible() returns void as $$ insert into t values ('--'); $$;"
		if err := readSQLFunctions(sql, bodies); err != nil {
			t.Fatal(err)
		}
		if len(bodies) != 1 || bodies[sqlFunction{"visible", ""}] != " insert into t values ('--'); " {
			t.Errorf("after %q the guard reads %v, want only visible with its original body", prefix, bodies)
		}
	}
}

// sqlFunctionBodyOf is the body of the create function whose text from the end of its argument
// list to the next definition, or to the end of its file, is rest: the text a dollar quote holds,
// to the next quote of the same tag, or a begin atomic body's statements, to the end that closes
// it (sqlAtomicToken). A statement that ends before either form opens, and a quote or an end
// that rest does not hold, are errors.
func sqlFunctionBodyOf(rest string) (string, error) {
	start := sqlFunctionBodyStart.FindStringIndex(rest)
	if start == nil || strings.Contains(rest[:start[0]], ";") {
		return "", errors.New("no body in a form the guard reads, a dollar quote or begin atomic, before the statement ends")
	}
	opening, statements := rest[start[0]:start[1]], rest[start[1]:]
	if strings.HasPrefix(opening, "$") {
		body, _, closed := strings.Cut(statements, opening)
		if !closed {
			return "", fmt.Errorf("no %s closes its body before the next definition", opening)
		}
		return body, nil
	}
	depth := 0
	for _, token := range sqlAtomicToken.FindAllStringSubmatchIndex(statements, -1) {
		switch {
		case token[2] < 0:
		case strings.EqualFold(statements[token[2]:token[3]], "case"):
			depth++
		case depth > 0:
			depth--
		default:
			return statements[:token[0]], nil
		}
	}
	return "", errors.New("no end closes its begin atomic body before the next definition")
}

// writingFunctions is every SQL function the module's migrations create of which an overload, as
// the latest migration to define that overload leaves it, writes a row - a write statement of its
// own, or a call of another such function - read from the migrations under root. A call names a
// function, never one of its overloads, so a name writes when any of its overloads does.
// A baseline defines no function of its own: it creates again, as pg_dump writes it, each function
// the files it covers left, so it is not read, and the last file that defines a function stays the
// one that does.
func writingFunctions(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "internal", "dispatch", "store", "migrations", "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", root)
	}
	slices.Sort(paths)
	bodies := map[sqlFunction]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if pgmigrate.IsBaselineText(string(data)) {
			continue
		}
		if err := readSQLFunctions(string(data), bodies); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	writing := map[string]bool{}
	for changed := true; changed; {
		changed = false
		calls := writingCallOf(slices.Collect(maps.Keys(writing)))
		for function, body := range bodies {
			if !writing[function.name] && (keyedwrite.WriteStatement.MatchString(body) || (calls != nil && calls.MatchString(body))) {
				writing[function.name], changed = true, true
			}
		}
	}
	return slices.Sorted(maps.Keys(writing)), nil
}

// writingCallOf matches a call of any of functions, nil when there are none.
func writingCallOf(functions []string) *regexp.Regexp {
	if len(functions) == 0 {
		return nil
	}
	return regexp.MustCompile(`\b(?:` + strings.Join(functions, "|") + `)\s*\(`)
}

// TestTheWritingSQLFunctionsAreTheKeyedWriteAnalyzersList holds keyedwrite.WritingSQLFunctions to
// the migrations. The code-rule analyzer keyedwrite (internal/lint/keyedwrite) refuses a bare pool
// statement that a keyed route's handler reaches when the statement writes a row, and a statement
// that calls a SQL function of that list writes one as surely as an insert does, so a select of
// it is refused too: what KEY_COMMITTED rests on (markRequestKeyCommitted). The list must be
// every SQL function the store's migrations create of which an overload, as the latest migration
// to define that overload leaves it, writes a row (writingFunctions): a migration that adds such a
// function, or makes one write or stop writing, fails here until the list says the same.
func TestTheWritingSQLFunctionsAreTheKeyedWriteAnalyzersList(t *testing.T) {
	t.Parallel()
	writing, err := writingFunctions(moduleRoot)
	if err != nil {
		t.Fatalf("read the SQL functions the migrations define: %v", err)
	}
	listed := keyedwrite.WritingSQLFunctions
	if slices.Equal(writing, listed) {
		return
	}
	var missing, stale []string
	for _, name := range writing {
		if !slices.Contains(listed, name) {
			missing = append(missing, name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(writing, name) {
			stale = append(stale, name)
		}
	}
	t.Fatalf("keyedwrite.WritingSQLFunctions is not the %d SQL functions the migrations define that write a row: "+
		"add %q, remove %q, and keep the list sorted with each name once", len(writing), missing, stale)
}
