package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Clearing a generation must resolve design news while its approval still exists.
func TestClearingAGenerationForgetsOnlyTheChangesRequestItsGatesApprovalSuperseded(t *testing.T) {
	t.Parallel()
	approvedAt := time.Date(2026, 9, 22, 9, 0, 0, 0, time.UTC)
	approved := record.EventMark{Seq: 10, At: approvedAt}
	const closedRoot, member, ref = "LEGION-500", "LEGION-501", "dispatch://LEGION-501/spec"
	for _, tc := range []struct {
		name string
		mark record.EventMark
		kept bool
	}{
		{"a changes request the approval came after", record.EventMark{Seq: 8, At: approvedAt.Add(-time.Hour)}, false},
		{"a changes request made after the approval", record.EventMark{Seq: 12, At: approvedAt.Add(time.Hour)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: closedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: closedRoot, Project: "LEGION", Title: "Closed root", Phase: phase.Done, Generation: 3, Status: record.DoneStatus, Rank: "W"}, phase.Done)
			parent := closedRoot
			adopted := record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: closedRoot, Project: "LEGION", Title: "Closed tree's member", Parent: &parent, Phase: phase.Admitted,
				Generation: 3, Status: "todo", Rank: "X"}
			seedIssue(t, pool, adopted)
			records := record.NewStore()
			version := 2
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if err := records.PutGate(ctx, tx, record.DesignGate{Issue: member, Step: record.DesignStepSpec, ArtifactID: "artifact-501",
					LatestVersion: version, ApprovedVersion: &version, ApprovedMark: approved, EverOpened: true}); err != nil {
					return err
				}
				return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: member, Ref: ref,
					Decision: record.DecisionDesignChangesRequested, Actor: "user:alice", At: tc.mark.At, Seq: tc.mark.Seq})
			}); err != nil {
				t.Fatalf("keep the person's changes request beside the gate's approval: %v", err)
			}

			engine := testEngine(config.DesignGateRootIssues, nil)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.ClearGeneration(ctx, tx, adopted, engine.now())
			})

			var kept []record.ParkedDecision
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				kept, err = records.ParkedDecisions(ctx, tx, closedRoot)
				return err
			}); err != nil {
				t.Fatalf("read what the tree of %s keeps: %v", closedRoot, err)
			}
			if !tc.kept {
				if len(kept) != 0 {
					t.Fatalf("the tree of %s keeps %#v after clearing: approval %+v already superseded the changes request at %+v",
						closedRoot, kept, approved, tc.mark)
				}
				return
			}
			if len(kept) != 1 || kept[0].Issue != member || kept[0].Seq != tc.mark.Seq || !kept[0].At.Equal(tc.mark.At) {
				t.Fatalf("the tree of %s keeps %#v after clearing, want the changes request at %#v, which came after the approval",
					closedRoot, kept, tc.mark)
			}
		})
	}
}

func TestAPlacedParkedMemberKeepsItsHeldTaskAndPosition(t *testing.T) {
	t.Parallel()
	const closedRoot, member, generation = "LEGION-500", "LEGION-501", 3
	pool := migratedPool(t)
	live := seedAdmittedTree(t, pool, 1)
	seedTreeLifecycle(t, pool, live.Key)
	// The park armed the root's linger, and the close of that linger ended the run of the member's
	// held step: an open run would hold the move until it ends.
	lingered := time.Date(2026, 9, 22, 8, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: closedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: closedRoot, Project: "LEGION", Title: "Parked root", Phase: phase.Done, Generation: generation, Status: "backlog", Rank: "W",
		LingerUntil: &lingered}, phase.Done)
	parent := closedRoot
	adopted := record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: closedRoot, Project: "LEGION", Title: "Closed tree's member", Parent: &parent, Phase: phase.Held,
		Hold: &record.Hold{From: phase.Reviewing, Reason: record.HoldEscalated}, Generation: generation, Status: "in_progress", Rank: "X"}
	seedIssue(t, pool, adopted)
	seedTasks(t, pool, member, generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, member, generation, "a"), record.HoldEscalated); err != nil {
			return err
		}
		open, err := records.OpenRuns(t.Context(), tx, []string{member})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(t.Context(), tx, run.Ref, ""); err != nil {
				return err
			}
		}
		return nil
	})

	engine := testEngine(config.DesignGateRootIssues, nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		moved, err := engine.AdoptMember(ctx, tx, &adopted, intake.DispatchIssue{Key: member, Seq: 2, Parent: live.Key, ParentChanged: true})
		if err == nil && !moved {
			t.Fatalf("%s's committed parent link did not move it to %s", member, live.Key)
		}
		return err
	})

	// The plan is read outside a fact: a boot pass before a fact would open a run of the held step,
	// which the linger's close ended and the move does not start again.
	var left *record.StoredPlan
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		left, err = engine.store.Plan(t.Context(), tx, member, generation)
		return err
	})
	if left == nil || len(left.Tasks) != 1 {
		t.Fatalf("the plan of %s at generation %d = %+v, want its one task", member, generation, left)
	}
	if task := left.Tasks[0]; task.State != record.TaskHeld || task.Place != stepPlace(2) || task.HoldReason != record.HoldEscalated {
		t.Fatalf("task a of %s = %+v, want its original hold at step 2", member, task)
	}
}
