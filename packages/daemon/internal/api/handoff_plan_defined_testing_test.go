package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seedPlanRoleStep writes the plan before the issue is seeded at step: task a of
// `implementer <role> reviewer`, whose plan defines role of the type kind.
func seedPlanRoleStep(t *testing.T, h *harness, key string, role claim.Role, kind plan.Type) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(role), Type: kind},
			{Issue: key, Generation: 1, Task: "a", Position: 3, Role: string(claim.RoleReviewer), Type: plan.TypeReview},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 2, []record.PlanRole{{Issue: key, Generation: 1, Role: string(role), PlanVersion: 2, Type: kind,
			Prompt: "# The step"}})
	})
	if err != nil {
		t.Fatalf("seed the %s's step of %s: %v", role, key, err)
	}
}

// A step of the type testing of a role the issue's plan defines is a testing step, and a step of
// the type review of such a role is decided as before. The plan is `implementer <role> reviewer`,
// the role at step 2. The daemon reaches Dispatch through its own client over a transport of the
// test's own (dispatchWire), which logs each request and answers the handoff write with the record
// as Dispatch stores it, with check_states_serial or without it as the row sets. Each row completes
// the step through the completion route.
//   - The checker, of the type testing, passes on a record that carries a serial: the daemon writes
//     the test record, the answer names VERDICT_NOT_TAKEN, and the fact carries the serial. The
//     step waits for the check states, and a state that fails at the tested head sends the task
//     back to the implementer's step.
//   - The checker fails on a record that carries no serial: the daemon writes the test record, the
//     fact carries no serial, and the verdict sends the task back to the implementer's step.
//   - The critic, of the type review, passes: the daemon writes no test record, and the verdict
//     moves the task on to the reviewer, as before.
func TestAPlanDefinedTestingStepIsATestingStep(t *testing.T) {
	const key = "LEGION-208"
	const testWrite = "POST /api/v1/issues/" + key + "/handoffs/test"
	for _, tc := range []struct {
		name     string
		role     claim.Role
		kind     plan.Type
		noSerial bool
		verdict  string
	}{
		{name: "a testing step passes on a record that carries a serial", role: "checker", kind: plan.TypeTesting, verdict: "pass"},
		{name: "a testing step fails on a record that carries no serial", role: "checker", kind: plan.TypeTesting, noSerial: true, verdict: "fail"},
		{name: "a review step passes", role: "critic", kind: plan.TypeReview, verdict: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := &dispatchWire{serial: 1, noSerial: tc.noSerial}
			h, facts, workflow := statesHarness(t, func(o *Options) { o.Dispatch = dispatch.New("http://dispatch.test", DaemonAPIVersion(), wire) })
			seedPlanRoleStep(t, h, key, tc.role, tc.kind)
			seedIssueAt(t, h, key, phase.Step)
			seedPullRequest(t, h, key, headSHA)
			seedEntry(t, h, key, tc.role, 1)
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "the step of "+key, 1, 1)

			answer := completion(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "Every check ran.", Verdict: tc.verdict,
				Commit: headSHA}))

			testingStep := tc.kind == plan.TypeTesting
			if asked := wire.asked(); slices.Contains(asked, testWrite) != testingStep {
				t.Fatalf("the daemon asked Dispatch %q, want the write %s only for a step of the type testing: %t", asked, testWrite, testingStep)
			}
			fact := lastCompletion(t, facts)
			serial := testingStep && !tc.noSerial
			if fact.Role != tc.role || fact.Verdict != tc.verdict || fact.Report != "" || (fact.HandoffRecord != "") != testingStep ||
				(fact.StatesSerial != nil) != serial || serial && *fact.StatesSerial != 1 {
				t.Fatalf("the completion = %+v, want the %s's with its verdict, no report, a record only at a testing step and serial 1 only on a serial record",
					fact, tc.role)
			}
			if (answer.Notice != nil && answer.Notice.Code == verdictNotTakenCode) != serial {
				t.Fatalf("the answer = %+v, want the notice VERDICT_NOT_TAKEN only on a serial record", answer)
			}
			switch {
			case serial:
				assertIssuePhase(t, h, phase.Step)
				applyStates(t, h, workflow, key, "acme/widgets", headSHA, 1, intake.DispatchCheckState{Check: "k1", State: "no", Reason: "fail"})
				assertIssuePhase(t, h, phase.Implementing)
			case tc.verdict == "fail":
				assertIssuePhase(t, h, phase.Implementing)
			default:
				assertIssuePhase(t, h, phase.Reviewing)
			}
		})
	}
}
