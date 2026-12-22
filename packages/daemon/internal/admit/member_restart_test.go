package admit

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAParkedMoveDoesNotRestartAMergedMergerStillWaitingOnALink(t *testing.T) {
	t.Parallel()
	const member, number = finalLingerMember, finalLingerPR
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, "backlog")
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Merging, "retro", 2))
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		pr := record.PullRequest{State: record.PullRequestMerged, Issue: member,
			Repo: "acme/widgets", Number: number, Branch: claim.IssueBranch(member), Base: "main",
			HeadSHA: "head-42", MergeSHA: rcMergeOf(number), Failing: []string{}}
		if err := records.PutPullRequest(t.Context(), tx, pr); err != nil {
			t.Fatal(err)
		}
		if err := records.ReplacePullRequestLinks(t.Context(), tx, member, []record.PullRequestLink{{Repo: "acme/widgets", Number: 43}}); err != nil {
			t.Fatal(err)
		}
	})
	oweMoveDuringLinger(t, pool, admission, member)
	finalLingerDeadline(t, pool, root)
	applyFact(t, pool, admission, "close-before-held-merge-move", intake.LingerExpired{Issue: root.Key, Generation: root.Generation})

	if got := issue(t, pool, member); got.Tree != liveTree || got.Generation != 2 || got.Phase != phase.Merging || got.Status != "backlog" {
		t.Errorf("merged member with a link still holding close is in %s at %s (%s), generation %d; want paused in %s at the same merge and generation", got.Tree, got.Phase, got.Status, got.Generation, liveTree)
	}
	if starts := roleStarts(t, pool, member, claim.RoleMerger); len(starts) != 0 {
		t.Errorf("member with its own pull request merged got merger starts %+v; want none", starts)
	}
	var notices int
	for _, row := range controllerNotices(t, pool) {
		note := row.payload.(record.ControllerNotice)
		if note.Kind != record.TreeMemberMovedNotice || row.issue != member {
			continue
		}
		notices++
		if strings.Contains(note.Reason, "Restarted merger work") {
			t.Errorf("controller got %q; no merger work restarted", note.Reason)
		}
	}
	if notices != 1 {
		t.Errorf("controller got %d move notices, want one", notices)
	}
}

func TestAParkedMoveDoesNotCountAnAlreadyQueuedMergerAsARestart(t *testing.T) {
	t.Parallel()
	const member = finalLingerMember
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, "backlog")
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Merging, "retro", 2))
	rcPullRequest(t, pool, member, finalLingerPR)
	endOpenRuns(t, pool, member)
	oweMoveDuringLinger(t, pool, admission, member)
	inTx(t, pool, func(tx pgx.Tx) {
		start := record.SuperviseRequest{Op: "start", Tree: closedTree, Role: claim.RoleMerger, Phase: phase.Merging,
			Generation: 2, Entry: 1, PlanTask: "default", Task: "Already queued merger task."}
		if err := admission.enqueue(t.Context(), tx, member, start, fixedNow); err != nil {
			t.Fatal(err)
		}
	})
	finalLingerDeadline(t, pool, root)
	applyUnsettled(t, pool, "catch-up", "move-with-an-owed-start", intake.CatchUpApplied{Issue: liveTree}, admission.engine)

	if starts := roleStarts(t, pool, member, claim.RoleMerger); len(starts) != 1 || starts[0].Tree != liveTree || starts[0].Task != "Already queued merger task." {
		t.Fatalf("merger starts after the move = %+v; want the one existing start, retargeted", starts)
	}
	var notices int
	for _, row := range controllerNotices(t, pool) {
		note := row.payload.(record.ControllerNotice)
		if note.Kind == record.TreeMemberMovedNotice && row.issue == member {
			notices++
			if strings.Contains(note.Reason, "Restarted merger work") {
				t.Errorf("controller got %q; the move did not queue another start", note.Reason)
			}
		}
	}
	if notices != 1 {
		t.Errorf("controller got %d move notices, want one", notices)
	}
}

func TestPromotionAndTransferLeaveAWaitingTaskUnstarted(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"promotion", "transfer"} {
		for _, waiting := range []bool{false, true} {
			name := route + "/ready"
			if waiting {
				name = route + "/waiting"
			}
			t.Run(name, func(t *testing.T) {
				const member = finalLingerMember
				pool := migratedPool(t)
				admission := quiet(t, 3)
				root := finalLingerRoot(t, pool, record.DoneStatus)
				putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
				seedOwnersPlan(t, pool, member, closedTree, 2, record.PlanTask{State: record.TaskRunning})
				endOpenRuns(t, pool, member)
				if waiting {
					inTx(t, pool, func(tx pgx.Tx) {
						if err := record.NewStore().SetStepWait(t.Context(), tx, member, 2, "a", record.StepWaitAgent, new(fixedNow.Add(-time.Minute))); err != nil {
							t.Fatal(err)
						}
					})
				}
				wantTree := closedTree
				if route == "promotion" {
					confirmNeverMerged(t, pool, closedTree)
					applyFact(t, pool, admission, "restart-source", intake.DispatchIssue{Key: closedTree, ResolvedRepo: "acme/widgets",
						Seq: 5, Type: "issue.updated", Status: "todo", Title: closedTree, Rank: "A", HandedOver: true, PersonActor: "operator", StatusChanged: true})
					if got := issue(t, pool, closedTree); got.Lingers() || got.Generation != root.Generation+1 {
						t.Fatalf("premise: source was not promoted: phase %s, linger %v, generation %d", got.Phase, got.LingerUntil, got.Generation)
					}
				} else {
					seedOpenTree(t, pool, liveTree)
					oweMoveDuringLinger(t, pool, admission, member)
					finalLingerDeadline(t, pool, root)
					applyUnsettled(t, pool, "catch-up", "move-after-deadline", intake.CatchUpApplied{Issue: "LEGION-999"}, admission.engine)
					wantTree = liveTree
				}
				if got := issue(t, pool, member); got.Tree != wantTree || got.Generation != 2 {
					t.Fatalf("member stands in %s at generation %d; want %s at generation 2", got.Tree, got.Generation, wantTree)
				}
				wantStarts := 1
				if waiting {
					wantStarts = 0
				}
				if starts, runs := workStarts(t, pool, member), openRuns(t, pool, member); starts != wantStarts || len(runs) != wantStarts {
					t.Errorf("%s wrote %d work starts and %d open runs; want %d of each", route, starts, len(runs), wantStarts)
				}
			})
		}
	}
}

func TestATransferWithNoWorkerDueKeepsItsParentWaiting(t *testing.T) {
	t.Parallel()
	const member, child = finalLingerMember, "LEGION-503"
	pool := migratedPool(t)
	admission := quiet(t, 3)
	seedOpenTree(t, pool, liveTree)
	root := finalLingerRoot(t, pool, record.DoneStatus)
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
	seedOwnersPlan(t, pool, member, closedTree, 2, record.PlanTask{State: record.TaskRunning})
	endOpenRuns(t, pool, member)
	seedMirrorChild(t, pool, child, "backlog", member)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().SetStepWait(t.Context(), tx, member, 2, "a", record.StepWaitAgent, new(fixedNow.Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
	})
	oweMoveDuringLinger(t, pool, admission, member)
	finalLingerDeadline(t, pool, root)
	// The move's settlement, not a later admission pass, must hold the parent.
	applyUnsettled(t, pool, "catch-up", "move-parent-after-deadline", intake.CatchUpApplied{Issue: "LEGION-999"}, admission.engine)
	if got := issue(t, pool, member); got.Tree != liveTree || got.Generation != 2 || got.Phase != phase.AwaitingChildren {
		t.Errorf("transferred parent stands in %s at %s, generation %d; want awaiting_children in %s at generation 2", got.Tree, got.Phase, got.Generation, liveTree)
	}
	if starts, runs := workStarts(t, pool, member), openRuns(t, pool, member); starts != 0 || len(runs) != 0 {
		t.Errorf("transferred parent got %d work starts and %d open runs while its child is open", starts, len(runs))
	}
}
