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
// statement for a statement of another table. A statement whose function adds a clause by a
// condition is matched whole in each form it is sent in: PausePodHoldsSince with an issue set and
// with none.
func TestTheClaimsMatcherNamesEachStatementAsItIsSent(t *testing.T) {
	t.Parallel()
	result, err := claimsWalk()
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
	const holds = "internal/store Store.PausePodHoldsSince 1"
	const ofIssues = " and h.issue = any($5::text[])"
	at := slices.IndexFunc(result.Statements, func(s claimwalk.Statement) bool {
		return s.Key() == holds && !strings.Contains(s.Text, ofIssues)
	})
	if at < 0 {
		t.Fatalf("the walk found no %s with no issue set", holds)
	}
	sweep := unread.ReplaceAllString(result.Statements[at].Text, "x")
	ofIssue := strings.Replace(sweep, "where h.project = $1", "where h.project = $1"+ofIssues, 1)
	if ofIssue == sweep {
		t.Fatalf("%s holds no `where h.project = $1` to add the issue set to:\n%s", holds, sweep)
	}
	for _, sent := range []struct{ form, sql string }{{"with no issue set", sweep}, {"with an issue set", ofIssue}} {
		found := matcher.Match(sent.sql)
		if len(found) == 0 || slices.ContainsFunc(found, func(s claimwalk.Statement) bool {
			return s.Key() != holds || strings.Contains(s.Text, ofIssues) != strings.Contains(sent.sql, ofIssues)
		}) {
			t.Errorf("%s %s as sent matches %v, want its text of that form alone:\n%s", holds, sent.form, found, sent.sql)
		}
	}
}
