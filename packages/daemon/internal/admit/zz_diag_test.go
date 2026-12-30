package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func diagDump(t *testing.T, r *ownerRig, when string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		g := issue(t, r.pool, key)
		t.Logf("DIAG %s | %s phase=%s gen=%d status=%s dstatus=%s last=%d stoppedBy=%q stopSeq=%d readmGen=%d readmSeq=%d todoMove=%d linger=%t own=%s readmitted=%v starts=%d",
			when, key, g.Phase, g.Generation, g.Status, g.DispatchStatus, g.LastDispatchSeq, g.StoppedBy, g.StopSeq,
			g.ReadmittedGeneration, g.ReadmittedSeq, g.TodoMoveSeq, g.Lingers(), g.OwnState, g.Readmitted() != nil, len(startsOf(t, r.pool, key)))
	}
}

func TestZZDiagAppliedTodo(t *testing.T) {
	rig := seedStopTree(t, nil)
	rig.mirrored = true
	diagDump(t, rig, "seed", ownerRoot, ownerChild)
	child := issue(t, rig.pool, ownerChild)
	move := intake.DispatchIssue{Key: ownerChild, Seq: child.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo",
		Title: child.Title, Rank: child.Rank, Parent: ownerRoot, HandedOver: child.HandedOver, ResolvedRepo: child.Repo,
		PersonActor: "smoke", StatusChanged: true}
	rig.applyEvent("the-childs-todo", move)
	diagDump(t, rig, "after child todo", ownerRoot, ownerChild, ownerGrandchild)
	rig.personMove(ownerRoot, "backlog", true)
	diagDump(t, rig, "after root backlog", ownerRoot, ownerChild, ownerGrandchild)
}

func TestZZDiagChildTodoDuringRootStop(t *testing.T) {
	for _, by := range []string{"person", "controller"} {
		t.Run(by, func(t *testing.T) {
			rig := seedStopTree(t, nil)
			rig.personMove(ownerRoot, "backlog", true)
			diagDump(t, rig, by+" after root backlog", ownerRoot, ownerChild, ownerGrandchild)
			rig.moveBy(ownerChild, "todo", false, by)
			diagDump(t, rig, by+" after child todo", ownerRoot, ownerChild, ownerGrandchild)
			rig.personMove(ownerRoot, "todo", true)
			diagDump(t, rig, by+" after root todo", ownerRoot, ownerChild, ownerGrandchild)
			settleOwedPasses(t, rig.pool, rig.admission)
			diagDump(t, rig, by+" after settle", ownerRoot, ownerChild, ownerGrandchild)
		})
	}
}

func TestZZDiagListed(t *testing.T) {
	t.Run("child", func(t *testing.T) {
		rig := seedStopTree(t, nil)
		rig.mirrored = true
		rig.personMove(ownerRoot, "backlog", true)
		diagDump(t, rig, "child after root backlog", ownerRoot, ownerChild)
		stopped := issue(t, rig.pool, ownerChild)
		seq := stopped.LastDispatchSeq + 1
		reconcileListed(t, rig.pool, rig.admission, []intake.DispatchIssue{intake.ListedIssue(dispatch.IssueSummary{Key: ownerChild, Title: stopped.Title,
			Status: "todo", Rank: stopped.Rank, Parent: stopped.Parent, HandedOver: stopped.HandedOver, LastSeq: seq, ResolvedRepo: stopped.Repo})}, 1, 1, true)
		diagDump(t, rig, "child after listing", ownerRoot, ownerChild)
		move := intake.DispatchIssue{Key: ownerChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: stopped.Title, Rank: stopped.Rank,
			Parent: deref(stopped.Parent), HandedOver: stopped.HandedOver, ResolvedRepo: stopped.Repo, ActorSession: "ses-controller",
			StatusRole: claim.RoleController, StatusChanged: true}
		t.Logf("DIAG child TodoMoveClearsStop=%t", record.Issue{}.Key == "" && true)
		rig.applyEvent("the-controllers-todo", move)
		diagDump(t, rig, "child after controller todo", ownerRoot, ownerChild)
	})
	for _, tc := range []struct {
		name   string
		past   int64
		mover  bool
		second bool
	}{{name: "own"}, {name: "later", past: 1, mover: true}, {name: "second", past: 1, mover: true, second: true}} {
		t.Run("root-"+tc.name, func(t *testing.T) {
			rig := seedStopTree(t, nil)
			rig.mirrored = true
			rig.personMove(ownerRoot, "backlog", true)
			diagDump(t, rig, tc.name+" root after backlog", ownerRoot)
			stopped := issue(t, rig.pool, ownerRoot)
			seq := stopped.LastDispatchSeq + 1
			listings := []bool{tc.mover}
			if tc.second {
				listings = append(listings, false)
			}
			for i, mover := range listings {
				listed := intake.ListedIssue(dispatch.IssueSummary{Key: ownerRoot, Title: stopped.Title, Status: "todo", Rank: stopped.Rank,
					HandedOver: true, LastSeq: seq + tc.past, ResolvedRepo: stopped.Repo})
				if mover {
					listed.StatusMoveSeq, listed.PersonActor = seq, "smoke"
				}
				t.Logf("DIAG %s listing %d fact=%+v", tc.name, i, listed)
				reconcileListed(t, rig.pool, rig.admission, []intake.DispatchIssue{listed}, 1, 1, true)
				diagDump(t, rig, tc.name+" root after listing", ownerRoot)
			}
			rig.applyEvent("the-persons-todo", intake.DispatchIssue{Key: ownerRoot, Seq: seq, Type: "issue.updated", Status: "todo",
				Title: stopped.Title, Rank: stopped.Rank, HandedOver: true, ResolvedRepo: stopped.Repo, PersonActor: "smoke", StatusChanged: true})
			diagDump(t, rig, tc.name+" root after todo", ownerRoot)
		})
	}
}
