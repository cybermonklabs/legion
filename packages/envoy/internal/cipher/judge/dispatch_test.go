package judge

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func newDispatchClient(t *testing.T, d *dispatchStandIn, token string) Dispatch {
	t.Helper()
	return Dispatch{BaseURL: d.server.URL, HTTP: fixtureDispatchHTTP(token)}
}

type fixtureDispatchTransport string

func (token fixtureDispatchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.TrimSpace(string(token)) == "" {
		return nil, errors.New("the fixture could not obtain a Dispatch credential")
	}
	out := r.Clone(r.Context())
	out.Header.Set("Authorization", "DPoP "+string(token))
	return http.DefaultTransport.RoundTrip(out)
}

func fixtureDispatchHTTP(token string) *http.Client {
	return &http.Client{Transport: fixtureDispatchTransport(token)}
}

func TestIssueReadsTheIssueAndItsSpec(t *testing.T) {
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
	want := []dispatchCall{
		{http.MethodGet, "/api/v2/issues/" + testIssue + "?exclude=artifacts", "DPoP projected-token"},
		{http.MethodGet, "/api/v2/artifacts?issue=" + testIssue + "&slug=spec&include=text", "DPoP projected-token"},
	}
	if len(calls) != len(want) {
		t.Fatalf("Dispatch got %+v; want exactly the two reads", calls)
	}
	for i, call := range calls {
		if call != want[i] {
			t.Errorf("call %d is %+v; want %+v", i, call, want[i])
		}
	}
}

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

func TestAnIssueWithNoSpecDocumentIsNoFailure(t *testing.T) {
	for _, c := range []struct {
		name string
		held map[string]any
	}{
		{"no document", documents()},
		{"a file at the spec's slug", documents(map[string]any{"issue_key": testIssue, "slug": "spec", "name": "spec", "kind": "file", "version": 1})},
		{"an image at the spec's slug", documents(map[string]any{"issue_key": testIssue, "slug": "spec", "name": "spec", "kind": "image", "version": 1})},
	} {
		stand := newDispatch(t, "doing", testSpec)
		stand.spec = c.held
		issue, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue)
		switch {
		case err != nil:
			t.Errorf("%s = %v; want no error", c.name, err)
		case issue.HasSpec || issue.Spec != "":
			t.Errorf("%s left has_spec %v, %q; want the absence", c.name, issue.HasSpec, issue.Spec)
		case issue.Key != testIssue || issue.Status != "doing":
			t.Errorf("%s left the issue %+v; want it read all the same", c.name, issue)
		}
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusInternalServerError} {
		stand := newDispatch(t, "doing", testSpec)
		stand.specStatus = status
		if _, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
			t.Errorf("the spec answering %d = %v; want a failure of the read", status, err)
		}
	}
	for _, c := range []struct {
		name string
		held map[string]any
	}{
		{"a spec document with no markdown", documents(map[string]any{"issue_key": testIssue, "slug": "spec", "name": "spec", "kind": "doc", "version": 1})},
		{"an answer with no list of documents", map[string]any{"total": 0, "next": nil}},
		{"an answer whose list of documents is null", map[string]any{"items": nil, "total": 0, "next": nil}},
		{"two documents", documents(document("spec", testSpec), document("spec", "# Another document"))},
		{"a document under another slug", documents(document("spec-2", "# Another document"))},
		{"a document of another issue", documents(map[string]any{"issue_key": "INFRA-1", "slug": "spec", "name": "spec", "kind": "doc", "markdown": testSpec, "version": 1})},
		{"a document of no issue", documents(map[string]any{"issue_key": nil, "slug": "spec", "name": "spec", "kind": "doc", "markdown": testSpec, "version": 1})},
	} {
		stand := newDispatch(t, "doing", testSpec)
		stand.spec = c.held
		if _, err := newDispatchClient(t, stand, "projected-token").Issue(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
			t.Errorf("%s = %v; want a failure of the read", c.name, err)
		}
	}
	gone := newDispatch(t, "doing", testSpec)
	gone.specStatus = http.StatusNotFound
	if _, err := newDispatchClient(t, gone, "projected-token").Issue(t.Context(), testIssue); !errors.Is(err, ErrNoIssue) {
		t.Errorf("an issue gone before its spec was read = %v; want ErrNoIssue", err)
	}
}

func TestA404OfNoIssueAndNoAskIsAFailedRead(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	stand.specStatus, stand.askStatus, stand.refusal = http.StatusNotFound, http.StatusNotFound, "NO_ROUTE"
	dispatch := newDispatchClient(t, stand, "projected-token")
	if issue, err := dispatch.Issue(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
		t.Errorf("the spec read answered 404 NO_ROUTE = %+v, %v; want a failure of the read, and no issue without a spec", issue, err)
	}
	stand.issueStatus = http.StatusNotFound
	if _, err := dispatch.Issue(t.Context(), testIssue); err == nil || errors.Is(err, ErrNoIssue) {
		t.Errorf("the issue read answered 404 NO_ROUTE = %v; want a failure of the read", err)
	}
	if _, err := dispatch.Ask(t.Context(), testAsk); err == nil || errors.Is(err, ErrNoAsk) {
		t.Errorf("the ask read answered 404 NO_ROUTE = %v; want a failure of the read", err)
	}
}

func TestIssueRefusesAnUnreadableToken(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	for _, c := range []struct{ name, token string }{
		{"no credential", ""},
		{"only spaces", "   \n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := newDispatchClient(t, stand, c.token).Issue(t.Context(), testIssue); err == nil {
				t.Error("Issue read an issue with no token; want a refusal")
			}
		})
	}
	if calls := stand.got(); len(calls) != 0 {
		t.Errorf("Dispatch got %d calls with no token to present; want none", len(calls))
	}
}

func TestAssigneeReadsTheIssueAlone(t *testing.T) {
	stand := newDispatch(t, "doing", testSpec)
	stand.issue["assignee"] = "ada@example.com"
	dispatch := newDispatchClient(t, stand, "projected-token")
	if got, err := dispatch.Assignee(t.Context(), testIssue); err != nil || got != "ada@example.com" {
		t.Fatalf("Assignee = %q, %v; want ada@example.com", got, err)
	}
	if calls := stand.got(); len(calls) != 1 || calls[0] != (dispatchCall{http.MethodGet, "/api/v2/issues/" + testIssue + "?exclude=artifacts", "DPoP projected-token"}) {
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
		want := dispatchCall{http.MethodGet, "/api/v2/asks/" + testAsk, "DPoP projected-token"}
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
