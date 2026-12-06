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
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Decision 2 of dispatch://INFRA-6576/comment/6cc0f99d-20d7-4a2c-8944-f0e98955c1ef, the store's
// side (case (n)): a write that authorizes an act that takes an issue's pod reads the stops of the
// project's pauses in its own transaction (PauseStopFence), so a stop whose record committed after
// the daemon's last read of the stops and before the write is read by it. The writes are a
// release's commit (CommitIssueRelease) and a replacement's record (RecordPodReplacement). The
// stops here are the tester's, as a pause's stop transaction records them (recordStopIn), of an
// ended pause of LEGION; the act takes pod-a.

// fencedPod is the pod each act here takes, and fencedOtherPod another pod of the issue.
const fencedPod, fencedOtherPod = "pod-a", "pod-b"

// fencedTester is the root issue's tester, which the stops here stop.
var fencedTester = PauseStopClaim{Claim: "legion-legion-legion-208-tester", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleTester}

// committableRelease is a release of the root's pod whose two role stops have run, so its
// teardown's commit acts unless something cancels it. It answers the release as the teardown names
// it.
func committableRelease(t *testing.T, st *Store) IssueReleased {
	t.Helper()
	openRunningTree(t, st)
	rootClaim(t, st, claim.RoleImplementer, supervise.StateIdle, "")
	rootClaim(t, st, claim.RoleArchitect, supervise.StateIdle, "")
	boundary, stop, last := releaseTwoRolesThroughTheStore(t, st)
	stoppedByTheRelease(t, st, claim.RoleImplementer, boundary)
	stoppedByTheRelease(t, st, claim.RoleArchitect, stop)
	return IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: last}
}

// endedPauseOf pauses project, a Dispatch key, and ends the pause a minute later, so a stop of it
// is recorded as the stop transaction records a stop that commits after its pause ended. It answers
// the pause.
func endedPauseOf(t *testing.T, st *Store, project string) Pause {
	t.Helper()
	pause, _ := pauseProject(t, st, project, pausedAt)
	endPause(t, st, pause.ID, pausedAt.Add(time.Minute))
	return pause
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

// testerStopIn records an ended pause of project's stop of the tester in pod, "" for a stop that
// names no pod (NULL).
func testerStopIn(project, pod string) func(t *testing.T, st *Store) {
	return func(t *testing.T, st *Store) {
		t.Helper()
		tester := fencedTester
		if project != "LEGION" {
			tester.Claim = claim.Token("legion-" + strings.ToLower(project) + "-legion-208-tester")
		}
		recordStopIn(t, st, endedPauseOf(t, st, project), tester, pod, pausedAt.Add(30*time.Second))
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
		inTx(t, st, func(tx pgx.Tx) error {
			_, err := OpenPauseStopTx(context.Background(), tx, pause, fencedTester, pausedAt)
			return err
		})
		if ended, err := st.EndPauseStop(context.Background(), pause.ID, fencedTester.Claim, PauseStopTakenOver, pausedAt.Add(time.Second)); err != nil || !ended {
			t.Fatalf("end the tester's stop as taken over = %t, %v; want it ended", ended, err)
		}
		endPause(t, st, pause.ID, pausedAt.Add(time.Minute))
	}, fence: PauseStopFence{Pod: fencedPod}},
	{name: "control: a stop of the pod over the clean read of every head", stop: testerStopIn("LEGION", fencedPod),
		fence: PauseStopFence{Pod: fencedPod, AllHeadsClean: true}},
}

// The teardown's commit (CommitIssueRelease) reads the stops in its own transaction: a stop that
// committed before it and covers the pod the teardown takes, over a check that did not read every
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

// owedFenceCases are the stops the claims' machines owe the store, with no row of them in the
// store, as the teardown hands them to its commit (PauseStopFence.Owed): an owed stop that names
// the act's pod, or names no pod, refuses the act over any read but the clean read of every head,
// as a stopped row does; an owed stop of another pod refuses nothing; and the clean read of every
// head lets the act go over an owed stop of its pod.
var owedFenceCases = []fenceCase{
	{name: "an owed stop of the pod", stop: func(*testing.T, *Store) {},
		fence: PauseStopFence{Pod: fencedPod, Owed: pods.PauseStopPods{}.With(fencedPod)}, refused: true},
	{name: "an owed stop that names no pod", stop: func(*testing.T, *Store) {},
		fence: PauseStopFence{Pod: fencedPod, Owed: pods.PauseStopPods{}.With("")}, refused: true},
	{name: "control: an owed stop of another pod", stop: func(*testing.T, *Store) {},
		fence: PauseStopFence{Pod: fencedPod, Owed: pods.PauseStopPods{}.With(fencedOtherPod)}},
	{name: "control: an owed stop of the pod over the clean read of every head", stop: func(*testing.T, *Store) {},
		fence: PauseStopFence{Pod: fencedPod, AllHeadsClean: true, Owed: pods.PauseStopPods{}.With(fencedPod)}},
}

// The teardown's commit (CommitIssueRelease) is the one decision over the stops the claims'
// machines owe as well, which no row records: an owed stop that covers the pod the teardown takes,
// over a check that did not read every head clean, cancels the release with
// ReleaseCausePauseStopped and commits nothing, exactly as a stopped row does, so a cancel of the
// mark still goes through; over the clean read of every head, or of another pod, it acts and
// commits.
func TestTheCommitOfAReleaseReadsTheStopsTheClaimsMachinesOweAsItReadsAStoppedRow(t *testing.T) {
	t.Parallel()
	for _, tc := range owedFenceCases {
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
	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: time.Now().UTC()}); err != nil {
		t.Fatalf("the cancel of the release the stop cancelled: %v", err)
	}
	if releaseMarked(t, st) {
		t.Error("the cancel left the mark, want it cleared")
	}
}

// A replacement's record (RecordPodReplacement) reads the stops in its own transaction: a stop
// that committed before it and covers the pod the act takes, over any read but the clean read of
// every head, refuses the record with runtime.ErrPauseStopCovers and writes nothing; any other stop
// lets the record be written.
func TestAReplacementsRecordReadsEveryStopThatCommittedBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range fenceCases {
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

// stopTx is a pause's stop transaction of the tester on a connection of its own, which the test
// drives one step at a time in the order the daemon's stop transaction takes its locks
// (internal/daemon's projectPause.stopTx): the issue's release mark for share, then the issue's
// pause lock, then the stop's row.
type stopTx struct {
	t  *testing.T
	st *Store
	tx pgx.Tx
}

// beginStop opens a stop transaction on a connection of its own; the test's cleanup rolls back
// whatever it did not commit.
func beginStop(t *testing.T, st *Store) *stopTx {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return &stopTx{t: t, st: st, tx: tx}
}

// lockMark takes the issue's release mark for share, as the stop transaction takes it first
// (PodRecords.LockReleaseMark).
func (s *stopTx) lockMark() {
	s.t.Helper()
	if err := podRecords(s.t, s.st).LockReleaseMark(context.Background(), s.tx, rootIssue); err != nil {
		s.t.Fatalf("the stop's lock of the release mark: %v", err)
	}
}

// lockIssue takes the issue's pause lock (LockIssueForPause), as the stop transaction takes it
// after the mark, and answers its error, which a lock that closes a cycle with another
// transaction gets from PostgreSQL's deadlock check (40P01).
func (s *stopTx) lockIssue() error {
	return LockIssueForPause(context.Background(), s.tx, rootIssue)
}

// recordIn writes pause's stop of the tester in pod (RecordPauseStopTx) and commits.
func (s *stopTx) recordIn(pause Pause, pod string) {
	s.t.Helper()
	ctx := context.Background()
	if _, err := RecordPauseStopTx(ctx, s.tx, PauseStopRecord{Pause: pause, Stop: fencedTester, At: pausedAt.Add(30 * time.Second), PodUID: pod}); err != nil {
		s.t.Fatalf("the stop's record: %v", err)
	}
	if err := s.tx.Commit(ctx); err != nil {
		s.t.Fatalf("commit the stop: %v", err)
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

// A stop transaction that holds the release mark for share when the teardown's commit begins is
// waited for by the commit, which locks the mark for update before it reads anything, and then
// read: the commit holds no issue pause lock while it waits, so the stop's next lock, that pause
// lock, is granted at once and closes no cycle, which PostgreSQL's deadlock check would abort one
// of the two for (40P01). Once the stop commits its row naming the pod, the commit reads it and
// cancels the release with nothing committed. The stop, the commit and the read of the waits each
// run on a connection of their own.
func TestAStopThatHoldsTheReleaseMarkIsReadByTheCommitThatWaitsForIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	release := committableRelease(t, st)
	pause := endedPauseOf(t, st, "LEGION")

	stop := beginStop(t, st)
	stop.lockMark()
	committed, ended := make(chan commitResult, 1), make(chan error, 1)
	go func() {
		decision, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{Pod: fencedPod}, record.OutOfWorkflow)
		ended <- err
		committed <- commitResult{decision, err}
	}()
	awaitLockWaitUnless(t, st, ended, "the commit ended while a stop held the release mark for share, want it to wait for the stop")
	if err := stop.lockIssue(); err != nil {
		t.Fatalf("the stop's pause lock while the commit waits for the mark = %v, want it granted: the commit takes that lock only after the mark", err)
	}
	stop.recordIn(pause, fencedPod)

	got := testwait.Receive(t, "the commit's answer once the stop committed", committed)
	if got.err != nil || got.decision.Act != ReleaseCancel || got.decision.Cause != ReleaseCausePauseStopped || got.decision.Committed {
		t.Fatalf("the commit after the stop = %s for %s (committed %t), %v; want a cancel for %s that commits nothing",
			got.decision.Act, got.decision.Cause, got.decision.Committed, got.err, ReleaseCausePauseStopped)
	}
	if releaseCommitted(t, st) {
		t.Fatal("the mark is committed, want it left uncommitted for the cancel")
	}
}

// A stop that comes once the teardown's commit holds the release mark waits for the commit and
// finds the release committed, which no stop undoes: the commit's later reads answer it
// committed, and a cancel of it is refused. Here a role's ready holds the issue's pause lock
// (EndLivePausePodHold takes it alone), so the commit, holding the mark for update, waits on that
// lock; the stop then waits on the mark. The ready ends, the commit reads no stop and commits,
// and only then does the stop take the mark, the pause lock and write its row naming the pod. Each
// of the three runs on a connection of its own.
func TestAStopThatComesAfterTheCommitFindsTheReleaseCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	release := committableRelease(t, st)
	pause := endedPauseOf(t, st, "LEGION")

	ready, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ready.Rollback(context.Background()) })
	if err := LockIssueForPause(ctx, ready, rootIssue); err != nil {
		t.Fatal(err)
	}
	committed := make(chan commitResult, 1)
	go func() {
		decision, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{Pod: fencedPod}, record.OutOfWorkflow)
		committed <- commitResult{decision, err}
	}()
	// The commit, holding the release mark, waits on the issue's pause lock the ready holds.
	awaitLockWait(t, st)
	stop, records := beginStop(t, st), podRecords(t, st)
	stopped := make(chan error, 1)
	go func() {
		err := records.LockReleaseMark(ctx, stop.tx, rootIssue)
		if err == nil {
			err = stop.lockIssue()
		}
		stopped <- err
	}()
	awaitLockWaiters(t, st, 2, "the stop on the release mark the commit holds for update")
	if err := ready.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	got := testwait.Receive(t, "the commit's answer once the ready ended", committed)
	if got.err != nil || got.decision.Act != ReleaseActs || !got.decision.Committed {
		t.Fatalf("the commit = %s for %s (committed %t), %v; want it to act and commit: no stop had committed",
			got.decision.Act, got.decision.Cause, got.decision.Committed, got.err)
	}
	if err := testwait.Receive(t, "the stop's locks once the commit committed", stopped); err != nil {
		t.Fatalf("the stop's locks after the commit: %v", err)
	}
	stop.recordIn(pause, fencedPod)

	again, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{Pod: fencedPod}, record.OutOfWorkflow)
	if err != nil || again.Act != ReleaseActs || !again.Committed {
		t.Fatalf("the teardown's next commit after the stop = %s for %s (committed %t), %v; want it to act: the release was committed before the stop",
			again.Act, again.Cause, again.Committed, err)
	}
	if read, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow); err != nil || read.Act != ReleaseActs || !read.Committed {
		t.Fatalf("the teardown's next read after the stop = %s for %s (committed %t), %v; want it to act on the committed release",
			read.Act, read.Cause, read.Committed, err)
	}
	if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: time.Now().UTC()}); err == nil {
		t.Fatal("a cancel of the committed release went through after the stop, want it refused")
	}
}

// A stop transaction that holds the issue's pause lock, with its row written and not yet committed,
// when a replacement's record begins is waited for by the record, which takes that lock before it
// reads the stops, and then read: the record refuses the act with runtime.ErrPauseStopCovers and
// writes nothing. The stop and the record run on connections of their own.
func TestAStopThatHoldsTheIssuesPauseLockIsReadByTheRecordThatWaitsForIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	pause := endedPauseOf(t, st, "LEGION")
	r := PodReplacement{Operation: "round", Issue: rootIssue, PodUID: fencedPod, Act: runtime.PodAct(fencedPod), Record: []byte(`{}`)}

	stop := beginStop(t, st)
	stop.lockMark()
	if err := stop.lockIssue(); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordPauseStopTx(ctx, stop.tx, PauseStopRecord{Pause: pause, Stop: fencedTester, At: pausedAt.Add(30 * time.Second), PodUID: fencedPod}); err != nil {
		t.Fatalf("the stop's record: %v", err)
	}
	recorded := make(chan error, 1)
	go func() {
		recorded <- st.RecordPodReplacement(ctx, "legion", r, false)
	}()
	awaitLockWaitUnless(t, st, recorded, "the record ended while a stop held the issue's pause lock, want it to wait for the stop")
	if err := stop.tx.Commit(ctx); err != nil {
		t.Fatalf("commit the stop: %v", err)
	}

	if err := testwait.Receive(t, "the record's answer once the stop committed", recorded); !errors.Is(err, runtime.ErrPauseStopCovers) {
		t.Fatalf("the record after the stop = %v, want runtime.ErrPauseStopCovers", err)
	}
	if standing := operationsStanding(t, st); len(standing) != 0 {
		t.Fatalf("records standing after the refused record = %v, want none", standing)
	}
}
