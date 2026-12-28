package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAKeptAnswerNamesNoApproverHiddenSinceItWasGiven(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	seen := f.project(t, "SEEN")
	f.project(t, "HIDDEN")
	const approver, person = "approving-session", "approver@example.com"
	seedExec(t, f.database, "a session of the project that becomes hidden", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, 'HIDDEN', true, $2)`, approver, accessOwner)
	spec := decodeBody[model.Issue](t, f.send(t, http.MethodGet, "/api/v1/issues/"+seen, nil, accessOwner)).PrimaryArtifactID
	seedExec(t, f.database, "the session's approval of the spec", `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		values ($1::uuid, 1, 'approved', 'person', jsonb_build_object('kind', 'session', 'id', $2::text), 1)`, spec, approver)
	other := createdIssue(t, "file the issue a person approves", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "SEEN", "title": "Approved by a person", "spec": "# Spec\n\nA passage."}, accessOwner))
	seedExec(t, f.database, "a person's approval of the other spec", `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		values ($1::uuid, 1, 'approved', 'person', jsonb_build_object('kind', 'user', 'id', $2::text), 1)`, other.PrimaryArtifactID, person)

	upload := func(issue, document, key string) func() *httptest.ResponseRecorder {
		body := map[string]any{"name": "spec.md", "content": "# Spec\n\nAnother passage.\n", "precondition": uploadBase(t, f.handler, document)}
		return func() *httptest.ResponseRecorder {
			return keyedRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body, accessFull, key)
		}
	}
	approverIn := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", what, response.Code, response.Body.String())
		}
		superseded := decodeBody[struct {
			Advice struct {
				Superseded *supersededApproval `json:"superseded_approval"`
			} `json:"advice"`
		}](t, response).Advice.Superseded
		if superseded == nil {
			t.Fatalf("%s holds no superseded approval: %s", what, response.Body.String())
		}
		return superseded.ApprovedBy
	}
	bySession, byPerson := upload(seen, spec, "over-a-session"), upload(other.Key, other.PrimaryArtifactID, "over-a-person")
	if got := approverIn("the first answer", bySession()); got != approver {
		t.Fatalf("the first answer names %q, want %q while its project is public", got, approver)
	}
	if got := approverIn("the first answer over a person's approval", byPerson()); got != person {
		t.Fatalf("the first answer names %q, want %q", got, person)
	}
	if got := approverIn("the repeat while public", bySession()); got != approver {
		t.Errorf("the repeat names %q, want %q while its project is public", got, approver)
	}
	f.makePrivate(t, "HIDDEN")

	repeated := bySession()
	if repeated.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the repeat was no replay: %d %s", repeated.Code, repeated.Body.String())
	}
	if got := approverIn("the repeat", repeated); got != contracts.DispatchHiddenWorkflowActorID {
		t.Errorf("the repeat names the approver %q of a hidden project, want %q", got, contracts.DispatchHiddenWorkflowActorID)
	}
	if got := approverIn("the repeat over a person's approval", byPerson()); got != person {
		t.Errorf("the repeat names %q, want the person %q", got, person)
	}
}
