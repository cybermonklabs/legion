package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A closed tree's member that a release adopts (AdoptMember, C4 of dispatch://INFRA-3107) brings
// what a person decided on it to the tree that now owes it, and the catch-up the adoption writes
// forgets what is no longer the person's word (ForgetSuperseded). A changes request the member's
// later approval answered is deleted: the catch-up, or any later task of the tree that takes the
// member, would send its architect to revise a spec the person approved. A changes request made
// after that approval is still the person's word, and the adoption keeps it for the tree that now
// owes it. The record's cache of the approval outlives the clear of the member's generation
// (Engine.ClearGeneration), so the clear changes neither answer.
func TestAnAdoptedClosedTreesMemberForgetsOnlyTheChangesRequestItsApprovalSuperseded(t *testing.T) {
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
			live := seedAdmittedTree(t, pool, 1)
			// The closed tree: its root finished with no linger left to run, and its member never
			// started a phase.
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
				if err := records.PutApproval(ctx, tx, record.DesignApproval{Issue: member, Step: record.DesignStepSpec, ArtifactID: "artifact-501",
					ApprovedVersion: &version, ApprovedMark: approved}); err != nil {
					return err
				}
				_, err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: member, Ref: ref,
					Decision: record.DecisionDesignChangesRequested, Actor: "user:alice", At: tc.mark.At, Seq: tc.mark.Seq})
				return err
			}); err != nil {
				t.Fatalf("keep the person's changes request beside the cached approval: %v", err)
			}

			engine := testEngine(config.DesignGateRootIssues, nil)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.AdoptMember(ctx, tx, adopted, live, intake.AdoptedChild{Issue: member, Parent: live.Key})
			})

			var kept []record.ParkedDecision
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				kept, err = records.ParkedDecisions(ctx, tx, live.Tree)
				return err
			}); err != nil {
				t.Fatalf("read what the tree of %s keeps: %v", live.Tree, err)
			}
			if !tc.kept {
				if len(kept) != 0 {
					t.Fatalf("the tree of %s keeps %#v after the adoption: the approval at %#v came after the changes request at %#v, so the request is no longer the person's word",
						live.Tree, kept, approved, tc.mark)
				}
				for _, payload := range noticeRows(t, pool) {
					if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" && notice.CatchUp != nil && strings.Contains(notice.CatchUp.Decided, ref) {
						t.Fatalf("a catch-up names %q after the adoption: the person approved past that changes request", notice.CatchUp.Decided)
					}
				}
				return
			}
			if len(kept) != 1 || kept[0].Issue != member || kept[0].Seq != tc.mark.Seq || !kept[0].At.Equal(tc.mark.At) {
				t.Fatalf("the tree of %s keeps %#v after the adoption, want the changes request at %#v, which came after the approval",
					live.Tree, kept, tc.mark)
			}
		})
	}
}

// A closed tree's member that stands held with its task, which a release adopts (AdoptMember),
// runs that task again where it stands: the adoption writes the member's next generation with no
// hold and moves no task of the run it leaves (moveIntoTree), so the task held at that run, at its
// reviewer's step for its owner's escalation, is released there (ReleaseHeldTasks), running at its
// place with no hold reason, as the end of any hold leaves its task.
//
// The fault it catches is an adoption that ends the member's hold and leaves its task held (its
// control: moveIntoTree without ReleaseHeldTasks, which leaves task a held for escalated).
func TestAnAdoptedHeldMemberRunsItsHeldTaskAgainWhereItStands(t *testing.T) {
	t.Parallel()
	const closedRoot, member, generation = "LEGION-500", "LEGION-501", 3
	pool := migratedPool(t)
	live := seedAdmittedTree(t, pool, 1)
	seedAt(t, pool, record.Issue{Key: closedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: closedRoot, Project: "LEGION", Title: "Closed root", Phase: phase.Done, Generation: generation, Status: record.DoneStatus, Rank: "W"}, phase.Done)
	parent := closedRoot
	adopted := record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: closedRoot, Project: "LEGION", Title: "Closed tree's member", Parent: &parent, Phase: phase.Held,
		Hold: &record.Hold{From: phase.Reviewing, Reason: record.HoldEscalated}, Generation: generation, Status: "in_progress", Rank: "X"}
	seedIssue(t, pool, adopted)
	seedTasks(t, pool, member, generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, member, generation, "a"), record.HoldEscalated)
	})

	engine := testEngine(config.DesignGateRootIssues, nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.AdoptMember(ctx, tx, adopted, live, intake.AdoptedChild{Issue: member, Parent: live.Key})
	})

	var left *record.StoredPlan
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		left, err = engine.store.Plan(ctx, tx, member, generation)
		return err
	})
	if left == nil || len(left.Tasks) != 1 {
		t.Fatalf("the plan of %s at generation %d = %+v, want its one task", member, generation, left)
	}
	if task := left.Tasks[0]; task.State != record.TaskRunning || task.Place != stepPlace(2) || task.HoldReason != "" {
		t.Fatalf("task a of the run %s left is %s at %+v for %q, want it running at step 2 with no hold reason", member, task.State, task.Place, task.HoldReason)
	}
}
