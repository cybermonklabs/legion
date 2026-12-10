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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func testOwnerRunIdentities(t *testing.T) {
	const key = "LEGION-208"
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint("uncounted run, omitted: ", missing), func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			old := ownerRunAt(t, h, key, "a", 2)
			err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "delete from step_starts where issue=$1 and generation=$2 and task=$3 and kind=$4 and place=$5 and starts=$6", key, old.Ref.Generation(), "a", old.Ref.Kind(), old.Ref.Position(), old.Ref.Starts()); err != nil {
					return err
				}
				_, err := record.NewStore().OpenUncountedStep(ctx, tx, old.Ref.Task(), record.ReportedPlace(2), record.RunStart{Claim: old.Claim, Record: func(ref record.StepRef) record.StepRecord {
					kept := old.Kept
					kept.ID = workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts())
					return kept
				}})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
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
				ownerAnswer(t, completeStep(h, body))
				if got := ownerRunAt(t, h, key, "a", 2); got.Mark != record.RunEnded || got.Ref != run.Ref {
					t.Fatalf("run 0 report did not end its actual run: %+v", got)
				}
			}
		})
	}
	for _, verdict := range []string{"pass", "fail"} {
		t.Run("replaced task "+verdict, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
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
			refused(t, completeStep(h, ownerReportBody(t, owner, old, map[string]any{"verdict": verdict, "commit": headSHA})), 409, "OWNER_STEP_NOT_RUNNING")
			noOwnerFact(t, facts)
			if got := ownerRunAt(t, h, key, "b", 2); got.Ref != current.Ref || got.Mark != record.RunOpen {
				t.Fatalf("old task report changed replacement: %+v", got)
			}
		})
	}
	t.Run("missing task and run", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "acceptance:owner", record.ReportedPlace(1))
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		body := ownerReportBody(t, owner, ownerRunAt(t, h, key, "a", 1), map[string]any{"verdict": "pass", "commit": headSHA})
		delete(body, "task")
		delete(body, "run")
		refused(t, completeStep(h, body), 400, "MISSING_FIELD")
		noOwnerFact(t, facts)
	})
	t.Run("the first owner acceptance has no earlier return target", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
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
	ownerAnswer(t, completeStep(h, body(1)))
	assertIssuePhase(t, h, phase.Implementing)
	message := refused(t, completeStep(h, body(1)), 409, "HANDOFF_ALREADY_RECORDED")
	if !strings.Contains(message, "step 1") || !strings.Contains(message, "run 1") {
		t.Fatalf("repeat refusal does not identify step/run: %q", message)
	}
	if got := ownerRunAt(t, h, "LEGION-208", "a", 1); got.Ref != run.Ref || got.Mark != record.RunOpen {
		t.Fatalf("repeat changed run: %+v", got)
	}
	ownerAnswer(t, completeStep(h, body(2)))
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
	ownerAnswer(t, completeStep(h, body(headSHA)))
	refused(t, completeStep(h, body(pushedSHA)), 409, "HANDOFF_NOT_NEW")
	if got := ownerRunAt(t, h, "LEGION-208", "a", 1); got.Ref != run.Ref || got.Mark != record.RunOpen {
		t.Fatalf("corrected report changed a refused run: %+v", got)
	}
}
