package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func TestCommandAutoReviewUsesIndependentJudgment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode string
		prob       float64
		apply      bool
	}{
		{"default_waits", "", .99, false},
		{"uncertain_waits", "auto_review", .7, false},
		{"not_requested_waits", "auto_review", .01, false},
		{"requested", "auto_review", .99, true},
		{"agent_route_waits", "auto_review", .99, false},
		{"full_queue_waits", "auto_review", .99, false},
		{"claimed_after_review", "auto_review", .99, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Old berth")
			other := w.newChild(t, "Other berth", issue)
			if tc.name == "agent_route_waits" {
				s7Exec(t, w.db, `update issues set route='session:ses_ship' where key=$1`, issue)
			}
			judgments := j1Decider(t, w.server, func(name string, q agentloop.Question) (agentloop.Decision, bool) {
				p := tc.prob
				if name == "requested:1" {
					p = .01
				} else if name != "requested:0" {
					return agentloop.Decision{}, false
				}
				return agentloop.Decision{Type: "noul", Noul: &p}, q.Type == "noul"
			})
			w.server.deps.Decider.ReviewConfidence = .9
			w.server.deps.CommandReachesAgent = outbox.CommandReachesAgent
			client := workerTLSClientFor(t, w.server)
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
				goingRunInput{Words: "Rename " + issue + " to East berth", Line: agentwire.LineDo, Mode: tc.mode}, ""))
			claim := s7Claim(t, client, id, "review-delivery")
			if tc.name == "full_queue_waits" {
				for range 20 {
					s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "Read " + issue}, ""))
				}
			}
			_, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: id, LeaseToken: claim.LeaseToken, Step: 1, Kind: agentwire.KindPlan, ParkPlan: &agentwire.Budget{},
				Proposal: &agentwire.PlanProposal{Summary: "Change both names", Changes: []agentwire.PlanChange{
					e4Rename(t, issue, "East berth"), e4Rename(t, other, "Unrequested rename"),
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			if len(plan.Rows) != 2 || plan.Rows[1].State != "waiting" || (plan.Rows[0].State == "approved") != tc.apply {
				t.Fatalf("automatic review released the wrong changes: %+v", plan)
			}
			if (tc.mode == "" && judgments.Load() != 0) || (tc.apply && judgments.Load() != 1) {
				t.Fatalf("independent decision batches: %d", judgments.Load())
			}
			if tc.name == "full_queue_waits" {
				requireCommandStatus(t, "the same person cannot resume past the queue limit",
					w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusConflict)
			}
			e4IssueTitle(t, w.alice, issue, "", "Old berth")
			if tc.apply {
				if tc.name == "claimed_after_review" {
					run, step := claimCommandRows(t, client, id, []int{0})
					s7Exec(t, w.db, `update issues set claimed_by='{"kind":"session","id":"ses_ship"}', claimed_at=now() where key=$1`, issue)
					row := run.Rows[0]
					_, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
						Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
					workerTLSRequireCode(t, err, agentwire.CodeRowWaits)
					e4IssueTitle(t, w.alice, issue, "", "Old berth")
				} else {
					applyCommandRows(t, client, id, []int{0})
					e4IssueTitle(t, w.alice, issue, "", "East berth")
				}
			}
			plan = w.readPlan(t, path)
			if plan.State != "waiting" || plan.Rows[1].State != "waiting" {
				t.Fatalf("remaining change not available for review: %+v", plan)
			}
			e4IssueTitle(t, w.alice, other, "", "Other berth")
		})
	}
}
