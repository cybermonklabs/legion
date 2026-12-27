package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// recorderHoldBound bounds how long a run holds the first recorder's transaction open while it
// waits for the second recorder: below the pool's idle-in-transaction bound (internal/store's
// idleBound, 30 s), at which the server ends a transaction that sends nothing.
const recorderHoldBound = 20 * time.Second

// keptApplyHold holds the transaction that applies the row's kept settlement (replayRecorded),
// right after the settlement's handlers ran in it, until released: the transaction of the recorder
// that recorded the pull request, with the row written and the identity lock held, uncommitted.
type keptApplyHold struct {
	mu      sync.Mutex
	taken   bool
	reached chan struct{}
	release chan struct{}
	let     sync.Once
}

// holdKeptApply arms the hold on the row's facts (whenApplied); the run's end lets it go.
func (r *replayRow) holdKeptApply() *keptApplyHold {
	h := &keptApplyHold{reached: make(chan struct{}), release: make(chan struct{})}
	r.whenApplied(func(name string) {
		if !strings.HasPrefix(name, "settlement of ") {
			return
		}
		h.mu.Lock()
		first := !h.taken
		h.taken = true
		h.mu.Unlock()
		if first {
			close(h.reached)
			<-h.release
		}
	})
	r.t().Cleanup(h.free)
	return h
}

func (h *keptApplyHold) free() { h.let.Do(func() { close(h.release) }) }

func (h *keptApplyHold) awaitReached(t *testing.T, what string) {
	t.Helper()
	select {
	case <-h.reached:
	case <-time.After(bootedReplayWait):
		t.Fatalf("%s never reached its hold", what)
	}
}

// reachedHold says whether a fact has reached h.
func reachedHold(h *replayHold) bool {
	select {
	case <-h.reached:
		return true
	default:
		return false
	}
}

// identityLockWaitersOf is the count of backends waiting on pull request number's identity lock
// (legion_take_pull_request_keys: pg_advisory_xact_lock(1208005, number)).
func identityLockWaitersOf(t *testing.T, pool *store.Pool, number int) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208005
		and objid::bigint = $1 and not granted and database = (select oid from pg_database where datname = current_database())`, number).Scan(&count); err != nil {
		t.Fatalf("read the waiters on #%d's identity lock: %v", number, err)
	}
	return count
}

// lockWaiters is the count of backends of the database that wait on a lock of any kind, read from
// pg_locks (lockwaittest.Waiting).
func lockWaiters(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&count); err != nil {
		t.Fatalf("read the lock waiters: %v", err)
	}
	return count
}

// checkRecorded fails t unless the row's pull request is recorded, with no fact kept and the kept
// settlement's checks on its row (head, pr-checks-result failing), when the test reads it.
func checkRecorded(t *testing.T, r *replayRow, when, second, first string) {
	t.Helper()
	rec := r.record()
	if !rec.Recorded {
		t.Fatalf("#%d is not recorded %s (record %+v)", r.number, when, rec)
	}
	if len(rec.Kept) != 0 {
		t.Errorf("kept facts of #%d %s = %v, want none: its recording takes them", r.number, when, rec.Kept)
	}
	if rec.CheckedHead != "head" || !slices.Contains(rec.Failing, "pr-checks-result") {
		t.Errorf("#%d's checks %s = head %q failing %v, want the kept settlement's (head, pr-checks-result failing): the %s wrote the pull request over the %s's recording\nrow: %s",
			r.number, when, rec.CheckedHead, rec.Failing, second, first, rec.row)
	}
}

// c-unrecorded-replay's test of the two boot recorders of one pull request at once, through
// startDaemon. The issue stands in merging with no pull request recorded and links one in Dispatch,
// open on its task's branch on GitHub, so both boot recorders record it: the start read, which
// lists the task's branch and applies the opened (readIssuesAtStart, issuePullRequest), and the
// boot's read of links (DaemonBooted.Links). Both are held at the start of their apply, past the
// stream point each read, and the pull request's checks settlement is delivered then and kept.
// One recorder is let go and held again in its transaction right after it applied the kept
// settlement, the pull request written and its identity lock held; the other is let go, and the
// test waits until pg_locks shows it waiting on that lock (legion_take_pull_request_keys), or it
// reaches the seam right after that lock, which it can reach only once the first one's transaction
// ended; the first then commits. Each order runs on a boot of its own.
// The fact transactions take no project barrier and no fact gate anywhere, their handlers included
// (testpg.TransactUnserialized), so the second recorder has to wait on the pull request's identity
// lock.
//
// A run passes when the second recorder waited, the pull request is recorded with nothing kept and
// the kept settlement's checks on its row both once the two recorders committed and once the reads
// that follow ended, the settlement applied once, and neither recorder failed its apply.
func TestTheTwoBootRecordersOfAPullRequest(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"start read", "boot links"} {
		t.Run(fmt.Sprintf("%s first", first), func(t *testing.T) {
			t.Parallel()
			raceBootRecorders(t, first)
		})
	}
}

// A boot recorder that skips serialization (testpg.TransactUnserialized) must not take the project
// barrier from its workflow handler. A normal fact can already hold the barrier and be waiting for
// the recorder's identity key.
//
//nolint:paralleltest // intake.UseTestHooksFor changes the hook for #86, which other tests use.
func TestUnserializedBootRecorderDoesNotDeadlockWithSerializedFact(t *testing.T) {
<<<<<<< HEAD
	// Not parallel: intake.UseTestHooksFor changes the hook for #86, which other tests use.
	r := newReplayRig(t, phase.Merging, "merging")
||||||| merged common ancestors
	// Not parallel: intake.UseTestHooksFor changes the hook for #86, which other tests use.
	r := heldReadsRig(t, &atomic.Bool{})
=======
	r := heldReadsRig(t, &atomic.Bool{})
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	ctx, cancel := context.WithTimeout(t.Context(), recorderHoldBound)
	var facts sync.WaitGroup
	defer func() {
		cancel()
		facts.Wait()
	}()

	held, release := make(chan struct{}), make(chan struct{})
	restore := sync.OnceFunc(intake.UseTestHooksFor(86, intake.TestHooks{
		Transact: testpg.TransactUnserialized,
		AfterPullRequestKeys: func(ctx context.Context, _, _ string, _ intake.Fact) {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
			}
		},
	}))
	defer restore()

	booted := make(chan error, 1)
	facts.Go(func() {
		booted <- r.w.applyBoot(ctx, intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
			Issues: map[string]intake.IssueLinks{"CAPTURE-1": {Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}}}},
			Reads:  []intake.PullRequestLinkReadDone{bootLinkRead(86, "legion/CAPTURE-1")},
		}})
	})
	select {
	case <-held:
	case err := <-booted:
		t.Fatalf("boot ended before taking #86's identity lock: %v", err)
	case <-ctx.Done():
		t.Fatal("boot did not reach the hold after #86's identity lock")
	}

	// ApplyFact already captured the boot's hooks. Removing the hook makes the next fact take
	// the project barrier first. Its wait on #86's identity lock then proves it reached the second lock.
	restore()
	serialized := make(chan error, 1)
	facts.Go(func() {
		_, err := intake.ApplyFact(ctx, r.w.pool, "github", "serialized-opened:86", intake.PullRequestOpened{
			Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: captureHead,
		})
		serialized <- err
	})
	testwait.WithinPolling(t, recorderHoldBound/2, 10*time.Millisecond, "the serialized fact to wait on #86's identity lock",
		func() bool { return identityLockWaitersOf(t, r.pool, 86) > 0 })
	close(release)
	if err := <-booted; err != nil {
		t.Errorf("apply the boot: %v", err)
	}
	if err := <-serialized; err != nil {
		t.Errorf("apply the serialized fact: %v", err)
	}
	if !t.Failed() {
		if _, pr := capturePhase(t, r.pool); pr == nil || pr.Number != 86 {
			t.Fatalf("the boot recorded %+v, want acme/widgets#86", pr)
		}
	}
}

// raceBootRecorders runs one boot of TestTheTwoBootRecordersOfAPullRequest, first the recorder
// that records the pull request.
func raceBootRecorders(t *testing.T, first string) {
	b := newReplayBoot(t)
	r := b.row(replayRowSpec{name: first + " first", at: phase.Merging, unserialized: true})
	r.runs(t)
	r.pull.open()
	r.pull.arm()
	b.showLinks(r)
	recorders := map[string]func(source, eventID string, fact intake.Fact) bool{
		// The opened the start read applies for the pull request it lists on the task's branch.
		"start read": func(_, eventID string, fact intake.Fact) bool {
			_, opened := fact.(intake.PullRequestOpened)
			return opened && strings.HasPrefix(eventID, "opened-read:")
		},
		// The boot's fact, which records each pull request its read of links read.
		"boot links": func(_, _ string, fact intake.Fact) bool {
			_, booted := fact.(intake.DaemonBooted)
			return booted
		},
	}
	second := map[string]string{"start read": "boot links", "boot links": "start read"}[first]
	held := map[string]*replayHold{"start read": r.hold("before", recorders["start read"]), "boot links": r.hold("before", recorders["boot links"])}
	tookLock := r.hold("keys", recorders[second])
	recording := r.holdKeptApply()
	b.bootUnwaited(nil)
	held["start read"].awaitReached(t, "the start read")
	held["boot links"].awaitReached(t, "the boot's read of links")
	settlement := r.publishKind("settlement", "")
	r.awaitMark("github", settlement)
	if got := r.kept(); !slices.Equal(got, []string{"checks"}) {
		t.Fatalf("kept facts of #%d = %v, want the settlement's: both recorders are held before their transactions", r.number, got)
	}

	held[first].free()
	recording.awaitReached(t, "the "+first+"'s apply of the kept settlement")
	held[second].free()
	waits := func() bool { return identityLockWaitersOf(t, b.pool, r.number) > 0 }
	testwait.Holds(recorderHoldBound, 10*time.Millisecond, func() bool { return waits() || reachedHold(tookLock) })
	switch {
	case reachedHold(tookLock):
		t.Errorf("the %s took #%d's identity lock while the %s held it, the pull request written and the kept settlement applied in its open transaction",
			second, r.number, first)
		// It reads the pull request unrecorded now and waits on the first recorder's row, so its
		// write comes after that recording commits: the run then shows what that write leaves.
		tookLock.free()
		testwait.Holds(recorderHoldBound/4, 10*time.Millisecond, func() bool { return lockWaiters(t, b.pool) > 0 })
	case waits():
		t.Logf("the %s waits on #%d's identity lock while the %s holds it", second, r.number, first)
	default:
		t.Errorf("the %s neither waited on #%d's identity lock nor took it within %s, while the %s held it", second, r.number, recorderHoldBound, first)
	}
	recording.free()
	tookLock.free()
	r.awaitMark("github", "opened-read:%#"+strconv.Itoa(r.number)+":%")
	testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "the boot fact", func() bool { return b.bootMarks() > 0 })
	// Read at once: the start read's read of the merge state, which follows its opened, can read the
	// row before the second recorder's write commits and write it whole after, putting back what that
	// write wiped.
	checkRecorded(t, r, "once both recorders committed", second, first)
	r.settle()
	checkRecorded(t, r, "once the reads that follow ended", second, first)
	applied := 0
	for _, name := range r.applies() {
		if strings.HasPrefix(name, "settlement of ") {
			applied++
		}
	}
	if applied != 1 {
		t.Errorf("the kept settlement applied %d times, want once (the facts applied %q)", applied, r.applies())
	}
	if logs := b.logs.String(); strings.Contains(logs, "could not apply its boot") {
		t.Errorf("the boot's fact failed an apply:\n%s", tailLines(logs, 40))
	}
	t.Logf("the %s first boot: %s", first, b.bootTook.Round(time.Millisecond))
}
