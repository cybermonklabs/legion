package workflow

import (
	"context"
	"slices"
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

// A closed tree's member that a release adopts (AdoptMember, C4 of dispatch://INFRA-3107) has its
// generation cleared, and its design gates with it, so what those gates show a person approved
// past is judged before the clear (Engine.ClearGeneration), as on every route that clears one. A
// changes request the gate's later approval answered is deleted with the gates still standing:
// asked after the clear, it would read as the person's word again, and the catch-up the adoption
// writes, or any later task of the tree that takes the member, would send its architect to
// revise a spec the person approved. A changes request made after that approval is still the
// person's word, and the adoption keeps it for the tree that now owes it.
func TestAnAdoptedClosedTreesMemberForgetsOnlyTheChangesRequestItsGatesApprovalSuperseded(t *testing.T) {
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
					t.Fatalf("the tree of %s keeps %#v after the adoption: the approval at %#v came after the changes request at %#v, so the request is forgotten before the clear deletes the gate that says so",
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

type divergentAdoptionRead struct {
	record.Store
	tree, omit string
	reads      int
}

func (s *divergentAdoptionRead) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	issues, err := s.Store.TreeIssues(ctx, tx, tree)
	if err == nil && tree == s.tree {
		s.reads++
		if s.reads > 1 {
			issues = slices.DeleteFunc(issues, func(issue record.Issue) bool { return issue.Key == s.omit })
		}
	}
	return issues, err
}

func TestTakeInWritesTheRecordsItPrepared(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 1)
	source := record.Issue{Key: "LEGION-500", Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
		Tree: "LEGION-500", Project: root.Project, Title: "Queued root", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "W"}
	member := record.Issue{Key: "LEGION-501", Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
		Tree: source.Tree, Parent: &source.Key, Project: root.Project, Title: "Queued member", Phase: phase.Admitted, Generation: 5, Status: "todo", Rank: "X"}
	seedIssue(t, pool, source)
	seedIssue(t, pool, member)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutSlot(t.Context(), tx, record.Slot{Index: 1, Issue: member.Key})
	})
	seedOutboxRow(t, pool, member.Key, record.OrdinaryStatusWrite("in_progress", "todo", ""))
	assertQueuedStatusWrites(t, pool, statusRow{member.Key, "in_progress", "todo"})

	engine := stepEngine(nil)
	reads := &divergentAdoptionRead{Store: engine.store, tree: source.Key, omit: member.Key}
	engine.store = reads
	var moved map[string]uint64
	var released []string
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		moved, released, err = engine.AdoptTakenIn(ctx, tx, root, record.TakeIn{
			Issue: source.Key, Parent: root.Key, Tree: root.Tree, Issues: []string{source.Key, member.Key},
		}, nil)
		return err
	})
	assertQueuedStatusWrites(t, pool)
	if !slices.Equal(released, []string{member.Key}) {
		t.Fatalf("take-in released %v, want the prepared member %s", released, member.Key)
	}
	for key, generation := range map[string]uint64{source.Key: 3, member.Key: 6} {
		got := issueRecord(t, pool, key)
		if got == nil || got.Tree != root.Tree || got.Generation != generation || moved[key] != generation {
			t.Errorf("prepared issue %s: record %+v and receipt %v, want tree %s at generation %d in both", key, got, moved, root.Tree, generation)
		}
	}
	if reads.reads != 1 {
		t.Errorf("read the source tree %d times, want the one read used to prepare its members", reads.reads)
	}
}
