package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func testOwnerRunIdentities(t *testing.T) {
	const key = "LEGION-208"
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint("uncounted run, omitted: ", missing), func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			openUncountedRun(t, h, ownerRunAt(t, h, key, "a", 2))
			run := ownerRunAt(t, h, key, "a", 2)
			if run.Ref.Starts() != 0 || run.Mark != record.RunOpen {
				t.Fatalf("upgrade did not open real run 0: %+v", run)
			}
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			body := ownerReportBody(t, owner, run, map[string]any{"verdict": "pass", "commit": headSHA})
			if missing {
				delete(body, "run")
				refused(t, completeStep(h, body), 400, "MISSING_FIELD")
				noOwnerFact(t, facts)
				if got := ownerRunAt(t, h, key, "a", 2); got.Mark != record.RunOpen || got.Ref != run.Ref {
					t.Fatalf("missing run changed upgrade run: %+v", got)
				}
			} else {
				taken(t, "complete_step", completeStep(h, body))
				if got := ownerRunAt(t, h, key, "a", 2); got.Mark != record.RunEnded || got.Ref != run.Ref {
					t.Fatalf("run 0 report did not end its actual run: %+v", got)
				}
			}
		})
	}
	for _, verdict := range []string{"pass", "fail"} {
		parallelOwnerReportRow(t, "replaced task "+verdict, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			old := ownerRunAt(t, h, key, "a", 2)
			err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				stored, err := records.Plan(ctx, tx, key, issue.Generation)
				if err != nil {
					return err
				}
				if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
					return err
				}
				if err := records.StopTask(ctx, tx, old.Ref.Task(), "replaced by task b"); err != nil {
					return err
				}
				if err := records.DeleteTasks(ctx, tx, key, issue.Generation, []string{"a"}); err != nil {
					return err
				}
				steps := append([]record.PlanStep(nil), stored.Steps["a"]...)
				for i := range steps {
					steps[i].Task = "b"
				}
				version := stored.Version
				version.Version++
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{{Issue: key, Generation: issue.Generation, Task: "b", PlanVersion: version.Version, BlockText: "The replacement task.", State: record.TaskWaiting}}, record.NameAgents(nil, nil, nil, steps)); err != nil {
					return err
				}
				issue.Hold = nil
				_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Accepting)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			current := ownerRunAt(t, h, key, "b", 2)
			if current.Ref.Starts() != 1 {
				t.Fatalf("replacement run = %+v, want task b's first run", current)
			}
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			message := refused(t, completeStep(h, ownerReportBody(t, owner, old, map[string]any{"verdict": verdict, "commit": headSHA})), 409, "OWNER_STEP_NOT_RUNNING")
			if !strings.Contains(message, "Your open run is step 2 of task b at run 1") {
				t.Fatalf("replaced-task refusal omits its actual open task/run: %q", message)
			}
			noOwnerFact(t, facts)
			if got := ownerRunAt(t, h, key, "b", 2); got.Ref != current.Ref || got.Mark != record.RunOpen {
				t.Fatalf("old task report changed replacement: %+v", got)
			}
		})
	}
	parallelOwnerReportRow(t, "missing task and run", func(t *testing.T, github *handoffGitHub) {
		h, facts := newHandoffHarness(t, github, nil, nil)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "acceptance:owner", record.ReportedPlace(1))
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		body := ownerReportBody(t, owner, ownerRunAt(t, h, key, "a", 1), map[string]any{"verdict": "pass", "commit": headSHA})
		delete(body, "task")
		delete(body, "run")
		refused(t, completeStep(h, body), 400, "MISSING_FIELD")
		noOwnerFact(t, facts)
	})
	parallelOwnerReportRow(t, "the first owner acceptance has no earlier return target", func(t *testing.T, github *handoffGitHub) {
		h, facts := newHandoffHarness(t, github, nil, nil)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "acceptance:owner implementer", record.ReportedPlace(1))
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		refused(t, completeStep(h, ownerReportBody(t, owner, ownerRunAt(t, h, key, "a", 1), map[string]any{"verdict": "fail", "commit": headSHA, "returnTo": 1})), 400, "INVALID_RETURN_TO")
		noOwnerFact(t, facts)
	})
}

func TestARepeatOfTheOwnersTakenReportIsAlreadyRecorded(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusInternalServerError })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	seedOwnerPlan(t, h, "LEGION-208", "implementer:owner reviewer", record.ReportedPlace(1))
	owner := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	run := ownerRunAt(t, h, "LEGION-208", "a", 1)
	body := func(version int) map[string]any {
		return ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "handoffId": owner.writeHandoff("implement", version), "handoffVersion": version})
	}
	taken(t, "complete_step", completeStep(h, body(1)))
	assertIssuePhase(t, h, phase.Implementing)
	message := refused(t, completeStep(h, body(1)), 409, "HANDOFF_ALREADY_RECORDED")
	if !strings.Contains(message, "step 1") || !strings.Contains(message, "run 1") {
		t.Fatalf("repeat refusal does not identify step/run: %q", message)
	}
	if got := ownerRunAt(t, h, "LEGION-208", "a", 1); got.Ref != run.Ref || got.Mark != record.RunOpen {
		t.Fatalf("repeat changed run: %+v", got)
	}
	taken(t, "complete_step", completeStep(h, body(2)))
}

func TestACorrectedOwnersReportIsAReportOfItsOwn(t *testing.T) {
	testOwnersReportWithChangedTreeGeneration(t)
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusInternalServerError })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	seedOwnerPlan(t, h, "LEGION-208", "implementer:owner reviewer", record.ReportedPlace(1))
	owner := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	run := ownerRunAt(t, h, "LEGION-208", "a", 1)
	handoff := owner.writeHandoff("implement", 1)
	body := func(commit string) map[string]any {
		return ownerReportBody(t, owner, run, map[string]any{"commit": commit, "handoffId": handoff, "handoffVersion": 1})
	}
	taken(t, "complete_step", completeStep(h, body(headSHA)))
	refused(t, completeStep(h, body(pushedSHA)), 409, "HANDOFF_NOT_NEW")
	if got := ownerRunAt(t, h, "LEGION-208", "a", 1); got.Ref != run.Ref || got.Mark != record.RunOpen {
		t.Fatalf("corrected report changed a refused run: %+v", got)
	}
}

func TestACorrectedOwnersAcceptanceFailAppliesAfterItsReasonWasRefused(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	const key = "LEGION-208"
	seedIssueAt(t, h, key, phase.Admitted)
	seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	run := ownerRunAt(t, h, key, "a", 2)
	body := ownerReportBody(t, owner, run, map[string]any{
		"verdict": "fail", "commit": headSHA,
		"summary": "The plan is wrong.\n\n:::ask{urgency=\"med\"}\nWhich table should the plan name?\n\n- users: the old one\n- accounts: the new one\n:::",
	})
	before := outboxRowsOf(t, h, key)
	refused(t, completeStep(h, body), http.StatusConflict, "BACKWARD_REASON_DECISION_BLOCK")
	if got := ownerRunAt(t, h, key, "a", 2); got.Ref != run.Ref || got.Mark != record.RunOpen {
		t.Fatalf("refused reason changed the acceptance run: %+v", got)
	}
	if got := outboxRowsOf(t, h, key); got != before {
		t.Fatalf("refused reason queued %d rows, want none", got-before)
	}
	body["summary"] = "Use the accounts table. The implementation still reads users."
	taken(t, "corrected acceptance fail", completeStep(h, body))
	assertIssuePhase(t, h, phase.Implementing)
	if got := ownerRunAt(t, h, key, "a", 2); got.Ref != run.Ref || got.Mark != record.RunEnded {
		t.Fatalf("corrected reason did not end the acceptance run: %+v", got)
	}
	if got := ownerRunAt(t, h, key, "a", 1); got.Mark != record.RunOpen || got.Ref.Generation() != run.Ref.Generation() || got.Ref.Task() != run.Ref.Task() {
		t.Fatalf("corrected reason did not start the task's implementation: %+v", got)
	}
}
