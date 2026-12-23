//go:build !race

// The test is static: it reads the store's migrations as text, so the race detector adds nothing
// to it.

package api

import (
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

// sqlFunctionStart is the start of a migration's create function: its name, with or without the
// public schema that qualifies it. A definition's body lies between its start and the next one's.
var sqlFunctionStart = regexp.MustCompile(`(?i)create\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(`)

// sqlDollarQuote opens a dollar-quoted body, $$ or $tag$, which the same quote closes.
var sqlDollarQuote = regexp.MustCompile(`(?i)\$[a-z_]*\$`)

// sqlStandardBody is an SQL-standard body: return and its expression, or begin atomic to its end.
var sqlStandardBody = regexp.MustCompile(`(?is)\b(?:return\b.*?;|begin\s+atomic\b.*?\bend\s*;)`)

// sqlFunctionBodies is each create function of a migration's text, its name and its body: the
// first dollar-quoted string of the definition, or its SQL-standard body where that comes first.
// A definition with neither, such as one a comment names, is left out.
func sqlFunctionBodies(text string) [][2]string {
	starts := sqlFunctionStart.FindAllStringSubmatchIndex(text, -1)
	var definitions [][2]string
	for i, start := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		if body, ok := sqlFunctionBody(text[start[1]:end]); ok {
			definitions = append(definitions, [2]string{text[start[2]:start[3]], body})
		}
	}
	return definitions
}

func sqlFunctionBody(definition string) (string, bool) {
	quote := sqlDollarQuote.FindStringIndex(definition)
	standard := sqlStandardBody.FindStringIndex(definition)
	switch {
	case quote != nil && (standard == nil || quote[0] < standard[0]):
		rest := definition[quote[1]:]
		end := strings.Index(rest, definition[quote[0]:quote[1]])
		if end < 0 {
			return "", false
		}
		return rest[:end], true
	case standard != nil:
		return definition[standard[0]:standard[1]], true
	}
	return "", false
}

// writingFunctions is every SQL function the module's migrations create whose body, as the latest
// migration to define it leaves it, writes a row - a write statement of its own, or a call of
// another such function - read from the migrations under root. A baseline defines no function of
// its own: it creates again, as pg_dump writes it, each function the files it covers left, so it is
// not read, and the last file that defines a function stays the one that does.
func writingFunctions(root string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(root, "internal", "dispatch", "store", "migrations", "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no migrations under %s", root)
	}
	slices.Sort(paths)
	bodies := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if pgmigrate.IsBaselineText(string(data)) {
			continue
		}
		for _, definition := range sqlFunctionBodies(string(data)) {
			bodies[strings.ToLower(definition[0])] = sqlWhitespace.ReplaceAllString(strings.ToLower(definition[1]), " ")
		}
	}
	writing := map[string]bool{}
	for changed := true; changed; {
		changed = false
		calls := writingCallOf(slices.Collect(maps.Keys(writing)))
		for name, body := range bodies {
			if !writing[name] && (keyedwrite.WriteStatement.MatchString(body) || (calls != nil && calls.MatchString(body))) {
				writing[name], changed = true, true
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
// every SQL function the store's migrations create whose body, as the latest migration to define
// it leaves it, writes a row (writingFunctions): a migration that adds such a function, or makes
// one write or stop writing, fails here until the list says the same.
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

// TestTheCensusReadsEachFunctionToItsOwnBody holds sqlFunctionBodies to each body form the
// migrations use: a $$ body, a $tag$ body, an SQL-standard return and a begin atomic. Each form
// sits before a definition whose body writes where its own does not, or the reverse, so a parse
// that runs a definition into the next one's body, or misses a form, names a wrong writer here;
// WritingSQLFunctions comes from the same parse and could not show it.
func TestTheCensusReadsEachFunctionToItsOwnBody(t *testing.T) {
	t.Parallel()
	const migration = `
-- create or replace function named_in_a_comment(…) … ;
create function public.standard_return(slot int) returns int language sql immutable
return pg_catalog.hashtext(slot::text);
create function public.dollar_writes() returns void language plpgsql as $$
begin update public.slots set n = n + 1 where true; end $$;
create function tagged_reads(p text) returns void language plpgsql as $guard$
begin perform format($q$select %s$q$, p); end $guard$;
create or replace function after_tag() returns trigger language plpgsql as $$
begin insert into public.log (id) values (1); return null; end $$;
create function atomic_writes() returns void language sql
begin atomic
  insert into public.log (id) values (2);
end;
create function atomic_reads() returns int language sql
begin atomic
  select 1;
end;
create function standard_after_atomic() returns int language sql stable
return 1;
create function dollar_after_standard() returns void language plpgsql as $$
begin delete from public.log where id = 1; end $$;
`
	want := map[string]bool{
		"standard_return": false, "dollar_writes": true, "tagged_reads": false, "after_tag": true,
		"atomic_writes": true, "atomic_reads": false, "standard_after_atomic": false, "dollar_after_standard": true,
	}
	got := map[string]bool{}
	for _, definition := range sqlFunctionBodies(migration) {
		name := strings.ToLower(definition[0])
		if _, twice := got[name]; twice {
			t.Errorf("the census reads %s twice", name)
		}
		got[name] = keyedwrite.WriteStatement.MatchString(sqlWhitespace.ReplaceAllString(strings.ToLower(definition[1]), " "))
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the census reads these functions as writing: %v; each function's own body says %v", got, want)
	}
}
