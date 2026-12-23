//go:build !race

// The test is static: it compares two lists of names, so the race detector adds nothing to it.

package api

import (
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// moduleRoot is the envoy module's root, from this package.
const moduleRoot = "../../.."

// sqlWhitespace collapses the whitespace of a statement, so a clause written across several
// lines of a raw string reads as one line.
var sqlWhitespace = regexp.MustCompile(`\s+`)

// TestTheWritingSQLFunctionsAreTheKeyedWriteAnalyzersList holds keyedwrite.WritingSQLFunctions to
// store.WritingSQLFunctions. The code-rule analyzer keyedwrite (internal/lint/keyedwrite) refuses a
// bare pool statement that a keyed route's handler reaches when the statement writes a row, and a
// statement that calls a SQL function of that list writes one as surely as an insert does, so a
// select of it is refused too: what KEY_COMMITTED rests on (markRequestKeyCommitted). The list must
// be every SQL function the store's migrations leave defined whose body writes a row, which is the
// store's generated list: functionlist.Read reads it from the migrations
// (internal/dispatch/store/internal/functionlist), and store's
// TestTheMigrationsFunctionListIsTheMigrations holds the generated file to them. A migration that
// adds such a function, or makes one write or stop writing, fails here until the analyzer's list
// says the same.
func TestTheWritingSQLFunctionsAreTheKeyedWriteAnalyzersList(t *testing.T) {
	t.Parallel()
	writing := store.WritingSQLFunctions()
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
	t.Fatalf("keyedwrite.WritingSQLFunctions is not the %d SQL functions the migrations define that write a row (store.WritingSQLFunctions): "+
		"add %q, remove %q, and keep the list sorted with each name once", len(writing), missing, stale)
}
