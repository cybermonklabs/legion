//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

func ListenForAutoReview(t *testing.T, w CommandWitness) *apitest.AutoReviewListener {
	t.Helper()
	listener := &apitest.AutoReviewListener{Watched: map[string]string{}}
	served := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/interests/":
			subject := r.URL.Query().Get("subject")
			listener.Mu.Lock()
			listener.Subjects = append(listener.Subjects, subject)
			rows := []listenerwire.InterestRow{}
			for issue, session := range listener.Watched {
				if strings.Contains(subject, "."+issue+".") {
					rows = append(rows, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: session,
						Topics: []string{"notifications.dispatch.issue." + issue + ".>"}}})
				}
			}
			listener.Mu.Unlock()
			core.WriteJSON(rw, http.StatusOK, rows)
		case "GET /v1/sessions":
			core.WriteJSON(rw, http.StatusOK, []listenerwire.SessionInfo{})
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, served.Close)
	api.ServerDepsForTest(w.Server).Envoy = envoy.New(served.URL)
	api.ServerDepsForTest(w.Server).WouldDeliver = outbox.WouldDeliver
	api.ServerDepsForTest(w.Server).WouldDeliverStored = outbox.WouldDeliverStored
	return listener
}

func NewAutoReviewWitness(t *testing.T, answers map[string]string) (CommandWitness, *apitest.AutoReviewJudge) {
	t.Helper()
	w := NewCommandWitness(t)
	judge := &apitest.AutoReviewJudge{Answers: answers}
	provider := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var asked struct {
			State     json.RawMessage
			Questions map[string]agentloop.Question
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("decode the judgment's request: %v", err)
		}
		judge.Mu.Lock()
		judge.Stated = append(judge.Stated, asked.State)
		given := map[string]agentloop.Decision{}
		for id, question := range asked.Questions {
			if question.Type == "noul" {
				given[id] = agentloop.Decision{Type: "noul", Noul: 1}
				continue
			}
			judge.Asked = append(judge.Asked, id)
			if choice := judge.Answers[id]; choice != "" {
				given[id] = agentloop.Decision{Type: "choice", Choice: choice, Confidence: 1}
			}
		}
		judge.Mu.Unlock()
		_ = json.NewEncoder(rw).Encode(map[string]any{"model": "jev-test", "answers": given,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(w.Server).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
	judge.Listener = ListenForAutoReview(t, w)
	return w, judge
}

func (w CommandWitness) SaveMode(t *testing.T, who http.Handler, mode string) {
	t.Helper()
	apitest.RequireCommandStatus(t, "save the approval mode", apitest.DispatchRequest(t, who, http.MethodPut, apitest.GoingApprovalModePath, apiMoveGoing.GoingApprovalModeForTest{Mode: mode}, ""), http.StatusOK)
}

func (w CommandWitness) ProposeReviewed(t *testing.T, words string, changes ...agentwire.PlanChange) apitest.AutoReviewed {
	t.Helper()
	return w.proposeReviewed(t, apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words}, ""), words, changes)
}

// ProposeReviewedByToken proposes the changes as ProposeReviewed does, in a run that the personal
// token started, so the run's grant is that token.
func (w CommandWitness) ProposeReviewedByToken(t *testing.T, token, words string, changes ...agentwire.PlanChange) apitest.AutoReviewed {
	t.Helper()
	return w.proposeReviewed(t, apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words}, token), words, changes)
}

func (w CommandWitness) proposeReviewed(t *testing.T, started *httptest.ResponseRecorder, words string, changes []agentwire.PlanChange) apitest.AutoReviewed {
	t.Helper()
	id := apitest.DecodeBody[struct{ ID string }](t, apitest.RequireCreated(t, started)).ID
	client, request := E4Lease(t, w.Server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: words, Changes: changes}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("propose the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	var plan agentwire.PlanAnswer
	if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Rows) != len(changes) {
		t.Fatalf("the plan answer holds %d rows, want %d: %s, %v", len(plan.Rows), len(changes), answer.Body, err)
	}
	return apitest.AutoReviewed{Path: apitest.CommandBarRuns + "/" + id, Client: client, Request: request, Answer: plan}
}

func (w CommandWitness) IssueTitle(t *testing.T, key string) string {
	t.Helper()
	var title string
	if err := w.Db.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
		t.Fatal(err)
	}
	return title
}

func AutoReviewClosed(t *testing.T, w CommandWitness, issue string) bool {
	t.Helper()
	var status string
	if err := w.Db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status == "done"
}
