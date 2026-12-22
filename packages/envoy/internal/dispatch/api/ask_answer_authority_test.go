package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func requireAskAuthorityRefusal(t *testing.T, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != code {
		t.Fatalf("status=%d body=%s, want 403 %s", response.Code, response.Body, code)
	}
}

func TestOnlyTheAddresseeCanAnswerAnOpenAsk(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ANSWER", "Who can answer a question", "A spec.")
	for _, tc := range []struct {
		name  string
		login string
		want  int
	}{
		{name: "addressee", login: "bob", want: http.StatusOK},
		{name: "another project reader", login: "carol", want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := createIssueAsk(t, handler, issue.Key, "Which transport?")
			ask := handAskOn(t, handler, id, "bob", "alice")
			if ask.AskedOf == nil || *ask.AskedOf != "bob" || ask.WaitingOnPerson != "bob" {
				t.Fatalf("ask not explicitly addressed to bob: %+v", ask)
			}
			if read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+id, nil, tc.login); read.Code != http.StatusOK {
				t.Fatalf("%s cannot read the ask: %d %s", tc.login, read.Code, read.Body)
			}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer",
				map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, tc.login)
			if response.Code != tc.want {
				t.Errorf("%s answered with HTTP %d, want %d: %s", tc.login, response.Code, tc.want, response.Body)
			}
			if tc.want == http.StatusForbidden && response.Code == tc.want {
				requireAskAuthorityRefusal(t, response, "ASK_NOT_ADDRESSEE")
			}
			got := readBlockAsk(t, handler, id)
			if tc.want == http.StatusOK {
				if got.State != "answered" || got.Answer == nil || got.Answer.User != tc.login {
					t.Errorf("stored ask: state=%q answer=%+v, want answered by %s", got.State, got.Answer, tc.login)
				}
			} else if got.State != "open" || got.Answer != nil {
				t.Errorf("stored ask: state=%q answer=%+v, want open with no answer", got.State, got.Answer)
			}
		})
	}
}

func TestOnlyTheAddresseeCanDeclineOrAnswerThroughAskState(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "STATE", "Who can decide an ask", "A spec.")
	assignIssue(t, handler, issue.Key, "bob")
	for _, tc := range []struct {
		name, method, path string
		body               map[string]any
		wantState          string
	}{
		{"answer v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, "answered"},
		{"decline v1", http.MethodPost, "/api/v1/asks/%s/decline", map[string]any{}, "resolved"},
		{"decline v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "declined"}, "resolved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := createIssueAsk(t, handler, issue.Key, "Which transport?")
			path := fmt.Sprintf(tc.path, id)
			if got := readBlockAsk(t, handler, id); got.WaitingOnPerson != "bob" || got.AskedOf != nil {
				t.Fatalf("ask did not follow the issue assignee: %+v", got)
			}
			requireAskAuthorityRefusal(t, dispatchRequest(t, handler, tc.method, path, tc.body, "carol"), "ASK_NOT_ADDRESSEE")
			if got := readBlockAsk(t, handler, id); got.State != "open" {
				t.Fatalf("refused write changed ask state to %q", got.State)
			}
			if allowed := dispatchRequest(t, handler, tc.method, path, tc.body, "bob"); allowed.Code != http.StatusOK {
				t.Fatalf("addressee's write: %d %s, want 200", allowed.Code, allowed.Body)
			}
			got := readBlockAsk(t, handler, id)
			if got.State != tc.wantState || (tc.wantState == "resolved" && (got.Resolution == nil || got.Resolution.Kind != "declined" || got.Resolution.Actor.ID != "bob")) {
				t.Errorf("addressee's write: state=%q resolution=%+v, want %q", got.State, got.Resolution, tc.wantState)
			}
		})
	}
}

func TestAnAskCanBeHandedToAnotherReaderButNotToOneself(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "HAND", "Who can hand on an ask", "A spec.")
	for _, route := range []struct{ method, path string }{
		{http.MethodPut, "/api/v1/asks/%s/asked-of"},
		{http.MethodPatch, "/api/v2/asks/%s"},
	} {
		t.Run(route.method, func(t *testing.T) {
			id := createIssueAsk(t, handler, issue.Key, "Which transport?")
			handAskOn(t, handler, id, "bob", "alice")
			path := fmt.Sprintf(route.path, id)
			requireAskAuthorityRefusal(t, dispatchRequest(t, handler, route.method, path, map[string]any{"asked_of": " CaRoL "}, "carol"), "ASK_HAND_ON_TO_SELF")
			if got := readBlockAsk(t, handler, id); got.WaitingOnPerson != "bob" {
				t.Fatalf("refused hand-on changed addressee to %q", got.WaitingOnPerson)
			}
			if handed := dispatchRequest(t, handler, route.method, path, map[string]any{"asked_of": "alice"}, "carol"); handed.Code != http.StatusOK {
				t.Fatalf("carol (not the addressee) hands the ask to alice: %d %s, want 200", handed.Code, handed.Body)
			}
			if got := readBlockAsk(t, handler, id); got.WaitingOnPerson != "alice" {
				t.Errorf("handed ask waits on %q, want alice", got.WaitingOnPerson)
			}
		})
	}
}

func TestOnlyTheAddresseeCanAnswerAnOpenApprovalRequest(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for i, tc := range []struct {
		name, method, path string
		body               map[string]any
		want               int
		usesArtifact       bool
	}{
		{"answer v1", http.MethodPost, "/api/v1/asks/%s/answer", map[string]any{"selected": []string{"Approve"}, "expected_edited_at": nil}, http.StatusOK, false},
		{"answer v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": nil}, http.StatusOK, false},
		{"review v1", http.MethodPost, "/api/v1/artifacts/%s/reviews", map[string]any{"state": "approved"}, http.StatusCreated, true},
		{"versioned review v1", http.MethodPost, "/api/v1/artifacts/%s/versions/1/reviews", map[string]any{"state": "approved"}, http.StatusCreated, true},
		{"review v2", http.MethodPost, "/api/v2/artifacts/%s/reviews", map[string]any{"state": "approved", "version": 1}, http.StatusCreated, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := createInteractionIssue(t, handler, fmt.Sprintf("REV%d", i), "Who can review", "A spec.")
			assignIssue(t, handler, issue.Key, "bob")
			approval := requestApproval(t, handler, issue.PrimaryArtifactID)
			id := approval.ID
			if tc.usesArtifact {
				id = issue.PrimaryArtifactID
			}
			path := fmt.Sprintf(tc.path, id)
			requireAskAuthorityRefusal(t, dispatchRequest(t, handler, tc.method, path, tc.body, "carol"), "ASK_NOT_ADDRESSEE")
			if ask := readBlockAsk(t, handler, approval.ID); ask.State != "open" || ask.Answer != nil {
				t.Fatalf("refused approval changed the ask: %+v", ask)
			}
			var reviews int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_reviews where artifact_id = $1`, issue.PrimaryArtifactID).Scan(&reviews); err != nil || reviews != 0 {
				t.Fatalf("after refused approval: %d reviews, err=%v, want no review", reviews, err)
			}
			if allowed := dispatchRequest(t, handler, tc.method, path, tc.body, "bob"); allowed.Code != tc.want {
				t.Fatalf("addressee's approval: %d %s, want %d", allowed.Code, allowed.Body, tc.want)
			}
			if ask := readBlockAsk(t, handler, approval.ID); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "bob" {
				t.Errorf("approved ask: %+v, want bob's answer", ask)
			}
		})
	}
}

func TestApproveOnlyProxyCanAnswerOnlyItsPersonsApprovalRequest(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	for _, version := range approveOnlyVersions {
		t.Run(version.prefix, func(t *testing.T) {
			asks := openApproveOnlyAsks(t, rig, version)
			handAskOn(t, rig.handler, asks.approval, "bob", "alice")
			answer := func() *httptest.ResponseRecorder {
				return rig.serve(version.answering(t, rig, rig.approveOnly, asks.approval, []string{"Approve"}, ""))
			}
			requireAskAuthorityRefusal(t, answer(), "ASK_NOT_ADDRESSEE")
			handAskOn(t, rig.handler, asks.approval, "alice", "bob")
			if approved := answer(); approved.Code != http.StatusOK {
				t.Fatalf("alice's proxy answers her approval request: %d %s, want 200", approved.Code, approved.Body)
			}
			got := readBlockAsk(t, rig.handler, asks.approval)
			if got.Answer == nil || got.Answer.User != "alice" || got.Answer.Act == nil || !got.Answer.Act.SessionProven {
				t.Errorf("recorded approval: %+v, want alice with the proxy's proven session", got.Answer)
			}
		})
	}
}

func TestResolvingAnotherPersonsApprovalRequestDoesNotApprove(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RESOLVE", "Closing is not approving", "A spec.")
	assignIssue(t, handler, issue.Key, "bob")
	ask := requestApproval(t, handler, issue.PrimaryArtifactID)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "No review needed."}, "carol")
	if response.Code != http.StatusOK {
		t.Fatalf("carol resolves bob's approval request: %d %s, want 200", response.Code, response.Body)
	}
	got := readBlockAsk(t, handler, ask.ID)
	if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != "resolved" || got.Answer != nil {
		t.Errorf("resolved request: %+v, want resolved and no answer", got)
	}
	var reviews int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_reviews where artifact_id = $1`, issue.PrimaryArtifactID).Scan(&reviews); err != nil || reviews != 0 {
		t.Errorf("after resolve: %d reviews, err=%v, want no review", reviews, err)
	}
}
