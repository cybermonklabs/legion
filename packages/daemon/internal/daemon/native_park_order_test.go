package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type stopProofBoard struct {
	*nativeRecoveryBoard
}

func (b *stopProofBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return storedEvent(b.log[key], key, id)
}

func (b *stopProofBoard) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	events := b.log[key]
	if after >= int64(len(events)) {
		return nil, nil
	}
	return events[after:], nil
}

type stopProofRig struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	board    *stopProofBoard
	queue    *taskIssueQueue
	snapshot *dispatch.WorkflowSnapshot
}

func newStopProofRig(t *testing.T, issues ...record.Issue) *stopProofRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	for _, issue := range issues {
		issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Project, issue.Title = "acme/widgets", "main", "acme/widgets", "LEGION", issue.Key
		putOutboxIssue(t, pool, records, issue)
	}
	snapshot := &dispatch.WorkflowSnapshot{}
	board := &stopProofBoard{&nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{children: map[string][]dispatch.IssueSummary{}}, log: map[string][]json.RawMessage{}, snapshot: snapshot}}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.client = nativeRecoverySnapshots{snapshot: snapshot}
	return &stopProofRig{t: t, pool: pool, records: records, board: board, queue: queue, snapshot: snapshot}
}

func (r *stopProofRig) event(key string, typ string, by dispatch.Actor, status, changed string, fields map[string]any) {
	seq := int64(len(r.board.log[key]) + 1)
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "U", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{changed}}
	for name, value := range fields {
		payload[name] = value
	}
	r.board.log[key] = append(r.board.log[key], issueEvent(key, seq, typ, by, payload))
}

func (r *stopProofRig) shows(key, status string, parent string) {
	*r.snapshot = dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: status, Revision: int64(len(r.board.log[key]))}
	if parent != "" {
		r.snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parent}
	}
}

func (r *stopProofRig) deliver(what string, hint intake.IssueHint) {
	r.t.Helper()
	if err := r.queue.reconcile(r.t.Context(), hint); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r *stopProofRig) state(what, key, by string) *record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.pool, key)
	seen, err := store.ReadOnly(r.t.Context(), r.pool, "receipts", func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
		return record.NewStore().StopsSeen(ctx, tx, key)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Logf("%s: %s at %s/%s (Dispatch %s) stopped by %q as %q at %d, receipt %d, at work %t", what, key, got.Phase, got.Status, got.DispatchStatus, got.StoppedBy, backlogStopActor(r.t, r.pool, key), got.StopSeq, seen[by].BySeq, record.InWorkflow(*got))
	return got
}

var stopProofPerson, stopProofController, stopProofSession = dispatch.Actor{Kind: "user", ID: "smoke"}, dispatch.Actor{Kind: "session", ID: "ses-controller"}, dispatch.Actor{Kind: "session", ID: "ses-parent"}

func TestASecondControllerParkOfAVerifyingRootEndsWorkStartedSinceTheFirst(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-400", "LEGION-401"
	at := workflow.PhaseStatus(phase.Verifying)
	r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Verifying, Generation: 1, Status: at, DispatchStatus: at, Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	controller := map[string]any{"status_role": string(claim.RoleController)}
	r.event(root, "issue.updated", stopProofPerson, at, "title", nil)
	r.event(root, "issue.updated", stopProofController, "icebox", "status", controller)
	r.shows(root, "icebox", "")
	r.deliver("the controller's first park", nativeLifecycleHint(root, 2))
	r.state("after the first park", root, root)
	under := root
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: child, Tree: root, Parent: &under, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V",
		LastDispatchSeq: 1, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Title: child})
	r.event(child, "issue.created", stopProofPerson, "in_progress", "status", map[string]any{"parent": root})
	r.board.children[root] = []dispatch.IssueSummary{{Key: child, Status: "in_progress", Parent: &under}}
	r.event(root, "issue.updated", stopProofPerson, "todo", "status", nil)
	r.event(root, "issue.updated", stopProofController, "backlog", "status", controller)
	r.shows(root, "backlog", "")
	r.deliver("the controller's second park", nativeLifecycleHint(root, 4))
	r.state("after the second park", root, root)
	r.state("after the second park", child, root)
	if err := r.queue.applyStopNotice(t.Context(), 5002, intake.StopReached{Issue: child, By: root, BySeq: 4, Seq: 2, Cause: record.StopBacklog}); err != nil {
		t.Fatal(err)
	}
	if got := r.state("after its own notice", child, root); got.StoppedBy != root || record.InWorkflow(*got) {
		t.Fatalf("the child stands at %s/%s, stopped by %q, after the controller's second park of %s; want its work ended", got.Phase, got.Status, got.StoppedBy, root)
	}
}

func TestAParkProvenFromTheLogSparesAnIssueThatHadLeftTheTree(t *testing.T) {
	t.Parallel()
	const root, gone = "LEGION-410", "LEGION-411"
	under := root
	r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "backlog", Rank: "U", LastDispatchSeq: 2, HandedOver: true},
		record.Issue{Key: gone, Tree: root, Parent: &under, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true})
	r.event(gone, "issue.created", stopProofPerson, "in_progress", "status", map[string]any{"parent": root})
	r.event(root, "issue.updated", stopProofPerson, "in_progress", "title", nil)
	r.event(root, "issue.updated", stopProofPerson, "backlog", "status", nil)
	r.event(root, "issue.updated", stopProofPerson, "backlog", "title", nil)
	r.shows(root, "backlog", "")
	r.deliver("the title edit", intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3})
	r.state("after the edit", root, root)
	if got := r.state("after the edit", gone, root); got.StoppedBy != "" || !record.InWorkflow(*got) {
		t.Fatalf("the issue that Dispatch no longer shows beneath %s stands at %s/%s, stopped by %q; want its run kept", root, got.Phase, got.Status, got.StoppedBy)
	}
}

func TestALateSessionTodoClearsNoNewerStop(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-420", "LEGION-421"
	under := root
	r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true},
		record.Issue{Key: child, Tree: root, Parent: &under, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true})
	place := map[string]any{"parent": root}
	r.event(child, "issue.updated", stopProofPerson, "in_progress", "title", place)
	r.event(child, "issue.updated", stopProofSession, "backlog", "status", place)
	r.shows(child, "backlog", root)
	r.deliver("the session's park", nativeLifecycleHint(child, 2))
	r.state("after the session's park", child, child)
	r.event(child, "issue.updated", stopProofSession, "todo", "status", place)
	r.event(child, intake.StopReachedEventType, stopProofPerson, "", "", map[string]any{"by": root, "by_seq": 7, "cause": "backlog"})
	r.shows(child, "todo", root)
	r.deliver("the notice of the person's stop of the root", intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1004, Revision: 4})
	if got := r.state("after the notice", child, root); got.StoppedBy == "" {
		t.Fatalf("the notice itself left the child unstopped")
	}
	r.deliver("the session's late todo", nativeLifecycleHint(child, 3))
	if got := r.state("after the late todo", child, root); got.StoppedBy == "" {
		t.Fatalf("the session's todo at 3, delivered after the notice at 4, cleared the person's stop of the root: the child stands at %s/%s", got.Phase, got.Status)
	}
}

// TestASessionsParkOfARootAtWorkEndsItsWorkingChildsWork: a session's backlog of a root at work,
// which Dispatch accepted, stops the root and, at the child's own notice of that stop, ends the work
// of its open child (R36). A session's title edit of the root is the control: it stops nothing.
func TestASessionsParkOfARootAtWorkEndsItsWorkingChildsWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, changed string
		hint                  func(string, int64) intake.IssueHint
		stops                 bool
	}{
		{name: "a session's backlog", status: "backlog", changed: "status", hint: nativeLifecycleHint, stops: true},
		{name: "control: a session's title edit", status: "in_progress", changed: "title", hint: func(key string, seq int64) intake.IssueHint {
			return intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 1000 + seq, Revision: seq}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const root, child = "LEGION-450", "LEGION-451"
			under := root
			r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true},
				record.Issue{Key: child, Tree: root, Parent: &under, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true})
			r.event(child, "issue.created", stopProofPerson, "in_progress", "status", map[string]any{"parent": root})
			r.board.children[root] = []dispatch.IssueSummary{{Key: child, Status: "in_progress", Parent: &under}}
			r.event(root, "issue.updated", stopProofPerson, "in_progress", "title", nil)
			r.event(root, "issue.updated", stopProofSession, tc.status, tc.changed, nil)
			r.shows(root, tc.status, "")
			r.deliver(tc.name, tc.hint(root, 2))
			if tc.stops {
				if err := r.queue.applyStopNotice(t.Context(), 5002, intake.StopReached{Issue: child, By: root, BySeq: 2, Seq: 2, Cause: record.StopBacklog}); err != nil {
					t.Fatal(err)
				}
			}
			parent, got := r.state("after "+tc.name, root, root), r.state("after "+tc.name, child, root)
			if !tc.stops {
				if parent.StoppedBy != "" || got.StoppedBy != "" || !record.InWorkflow(*got) {
					t.Fatalf("a session's title edit of %s left it stopped by %q and the child at %s/%s stopped by %q; want both at work",
						root, parent.StoppedBy, got.Phase, got.Status, got.StoppedBy)
				}
				return
			}
			if parent.StoppedBy != root || got.StoppedBy != root || record.InWorkflow(*got) {
				t.Fatalf("a session's backlog of %s left it stopped by %q and the child at %s/%s stopped by %q; want both stopped by %s, the child's work ended",
					root, parent.StoppedBy, got.Phase, got.Status, got.StoppedBy, root)
			}
		})
	}
}
