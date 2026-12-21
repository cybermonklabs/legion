package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goalTestAnswer struct {
	Goal *struct {
		ID        string      `json:"goal_id"`
		Issue     string      `json:"issue"`
		StartedBy model.Actor `json:"started_by"`
		EndedAt   *time.Time  `json:"ended_at"`
		EndReason string      `json:"end_reason"`
		Holder    struct {
			Kind    string `json:"kind"`
			Session string `json:"session_id"`
		} `json:"holder"`
		Objective struct {
			Title string `json:"title"`
			Spec  struct {
				Link string `json:"link"`
			} `json:"spec"`
			Plan string `json:"plan_link"`
		} `json:"objective"`
	} `json:"goal"`
}

func checkGoalResponse(t *testing.T, got *httptest.ResponseRecorder, want int) goalTestAnswer {
	t.Helper()
	if got.Code != want {
		t.Fatalf("goal response: got %d %s, want %d", got.Code, got.Body, want)
	}
	if want == http.StatusOK {
		return decodeBody[goalTestAnswer](t, got)
	}
	return goalTestAnswer{}
}

func TestGoalMovesAndOnlyEndsAfterTheLastOwnerItem(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	otherAnswer := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": brokerTestProject, "title": "Another goal"})
	if otherAnswer.Code != http.StatusCreated {
		t.Fatalf("create another issue: %d %s", otherAnswer.Code, otherAnswer.Body)
	}
	other := decodeBody[model.Issue](t, otherAnswer).Key
	base := "/api/v2/issues/" + issue
	goalURL := base + "/goal"
	caller := newBrokerCaller(t)
	alice := liveNamedToken(caller.jkt)
	alice.Session = "goal-first-holder"
	rig.broker.Says("first", alice)
	bob := alice
	bob.Session = "goal-next-holder"
	rig.broker.Says("next", bob)
	delegate := personScopedTokenAnswer(caller.jkt)
	delegate.Session = "goal-person-agent"
	rig.broker.Says("person-agent", delegate)

	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK); got.Goal != nil {
		t.Fatalf("an issue without a goal returned %+v", got.Goal)
	}
	checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodPut, goalURL, "first", map[string]string{"session_id": alice.Session})), http.StatusForbidden)
	opened := checkGoalResponse(t, rig.asPerson(t, http.MethodPut, goalURL, map[string]string{"session_id": alice.Session}), http.StatusOK)
	if opened.Goal == nil || opened.Goal.ID == "" || opened.Goal.Issue != issue || opened.Goal.Holder.Session != alice.Session || opened.Goal.StartedBy.Kind != "user" || opened.Goal.Objective.Title == "" || opened.Goal.Objective.Spec.Link == "" || opened.Goal.Objective.Plan == "" {
		t.Fatalf("opened goal: %+v", opened.Goal)
	}
	checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodDelete, goalURL+"?goal_id="+opened.Goal.ID, "first", nil)), http.StatusForbidden)
	checkGoalResponse(t, rig.asPerson(t, http.MethodPut, "/api/v2/issues/"+other+"/goal", map[string]string{"session_id": alice.Session}), http.StatusConflict)
	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK); got.Goal == nil || got.Goal.EndedAt != nil {
		t.Fatalf("empty plan ended goal: %+v", got.Goal)
	}
	proxied := checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/issues/"+other+"/goal", "person-agent", map[string]string{"session_id": "goal-third-holder"})), http.StatusOK)
	if proxied.Goal == nil || proxied.Goal.StartedBy.Kind != "user" || proxied.Goal.StartedBy.Act == nil || proxied.Goal.StartedBy.Act.Session != delegate.Session {
		t.Fatalf("person's acting session was lost: %+v", proxied.Goal)
	}

	createIssueDocument(t, rig.handler, issue, "plan.md", ":::plan_task{#a}\nFirst item.\n:::\n\n:::plan_task{#b}\nSecond item.\n:::\n")
	check := func(token, key string, change map[string]any, want int) {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, base+"/plan-updates", token, map[string]any{"note": "Check the owner's work", "changes": []map[string]any{change}})
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		checkGoalResponse(t, rig.serve(req), want)
	}
	check("first", "give-a", map[string]any{"block_id": "a", "revision": 1, "holder_session": "another-item-holder"}, http.StatusOK)
	moved := checkGoalResponse(t, rig.asPerson(t, http.MethodPut, goalURL, map[string]string{"session_id": bob.Session}), http.StatusOK)
	if moved.Goal == nil || moved.Goal.ID != opened.Goal.ID || moved.Goal.Holder.Session != bob.Session {
		t.Fatalf("moving changed goal identity or kept old holder: %+v", moved.Goal)
	}
	items := decodeBody[struct {
		Goal *struct {
			ID string `json:"goal_id"`
		} `json:"goal"`
	}](t, rig.asPerson(t, http.MethodGet, base+"/items", nil))
	if items.Goal == nil || items.Goal.ID != opened.Goal.ID {
		t.Fatalf("C4 read did not include active goal: %+v", items)
	}
	localURL := "/api/v2/goals/" + opened.Goal.ID + "/local-ends"
	localEnd := map[string]string{"session_id": bob.Session, "kind": "drop", "host_goal_id": "host-test-42"}
	checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodPost, localURL, "first", localEnd)), http.StatusForbidden)
	firstLocal := rig.serve(caller.presenting(t, http.MethodPost, localURL, "next", localEnd))
	replayLocal := rig.serve(caller.presenting(t, http.MethodPost, localURL, "next", localEnd))
	if firstLocal.Code != http.StatusOK || replayLocal.Code != http.StatusOK || firstLocal.Body.String() != replayLocal.Body.String() {
		t.Fatalf("local-end replay %d %s then %d %s", firstLocal.Code, firstLocal.Body, replayLocal.Code, replayLocal.Body)
	}
	doneA := map[string]any{"block_id": "a", "revision": 2, "state": "done", "evidence_url": "https://example.com/a"}
	check("first", "former-writer", doneA, http.StatusForbidden)
	check("next", "finish-a", doneA, http.StatusOK)
	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK); got.Goal == nil || got.Goal.EndedAt != nil {
		t.Fatalf("first of two items ended goal: %+v", got.Goal)
	}
	check("next", "finish-b", map[string]any{"block_id": "b", "revision": 1, "state": "done", "evidence_url": "https://example.com/b"}, http.StatusOK)
	var ended int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key=$1 and type='goal.ended'`, issue).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("last item wrote %d goal-end events: %v", ended, err)
	}
}

func TestGoalStopRefusesAnOlderGoalID(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	path := "/api/v2/issues/" + issue + "/goal"
	start := func() goalTestAnswer {
		t.Helper()
		return checkGoalResponse(t, rig.asPerson(t, http.MethodPut, path, map[string]string{"session_id": "stop-goal-holder"}), http.StatusOK)
	}
	prior := start()
	stop := path + "?goal_id=" + prior.Goal.ID
	ended := checkGoalResponse(t, rig.asPerson(t, http.MethodDelete, stop, nil), http.StatusOK)
	if ended.Goal == nil || ended.Goal.EndedAt == nil {
		t.Fatalf("the stop did not end its goal: %+v", ended)
	}
	current := start()
	if prior.Goal.ID == current.Goal.ID {
		t.Fatal("starting after a stop reused the old goal ID")
	}
	refused := rig.asPerson(t, http.MethodDelete, stop, nil)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "GOAL_CHANGED") {
		t.Fatalf("late stop: %d %s", refused.Code, refused.Body)
	}
	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, path, nil), http.StatusOK); got.Goal == nil || got.Goal.ID != current.Goal.ID || got.Goal.EndedAt != nil {
		t.Fatalf("late stop changed the new goal: %+v", got.Goal)
	}
}
