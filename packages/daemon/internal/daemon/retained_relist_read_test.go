package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var errRelistEventLogDown = errors.New("Dispatch is restarting")

type relistFailingEventLog struct {
	listedProofLog
	failing atomic.Bool
}

func (d *relistFailingEventLog) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if d.failing.Load() {
		return dispatch.EventPage{}, errRelistEventLogDown
	}
	return d.listedProofLog.EventsPage(ctx, issue, after)
}

func (d *relistFailingEventLog) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if d.failing.Load() {
		return nil, errRelistEventLogDown
	}
	return d.listedProofLog.EventsAfter(ctx, key, after)
}

func (d *relistFailingEventLog) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if d.failing.Load() {
		return nil, false, errRelistEventLogDown
	}
	return d.listedProofLog.IssueEvent(ctx, key, id)
}

func TestARelistWhoseReadFailsLeavesAdmissionToDecideTheUnlabelledChildAgain(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	done := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", TodoMoveSeq: 1, LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	log := []json.RawMessage{
		listedProofMove(1, listedProofPerson, "todo", false),
		listedProofMove(2, listedProofPerson, record.DoneStatus, false),
		listedProofMove(3, listedProofPerson, "backlog", false),
		listedProofMove(4, listedProofPerson, "todo", false),
	}
	r := newListedProofRig(t, log, done, liveProofRoot())
	client := r.w.dispatch.(listedProofLog).eventLogDispatch
	client.issues = map[string]dispatch.Issue{
		writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress", Rank: "A", Labels: []string{dispatch.LegionLabel},
			HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
		writeChild: {Key: writeChild, Project: "CAPTURE", Title: writeChild, Status: "todo", Rank: "B", Parent: &parent, LastSeq: 4,
			ResolvedRepo: "acme/widgets"},
	}
	events := &relistFailingEventLog{listedProofLog: listedProofLog{client}}
	r.w.dispatch = events
	if err := r.listAt(3, "backlog", false); err != nil {
		t.Fatalf("the owed pass after the listing at 3: %v\nlog:\n%s", err, r.logs.String())
	}
	events.failing.Store(true)
	err := r.listAt(4, "todo", false)
	events.failing.Store(false)
	if err != nil {
		t.Fatalf("the owed pass after the relist whose read failed: %v\nlog:\n%s", err, r.logs.String())
	}
	if got := r.child(); got.Generation != done.Generation || got.Status != record.DoneStatus {
		t.Fatalf("the relist whose read failed left %s at generation %d, %s; want it still done at generation %d: the case's premise",
			writeChild, got.Generation, got.Status, done.Generation)
	}
	r.queue.mu.Lock()
	owed := r.queue.retryAdmissions[writeChild]
	r.queue.mu.Unlock()
	if !owed {
		t.Fatalf("after the relist's read of %s failed no admission retry is owed; the issue worker hands no unlabelled child to admission, so its todo waits for another listing\nlog:\n%s",
			writeChild, r.logs.String())
	}
	r.queue.retry(r.t.Context())
	testwait.Eventually(t, "the issue worker runs the reads the retry offered", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	r.w.issueReconcileMu.Lock()
	keys := slices.Sorted(maps.Keys(r.w.issueReconcileOwed.issues))
	r.w.issueReconcileOwed = issueReconcileOwed{}
	r.w.issueReconcileMu.Unlock()
	if !slices.Contains(keys, writeChild) {
		t.Fatalf("the paced retry owes the issue reconcile %v, want %s", keys, writeChild)
	}
	if left := r.w.reconcileIssues(r.t.Context(), "the admission retry", keys); len(left.issues) != 0 || left.all {
		t.Fatalf("the issue reconcile of %v left %+v owed\nlog:\n%s", keys, left, r.logs.String())
	}
	testwait.Eventually(t, "the issue worker runs what the issue reconcile handed it", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "relist-read-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("the owed pass after the admission retry: %v\nlog:\n%s", err, r.logs.String())
	}
	got := r.child()
	if got.Generation != done.Generation+1 || got.Status != "todo" || got.TodoMoveSeq != 4 || got.ReadmittedSeq != 4 {
		t.Fatalf("%s after the admission retry = generation %d, status %s, phase %s, move %d, re-admitted at %d; want it admitted again at generation %d, todo, on the move at 4\nlog:\n%s",
			writeChild, got.Generation, got.Status, got.Phase, got.TodoMoveSeq, got.ReadmittedSeq, done.Generation+1, r.logs.String())
	}
}
