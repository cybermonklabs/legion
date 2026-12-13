package textcheck

//ci:reads packages/daemon/**/*.go TestTheClaimsMatcherNamesEachStatementAsItIsSent walks every non-test .go file under packages/daemon (../..)

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// The matcher a traced test holds the daemon's claims reads with (internal/daemon's
// claimsInventory) names each statement of the walk in the form a store sends it: over several
// lines, with a comment, and with each part the walk could not read filled in; and it names no
// statement for a statement of another table. A statement whose function adds a clause by a
// condition is matched whole in each form it is sent in: PausePodHoldsSince with an issue set,
// which it adds after each `where h.project = $1` of the statement, and with none.
func TestTheClaimsMatcherNamesEachStatementAsItIsSent(t *testing.T) {
	t.Parallel()
	result, err := claimsWalk()
	if err != nil {
		t.Fatal(err)
	}
	matcher := result.Matcher()
	for _, statement := range result.Statements {
		sent := claimwalk.Unread.ReplaceAllString(statement.Text, "c.issue = $9")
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
	const ofIssues = " and h.issue = any($4::text[])"
	at := slices.IndexFunc(result.Statements, func(s claimwalk.Statement) bool {
		return s.Key() == holds && !strings.Contains(s.Text, ofIssues)
	})
	if at < 0 {
		t.Fatalf("the walk found no %s with no issue set", holds)
	}
	sweep := claimwalk.Unread.ReplaceAllString(result.Statements[at].Text, "x")
	ofIssue := strings.ReplaceAll(sweep, "where h.project = $1", "where h.project = $1"+ofIssues)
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

// The matcher holds a regular expression's repeat count in a statement's text, fixed ({40}),
// ranged ({2,4}) or open ({2,}), to the count the text names: braces around digits and commas
// alone are no label of a part the walk could not read (claimwalk.Unread), so a statement sent
// with another count is not that statement. In the same text a part the walk could not read, a
// call's name or an expression that opens with punctuation, still stands for the value sent there.
func TestTheClaimsMatcherHoldsARepeatCountToItsText(t *testing.T) {
	t.Parallel()
	const text = `select token from claims where head ~ '^[0-9a-f]{40}$' and role ~ '^r{2,4}$' and session ~ '^s{2,}$'` +
		` limit {strconv.Itoa()} offset {*skip}`
	if got, want := claimwalk.Unread.FindAllString(text, -1), []string{"{strconv.Itoa()}", "{*skip}"}; !slices.Equal(got, want) {
		t.Fatalf("the parts of the text the walk could not read are %q, want %q", got, want)
	}
	statement := claimwalk.Statement{Package: "internal/store", Function: "repeated", Order: 1, Text: text}
	matcher := claimwalk.Result{Statements: []claimwalk.Statement{statement}}.Matcher()
	sent := strings.NewReplacer("{strconv.Itoa()}", "50", "{*skip}", "100").Replace(text)
	if found := matcher.Match(sent); len(found) != 1 || found[0].Key() != statement.Key() {
		t.Errorf("the text sent with its unread parts filled in matches %v, want %s:\n%s", found, statement.Key(), sent)
	}
	for _, count := range []struct{ form, read, sent string }{
		{"fixed", "{40}", "{41}"},
		{"ranged", "{2,4}", "{2,5}"},
		{"open", "{2,}", "{3,}"},
	} {
		other := strings.Replace(sent, count.read, count.sent, 1)
		if other == sent {
			t.Fatalf("the sent text holds no %s repeat count %s:\n%s", count.form, count.read, sent)
		}
		if found := matcher.Match(other); len(found) != 0 {
			t.Errorf("the text sent with its %s repeat count %s as %s matches %v, want none:\n%s", count.form, count.read, count.sent, found, other)
		}
	}
}
