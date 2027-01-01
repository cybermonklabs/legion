package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The tree of these cases, all in one project: the root nativeParkRoot, its child nativeParkChild,
// which is parked, and beneath the child a closed child nativeParkMiddle with an open grandchild
// nativeParkGrandchild, and an open child nativeParkEarlier that an earlier stop of another source
// already holds. nativeParkSibling is beside the child, not beneath it.
const (
	nativeParkRoot, nativeParkChild, nativeParkMiddle  = "LEGION-208", "LEGION-209", "LEGION-210"
	nativeParkGrandchild, nativeParkEarlier            = "LEGION-211", "LEGION-212"
	nativeParkSibling, nativeParkOther, nativeParkArch = "LEGION-213", "OTHER-7", "ses-current-managing-architect"
)

func seedNativeParkTree(t *testing.T, pool *store.Pool, records record.Store) {
	t.Helper()
	under := func(key string) *string { return &key }
	putOutboxIssue(t, pool, records, record.Issue{Key: nativeParkRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: nativeParkRoot, Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1, HandedOver: true})
	for _, seeded := range []struct {
		key, parent, rank string
		closed            bool
	}{
		{key: nativeParkChild, parent: nativeParkRoot, rank: "V"},
		{key: nativeParkMiddle, parent: nativeParkChild, rank: "W", closed: true},
		{key: nativeParkGrandchild, parent: nativeParkMiddle, rank: "X"},
		{key: nativeParkEarlier, parent: nativeParkChild, rank: "Y"},
		{key: nativeParkSibling, parent: nativeParkRoot, rank: "Z"},
	} {
		issue := record.Issue{Key: seeded.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: nativeParkRoot, Parent: under(seeded.parent), Title: seeded.key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}
		if seeded.closed {
			issue.Phase, issue.Status, issue.DispatchStatus = phase.Done, record.DoneStatus, record.DoneStatus
		}
		putOutboxIssue(t, pool, records, issue)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.MarkStopped(ctx, tx, []string{nativeParkEarlier}, nativeParkOther)
		return err
	})
}

// nativeParkBoard is Dispatch with the child's status moves by sequence and the children of each
// issue, closed ones included, as ListChildren answers without a filter.
func nativeParkBoard(moves map[int64]json.RawMessage) *nativeStopBoard {
	under := func(key string) *string { return &key }
	return &nativeStopBoard{events: moves, children: map[string][]dispatch.IssueSummary{
		nativeParkRoot: {
			{Key: nativeParkChild, Status: "in_progress", Parent: under(nativeParkRoot)},
			{Key: nativeParkSibling, Status: "in_progress", Parent: under(nativeParkRoot)},
		},
		nativeParkChild: {
			{Key: nativeParkMiddle, Status: record.DoneStatus, Parent: under(nativeParkChild)},
			{Key: nativeParkEarlier, Status: "in_progress", Parent: under(nativeParkChild)},
		},
		nativeParkMiddle: {{Key: nativeParkGrandchild, Status: "in_progress", Parent: under(nativeParkMiddle)}},
	}}
}

// nativeParkMove is the child's status move as Dispatch stores it, with status_role where Dispatch
// names the permission used.
func nativeParkMove(seq int64, actor dispatch.Actor, status, statusRole string) json.RawMessage {
	fields := map[string]any{"parent": nativeParkRoot, "rank": "V", "labels": []string{}}
	if statusRole != "" {
		fields["status_role"] = statusRole
	}
	return nativeStatusMove(nativeParkChild, seq, actor, status, fields)
}

func nativeParkSnapshot(status string, revision int64) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{Issue: nativeParkChild, Project: "LEGION", Open: true, Status: status, Revision: revision,
		Parent: &dispatch.WorkflowTaskReference{Issue: nativeParkRoot, TaskKey: "default/child"}}
}

var nativeManagingPark = nativeParkMove(2, dispatch.Actor{Kind: "session", ID: nativeParkArch}, "backlog", "managing_parent")

// TestANativeManagingParentsParkHoldsTheOpenIssuesBeneathTheChild is the native route's
// TestAManagingParentsParkHoldsTheOpenIssuesBeneathTheChild (workflow). R35 lets the managing
// parent park its active child, and Dispatch commits that park as the child's move to backlog,
// with status_role managing_parent. R36: backlog "stops local work in an issue and its open
// descendants at every depth, across projects". So the issue worker's custody write holds the
// open grandchild beneath the closed middle, stopped by the parked child, as it holds it for a
// person's backlog. The closed middle is passed through and not marked, and the parked child itself
// takes no mark: its managing parent may resume the child it parked, which a mark refuses
// (rerun_child, CHILD_STOPPED). An earlier stop of another source keeps its own mark, and neither
// the root nor a sibling stops.
//
// The person's backlog is the control that the rig can see a mark at all, and a mark on the parked
// child itself. A session's backlog that Dispatch does not attribute to the managing parent is still
// a park Dispatch accepted (R36: Dispatch decides who may park an issue, so each park it accepted
// stops work, a session's too), so the custody write marks the open grandchild as a person's does.
// It marks the child itself, and the stop keeps that session as its actor, which decides who may
// clear it: so the child is spared only on Dispatch's managing_parent attribution, not because a
// session parked it. The rig checks the marks and the actor only: it has no workflow handler, so it
// shows nothing about whether the park ends the running work beneath the child. A session's move of
// the child that is not a park (to needs_review) is the control that the rig can see no mark: it
// marks nothing.
func TestANativeManagingParentsParkHoldsTheOpenIssuesBeneathTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		move       json.RawMessage
		status     string
		holds      bool
		childStop  string
		childActor string
	}{
		{name: "the managing parent parks the child", move: nativeManagingPark, status: "backlog", holds: true},
		{name: "control: a person moves the child to backlog", status: "backlog", holds: true, childStop: nativeParkChild, childActor: "user:smoke",
			move: nativeParkMove(2, dispatch.Actor{Kind: "user", ID: "smoke"}, "backlog", "")},
		{name: "a session's backlog that Dispatch does not attribute to the managing parent", status: "backlog", holds: true,
			childStop: nativeParkChild, childActor: "session:" + nativeParkArch,
			move: nativeParkMove(2, dispatch.Actor{Kind: "session", ID: nativeParkArch}, "backlog", "")},
		{name: "control: a session's move of the child that is not a park", status: "needs_review",
			move: nativeParkMove(2, dispatch.Actor{Kind: "session", ID: nativeParkArch}, "needs_review", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seedNativeParkTree(t, pool, records)
			queue := nativeStopQueue(t, pool, records, nativeParkBoard(map[int64]json.RawMessage{1002: tc.move}))
			if _, err := queue.applyLifecycle(ctx, nativeParkSnapshot(tc.status, 2), nativeLifecycleHint(nativeParkChild, 2), queue.work.dispatch.IssueEvent); err != nil {
				t.Fatal(err)
			}

			want := ""
			if tc.holds {
				want = nativeParkChild
			}
			if got := readIssue(t, pool, nativeParkGrandchild).StoppedBy; got != want {
				t.Errorf("the open %s beneath the closed %s is stopped by %q after %s, want %q",
					nativeParkGrandchild, nativeParkMiddle, got, tc.name, want)
			}
			if got := readIssue(t, pool, nativeParkMiddle).StoppedBy; got != "" {
				t.Errorf("the closed %s is stopped by %q, want it passed through with no stop", nativeParkMiddle, got)
			}
			if got := readIssue(t, pool, nativeParkChild).StoppedBy; got != tc.childStop {
				t.Errorf("the parked %s is stopped by %q, want %q", nativeParkChild, got, tc.childStop)
			}
			if got := backlogStopActor(t, pool, nativeParkChild); got != tc.childActor {
				t.Errorf("the stop of the parked %s keeps the actor %q, want %q", nativeParkChild, got, tc.childActor)
			}
			if got := readIssue(t, pool, nativeParkEarlier).StoppedBy; got != nativeParkOther {
				t.Errorf("%s, held by the earlier stop of %s, is stopped by %q after the backlog of %s; want %s kept",
					nativeParkEarlier, nativeParkOther, got, nativeParkChild, nativeParkOther)
			}
			for _, key := range []string{nativeParkRoot, nativeParkSibling} {
				if got := readIssue(t, pool, key).StoppedBy; got != "" {
					t.Errorf("%s, which is not beneath %s, is stopped by %q, want no stop", key, nativeParkChild, got)
				}
			}
		})
	}
}

// TestTheChildsOwnTodoOnTheNativeRouteResumesOnlyTheChild: after the managing parent's park, the
// child's own move to todo runs it again, whether a person moves it or its managing parent resumes
// it (Dispatch's verified resume of its own park, which names no status_role). Nothing holds the
// child, and R36: "A parent resume does not resume its descendants", so the grandchild beneath the
// closed middle stays stopped by the parked child, and the issue an earlier stop of another source
// holds keeps that source.
func TestTheChildsOwnTodoOnTheNativeRouteResumesOnlyTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		actor dispatch.Actor
	}{
		{name: "a person moves the child to todo", actor: dispatch.Actor{Kind: "user", ID: "smoke"}},
		{name: "the managing parent resumes the child it parked", actor: dispatch.Actor{Kind: "session", ID: nativeParkArch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			seedNativeParkTree(t, pool, records)
			queue := nativeStopQueue(t, pool, records, nativeParkBoard(map[int64]json.RawMessage{
				1002: nativeManagingPark,
				1003: nativeParkMove(3, tc.actor, "todo", ""),
			}))
			if _, err := queue.applyLifecycle(ctx, nativeParkSnapshot("backlog", 2), nativeLifecycleHint(nativeParkChild, 2), queue.work.dispatch.IssueEvent); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, nativeParkGrandchild).StoppedBy; got != nativeParkChild {
				t.Fatalf("premise: the managing parent's park left %s stopped by %q, want %s", nativeParkGrandchild, got, nativeParkChild)
			}

			if _, err := queue.applyLifecycle(ctx, nativeParkSnapshot("todo", 3), nativeLifecycleHint(nativeParkChild, 3), queue.work.dispatch.IssueEvent); err != nil {
				t.Fatal(err)
			}

			if got := readIssue(t, pool, nativeParkChild).StoppedBy; got != "" {
				t.Errorf("%s after its own todo is stopped by %q, want nothing holding it", nativeParkChild, got)
			}
			if got := readIssue(t, pool, nativeParkGrandchild).StoppedBy; got != nativeParkChild {
				t.Errorf("%s beneath %s is stopped by %q after %s's own todo, want the park's stop by %s kept",
					nativeParkGrandchild, nativeParkChild, got, nativeParkChild, nativeParkChild)
			}
			if got := readIssue(t, pool, nativeParkEarlier).StoppedBy; got != nativeParkOther {
				t.Errorf("%s is stopped by %q after %s's own todo, want the earlier stop of %s kept",
					nativeParkEarlier, got, nativeParkChild, nativeParkOther)
			}
		})
	}
}
