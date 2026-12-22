package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The store's side of the stop fence: a write that authorizes an act that takes an issue's pod
// reads the stops of the project's pauses in its own transaction (PauseStopFence), so a stop asked
// after the daemon's last read of the stops and before the write is read by it. The writes are a
// release's commit (CommitIssueRelease) and a replacement's record (RecordPodReplacement). The
// stops here are the tester's, as the daemon records a stop (recordStopIn: asked, bound to its pod,
// ended `stopped`) under a pause of LEGION the operator then resumed, or open while the pause
// stands (openStopIn); the act takes pod-a.

// fencedPod is the pod each act here takes, and fencedOtherPod another pod of the issue.
const fencedPod, fencedOtherPod = "pod-a", "pod-b"

// fencedTester is the root issue's tester, which the stops here stop.
var fencedTester = PauseStopClaim{Claim: "legion-legion-legion-208-tester", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleTester}

// committableRelease is a release of the root's pod no claim owns, marked and not yet committed,
// so its teardown's commit acts unless something cancels it. It answers the release as the
// teardown names it.
func committableRelease(t *testing.T, st *Store) IssueReleased {
	t.Helper()
	openRunningTree(t, st)
	markRelease(t, st, 18, 20, 22, 0)
	return IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 22}
}

// releaseCommitted is whether the root's release mark is committed (issue_releases.committed).
func releaseCommitted(t *testing.T, st *Store) bool {
	t.Helper()
	var committed bool
	if err := st.Pool().QueryRow(context.Background(), `select committed from issue_releases where project = 'legion' and issue = $1`,
		rootIssue).Scan(&committed); err != nil {
		t.Fatalf("read whether the release is committed: %v", err)
	}
	return committed
}

// fenceCase is one stop the store holds before the act's write, and the fence the write carries:
// stop records it, and refused is whether the write refuses its act. A replacement's record
// carries the fence's AllHeadsClean alone, since its fence's Pod is the pod its act takes.
type fenceCase struct {
	name    string
	stop    func(t *testing.T, st *Store)
	fence   PauseStopFence
	refused bool
}

// testerOf is the root issue's tester as a stop of project's pause names it: the claim under that
// project's token.
func testerOf(project string) PauseStopClaim {
	tester := fencedTester
	if project != "LEGION" {
		tester.Claim = claim.Token("legion-" + strings.ToLower(project) + "-legion-208-tester")
	}
	return tester
}

// testerStopIn records a stop of the tester in pod, "" for a stop that names no pod (NULL), under
// a pause of project the operator resumes once the stop ended: a stop covers after its pause ends.
func testerStopIn(project, pod string) func(t *testing.T, st *Store) {
	return func(t *testing.T, st *Store) {
		t.Helper()
		pause, _ := pauseProject(t, st, project, pausedAt)
		recordStopIn(t, st, pause, testerOf(project), pod, pausedAt.Add(30*time.Second))
		resumeProjectAt(t, st, project, pausedAt.Add(time.Minute))
	}
}

// testerOpenIn asks a stop of the tester, bound to pod, "" for none, under a pause of project that
// still stands: the stop is open, and its end has not landed.
func testerOpenIn(project, pod string) func(t *testing.T, st *Store) {
	return func(t *testing.T, st *Store) {
		t.Helper()
		pause, _ := pauseProject(t, st, project, pausedAt)
		openStopIn(t, st, pause, testerOf(project), pod, pausedAt.Add(30*time.Second))
	}
}

// fenceCases are the stops a fence reads and the one it reads no stop over: a stop that names the
// act's pod, or names no pod yet, refuses an act over any read but the clean read of every head; a
// stop of another pod, a stop of another project's pause and a stop that ended taken over refuse
// nothing; and the clean read of every head lets the act go over a stop of its pod.
var fenceCases = []fenceCase{
	{name: "a stop of the pod", stop: testerStopIn("LEGION", fencedPod), fence: PauseStopFence{Pod: fencedPod}, refused: true},
	{name: "a stop that names no pod", stop: testerStopIn("LEGION", ""), fence: PauseStopFence{Pod: fencedPod}, refused: true},
	{name: "control: no stop", stop: func(*testing.T, *Store) {}, fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: a stop of another pod", stop: testerStopIn("LEGION", fencedOtherPod), fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: a stop of another project's pause", stop: testerStopIn("INFRA", fencedPod), fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: a stop that ended taken over", stop: func(t *testing.T, st *Store) {
		t.Helper()
		pause, _ := pauseLegion(t, st, pausedAt)
		openStopIn(t, st, pause, fencedTester, "", pausedAt)
		if ended, err := st.EndPauseStop(context.Background(), pause.ID, fencedTester.Claim, PauseStopTakenOver, pausedAt.Add(time.Second)); err != nil || !ended {
			t.Fatalf("end the tester's stop as taken over = %t, %v; want it ended", ended, err)
		}
		resumeProjectAt(t, st, "LEGION", pausedAt.Add(time.Minute))
	}, fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: a stop of the pod over the clean read of every head", stop: testerStopIn("LEGION", fencedPod),
		fence: PauseStopFence{Pod: fencedPod, AllHeadsClean: true}},
}

// openFenceCases are the stops a pause has asked whose end has not landed, the pause still
// standing: the daemon asks a stop before the role's session ends and ends it `stopped` after, so
// an open stop may be one whose session already ended. An open stop bound to the act's pod, or
// naming no pod yet, refuses the act over any read but the clean read of every head, as a stopped
// row does; an open stop bound to another pod, and one the resume cancelled, refuse nothing; and
// the clean read of every head lets the act go over an open stop of its pod.
var openFenceCases = []fenceCase{
	{name: "an open stop of the pod", stop: testerOpenIn("LEGION", fencedPod), fence: PauseStopFence{Pod: fencedPod}, refused: true},
	{name: "an open stop that names no pod", stop: testerOpenIn("LEGION", ""), fence: PauseStopFence{Pod: fencedPod}, refused: true},
	{name: "control: an open stop of another pod", stop: testerOpenIn("LEGION", fencedOtherPod), fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: an open stop the resume cancelled", stop: func(t *testing.T, st *Store) {
		t.Helper()
		testerOpenIn("LEGION", fencedPod)(t, st)
		resumeProjectAt(t, st, "LEGION", pausedAt.Add(time.Minute))
	}, fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: an open stop of the pod over the clean read of every head", stop: testerOpenIn("LEGION", fencedPod),
		fence: PauseStopFence{Pod: fencedPod, AllHeadsClean: true}},
}

// The teardown's commit (CommitIssueRelease) reads the stops in its own transaction: a stop that
// was asked before it and covers the pod the teardown takes, over a check that did not read every
// head clean, cancels the release with ReleaseCausePauseStopped and commits nothing, so a cancel of
// the mark still goes through; any other stop lets it act and commit.
func TestTheCommitOfAReleaseReadsEveryStopThatCommittedBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range fenceCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantCommitFenced(t, tc)
		})
	}
}

// The teardown's commit (CommitIssueRelease) reads a stop that is still open as it reads a stopped
// row: an open stop that covers the pod the teardown takes, over a check that did not read every
// head clean, cancels the release with ReleaseCausePauseStopped and commits nothing, so a cancel of
// the mark still goes through; over the clean read of every head, of another pod, or once the
// resume cancelled it, it acts and commits.
func TestTheCommitOfAReleaseReadsAnOpenStopAsItReadsAStoppedRow(t *testing.T) {
	t.Parallel()
	for _, tc := range openFenceCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantCommitFenced(t, tc)
		})
	}
}

// wantCommitFenced holds the teardown's commit of committableRelease, over tc's stop and with tc's
// fence, to tc's answer: refused, a cancel for ReleaseCausePauseStopped that commits nothing and
// leaves a mark the cancel then clears; otherwise an act that commits the release.
func wantCommitFenced(t *testing.T, tc fenceCase) {
	t.Helper()
	st := migratedStore(t)
	ctx := context.Background()
	release := committableRelease(t, st)
	tc.stop(t, st)

	decision, err := st.CommitIssueRelease(ctx, "legion", release, tc.fence, record.OutOfWorkflow)
	if err != nil {
		t.Fatalf("CommitIssueRelease: %v", err)
	}
	if !tc.refused {
		if decision.Act != ReleaseActs || !decision.Committed || !releaseCommitted(t, st) {
			t.Fatalf("the commit = %s for %s (committed %t, mark committed %t); want it to act and commit: no stop it reads covers %s",
				decision.Act, decision.Cause, decision.Committed, releaseCommitted(t, st), fencedPod)
		}
		return
	}
	if decision.Act != ReleaseCancel || decision.Cause != ReleaseCausePauseStopped || decision.Committed || releaseCommitted(t, st) {
		t.Fatalf("the commit = %s for %s (committed %t, mark committed %t); want a cancel for %s that commits nothing",
			decision.Act, decision.Cause, decision.Committed, releaseCommitted(t, st), ReleaseCausePauseStopped)
	}
	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("the cancel of the release the stop cancelled: %v", err)
	}
	if releaseMarked(t, st) {
		t.Error("the cancel left the mark, want it cleared")
	}
}

// A replacement's record (RecordPodReplacement) reads the stops in its own transaction: a stop,
// ended `stopped` or still open, that was asked before it and covers the pod the act takes, over
// any read but the clean read of every head, refuses the record with runtime.ErrPauseStopCovers
// and writes nothing; any other stop lets the record be written.
func TestAReplacementsRecordReadsEveryStopThatCommittedBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range append(append([]fenceCase{}, fenceCases...), openFenceCases...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			tc.stop(t, st)
			r := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: fencedPod, Act: runtime.PodAct(fencedPod), Record: []byte(`{}`)}

			err := st.RecordPodReplacement(ctx, "legion", r, tc.fence.AllHeadsClean)
			standing := operationsStanding(t, st)
			if !tc.refused {
				if err != nil || len(standing) != 1 {
					t.Fatalf("the record = %v, standing %v; want it written: no stop it reads covers %s", err, standing, fencedPod)
				}
				return
			}
			if !errors.Is(err, runtime.ErrPauseStopCovers) || len(standing) != 0 {
				t.Fatalf("the record = %v, standing %v; want runtime.ErrPauseStopCovers and no record", err, standing)
			}
		})
	}
}

// askTx is a pause's ask of the tester's stop on a connection of its own, which the test drives
// one step at a time in the order OpenPauseStopTx takes its lock: the issue's pause lock, then the
// stop's row.
type askTx struct {
	t  *testing.T
	st *Store
	tx pgx.Tx
}

// beginAsk opens an ask's transaction on a connection of its own; the test's cleanup rolls back
// whatever it did not commit.
func beginAsk(t *testing.T, st *Store) *askTx {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return &askTx{t: t, st: st, tx: tx}
}

// lockIssue takes the issue's pause lock (LockIssueForPause), as the ask takes it before its row,
// and answers its error.
func (a *askTx) lockIssue() error {
	return LockIssueForPause(context.Background(), a.tx, rootIssue)
}

// open writes pause's open stop of the tester (OpenPauseStopTx), which names no pod and so covers
// whatever pod the issue has.
func (a *askTx) open(pause Pause) {
	a.t.Helper()
	if _, err := OpenPauseStopTx(context.Background(), a.tx, pause, fencedTester, pausedAt.Add(30*time.Second)); err != nil {
		a.t.Fatalf("the ask's row: %v", err)
	}
}

// commit commits the ask.
func (a *askTx) commit() {
	a.t.Helper()
	if err := a.tx.Commit(context.Background()); err != nil {
		a.t.Fatalf("commit the ask: %v", err)
	}
}

// lockWaiters is how many sessions of st's database wait on a lock (lockwaittest.Waiting).
func lockWaiters(t *testing.T, st *Store) int {
	t.Helper()
	var waiting int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}

// awaitLockWaiters waits until n sessions of st's database wait on a lock.
func awaitLockWaiters(t *testing.T, st *Store, n int, what string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d sessions to wait on a lock: %s", n, what), func() bool { return lockWaiters(t, st) >= n })
}

// commitResult is what a commit run on a goroutine of its own answered.
type commitResult struct {
	decision ReleaseDecision
	err      error
}

// An ask that holds the issue's pause lock when the teardown's commit reaches its read of the
// stops is waited for by the commit, which takes that lock before it reads them, and then read:
// once the ask commits its open row, which names no pod, the commit reads it and cancels the
// release with nothing committed. The ask, the commit and the read of the waits each run on a
// connection of their own.
func TestAnAskThatHoldsTheIssuesPauseLockIsReadByTheCommitThatWaitsForIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	release := committableRelease(t, st)
	pause, _ := pauseLegion(t, st, pausedAt)

	ask := beginAsk(t, st)
	if err := ask.lockIssue(); err != nil {
		t.Fatal(err)
	}
	ask.open(pause)
	committed, ended := make(chan commitResult, 1), make(chan error, 1)
	go func() {
		decision, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{Pod: fencedPod}, record.OutOfWorkflow)
		ended <- err
		committed <- commitResult{decision, err}
	}()
	awaitLockWaitUnless(t, st, ended, "the commit ended while an ask held the issue's pause lock, want it to wait for the ask")
	ask.commit()

	got := testwait.Receive(t, "the commit's answer once the ask committed", committed)
	if got.err != nil || got.decision.Act != ReleaseCancel || got.decision.Cause != ReleaseCausePauseStopped || got.decision.Committed {
		t.Fatalf("the commit after the ask = %s for %s (committed %t), %v; want a cancel for %s that commits nothing",
			got.decision.Act, got.decision.Cause, got.decision.Committed, got.err, ReleaseCausePauseStopped)
	}
	if releaseCommitted(t, st) {
		t.Fatal("the mark is committed, want it left uncommitted for the cancel")
	}
}

// An ask that comes once the teardown's commit holds the issue's pause lock waits for the commit
// and finds the release committed, which no stop undoes: the commit's later reads answer it
// committed, and a cancel of it is refused. Here another transaction holds the issue's pause lock
// first (as the finish of a replacement takes it, FinishPodReplacement), so the commit, holding the
// release mark for update, waits on that lock, and the ask waits behind it. The holder ends, the
// commit reads no stop and commits, and only then does the ask take the lock and write its row.
// Each of the three runs on a connection of its own.
func TestAnAskThatComesAfterTheCommitFindsTheReleaseCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	release := committableRelease(t, st)
	pause, _ := pauseLegion(t, st, pausedAt)

	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := LockIssueForPause(ctx, holder, rootIssue); err != nil {
		t.Fatal(err)
	}
	committed := make(chan commitResult, 1)
	go func() {
		decision, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{Pod: fencedPod}, record.OutOfWorkflow)
		committed <- commitResult{decision, err}
	}()
	// The commit, holding the release mark, waits on the issue's pause lock the holder holds.
	awaitLockWait(t, st)
	ask := beginAsk(t, st)
	locked := make(chan error, 1)
	go func() { locked <- ask.lockIssue() }()
	awaitLockWaiters(t, st, 2, "the ask on the issue's pause lock behind the commit")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	got := testwait.Receive(t, "the commit's answer once the holder ended", committed)
	if got.err != nil || got.decision.Act != ReleaseActs || !got.decision.Committed {
		t.Fatalf("the commit = %s for %s (committed %t), %v; want it to act and commit: no stop had been asked",
			got.decision.Act, got.decision.Cause, got.decision.Committed, got.err)
	}
	if err := testwait.Receive(t, "the ask's lock once the commit committed", locked); err != nil {
		t.Fatalf("the ask's lock after the commit: %v", err)
	}
	ask.open(pause)
	ask.commit()

	again, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{Pod: fencedPod}, record.OutOfWorkflow)
	if err != nil || again.Act != ReleaseActs || !again.Committed {
		t.Fatalf("the teardown's next commit after the ask = %s for %s (committed %t), %v; want it to act: the release was committed before the ask",
			again.Act, again.Cause, again.Committed, err)
	}
	if read, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow); err != nil || read.Act != ReleaseActs || !read.Committed {
		t.Fatalf("the teardown's next read after the ask = %s for %s (committed %t), %v; want it to act on the committed release",
			read.Act, read.Cause, read.Committed, err)
	}
	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err == nil {
		t.Fatal("a cancel of the committed release went through after the ask, want it refused")
	}
}

// An ask that holds the issue's pause lock, with its row written and not yet committed, when a
// replacement's record begins is waited for by the record, which takes that lock before it reads
// the stops, and then read: the record refuses the act with runtime.ErrPauseStopCovers and writes
// nothing. The ask and the record run on connections of their own.
func TestAnAskThatHoldsTheIssuesPauseLockIsReadByTheRecordThatWaitsForIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	pause, _ := pauseLegion(t, st, pausedAt)
	r := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: fencedPod, Act: runtime.PodAct(fencedPod), Record: []byte(`{}`)}

	ask := beginAsk(t, st)
	if err := ask.lockIssue(); err != nil {
		t.Fatal(err)
	}
	ask.open(pause)
	recorded := make(chan error, 1)
	go func() {
		recorded <- st.RecordPodReplacement(ctx, "legion", r, false)
	}()
	awaitLockWaitUnless(t, st, recorded, "the record ended while an ask held the issue's pause lock, want it to wait for the ask")
	ask.commit()

	if err := testwait.Receive(t, "the record's answer once the ask committed", recorded); !errors.Is(err, runtime.ErrPauseStopCovers) {
		t.Fatalf("the record after the ask = %v, want runtime.ErrPauseStopCovers", err)
	}
	if standing := operationsStanding(t, st); len(standing) != 0 {
		t.Fatalf("records standing after the refused record = %v, want none", standing)
	}
}
