//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

type milestoneAskDetail struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	State     string  `json:"state"`
	Recipient *string `json:"recipient"`
	IssueKey  string  `json:"issue_key"`
}

func milestoneAskWaits(ids ...string) map[string]any {
	return map[string]any{"milestones": []string{}, "issues": []string{}, "asks": append([]string{}, ids...)}
}

func TestMilestoneAskWaitsFollowTheCurrentQuestion(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	owner := tour.Issue(t)
	other := tour.Issue(t)
	answered := apitest.CreateReferenceAPIAsk(t, tour.Handler, other.Key, "Should we send the report?")
	withdrawn := apitest.CreateReferenceAPIAsk(t, tour.Handler, owner.Key, "Do we need a second review?")
	path := "/api/v2/issues/" + owner.Key
	patch := func(fields map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, milestonePatch(firstMilestone, fields), "alice")
	}
	ids := []string{withdrawn.ID, answered.ID}
	observe := func(row readMilestone, first, second string) {
		t.Helper()
		if !slices.Equal(row.WaitsFor.Asks, ids) || len(row.AskDetails) != 2 || row.WaitsFor.OmittedAsks != 0 {
			t.Fatalf("ask wait list or summaries = %+v", row)
		}
		a, b := row.AskDetails[0], row.AskDetails[1]
		if a.ID != ids[0] || a.Title != "Do we need a second review?" || a.State != first || a.IssueKey != owner.Key ||
			b.ID != ids[1] || b.Title != "Should we send the report?" || b.State != second || b.IssueKey != other.Key {
			t.Fatalf("ask details in member order = %+v", row.AskDetails)
		}
		if second == "open" && (b.Recipient == nil || *b.Recipient != "alice") {
			t.Fatalf("open question's recipient = %v, want alice", b.Recipient)
		}
	}
	observe(milestoneChange(t, patch(map[string]any{"name": "Evaluation", "waits_for": milestoneAskWaits(ids...)}), firstMilestone), "open", "open")
	legacy := map[string]any{"milestones": []string{}, "issues": []string{}}
	observe(milestoneChange(t, patch(map[string]any{"waits_for": legacy}), firstMilestone), "open", "open")
	apitest.AnswerAskForChange(t, tour.Handler, answered.ID, "alice", "Yes", nil)
	apitest.WantStatus(t, "withdraw the other question", apitest.DispatchRequest(t, tour.Handler, http.MethodPut,
		"/api/v2/asks/"+withdrawn.ID+"/state", map[string]any{"state": "retracted", "reason": "One review is enough."}, "alice"), http.StatusOK)
	observe(milestoneInIssue(t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, "alice"), firstMilestone), "resolved", "answered")
	var answeredEvent, withdrawnEvent bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select
			exists(select 1 from events where type = 'ask.answered' and payload->>'id' = $1),
			exists(select 1 from events where type = 'ask.resolved' and payload->>'id' = $2)`, answered.ID, withdrawn.ID).Scan(&answeredEvent, &withdrawnEvent); err != nil || !answeredEvent || !withdrawnEvent {
		t.Fatalf("missing ask refresh events: answered=%v resolved=%v err=%v", answeredEvent, withdrawnEvent, err)
	}
	cleared := milestoneChange(t, patch(map[string]any{"waits_for": milestoneAskWaits()}), firstMilestone)
	if cleared.WaitsFor.Asks == nil || len(cleared.WaitsFor.Asks) != 0 || cleared.AskDetails == nil || len(cleared.AskDetails) != 0 {
		t.Fatalf("clearing asks did not return empty arrays: %+v", cleared)
	}
}

func TestMilestoneAskWaitsHideUnreadableQuestionsInReadsAndReplays(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	owner, otherProject := tour.Issue(t), tour.Project(t)
	other := tour.IssueIn(t, otherProject)
	visible := apitest.CreateReferenceAPIAsk(t, tour.Handler, owner.Key, "Can we publish?")
	hidden := apitest.CreateReferenceAPIAsk(t, tour.Handler, other.Key, "Can the private draft go out?")
	path := "/api/v2/issues/" + owner.Key
	body := milestonePatch(firstMilestone, map[string]any{"name": "Release", "waits_for": milestoneAskWaits(hidden.ID, visible.ID)})
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, path, body, "bob", "ask-wait-before-privacy-change")
	}
	first := milestoneChange(t, send(), firstMilestone)
	if !slices.Equal(first.WaitsFor.Asks, []string{hidden.ID, visible.ID}) || len(first.AskDetails) != 2 {
		t.Fatalf("saved answer must include both asks before access changes: %+v", first)
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, otherProject)
	for _, answer := range []*httptest.ResponseRecorder{
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, "bob"),
		send(),
	} {
		if strings.Contains(answer.Body.String(), hidden.ID) || strings.Contains(answer.Body.String(), hidden.Question) || strings.Contains(answer.Body.String(), other.Key) {
			t.Fatalf("unreadable question or issue leaked: %s", answer.Body)
		}
		row := milestoneInIssue(t, answer, firstMilestone)
		if !slices.Equal(row.WaitsFor.Asks, []string{visible.ID}) || row.WaitsFor.OmittedAsks != 1 || len(row.AskDetails) != 1 || row.AskDetails[0].ID != visible.ID {
			t.Fatalf("visible questions or omission count = %+v", row)
		}
		if apitest.Replayed(answer) {
			row = milestoneAnswer(t, "stored write returned with current sight", answer).Change[firstMilestone]
			if row.WaitsFor.OmittedAsks != 1 || len(row.AskDetails) != 1 {
				t.Fatalf("saved change did not project ask waits: %+v", row)
			}
		}
	}
	replay := send()
	if !apitest.Replayed(replay) {
		t.Fatalf("expected an actual kept answer: %s", replay.Body)
	}
	fail := func(id string) string {
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path,
			milestonePatch(firstMilestone, map[string]any{"waits_for": milestoneAskWaits(id)}), "bob")
		apitest.RequireRefused(t, response, http.StatusNotFound, "ASK_NOT_FOUND")
		return strings.ReplaceAll(response.Body.String(), id, "question-id")
	}
	if unreadable, missing := fail(hidden.ID), fail("b2c70839-db40-4c53-b6b5-c5973182d66a"); unreadable != missing {
		t.Fatalf("write distinguishes hidden from missing asks: %s versus %s", unreadable, missing)
	}
	replaced := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path,
		milestonePatch(firstMilestone, map[string]any{"waits_for": milestoneAskWaits()}), "bob")
	projected := milestoneChange(t, replaced, firstMilestone)
	if len(projected.WaitsFor.Asks) != 0 || projected.WaitsFor.OmittedAsks != 1 || len(projected.AskDetails) != 0 ||
		strings.Contains(replaced.Body.String(), hidden.ID) {
		t.Errorf("replacing waits lost or exposed an unreadable ask: %s", replaced.Body)
	}
	held := milestoneInIssue(t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, "alice"), firstMilestone)
	if !slices.Equal(held.WaitsFor.Asks, []string{hidden.ID}) || len(held.AskDetails) != 1 || held.AskDetails[0].ID != hidden.ID {
		t.Errorf("the authorized read lost the retained ask: %+v", held)
	}
}

func TestMilestoneAskWaitsRecheckSightInTheAskQuery(t *testing.T) {
	t.Parallel()
	gate := newStatementGate("select a.id::text, a.question, a.state, a.person, a.issue_key")
	tour := testserver.NewRouteTourTracing(t, gate)
	owner, other := tour.Issue(t), tour.Issue(t)
	ask := apitest.CreateReferenceAPIAsk(t, tour.Handler, other.Key, "Can we publish now?")
	path := "/api/v2/issues/" + owner.Key
	body := milestonePatch(firstMilestone, map[string]any{"name": "Release", "waits_for": milestoneAskWaits(ask.ID)})
	reply := milestoneReplyAfterProjectBecomesPrivate(t, tour, other.Key, gate, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, body, "bob")
	})
	apitest.RequireRefused(t, reply, http.StatusNotFound, "ASK_NOT_FOUND")
}

func TestMilestoneAskWaitsRefuseNullForCaseFoldedField(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	waits := map[string]any{"milestones": []string{}, "issues": []string{}, "ASKS": nil}
	body := milestonePatch(firstMilestone, map[string]any{"name": "Release", "waits_for": waits})
	apitest.RequireRefused(t, rig.Call(t, http.MethodPatch, "", milestonePerson, body), http.StatusBadRequest, "MILESTONE_INPUT")
}

func TestMilestoneAskWaitsRefuseNumbersAsInvalidJSON(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	waits := map[string]any{"milestones": []string{}, "issues": []string{}, "asks": []int{1}}
	body := milestonePatch(firstMilestone, map[string]any{"name": "Release", "waits_for": waits})
	apitest.RequireRefused(t, rig.Call(t, http.MethodPatch, "", milestonePerson, body), http.StatusBadRequest, "INVALID_JSON")
}
