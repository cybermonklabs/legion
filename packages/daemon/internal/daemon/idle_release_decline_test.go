package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// idleRigUnpushed is what the rig's shim reads in a workspace that holds one commit no branch or
// tag on origin holds: the working copy sits on it and holds no change of its own.
var idleRigUnpushed = runtime.WorkspaceWork{Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Count: 1,
	Commits: []string{"9b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c"}}

// idleRigPasses is how many pod passes a test runs where it asserts that a pass did nothing: each
// one a pass of the rules over the pod and a drain of the outbox after it, as the daemon's own pod
// pass and outbox runner make them.
const idleRigPasses = 6

// passes runs n pod passes over the rig's pod, each followed by a drain of the outbox.
func (r *idleRig) passes(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.w.releaseUnownedPods(context.Background())
		r.drain(t)
	}
}

// sequenceValue is the last id the sequence of table's id column handed out: an insert into that
// table takes the next one, so a value that does not move is a table nothing was inserted into,
// rows written and deleted again included.
func (r *idleRig) sequenceValue(t *testing.T, table string) int64 {
	t.Helper()
	var last *int64
	if err := r.pool.QueryRow(context.Background(), `select pg_sequence_last_value(pg_get_serial_sequence($1, 'id')::regclass)`,
		table).Scan(&last); err != nil {
		t.Fatalf("read the id sequence of %s: %v", table, err)
	}
	if last == nil {
		return 0
	}
	return *last
}

// roleMessages is every message the outbox published to the topic of the rig's role.
func roleMessages(publisher *outboxPublisher, token string) []string {
	var messages []string
	for _, published := range publisher.publishes() {
		if published.topic == notify.RoleTopicPrefix+token {
			messages = append(messages, published.message)
		}
	}
	return messages
}

// A pod no claim owns whose release the launcher's check declined for unpushed work runs no role
// to read its disk through again, and the release of a pod no claim owns reads the decline
// instead (pods.IdleDecline.HoldsUnpushedWork): the disk holds the work the check found, so the
// pass holds the pod as unowned_unpushed_work, records that hold, marks no release and asks for no
// teardown. A role started again in that same pod and stopped since can have pushed the work, so
// the release reads the disk again through the pod's launcher first (the Legion reviewer's point 2
// on R6), and a read that finds the same work keeps the pod as before. Only a pod made again — the
// runtime answering another pod for the issue than the one the check read — takes the disk the
// decline spoke of, and the pass releases it.
func TestAnUnownedPodWhoseDeclineNamesUnpushedWorkIsKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
	rig.passes(t, 1)
	var started int64
	var pod string
	if err := rig.pool.QueryRow(ctx, `select started_row, pod_uid from idle_release_declines where issue = $1 and reason = $2`,
		rig.issue.Key, pods.DeclineUnpushedWork).Scan(&started, &pod); err != nil || pod != "pod-a" {
		t.Fatalf("the decline = start row %d in pod %q (%v), want one for unpushed work read in pod-a", started, pod, err)
	}

	releases := rig.sequenceValue(t, "issue_releases")
	rig.passes(t, idleRigPasses)
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns asked = %v, want none: the pod's disk holds work origin does not", asked)
	}
	if after := rig.sequenceValue(t, "issue_releases"); after != releases || rig.marked(t) {
		t.Fatalf("the unowned passes marked a release (the mark sequence moved from %d to %d, marked now %t), want none",
			releases, after, rig.marked(t))
	}
	if reads := launcherReads(rig); reads != 1 {
		t.Fatalf("the launcher read the workspace %d times, want only the declined release's read: the decline holds the pod", reads)
	}
	if held := holdsOf(t, rig, workflow.IdleHoldUnownedUnpushedWork); len(held) != 1 || held[0].Passes < 2 {
		t.Fatalf("holds = %+v, want one %s streak the unowned passes counted on", rig.records(t).Holds, workflow.IdleHoldUnownedUnpushedWork)
	}

	// A start of the implementer after the decline, whose relaunches ran out again, in the same
	// pod: its process can have pushed the work, so the pass has the launcher read the disk again,
	// once, and the read finds the same work there, which keeps the pod.
	if _, err := rig.pool.Exec(ctx, `update claims set last_start_row = $2, updated_at = now() - interval '30 minutes'
		where token = $1`, string(rig.token), started+1); err != nil {
		t.Fatalf("record a start of the implementer after the decline: %v", err)
	}
	rig.passes(t, idleRigPasses)
	if reads := launcherReads(rig); reads != 2 {
		t.Fatalf("the launcher read the workspace %d times in all after a start in the same pod, want twice: the start ends the decline's hold, and the read's own decline holds the pod again",
			reads)
	}
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns asked after a start in the same pod = %v, want none: the read found the work still there", asked)
	}

	// A relaunch built pod-b in pod-a's place: the disk, and the work on it, went with pod-a. The
	// release reads pod-b's disk through its launcher first (R6), which holds nothing origin lacks.
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-b")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: idleRigUnpushed.Head})
	if queued := rig.queuedBy(t, func() { rig.w.releaseUnownedPods(ctx) }); !slices.Equal(queued, []string{"issue_bundle", "issue_release"}) {
		t.Fatalf("the pass after the pod was made again queued %v, want the unowned release's launcher check and its teardown", queued)
	}
	rig.drain(t)
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("teardowns asked = %v, want the release of the pod no claim owns", asked)
	}
}

// A clean read is the daemon's newest word of the workspace, and the work a decline on record
// named is gone from it: the check deletes that decline before it goes on (store.ForgetIdleDecline).
// Kept, the decline would hold the pod for work that is no longer there, through the release of a
// pod no claim owns or a later close, once its roles have stopped. The test stands a decline that
// no longer holds the pod — a turn of the live role after its last check — so the pass asks the
// workspace again, the read is clean, and after the drain no decline of the issue remains: the
// close of a parked child whose planner an operator's resume brought back reads the workspace
// through the planner, and the close goes on.
func TestACleanReadForgetsTheDecline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newLeftPodRig(t, false)
	parkChild(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	resumeAsOperator(t, rig)
	// The decline of the rig's issue for one commit, read two hours ago in a pod the runtime could
	// not name, and a turn of the planner an hour ago, after that read.
	if _, err := rig.pool.Exec(ctx, `insert into idle_release_declines
		(project, issue, declined_at, checked_at, role, reason, head, commits, changed, started_row, pod_uid)
		values ('legion', $1, now() - interval '2 hours', now() - interval '2 hours', $2, $3, $4, 1, false, 0, '')`,
		rig.issue.Key, string(claim.RolePlanner), pods.DeclineUnpushedWork, idleRigUnpushed.Head); err != nil {
		t.Fatalf("record the decline: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `update claims set last_turn_start = now() - interval '1 hour' where token = $1`,
		string(rig.token)); err != nil {
		t.Fatalf("record the role's turn after the decline: %v", err)
	}
	idlePasses(rig)
	rig.drain(t)
	if read, _ := rig.rt.reads(); !slices.Equal(read, []claim.Role{claim.RolePlanner}) {
		t.Fatalf("the workspace was read through %v, want one clean read through the planner", read)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateSuspended {
		t.Fatalf("the planner after the clean read = %s, want it stopped by the close", got.State)
	}
	if rig.declined(t) {
		t.Fatal("the decline stands after a read that found nothing origin does not hold")
	}
}

// readClockRuntime is the idle rig's runtime with a hook run as the workspace read begins, before
// the fake answers it.
type readClockRuntime struct {
	*releaseRuntime
	reading func()
}

func (r *readClockRuntime) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	r.reading()
	return r.releaseRuntime.WorkspaceWork(ctx, issue, token, mergedHeads)
}

// A decline is stamped with the moment its read began, not the moment the read answered: a turn
// that started while the read ran may have pushed the work the read found, and it is a turn after
// the decline, which ends it, only where the decline's moment is the read's start
// (pods.IdleDecline.Stands). The runner's clock reads t1 until the pod launcher's read begins and
// t2, ten seconds later, from then on; the decline reads t1.
func TestADeclineIsStampedWithTheMomentItsReadBegan(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
	t1 := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	t2 := t1.Add(10 * time.Second)
	var mu sync.Mutex
	began := false
	rig.runner.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if began {
			return t2
		}
		return t1
	}
	rig.rt.OnWorkspaceWork(func() {
		mu.Lock()
		defer mu.Unlock()
		began = true
	})

	rig.passes(t, 1)

	if reads := launcherReads(rig); reads != 1 {
		t.Fatalf("the launcher read the workspace %d times, want the unowned release's one read", reads)
	}
	var declined, checked time.Time
	if err := rig.pool.QueryRow(context.Background(), `select declined_at, checked_at from idle_release_declines where issue = $1`,
		rig.issue.Key).Scan(&declined, &checked); err != nil {
		t.Fatalf("read the decline: %v", err)
	}
	if !declined.Equal(t1) || !checked.Equal(t1) {
		t.Fatalf("the decline reads declined at %s and checked at %s, want both at %s, when the read began (it answered at %s)",
			declined.UTC(), checked.UTC(), t1, t2)
	}
}

// A decline holds the pod its check read, and that pod's disk is where the work it found lives. A
// relaunch that builds the issue's pod again takes that disk, and the work with it, with no turn
// and no start row a pass could read: the runtime answers another pod for the issue
// (runtime.IssuePodReader), and the decline ends there (pods.IdleDecline.Stands). The next pass
// marks the release of the pod no claim owns again and its launcher's check reads the new pod
// once; that read finds nothing, and the release takes the pod.
func TestADeclineInAReplacedPodEndsWithThePod(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
	rig.passes(t, 1+idleRigPasses)
	if _, suspended := rig.rt.reads(); launcherReads(rig) != 1 || suspended != 0 {
		t.Fatalf("pod-a was read %d times and %d pods were taken, want one read and the decline keeping the pod", launcherReads(rig), suspended)
	}
	if !rig.declined(t) {
		t.Fatal("the read of pod-a's unpushed commit recorded no decline")
	}

	// The relaunch built pod-b in pod-a's place: its workspace was made again from origin.
	rig.rt.ScriptIssuePod(rig.issue.Key, "pod-b")
	rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{})
	rig.passes(t, 1)
	if _, suspended := rig.rt.reads(); launcherReads(rig) != 2 || suspended != 1 {
		t.Fatalf("after the pod was replaced the workspace was read %d times in all and %d pods were taken, want one more read and the release of pod-b",
			launcherReads(rig), suspended)
	}
	if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"ReleaseIssue"}) {
		t.Fatalf("teardowns asked = %v, want the release's", asked)
	}
}
