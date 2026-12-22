package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestHistoricalAskImportRequiresTestHooks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	disabled, _, _ := newTestServer(t, testServerOptions{store: database})
	importDecision := func(t *testing.T, id string, decision historicalAskDecision) {
		t.Helper()
		for _, path := range []string{"/api/v1/asks/" + id + "/_test/decision-history", "/api/v2/_test/asks/" + id + "/decision-history"} {
			if refused := sessionRequest(t, disabled, http.MethodPost, path, decision); refused.Code != http.StatusNotFound {
				t.Fatalf("hook off at %s: %d %s, want 404", path, refused.Code, refused.Body)
			}
		}
		if imported := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/_test/decision-history", decision); imported.Code != http.StatusNoContent {
			t.Fatalf("hook on: %d %s, want 204", imported.Code, imported.Body)
		}
	}
	issue := createInteractionIssue(t, handler, "IMPORT", "A copy of past decisions", "A spec.")
	assignIssue(t, handler, issue.Key, "bob")

	t.Run("first answer", func(t *testing.T) {
		id := createIssueAsk(t, handler, issue.Key, "Which transport?")
		original := readBlockAsk(t, handler, id)
		at := original.CreatedAt.Add(time.Minute)
		decision := historicalAskDecision{Answer: &model.AskAnswer{
			User: "carol", Selected: []string{"Yes"}, At: at,
		}}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
			"selected": []string{"Yes"}, "expected_edited_at": nil, "historical_at": at, "answer": decision.Answer,
		}, "carol")
		requireAskAuthorityRefusal(t, response, "ASK_NOT_ADDRESSEE")
		importDecision(t, id, decision)
		got := readBlockAsk(t, handler, id)
		if got.WaitingOnPerson != "bob" || got.Answer == nil || got.Answer.User != "carol" || !got.Answer.At.Equal(at) {
			t.Fatalf("copied ask waits on %q and holds answer %+v, want Bob and Carol's recorded answer at %s", got.WaitingOnPerson, got.Answer, at)
		}
	})

	t.Run("approval", func(t *testing.T) {
		request := requestApproval(t, handler, issue.PrimaryArtifactID)
		at := readBlockAsk(t, handler, request.ID).CreatedAt.Add(time.Minute)
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{
			"state": "approved", "version": 1,
		}, "carol")
		requireAskAuthorityRefusal(t, response, "ASK_NOT_ADDRESSEE")
		importDecision(t, request.ID, historicalAskDecision{Answer: &model.AskAnswer{
			User: "carol", Selected: []string{"Approve"}, At: at,
		}})
		var reviewer string
		if err := database.Pool.QueryRow(t.Context(), `select actor->>'id' from artifact_reviews where artifact_id = $1 and ask_id = $2`, issue.PrimaryArtifactID, request.ID).Scan(&reviewer); err != nil || reviewer != "carol" {
			t.Fatalf("copied approval's reviewer = %q, err=%v; want Carol", reviewer, err)
		}
	})

	t.Run("decline", func(t *testing.T) {
		id := createIssueAsk(t, handler, issue.Key, "Do you need another review?")
		at := readBlockAsk(t, handler, id).CreatedAt.Add(time.Minute)
		response := dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
			"state": "declined", "reason": "No review needed.",
		}, "carol")
		requireAskAuthorityRefusal(t, response, "ASK_NOT_ADDRESSEE")
		importDecision(t, id, historicalAskDecision{Resolution: &model.AskResolution{
			Kind: model.AskResolutionDeclined, Reason: "No review needed.", Actor: model.Actor{Kind: "user", ID: "carol"}, At: at,
		}})
		got := readBlockAsk(t, handler, id)
		if got.WaitingOnPerson != "bob" || got.Resolution == nil || got.Resolution.Actor.ID != "carol" || !got.Resolution.At.Equal(at) {
			t.Fatalf("copied ask waits on %q and holds resolution %+v, want Bob and Carol's recorded decline at %s", got.WaitingOnPerson, got.Resolution, at)
		}
	})
}
