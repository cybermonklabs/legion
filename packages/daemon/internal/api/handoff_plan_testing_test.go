package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedCheckerStepOf writes the plan before the issue is seeded at step: task a of
// `implementer checker`, whose plan defines checker of the type kind.
func seedCheckerStepOf(t *testing.T, h *harness, key string, kind plan.Type) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: kind},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 2, []record.PlanRole{{Issue: key, Generation: 1, Role: "checker", PlanVersion: 2, Type: kind, Prompt: "# Checker"}})
	})
	if err != nil {
		t.Fatalf("seed the checker's step of %s: %v", key, err)
	}
}

// planTestRecord is the body of the test record the daemon writes for a plan role's completion.
type planTestRecord struct {
	Head    string `json:"head"`
	Verdict string `json:"verdict"`
	Summary string `json:"summary"`
}

// A step of the type testing of a role the issue's plan defines is decided as the tester's step
// is, so the daemon writes the test record of the checker's completion, which carries no report:
// one record of phase test, under the session the checker's claim registered (its step_session),
// whose body is the completion's head, verdict and summary. The fact names that record and carries
// no report, and it carries the check states serial that Dispatch's answer to the write names, none
// where the answer names none. The answer says the verdict was not taken where the record carries
// a serial. A step of the type review writes no record and carries no serial.
func TestAPlanTestingStepWritesItsTestRecord(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		kind   plan.Type
		serial *int64
	}{
		{"a testing step whose record carries serial 3", plan.TypeTesting, new(int64(3))},
		{"a testing step whose record carries no serial", plan.TypeTesting, nil},
		{"control: a review step", plan.TypeReview, new(int64(3))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()})
			h.handoffs.testSerial = tc.serial
			seedCheckerStepOf(t, h, key, tc.kind)
			seedIssueAt(t, h, key, phase.Step)
			seedPullRequest(t, h, key, headSHA)
			seedEntry(t, h, key, "checker", 1)
			checker := newLiveClaim(t, h, key, "checker")
			takeTask(t, h, checker.token, "outbox:77", "check "+key, 1, 1)

			answer := completion(t, h.complete(HandoffCompleteRequest{GrantID: checker.grant(t), Summary: "Every check ran.", Verdict: "pass",
				Commit: headSHA}))

			fact := lastCompletion(t, facts)
			if fact.Role != "checker" || fact.Report != "" {
				t.Fatalf("the completion = %+v, want the checker's with no report", fact)
			}
			if tc.kind != plan.TypeTesting {
				if len(h.handoffs.written) != 0 || fact.HandoffRecord != "" || fact.StatesSerial != nil || answer.Notice != nil {
					t.Fatalf("the review step wrote %+v, its fact %+v, its answer %+v; want no record, no serial and no notice",
						h.handoffs.written, fact, answer)
				}
				return
			}
			if len(h.handoffs.written) != 1 {
				t.Fatalf("the daemon wrote the handoff records %+v, want one test record", h.handoffs.written)
			}
			written := h.handoffs.written[0]
			var body planTestRecord
			if err := json.Unmarshal([]byte(written.body), &body); err != nil || written.phase != "test" || written.session != checker.session ||
				body != (planTestRecord{Head: headSHA, Verdict: "pass", Summary: "Every check ran."}) {
				t.Fatalf("the record written = %+v (body %+v, %v), want phase test for the checker's session %s with its head, verdict and summary",
					written, body, err, checker.session)
			}
			if fact.HandoffRecord != written.record.ID || fact.HandoffVersion != written.record.Version || fact.Session != checker.session ||
				(fact.StatesSerial == nil) != (tc.serial == nil) || tc.serial != nil && *fact.StatesSerial != *tc.serial {
				t.Fatalf("the completion = %+v, want it to name record %s version %d for session %s with the record's serial %v",
					fact, written.record.ID, written.record.Version, checker.session, tc.serial)
			}
			if (answer.Notice != nil && answer.Notice.Code == verdictNotTakenCode) != (tc.serial != nil) {
				t.Fatalf("the answer = %+v, want the notice that the verdict was not taken only where the record carries a serial", answer)
			}
		})
	}
}
