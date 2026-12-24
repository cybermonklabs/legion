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

// sqlFunctionDefinition is a migration's create function: its name, and its dollar-quoted body.
var sqlFunctionDefinition = regexp.MustCompile(
	`(?is)create\s+(?:or\s+replace\s+)?function\s+([a-z_][a-z0-9_]*)\s*\(.*?\$\$(.*?)\$\$`)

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
		for _, definition := range sqlFunctionDefinition.FindAllStringSubmatch(string(data), -1) {
			bodies[strings.ToLower(definition[1])] = sqlWhitespace.ReplaceAllString(strings.ToLower(definition[2]), " ")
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
