package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const recorderHoldBound = 20 * time.Second

type keptApplyHold struct {
	mu      sync.Mutex
	taken   bool
	reached chan struct{}
	release chan struct{}
	let     sync.Once
}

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

func reachedHold(h *replayHold) bool {
	select {
	case <-h.reached:
		return true
	default:
		return false
	}
}

func identityLockWaitersOf(t *testing.T, pool *store.Pool, number int) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208005
		and objid::bigint = $1 and not granted and database = (select oid from pg_database where datname = current_database())`, number).Scan(&count); err != nil {
		t.Fatalf("read the waiters on #%d's identity lock: %v", number, err)
	}
	return count
}

func lockWaiters(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&count); err != nil {
		t.Fatalf("read the lock waiters: %v", err)
	}
	return count
}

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

func TestTheTwoBootRecordersOfAPullRequest(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"start read", "boot links"} {
		t.Run(fmt.Sprintf("%s first", first), func(t *testing.T) {
			t.Parallel()
			raceBootRecorders(t, first)
		})
	}
}

//nolint:paralleltest // intake.UseTestHooksFor changes the hook for #86, which other tests use.
func TestUnserializedBootRecorderDoesNotDeadlockWithSerializedFact(t *testing.T) {
	r := heldReadsRig(t, &atomic.Bool{})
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
	if !t.Failed() && !r.recorded86() {
		t.Fatal("the boot did not record #86")
	}
}

func raceBootRecorders(t *testing.T, first string) {
	b := newReplayBoot(t)
	r := b.row(replayRowSpec{name: first + " first", at: phase.Merging, unserialized: true})
	r.runs(t)
	r.pull.open()
	r.pull.arm()
	b.showLinks(r)
	recorders := map[string]func(source, eventID string, fact intake.Fact) bool{
		"start read": func(_, eventID string, fact intake.Fact) bool {
			_, opened := fact.(intake.PullRequestOpened)
			return opened && strings.HasPrefix(eventID, "opened-read:")
		},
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
