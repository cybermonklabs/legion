package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A phase worker's move carries the entry its claim serves (PhaseEntry), which the workflow holds
// to the worker's phases row under the fact's lock: 0 for a claim that took no task of an entry,
// and 2 for the tester that took entry 2's task. It names the task of the step the tester's run is
// of, the default plan's one task, which the seed writes for a run whose owner gave none
// (recordtest.SeedAt; the route's taskOfAgent). The move is a direct request_backward_move
// (intake.BackwardMove.Direct) and carries whether its claim's contract obliges it to name the
// commit it read (intake.BackwardMove.CommitRequired), which the workflow reads at a review step
// that ends by its agent's verdict: this claim's contract is the current one.
func TestAPhaseWorkersMoveBackNamesTheEntryItsClaimServes(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name  string
		take  bool
		entry int64
	}{
		{"the tester's move names the entry its claim serves", true, 2},
		{"the control: a claim that took no task of an entry names none", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, _ := newArchitectHarness(t, nil, nil)
			seedIssueAt(t, h, key, phase.Testing)
			tester := newLiveClaim(t, h, key, claim.RoleTester)
			if tc.take {
				takeTask(t, h, tester.token, "outbox:77", "test "+key, 2, 1)
			}

			answer := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: tester.grant(t), To: phase.Implementing,
				Reason: "the build is broken"}, nil)

			if answer.Code != http.StatusOK {
				t.Fatalf("the tester's move = %d %s, want 200", answer.Code, answer.Body)
			}
			want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the build is broken", By: tester.token,
				PhaseEntry: tc.entry, Task: plan.DefaultTask, Direct: true, CommitRequired: true}}
			if got := facts.recorded(); !reflect.DeepEqual(got, want) {
				t.Fatalf("facts = %#v, want %#v", got, want)
			}
		})
	}
}
