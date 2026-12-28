package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestCommandClaimOfAClosedIssueWaitsForItsReopen(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, w commandWitness) string {
		t.Helper()
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Finished ferry survey")
		res := dispatchRequest(t, w.alice, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "")
		requireCommandStatus(t, "close the issue", res, http.StatusOK)
		return issue
	}
	state := func(t *testing.T, w commandWitness, issue string) (status, holder string) {
		t.Helper()
		if err := w.db.Pool.QueryRow(t.Context(), `select status, coalesce(claimed_by->>'id', '') from issues where key = $1`, issue).Scan(&status, &holder); err != nil {
			t.Fatal(err)
		}
		return status, holder
	}
	claim := func(t *testing.T, issue string, needs ...int) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: "dispatch_claim", Arguments: commandJSON(t, map[string]string{"issue": issue}), Needs: needs}
	}

	t.Run("without_the_reopen_the_claim_is_refused", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := closed(t, w)
		created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "claim it"}, "")
		requireCommandStatus(t, "start command run", created, http.StatusCreated)
		client, request := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
		request.Proposal = &agentwire.PlanProposal{Summary: "claim it", Changes: []agentwire.PlanChange{claim(t, issue)}}
		reply, err := client.Call(t.Context(), request)
		e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
	})

	t.Run("after_the_reopen_the_claim_lands_and_undoes", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := closed(t, w)
		reopen := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": issue, "status": "todo"})}
		path, client := w.propose(t, "reopen it and claim it", reopen, claim(t, issue, 0))
		plan := w.readPlan(t, path)
		if status, holder := state(t, w, issue); status != "done" || holder != "" {
			t.Fatalf("the plan wrote before approval: status %s, claim %q", status, holder)
		}
		res := dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review", map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version}, "")
		if res.Code < 400 {
			t.Fatalf("another person approved the plan: HTTP %d %s", res.Code, res.Body)
		}
		res = w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true})
		requireCommandStatus(t, "approve the reopen and the claim", res, http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0, 1})
		if status, holder := state(t, w, issue); status != "todo" || holder != commandWitnessAlice {
			t.Fatalf("after the run: status %s, claim %q; want todo, claimed by %s", status, holder, commandWitnessAlice)
		}
		requireCommandStatus(t, "Undo", reverseCommand(w.alice, path), http.StatusOK)
		if status, holder := state(t, w, issue); status != "done" || holder != "" {
			t.Fatalf("after Undo: status %s, claim %q; want done and no claim", status, holder)
		}
	})
}
