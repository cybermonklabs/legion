// packages/envoy/internal/cipher/judge/dispatch_test.go
// The broker's read of Dispatch: what it asks for, what it presents, which answers are the
// issue's absence and which are a failure, and that it only ever reads.
package judge

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// newDispatchClient is the judge's Dispatch pointed at the stand-in, with a token file holding
// token.
func newDispatchClient(t *testing.T, d *dispatchStandIn, token string) Dispatch {
	t.Helper()
	return Dispatch{
		BaseURL: d.server.URL,
		Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", tokenFile(t, token)),
		HTTP:    d.server.Client(),
	}
}

// TestTheReadNamesItself: every read names the judge and the broker's build in its User-Agent,
// so Dispatch's access log tells the judge's reads from other callers'; a broker whose build
// names no commit sends `(devel)`. The issue is read on /api/v1, and its spec, its plan and its
// asks on /api/v2's lists, the successors of /api/v1's document text and asks list.
func TestTheReadNamesItself(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct{ commit, want string }{
		{commit, "envoy-broker-judge/" + commit},
		{"", "envoy-broker-judge/(devel)"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			stand := newDispatch(t, "doing", testSpec)
			var mu sync.Mutex
			var sent []string
			named := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				sent = append(sent, r.URL.RequestURI()+" "+r.UserAgent())
				mu.Unlock()
				stand.serve(w, r)
			}))
			t.Cleanup(named.Close)
			dispatch := Dispatch{
				BaseURL: named.URL,
				Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", tokenFile(t, "projected-token")),
				HTTP:    named.Client(),
				Commit:  tc.commit,
			}
			if _, err := dispatch.Issue(t.Context(), testIssue); err != nil {
				t.Fatalf("Issue: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := []string{
				"/api/v1/issues/" + testIssue + " " + tc.want,
				"/api/v2/issues/" + testIssue + "/artifacts?include=text&slug=plan-md&limit=200&offset=0 " + tc.want,
				"/api/v2/issues/" + testIssue + "/artifacts?include=text&slug=spec&limit=200&offset=0 " + tc.want,
				"/api/v2/issues/" + testIssue + "/asks?state=all&limit=200&offset=0 " + tc.want,
			}
			slices.Sort(sent)
			if !slices.Equal(sent, want) {
				t.Fatalf("Dispatch got %q; want %q", sent, want)
			}
		})
	}
}

// issueReads are the four GETs Issue makes of testIssue, each list's first page, in the order a
// sort puts them: the issue, its plan, its spec and its asks. The last three are made side by
// side, so a test reads them sorted.
func issueReads(authorization string) []dispatchCall {
	return []dispatchCall{
		{http.MethodGet, "/api/v1/issues/" + testIssue, authorization},
		{http.MethodGet, "/api/v2/issues/" + testIssue + "/artifacts?include=text&slug=plan-md&limit=200&offset=0", authorization},
		{http.MethodGet, "/api/v2/issues/" + testIssue + "/artifacts?include=text&slug=spec&limit=200&offset=0", authorization},
		{http.MethodGet, "/api/v2/issues/" + testIssue + "/asks?state=all&limit=200&offset=0", authorization},
	}
}

// sortedCalls is calls sorted by path, so reads made side by side compare in one order.
func sortedCalls(calls []dispatchCall) []dispatchCall {
	return slices.SortedFunc(slices.Values(calls), func(a, b dispatchCall) int { return strings.Compare(a.path, b.path) })
}

// TestIssueReadsTheIssueAndItsSpecWithTheProjectedToken: four GETs — the issue, then its spec,
// its plan and its asks — each presenting the token as it stands in the file, and nothing else.
// A read that writes would be a read the broker's Dispatch credential is not there for.
func TestIssueReadsTheIssueAndItsSpecWithTheProjectedToken(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	issue, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if issue.Key != testIssue || issue.Title != "The broker's model judge" || issue.Status != "doing" {
		t.Errorf("Issue = %+v; want the key, title and status Dispatch showed", issue)
	}
	if !issue.HasSpec || issue.Spec != testSpec {
		t.Errorf("the spec reads has_spec %v, %q; want the document's whole markdown", issue.HasSpec, issue.Spec)
	}
	calls := stand.got()
	if len(calls) == 0 || calls[0] != issueReads("Bearer projected-token")[0] {
		t.Fatalf("Dispatch got %+v; want the issue read first", calls)
	}
	if got, want := sortedCalls(calls), issueReads("Bearer projected-token"); !slices.Equal(got, want) {
		t.Errorf("Dispatch got %+v; want exactly %+v", got, want)
	}
}

// TestIssueReadsTheTokenAgainForEveryCall: a token rotated under the broker is used by the next
// call, with no restart, as secrets.AzureLogin's projected token is. The reader's cache is
// lapsed here (TTL zero, as ciphertoken.AccountToken's own doc says such a test does), since a
// broker's reader holds what it read for ciphertoken.AccountTokenCacheTTL and the rotation this
// proves is one a run meets 30 seconds later.
func TestIssueReadsTheTokenAgainForEveryCall(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	path := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(path, []byte("first-token\n"), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	dispatch := Dispatch{
		BaseURL: stand.server.URL,
		Account: &ciphertoken.AccountToken{Path: path},
		HTTP:    stand.server.Client(),
	}
	if _, err := dispatch.Issue(t.Context(), testIssue); err != nil {
		t.Fatalf("the first read: %v", err)
	}
	if err := os.WriteFile(path, []byte("second-token\n"), 0o600); err != nil {
		t.Fatalf("rotate the token file: %v", err)
	}
	if _, err := dispatch.Issue(t.Context(), testIssue); err != nil {
		t.Fatalf("the read after the rotation: %v", err)
	}
	calls := stand.got()
	reads := len(issueReads(""))
	if len(calls) != 2*reads || calls[0].authorization != "Bearer first-token" || calls[reads-1].authorization != "Bearer first-token" ||
		calls[reads].authorization != "Bearer second-token" || calls[2*reads-1].authorization != "Bearer second-token" {
		t.Errorf("Dispatch got %+v; want the first read's four GETs on the first token and the second's on the rotated one", calls)
	}
}

// TestIssueTellsAMissingIssueFromAFailedRead: a 404 on the issue is ErrNoIssue, which the judge
// shows the model as an issue that is not found, and every other refusal is a failure of the
// read, which hands the request to its person.
func TestIssueTellsAMissingIssueFromAFailedRead(t *testing.T) {
	for _, c := range []struct {
		status int
		want   error
	}{
		{http.StatusNotFound, ErrNoIssue},
		{http.StatusUnauthorized, nil},
		{http.StatusInternalServerError, nil},
		{http.StatusBadGateway, nil},
	} {
		stand := newDispatch(t, "doing", testSpec)
		stand.issueStatus = c.status
		_, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
		switch {
		case err == nil:
			t.Errorf("Dispatch answering %d read as an issue; want a failure", c.status)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("Dispatch answering %d = %v; want %v", c.status, err, c.want)
		case c.want == nil && errors.Is(err, ErrNoIssue):
			t.Errorf("Dispatch answering %d read as no such issue; want a failure of the read", c.status)
		}
		if calls := stand.got(); len(calls) != 1 {
			t.Errorf("Dispatch got %d calls for a refused issue read; want the spec never asked for", len(calls))
		}
	}
}

// TestAnIssueWithNoSpecDocumentIsNoFailure: the artifact list answering no row for the spec, or a
// row that is no document (a file under that slug, which carries no markdown), leaves HasSpec
// false and the issue itself intact. A list that answers 500 is a failure of the read.
func TestAnIssueWithNoSpecDocumentIsNoFailure(t *testing.T) {
	for name, spec := range map[string]map[string]any{
		"no row":               nil,
		"a row of no document": {"name": "spec", "slug": "spec", "kind": "file"},
	} {
		stand := newDispatch(t, "doing", testSpec)
		stand.spec = spec
		issue, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
		switch {
		case err != nil:
			t.Errorf("the spec read answering %s = %v; want no error", name, err)
		case issue.HasSpec || issue.Spec != "":
			t.Errorf("the spec read answering %s left has_spec %v, %q; want the absence", name, issue.HasSpec, issue.Spec)
		case issue.Key != testIssue || issue.Status != "doing":
			t.Errorf("the spec read answering %s left the issue %+v; want it read all the same", name, issue)
		}
	}
	stand := newDispatch(t, "doing", testSpec)
	stand.specStatus = http.StatusInternalServerError
	if _, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue); err == nil {
		t.Error("the spec answering 500 read as an issue with no spec; want a failure of the read")
	}
}

// TestIssueRefusesAnUnreadableToken: a token file the broker cannot read, or one that is empty,
// is this deployment's own misconfiguration, and no call is made at all.
func TestIssueRefusesAnUnreadableToken(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	for _, c := range []struct{ name, token string }{
		{"an empty file", ""},
		{"a file of spaces", "   \n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := newDispatchClient(t, stand, c.token).Issue(t.Context(), testIssue); err == nil {
				t.Error("Issue read an issue with no token; want a refusal")
			}
		})
	}
	missing := Dispatch{
		BaseURL: stand.server.URL,
		Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", filepath.Join(t.TempDir(), "absent")),
		HTTP:    stand.server.Client(),
	}
	if _, err := missing.Issue(t.Context(), testIssue); err == nil {
		t.Error("Issue read an issue with no token file; want a refusal")
	}
	if calls := stand.got(); len(calls) != 0 {
		t.Errorf("Dispatch got %d calls with no token to present; want none", len(calls))
	}
}

// TestAssigneeReadsTheIssueAlone: the broker asks Dispatch whose issue a Legion pod's claim names
// in one GET of the issue, with the projected token, and never reads its spec. The answer is the
// issue's assignee, and an issue nobody is assigned to answers "". A 404 is ErrNoIssue and any
// other refusal a failure of the read, as for Issue.
func TestAssigneeReadsTheIssueAlone(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	stand.issue["assignee"] = "ada@example.com"
	dispatch := newDispatchClient(t, stand, "projected-token")
	if got, err := dispatch.Assignee(t.Context(), testIssue); err != nil || got != "ada@example.com" {
		t.Fatalf("Assignee = %q, %v; want ada@example.com", got, err)
	}
	if calls := stand.got(); len(calls) != 1 || calls[0] != (dispatchCall{http.MethodGet, "/api/v1/issues/" + testIssue, "Bearer projected-token"}) {
		t.Fatalf("Dispatch got %+v; want exactly the one issue read", calls)
	}

	stand.issue["assignee"] = nil
	if got, err := dispatch.Assignee(t.Context(), testIssue); err != nil || got != "" {
		t.Fatalf("Assignee of an unassigned issue = %q, %v; want \"\"", got, err)
	}
	stand.issueStatus = http.StatusNotFound
	if _, err := dispatch.Assignee(t.Context(), testIssue); !errors.Is(err, ErrNoIssue) {
		t.Fatalf("Assignee of an issue Dispatch does not hold = %v; want ErrNoIssue", err)
	}
	stand.issueStatus = http.StatusInternalServerError
	if _, err := dispatch.Assignee(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
		t.Fatalf("Assignee with Dispatch answering 500 = %v; want a failure of the read", err)
	}
}

// TestTheJudgesIssueReadDoesNotReadTheAssignee: the judge's Issue decodes the issue's key, title
// and status and nothing else, so an assignee Dispatch answers in another shape than a string
// leaves the judge's read as it is, and fails the assignee read alone.
func TestTheJudgesIssueReadDoesNotReadTheAssignee(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	stand.issue["assignee"] = map[string]any{"login": "ada@example.com"}
	dispatch := newDispatchClient(t, stand, "projected-token")
	if issue, err := dispatch.Issue(t.Context(), testIssue); err != nil || issue.Key != testIssue || issue.Status != "doing" || !issue.HasSpec {
		t.Fatalf("Issue with an assignee that is no string = %+v, %v; want the issue read as before", issue, err)
	}
	if got, err := dispatch.Assignee(t.Context(), testIssue); err == nil {
		t.Fatalf("Assignee with an assignee that is no string = %q, nil; want a failure of the read", got)
	}
}

// TestDispatchReadsAnAsk: the third read, GET /api/v1/asks/{id}, which the judge makes when a
// request's reason cites an ask. It presents the same projected token, reads the ask
// out of the body the route answers with, tells an ask Dispatch does not hold (404, ErrNoAsk)
// from a read that failed, and refuses an answer that is no JSON object.
func TestDispatchReadsAnAsk(t *testing.T) {
	t.Run("the route, the token and the fields", func(t *testing.T) {
		stand := newDispatch(t, "doing", testSpec)
		ask, err := newDispatchClient(t, stand, "projected-token").Ask(t.Context(), testAsk)
		if err != nil {
			t.Fatalf("Ask: %v", err)
		}
		if ask.ID != testAsk || ask.IssueKey != testIssue || ask.State != "answered" || ask.Question != testQuestion {
			t.Errorf("Ask = %+v; want the id, issue, state and question Dispatch showed", ask)
		}
		if ask.AnsweredBy != testApprover || len(ask.Selected) != 1 || ask.Selected[0] != "Spend it" || ask.Text != testAnswerText {
			t.Errorf("the answer reads %q / %v / %q; want the person, their option and their text", ask.AnsweredBy, ask.Selected, ask.Text)
		}
		if len(ask.Options) != 2 || ask.Options[0] != "Spend it" || ask.Options[1] != "Leave it" {
			t.Errorf("the options read %v; want the labels the ask offered", ask.Options)
		}
		calls := stand.got()
		want := dispatchCall{http.MethodGet, "/api/v1/asks/" + testAsk, "Bearer projected-token"}
		if len(calls) != 1 || calls[0] != want {
			t.Errorf("Dispatch got %+v; want exactly %+v", calls, want)
		}
	})

	t.Run("an ask Dispatch does not hold, and a read that failed", func(t *testing.T) {
		for _, c := range []struct {
			status int
			want   error
		}{
			{http.StatusNotFound, ErrNoAsk},
			{http.StatusUnauthorized, nil},
			{http.StatusInternalServerError, nil},
		} {
			stand := newDispatch(t, "doing", testSpec)
			stand.askStatus = c.status
			_, err := newDispatchClient(t, stand, "projected-token").Ask(t.Context(), testAsk)
			switch {
			case err == nil:
				t.Errorf("Dispatch answering %d read as an ask; want a failure", c.status)
			case c.want != nil && !errors.Is(err, c.want):
				t.Errorf("Dispatch answering %d = %v; want %v", c.status, err, c.want)
			case c.want == nil && errors.Is(err, ErrNoAsk):
				t.Errorf("Dispatch answering %d read as no such ask; want a failure of the read", c.status)
			}
		}
	})

	t.Run("an answer that is no JSON object", func(t *testing.T) {
		stand := newDispatch(t, "doing", testSpec)
		stand.askRaw = "the stand-in forgot how to write JSON"
		if _, err := newDispatchClient(t, stand, "projected-token").Ask(t.Context(), testAsk); err == nil {
			t.Error("Ask read an ask out of an answer that is no JSON; want a failure of the read")
		}
	})

	t.Run("a token the broker cannot read", func(t *testing.T) {
		stand := newDispatch(t, "doing", testSpec)
		if _, err := newDispatchClient(t, stand, "").Ask(t.Context(), testAsk); err == nil {
			t.Error("Ask read an ask with no token; want a refusal")
		}
		if calls := stand.got(); len(calls) != 0 {
			t.Errorf("Dispatch got %d calls with no token to present; want none", len(calls))
		}
	})
}

// fixture is one captured answer of Dispatch's, testdata/dispatch/name, scrubbed as that
// directory's README says.
func fixture(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "dispatch", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return string(body)
}

// at is a moment of a fixture, as RFC 3339 writes it.
func at(t *testing.T, moment string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, moment)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// TestIssueReadsThePlanAndApprovals: served Dispatch's own answers — a spec a person approved, a
// plan its review approved, and the issue's asks — Issue reads the plan's whole markdown and its
// version, and every recorded approval: each document's, and each ask that holds an answer, with
// its state, its version, whether a person or an agent gave it (an answer a credential gave for
// its person is an agent's), and its answer. The open ask is no approval.
func TestIssueReadsThePlanAndApprovals(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	stand.specRaw = fixture(t, "spec-approved-by-a-person.json")
	stand.planRaw = fixture(t, "plan-approved-by-its-review.json")
	stand.asksRaw = fixture(t, "asks.json")
	issue, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !issue.HasSpec || !strings.Contains(issue.Spec, "## Requirements") {
		t.Errorf("the spec reads has_spec %v, %q; want the document's markdown", issue.HasSpec, issue.Spec)
	}
	if want := "# Plan\n\n:::plan_task{#t1}\n**Commit 1: the widget writes each record once.**\n:::\n"; !issue.HasPlan || issue.Plan != want || issue.PlanVersion != 30 {
		t.Errorf("the plan reads has_plan %v, version %d, %q; want version 30's whole markdown, %q", issue.HasPlan, issue.PlanVersion, issue.Plan, want)
	}
	const head = " The widget now writes each record once."
	want := []Approval{
		{Document: "spec.md", State: "approved", Version: 12, ByKind: approvalByPerson, At: at(t, "2026-12-07T03:25:45.953675Z")},
		{Document: "plan.md", State: "approved", Version: 30, ByKind: approvalByAgent, At: at(t, "2026-12-07T01:45:17.049877Z")},
		{Document: "Approve spec.md (version 3) and verification.md (version 2)?" + head, State: "answered", Version: 3, ByKind: approvalByAgent,
			Answer: "Request changes: Yes, as the plan says.", At: at(t, "2026-12-01T08:27:23.816701Z")},
		{Document: "Approve spec.md (version 5) and verification.md (version 4)?" + head, State: "answered", Version: 5, ByKind: approvalByPerson,
			Answer: "Approve", At: at(t, "2026-12-01T23:17:35.430748Z")},
		{Document: "Approve spec.md (version 8) and verification.md (version 7)?" + head, State: "answered", Version: 8, ByKind: approvalByAgent,
			Answer: "Approve: Yes, as the plan says.", At: at(t, "2026-12-05T20:49:17.084399Z")},
		{Document: "Is the widget ready to write each record once?", State: "answered", ByKind: approvalByPerson,
			Answer: "Done: Yes, as the plan says.", At: at(t, "2026-12-06T16:43:01.227587Z")},
	}
	if !slices.EqualFunc(issue.Approvals, want, func(a, b Approval) bool {
		return a.At.Equal(b.At) && a.Document == b.Document && a.State == b.State && a.Version == b.Version && a.ByKind == b.ByKind && a.Answer == b.Answer
	}) {
		t.Errorf("the approvals read are\n%+v\nwant\n%+v", issue.Approvals, want)
	}
	if got, want := sortedCalls(stand.got()), issueReads("Bearer projected-token"); !slices.Equal(got, want) {
		t.Errorf("Dispatch got %+v; want exactly %+v, one page of each list", got, want)
	}
}

// TestAFailedPlanOrApprovalsReadIsAnError: a 500 on the plan, a 500 on the asks, a body that is
// no JSON, and a list that ends before its total are each a failure of the read, which hands the
// request to its person, and never an issue read as holding no plan or no approval.
func TestAFailedPlanOrApprovalsReadIsAnError(t *testing.T) {
	for _, c := range []struct {
		name  string
		setUp func(*dispatchStandIn)
	}{
		{"a 500 on the plan", func(d *dispatchStandIn) { d.planStatus = http.StatusInternalServerError }},
		{"a 500 on the asks", func(d *dispatchStandIn) { d.asksStatus = http.StatusInternalServerError }},
		{"a body that is no JSON", func(d *dispatchStandIn) { d.planRaw = "the stand-in forgot how to write JSON" }},
		{"a list that ends before its total", func(d *dispatchStandIn) { d.asksRaw = `{"items":[],"total":3,"limit":200,"offset":0}` }},
	} {
		t.Run(c.name, func(t *testing.T) {
			stand := newDispatch(t, "doing", testSpec)
			c.setUp(stand)
			if issue, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
				t.Errorf("Issue = %+v, %v; want a failure of the read", issue, err)
			}
		})
	}
}

// TestAnIssueWithNoPlanShowsItAbsent: an issue whose artifact list holds no plan reads as holding
// none, with no plan approval among its approvals; a plan in draft is there, and its approval
// reads draft, given by nobody.
func TestAnIssueWithNoPlanShowsItAbsent(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	stand.planRaw = fixture(t, "no-plan.json")
	issue, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if issue.HasPlan || issue.Plan != "" || issue.PlanVersion != 0 {
		t.Errorf("the plan reads has_plan %v, version %d, %q; want it absent", issue.HasPlan, issue.PlanVersion, issue.Plan)
	}
	for _, a := range issue.Approvals {
		if a.Document == "plan.md" {
			t.Errorf("the approvals hold %+v; want no plan approval for an issue with no plan", a)
		}
	}

	stand.planRaw = fixture(t, "plan-in-draft.json")
	draft, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !draft.HasPlan || draft.PlanVersion != 6 || !slices.Contains(draft.Approvals, Approval{Document: "plan.md", State: "draft"}) {
		t.Errorf("the plan in draft reads has_plan %v at version %d, approvals %+v; want it there, its approval draft and given by nobody", draft.HasPlan, draft.PlanVersion, draft.Approvals)
	}
}
