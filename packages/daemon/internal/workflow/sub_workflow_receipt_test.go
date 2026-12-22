package workflow_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestBindingCannotLeaveLiveMembersWithoutTheirTreeRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		members []string
	}{
		{name: "live members", members: []string{"LEGION-210", "LEGION-211"}},
		{name: "singleton can bind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := testpg.Counted(testpg.ClonePool(t, "legion_workflow_test"))
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION"}, nil, workflowtest.Core)
			const root, child = "LEGION-208", "LEGION-209"
			owner, err := claim.NewToken("legion", root, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.TransactWith(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(key, tree, parent string) error {
					_, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: tree,
						Parent: record.ParentOf(parent), Title: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
						DefaultBranch: "main", Generation: 1, Phase: phase.Admitted, Status: "todo", DispatchStatus: "todo"}, phase.Admitted)
					return err
				}
				if err := seed(root, root, ""); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'LEGION', $2, $2, 'architect', 1, 'session-architect', '', 'ready', 0, 0, 0, 0)`, owner, root); err != nil {
					return err
				}
				if err := seed(child, child, ""); err != nil {
					return err
				}
				for _, member := range tc.members {
					if err := seed(member, child, child); err != nil {
						return err
					}
				}
				got, err := engine.Apply(ctx, tx, intake.PlanGiven{Issue: root, Generation: 1, GivenBy: owner,
					Plan: plan.Plan{ArtifactID: "plan-208", Version: 1, Tasks: []plan.Task{{ID: "f", BlockID: "f-block", IssueRef: "dispatch://" + child}}}})
				if err != nil {
					return err
				}
				staged, err := records.PendingStagedPlanVersion(ctx, tx, root)
				if err != nil {
					return err
				}
				if len(tc.members) != 0 {
					if got.Refusal == nil || got.Refusal.Code != "PLAN_REFUSED" || staged != nil {
						t.Fatalf("binding tree %s with live members %v refused as %+v and staged %+v; want a refusal without a reservation", child, tc.members, got.Refusal, staged)
					}
					for _, text := range []string{child, tc.members[0], tc.members[1], "takeover"} {
						if !strings.Contains(got.Refusal.Message, text) {
							t.Errorf("refusal %q does not name %q", got.Refusal.Message, text)
						}
					}
					return nil
				}
				if got.Refusal != nil || staged == nil {
					t.Fatalf("binding the singleton refused as %+v and staged %+v; want a reservation", got.Refusal, staged)
				}
				take, err := records.TakeIn(ctx, tx, staged.Operation)
				if err != nil {
					return err
				}
				if take == nil {
					t.Fatal("the singleton did not reserve its binding")
				}
				if err := engine.SettleSubWorkflow(ctx, tx, *take, intake.TakeInSettled{Taken: true, Operation: staged.Operation, Architect: owner,
					SubWorkflowChildren: []intake.SubWorkflowChildReceipt{{Child: child, ManagementRevision: 1}}}); err != nil {
					return err
				}
				binding, found, err := records.SubWorkflowOf(ctx, tx, child)
				if err != nil || !found || binding.Issue != root {
					t.Fatalf("singleton binding = %+v, found=%t, %v; want it bound in %s", binding, found, err, root)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Without the ordinary root readmission carry, the root reaches generation 4 but its pending
// receipt stays at generation 3. The control is the original generation in the staged fact: it
// must not change, even though the reservation moves.
func TestRootReadmissionCarriesPendingSubWorkflowReceipt(t *testing.T) {
	t.Parallel()
	const (
		parent    = "LEGION-208"
		repo      = "acme/widgets"
		artifact  = "plan-208"
		operation = "923fd8b4-a9f1-5217-a59a-3f44f32088d1"
	)
	ctx := t.Context()
	pool := testpg.Counted(testpg.ClonePool(t, "legion_workflow_test"))
	records := record.NewStore()
	now := time.Now().UTC()
	engine := workflow.New(records, workflow.Config{Project: "LEGION"}, nil, workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", nil)
	tx := func(f func(pgx.Tx) error) {
		t.Helper()
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{}, func(_ context.Context, tx pgx.Tx) error { return f(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := claim.NewToken("legion", parent, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	fact := intake.PlanGiven{Issue: parent, Generation: 3, GivenBy: owner,
		Plan: plan.Plan{ArtifactID: artifact, Version: 2, Tasks: []plan.Task{
			{ID: "api", BlockID: "api-block", IssueRef: "dispatch://LEGION-209"},
			{ID: "ui", BlockID: "ui-block", IssueRef: "dispatch://LEGION-210", Needs: []string{"api"}},
		}}}
	candidate, err := json.Marshal(struct {
		Fact     intake.PlanGiven
		Version  record.PlanVersion
		Tasks    []record.PlanTask
		Bindings []record.SubWorkflow
	}{
		Fact: fact,
		Version: record.PlanVersion{Issue: parent, Generation: 3, Version: 2, Source: record.PlanSourceOwner,
			ArtifactID: artifact, GivenAt: now, GivenBy: owner, Added: []string{"api", "ui"}},
		Tasks: []record.PlanTask{
			{Issue: parent, Generation: 3, Task: "api", PlanVersion: 2, BlockID: "api-block", Owner: "architect", State: record.TaskWaiting},
			{Issue: parent, Generation: 3, Task: "ui", PlanVersion: 2, BlockID: "ui-block", Owner: "architect", State: record.TaskWaiting, Needs: []string{"api"}},
		},
		Bindings: []record.SubWorkflow{
			{Issue: parent, Generation: 3, Task: "api", Child: "LEGION-209", Owner: "architect"},
			{Issue: parent, Generation: 3, Task: "ui", Child: "LEGION-210", Owner: "architect"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx(func(tx pgx.Tx) error {
		until := now.Add(time.Hour)
		root, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: parent, Project: "LEGION", Tree: parent,
			Title: "root", Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Generation: 3, Phase: phase.Done,
			Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 1, LingerUntil: &until}, phase.Done)
		if err != nil {
			return err
		}
		if err := engine.WriteIssue(ctx, tx, root); err != nil {
			return err
		}
		if err := records.ConfirmNeverMerged(ctx, tx, parent); err != nil {
			return err
		}
		for _, key := range []string{"LEGION-209", "LEGION-210"} {
			_, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Project: "LEGION", Tree: key,
				Title: "planned child", Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Generation: 1, Phase: phase.Admitted, Status: "todo", DispatchStatus: "todo", Rank: "B"}, phase.Admitted)
			if err != nil {
				return err
			}
			giver, err := claim.NewToken("legion", key, claim.RoleArchitect)
			if err != nil {
				return err
			}
			version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
				ArtifactID: "plan-" + key, GivenAt: now, GivenBy: giver}
			tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: "work", PlanVersion: 1, BlockID: "work-block", State: record.TaskWaiting}}
			steps := []record.PlanStep{{Issue: key, Generation: 1, Task: "work", Position: 1,
				Role: "implementer", Agent: "implementer", Type: plan.TypeImplementation}}
			if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
				return err
			}
		}
		_, err = records.PutStagedPlanVersion(ctx, tx, record.StagedPlanVersion{Issue: parent, Generation: 3,
			ArtifactID: artifact, Version: 2, ExpectedVersion: 1, Operation: operation, Fact: candidate, CreatedAt: now})
		if err != nil {
			return err
		}
		return records.PutTakeIn(ctx, tx, record.TakeIn{Operation: operation, Issue: "LEGION-209", Tree: parent, Parent: parent,
			Task: "api", BlockID: "api-block", Session: "registering-session", State: record.TakeInPending,
			Kind: intake.SubWorkflowTakeIn, Issues: []string{"LEGION-209", "LEGION-210"}})
	})
	read := func(wantGeneration uint64) {
		t.Helper()
		tx(func(tx pgx.Tx) error {
			root, err := records.Issue(ctx, tx, parent)
			if err != nil {
				return err
			}
			if root == nil || root.Generation != wantGeneration {
				t.Fatalf("root = %+v, want generation %d", root, wantGeneration)
			}
			staged, err := records.StagedPlanVersion(ctx, tx, operation)
			if err != nil {
				return err
			}
			if staged == nil || staged.State != "pending" || staged.Generation != wantGeneration || staged.ExpectedVersion != 1 {
				t.Fatalf("staged receipt = %+v, want pending at generation %d over version 1", staged, wantGeneration)
			}
			var payload struct{ Fact intake.PlanGiven }
			if err := json.Unmarshal(staged.Fact, &payload); err != nil {
				return err
			}
			if payload.Fact.Generation != 3 {
				t.Fatalf("payload generation = %d, want the original 3", payload.Fact.Generation)
			}
			return nil
		})
	}
	read(3)
	result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "dispatch", "sub-workflow-readmit", intake.DispatchIssue{
		Key: parent, ResolvedRepo: repo, Seq: 2, Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: true,
	}, engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("readmit root: %+v, %v", result, err)
	}
	read(4)
	receipt := intake.TakeInSettled{Operation: operation, Architect: owner, Taken: true, Kind: intake.SubWorkflowTakeIn,
		SubWorkflowChildren: []intake.SubWorkflowChildReceipt{{Child: "LEGION-209", ManagementRevision: 9}, {Child: "LEGION-210", ManagementRevision: 12}}}
	for _, id := range []string{"receipt", "receipt-after-restart"} {
		engine = workflow.New(records, workflow.Config{Project: "LEGION"}, nil, workflowtest.Core)
		admission = admit.New(records, engine, 1, "LEGION", nil)
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "outbox", id, receipt, engine, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply %s: %+v, %v", id, result, err)
		}
		tx(func(tx pgx.Tx) error {
			staged, err := records.StagedPlanVersion(ctx, tx, operation)
			if err != nil {
				return err
			}
			if staged == nil || staged.State != "taken" || staged.Generation != 4 || len(staged.Fact) != 0 {
				t.Fatalf("terminal receipt = %+v, want taken at generation 4 with no retained payload", staged)
			}
			selected, err := records.Plan(ctx, tx, parent, 4)
			if err != nil {
				return err
			}
			if selected == nil || selected.Version.Version != 2 {
				t.Fatalf("selected plan = %+v, want version 2 at generation 4", selected)
			}
			for _, child := range receipt.SubWorkflowChildren {
				binding, found, err := records.SubWorkflowOf(ctx, tx, child.Child)
				if err != nil {
					return err
				}
				if !found || binding.Issue != parent || binding.Generation != 4 || binding.Revision != child.ManagementRevision {
					t.Fatalf("binding of %s = %+v, want parent %s at generation 4 with revision %d", child.Child, binding, parent, child.ManagementRevision)
				}
				// A child planned before the binding keeps its default merge only under the
				// merging reference; the sibling under the non-merging reference loses it.
				work, err := records.Plan(ctx, tx, child.Child, 1)
				if err != nil {
					return err
				}
				if wantPartsOnly := child.Child == "LEGION-209"; work == nil || work.PartsOnly != wantPartsOnly {
					t.Fatalf("selected plan of %s = %+v, want PartsOnly=%t", child.Child, work, wantPartsOnly)
				}
			}
			return nil
		})
	}
	const declined = "0f615006-ec25-5301-8dcd-0c509186c2ee"
	tx(func(tx pgx.Tx) error {
		_, err := records.PutStagedPlanVersion(ctx, tx, record.StagedPlanVersion{Issue: parent, Generation: 4,
			ArtifactID: artifact, Version: 3, ExpectedVersion: 2, Operation: declined, Fact: candidate, CreatedAt: now})
		if err != nil {
			return err
		}
		return records.PutTakeIn(ctx, tx, record.TakeIn{Operation: declined, Issue: "LEGION-209", Tree: parent, Parent: parent,
			Task: "api", BlockID: "api-block", Session: "registering-session", State: record.TakeInPending,
			Kind: intake.SubWorkflowTakeIn, Issues: []string{"LEGION-209"}})
	})
	refused := intake.TakeInSettled{Operation: declined, Architect: owner, Kind: intake.SubWorkflowTakeIn,
		Refusal: &intake.Refusal{Code: "ISSUE_CHANGED", Message: "Dispatch refused the management move"}}
	result, err = intake.ApplyFact(ctx, pool, "outbox", "refused-receipt", refused, engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("record refused receipt: %+v, %v", result, err)
	}
	tx(func(tx pgx.Tx) error {
		rejected, err := records.StagedPlanVersion(ctx, tx, declined)
		if err != nil {
			return err
		}
		if rejected == nil || rejected.State != "refused" || rejected.Code != refused.Refusal.Code || rejected.Message != refused.Refusal.Message {
			t.Fatalf("terminal refusal = %+v, want persisted %s with its message", rejected, refused.Refusal.Code)
		}
		selected, err := records.Plan(ctx, tx, parent, 4)
		if err == nil && (selected == nil || selected.Version.Version != 2) {
			t.Fatalf("selected plan after refusal = %+v, want version 2 still in force", selected)
		}
		return err
	})
}
