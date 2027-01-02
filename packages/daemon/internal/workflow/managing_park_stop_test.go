package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The tree of these cases, all in one project: the managing parent's issue mpRoot, its child
// mpChild, which is parked, and beneath the child a closed child mpClosed, an open member mpOpen
// and a separate tree mpLowerRoot beneath that closed child, and an open member mpEarlier that an
// earlier stop of another source already holds. mpSibling is beside the child, not beneath it.
const (
	mpRoot, mpChild, mpClosed, mpOpen, mpEarlier, mpSibling = "LEGION-208", "LEGION-209", "LEGION-210", "LEGION-211", "LEGION-212", "LEGION-213"
	mpLowerRoot                                             = "LEGION-300"
	mpEarlierSource                                         = "OTHER-7"
	mpArchitectSession                                      = "ses-current-managing-architect"
)

func seedParkTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	liveRootOf(t, pool, mpRoot, 0)
	seedWorkingClaim(t, pool, mpRoot, mpRoot)
	for _, seeded := range []struct {
		key, tree, parent, rank string
		closed                  bool
	}{
		{key: mpChild, tree: mpRoot, parent: mpRoot, rank: "V"},
		{key: mpClosed, tree: mpRoot, parent: mpChild, rank: "W", closed: true},
		{key: mpOpen, tree: mpRoot, parent: mpClosed, rank: "X"},
		{key: mpLowerRoot, tree: mpLowerRoot, parent: mpClosed, rank: "Y"},
		{key: mpEarlier, tree: mpRoot, parent: mpChild, rank: "Z"},
		{key: mpSibling, tree: mpRoot, parent: mpRoot, rank: "a"},
	} {
		issue := record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.tree, Parent: record.ParentOf(seeded.parent), Project: "LEGION", Title: seeded.key, Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}
		if seeded.closed {
			issue.Phase, issue.Status, issue.DispatchStatus = phase.Done, record.DoneStatus, record.DoneStatus
		}
		seedAt(t, pool, issue, issue.Phase)
		if !seeded.closed {
			seedWorkingClaim(t, pool, seeded.key, seeded.tree)
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().MarkStopped(t.Context(), tx, []string{mpEarlier}, mpEarlierSource)
		return err
	})
}

// parkEvent is the child's issue.updated as Dispatch commits a move of it to backlog: the payload
// Dispatch writes (issuekit's queueChange), with status_role where Dispatch names the permission used.
// The managing parent's park is a status write of backlog by the current managing architect's
// proven session, with status_role managing_parent (issue_status_rights.go managingPark,
// issue_managing_park_test.go requireManagingParkHistory); its labels do not change.
func parkEvent(t *testing.T, actorKind, actorID, statusRole string) intake.Fact {
	t.Helper()
	role := ""
	if statusRole != "" {
		role = fmt.Sprintf(`,"status_role":%q`, statusRole)
	}
	raw := fmt.Sprintf(`{"id":102,"seq":2,"type":"issue.updated","issue_key":%q,"notify":true,
		"actor":{"kind":%q,"id":%q,"proven":true},
		"payload":{"key":%q,"status":"backlog","title":%q,"parent":%q,"rank":"V","labels":[],
			"resolved_repo":"sjawhar/legion","changed":["status"]%s}}`,
		mpChild, actorKind, actorID, mpChild, mpChild, mpRoot, role)
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", mpChild, []byte(raw))
	if err != nil || fact == nil || len(unread) != 0 {
		t.Fatalf("decode the backlog of %s: fact %#v, unread %q, %v", mpChild, fact, unread, err)
	}
	return fact
}

// TestAManagingParentsParkHoldsTheOpenIssuesBeneathTheChild: R35 lets the managing parent park
// its active child, and Dispatch commits that park as a move of the child to backlog. R36: backlog
// "stops local work in an issue and its open descendants at every depth, across projects". In
// another project Dispatch's fan-out already holds them (issue_stop_fanout.go counts any permitted
// backlog); in the child's own project the daemon is the one that walks, so it must hold them too:
// the open member beneath a closed child, and the separate tree beneath that closed child, each
// stopped by the parked child. The closed child is passed through and not marked: nothing of it is
// left to hold.
//
// The parked child itself takes no mark. R35: the parent "can resume a child it parked if that
// child can run". Dispatch verifies that resume (issue_managing_park.go), and the parent's restart
// is rerun_child, which refuses a marked child (api/architect.go CHILD_STOPPED). An earlier stop
// of another source keeps its own mark (R35: the parent "cannot undo a person or controller
// stop"), and neither the parent nor a sibling stops.
//
// The person's backlog is the control that the rig can see a hold at all. A session's backlog that
// Dispatch does not attribute to the managing parent is a stop as the person's is: Dispatch decides
// who may park an issue, so each park it accepted stops work, a session's too (R36), and the stop
// keeps that session as its actor, which decides who may clear it. It marks the child itself, the
// control that only the park Dispatch attributed to the managing parent spares the child. The
// daemon's own backlog that no person or controller asked for is an internal park, the control
// that the rig can see no hold: it holds nothing beneath the child.
func TestAManagingParentsParkHoldsTheOpenIssuesBeneathTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		actorKind  string
		actorID    string
		statusRole string
		holds      bool
		childStop  string
		childActor string
	}{
		{name: "the managing parent parks the child", actorKind: "session", actorID: mpArchitectSession,
			statusRole: "managing_parent", holds: true},
		{name: "control: a person moves the child to backlog", actorKind: "user", actorID: "a-person",
			holds: true, childStop: mpChild, childActor: "user:a-person"},
		{name: "a session's backlog that Dispatch does not attribute to the managing parent", actorKind: "session",
			actorID: mpArchitectSession, holds: true, childStop: mpChild, childActor: "session:" + mpArchitectSession},
		{name: "control: the daemon's own backlog that no person or controller asked for", actorKind: "session",
			actorID: dispatch.DaemonSession(mpChild)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			seedParkTree(t, pool)
			for _, key := range []string{mpOpen, mpLowerRoot} {
				if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning {
					t.Fatalf("premise: %s starts with task %s in %s, want a running task for a stop to end", key, task.Task, task.State)
				}
			}

			applyFacts(t, pool, engine)("park", parkEvent(t, tc.actorKind, tc.actorID, tc.statusRole))

			for _, key := range []string{mpOpen, mpLowerRoot} {
				got := issueRecord(t, pool, key)
				if !tc.holds {
					if got.StoppedBy != "" {
						t.Errorf("%s beneath %s is stopped by %q after the daemon's own backlog, an internal park, want no stop", key, mpChild, got.StoppedBy)
					}
					continue
				}
				if got.StoppedBy != mpChild {
					t.Errorf("%s beneath %s (through the closed %s) is stopped by %q, want %s", key, mpChild, mpClosed, got.StoppedBy, mpChild)
				}
				if got.Phase != phase.Done {
					t.Errorf("%s after the stop of %s stands at %s, want its local work ended at done", key, mpChild, got.Phase)
				}
				if task := taskOf(t, pool, engine, key); task.State != record.TaskLeft {
					t.Errorf("%s after the stop of %s has task %s in %s, want left", key, mpChild, task.Task, task.State)
				}
			}
			if !tc.holds {
				if task := taskOf(t, pool, engine, mpLowerRoot); task.State != record.TaskRunning {
					t.Errorf("the tree %s has task %s in %s after the daemon's own backlog, an internal park, want running", mpLowerRoot, task.Task, task.State)
				}
			}
			if got := issueRecord(t, pool, mpClosed); got.StoppedBy != "" || got.Status != record.DoneStatus {
				t.Errorf("the closed %s stands %s, stopped by %q; want it passed through: done, with no stop", mpClosed, got.Status, got.StoppedBy)
			}
			if got := issueRecord(t, pool, mpChild); got.StoppedBy != tc.childStop || record.InWorkflow(*got) {
				t.Errorf("the parked %s stands %s/%s, stopped by %q; want it out of the workflow, stopped by %q",
					mpChild, got.Phase, got.Status, got.StoppedBy, tc.childStop)
			}
			if tc.childStop != "" {
				var actor string
				if err := pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, mpChild).Scan(&actor); err != nil {
					t.Fatal(err)
				}
				if actor != tc.childActor {
					t.Errorf("the stop of the parked %s keeps the actor %q, want %q", mpChild, actor, tc.childActor)
				}
			}
			if got := issueRecord(t, pool, mpEarlier); got.StoppedBy != mpEarlierSource {
				t.Errorf("%s, held by the earlier stop of %s, is stopped by %q after the backlog of %s; want %s kept",
					mpEarlier, mpEarlierSource, got.StoppedBy, mpChild, mpEarlierSource)
			}
			for _, key := range []string{mpRoot, mpSibling} {
				if got := issueRecord(t, pool, key); got.StoppedBy != "" {
					t.Errorf("%s, which is not beneath %s, is stopped by %q, want no stop", key, mpChild, got.StoppedBy)
				}
				if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning {
					t.Errorf("%s, which is not beneath %s, has task %s in %s, want running", key, mpChild, task.Task, task.State)
				}
			}
		})
	}
}

// TestTheChildsResumeAfterItsParentsParkLeavesTheStopsBeneathIt: after the managing parent's
// park, the child's own move to todo runs it again, whether it is the parent's restart (the
// daemon's own write that rerun_child makes for the child's managing architect) or a person's move.
// R36: "A parent resume does not resume its descendants", so the open member and the tree beneath
// the closed child stay stopped by the parked child; and the resume clears no separate stop, so
// the member an earlier stop of another source holds keeps that source.
func TestTheChildsResumeAfterItsParentsParkLeavesTheStopsBeneathIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resume intake.DispatchIssue
	}{
		{name: "the managing parent restarts the child", resume: intake.DispatchIssue{DaemonActor: true,
			Requester: claim.RoleArchitect, StatusMoveSeq: 3}},
		{name: "a person moves the child to todo", resume: intake.DispatchIssue{PersonActor: "a-person"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			seedParkTree(t, pool)
			apply := applyFacts(t, pool, engine)
			apply("park", parkEvent(t, "session", mpArchitectSession, "managing_parent"))
			parked := issueRecord(t, pool, mpChild)
			if record.InWorkflow(*parked) {
				t.Fatalf("premise: the parked %s stands %s/%s, want it out of the workflow", mpChild, parked.Phase, parked.Status)
			}

			resume := tc.resume
			resume.Key, resume.Seq, resume.Type, resume.Status = mpChild, 3, "issue.updated", "todo"
			resume.Title, resume.Parent, resume.Rank, resume.ResolvedRepo, resume.StatusChanged = mpChild, mpRoot, "V", "sjawhar/legion", true
			apply("resume", resume)

			if got := issueRecord(t, pool, mpChild); got.StoppedBy != "" || got.Generation <= parked.Generation {
				t.Errorf("after its own todo %s is at generation %d, stopped by %q; want it run again past generation %d with no stop",
					mpChild, got.Generation, got.StoppedBy, parked.Generation)
			}
			for _, key := range []string{mpOpen, mpLowerRoot} {
				if got := issueRecord(t, pool, key); got.StoppedBy != mpChild {
					t.Errorf("%s beneath %s is stopped by %q after %s's own todo, want the park's stop by %s kept",
						key, mpChild, got.StoppedBy, mpChild, mpChild)
				}
			}
			if got := issueRecord(t, pool, mpEarlier); got.StoppedBy != mpEarlierSource {
				t.Errorf("%s is stopped by %q after %s's own todo, want the earlier stop of %s kept", mpEarlier, got.StoppedBy, mpChild, mpEarlierSource)
			}
		})
	}
}

// TestTheParkOfAChildInAnotherProjectHoldsItsDescendantHere is the remote witness of the same
// park: a child of another project parked by its managing parent, and an issue of this project
// beneath it, which Dispatch's fan-out notifies with the park's cause (backlog). The issue here is
// stopped by the parked child, as the same-project issues beneath a park are above.
func TestTheParkOfAChildInAnotherProjectHoldsItsDescendantHere(t *testing.T) {
	t.Parallel()
	const parkedElsewhere, here = "OTHER-9", "LEGION-400"
	pool := migratedPool(t)
	engine := readsAfter(3 * time.Minute)
	root := liveRootOf(t, pool, here, 0)
	root.Parent = record.ParentOf(parkedElsewhere)
	seedAt(t, pool, root, phase.Implementing)
	seedWorkingClaim(t, pool, here, here)

	applyFacts(t, pool, engine)("stop-reached", intake.StopReached{Issue: here, By: parkedElsewhere, Cause: record.StopBacklog, BySeq: 3})

	if got := issueRecord(t, pool, here); got.StoppedBy != parkedElsewhere || got.Phase != phase.Done {
		t.Errorf("%s beneath the parked %s stands at %s, stopped by %q; want its local work ended, stopped by %s",
			here, parkedElsewhere, got.Phase, got.StoppedBy, parkedElsewhere)
	}
	if task := taskOf(t, pool, engine, here); task.State != record.TaskLeft {
		t.Errorf("%s beneath the parked %s has task %s in %s, want left", here, parkedElsewhere, task.Task, task.State)
	}
}
