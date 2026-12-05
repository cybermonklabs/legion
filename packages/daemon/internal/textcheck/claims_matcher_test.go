package textcheck

//ci:reads packages/daemon/**/*.go TestTheClaimsMatcherNamesEachStatementAsItIsSent walks every non-test .go file under packages/daemon (../..)

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// The matcher a traced test holds the daemon's claims reads with (internal/daemon's
// claimsInventory) names each statement of the walk in the form a store sends it: over several
// lines, with a comment, and with each part the walk could not read filled in; and it names no
// statement for a statement of another table (R1 of dispatch://INFRA-7786).
func TestTheClaimsMatcherNamesEachStatementAsItIsSent(t *testing.T) {
	t.Parallel()
	result, err := claimwalk.Walk(*claimsRoot, "claims")
	if err != nil {
		t.Fatal(err)
	}
	matcher := result.Matcher()
	unread := regexp.MustCompile(`\{[^{}]*\}`)
	for _, statement := range result.Statements {
		sent := unread.ReplaceAllString(statement.Text, "c.issue = $9")
		sent = "-- " + statement.Function + "\n" + strings.ReplaceAll(sent, " ", "\n\t")
		found := matcher.Match(sent)
		if !slices.ContainsFunc(found, func(match claimwalk.Statement) bool { return match.Key() == statement.Key() }) {
			t.Errorf("%s as it is sent matches %v, want it among them:\n%s", statement.Key(), found, sent)
		}
	}
	if found := matcher.Match("select key, tree from issues where key = $1"); len(found) != 0 {
		t.Errorf("a statement of issues matches %v, want none", found)
	}
	// A statement whose function writes a clause by a condition, of which the walk read another:
	// PausePodHoldsSince with the issue set the walk read no variant of.
	const holds = "internal/store Store.PausePodHoldsSince 1"
	at := slices.IndexFunc(result.Statements, func(s claimwalk.Statement) bool { return s.Key() == holds })
	if at < 0 {
		t.Fatalf("the walk found no %s", holds)
	}
	sent := unread.ReplaceAllString(result.Statements[at].Text, "x") + " and h.issue = any($5::text[])"
	if found := matcher.Match(sent); len(found) != 0 {
		t.Fatalf("a variant the walk did not read matches %v whole: this case proves nothing", found)
	}
	if found := matcher.Nearest(sent, 200); len(found) != 1 || found[0].Key() != holds {
		t.Errorf("the nearest statement of the variant is %v, want %s alone", found, holds)
	}
}
