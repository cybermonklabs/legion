//go:build linux

package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const idleForTest = 50 * time.Millisecond

type idleRig struct {
	*rig
	active     atomic.Int64
	scheduled  atomic.Int64
	cgroupRoot string
}

func newIdleRig(t *testing.T, wrap func(*pgLog) Log) *idleRig {
	t.Helper()
	log := newTestLog(t)
	work := evalTemp(t)
	r := &idleRig{rig: &rig{t: t, log: log, dir: t.TempDir(), work: work, sid: log.session(t, work), epoch: 1}}
	var l Log = log
	if wrap != nil {
		l = wrap(log)
	}
	r.e = r.openIdle(l, uuid.Nil)
	return r
}

func (r *idleRig) openIdle(log Log, incarnation uuid.UUID) *Executor {
	r.t.Helper()
	e, err := New(Config{
		ID: "executor-test", Dir: r.dir, Toolwrap: toolwrapBin, Resolve: shell, Log: log,
		Start: procgroup.NoReaper, Token: "test", Reaper: reaperBin, TrustReadOnlyUnmapped: true,
		Grace: 500 * time.Millisecond, Poll: 20 * time.Millisecond, Logf: r.t.Logf,
		Activity: func(delta int) {
			r.active.Add(int64(delta))
			if delta > 0 {
				r.scheduled.Add(1)
			}
		},
		IdleRelease: idleForTest, CgroupRoot: r.cgroupRoot,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = e.Close() })
	if incarnation == uuid.Nil {
		incarnation, err = r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Registration{
			Executor: sessionlog.Executor{ID: e.cfg.ID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
			HostRef:  rigHost, Evidence: cmp.Or(r.evidence, EvidenceFenceOnly), RecordDirID: uuid.New(),
		})
		if err != nil {
			r.t.Fatal(err)
		}
	}
	e.BindRegistration(incarnation)
	return e
}

func evalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func (r *idleRig) hold(t *testing.T, sid uuid.UUID) *generation {
	t.Helper()
	gen, err := r.e.openGeneration(testwait.Context(t), r.e.sessionState(sid), sid, 1)
	if err != nil {
		t.Fatalf("open session %s's generation: %v", sid, err)
	}
	return gen
}

func (r *idleRig) stateDir(sid uuid.UUID, gen *generation) string {
	return reaperStateDir(r.dir, sid, uuid.MustParse(r.e.incarnation), gen.number)
}

func (r *idleRig) refused(t *testing.T, sid uuid.UUID, reason string) {
	t.Helper()
	var cause error
	testwait.Eventually(t, "an idle check to refuse the generation and retry it later", func() bool {
		r.e.generationsMu.Lock()
		defer r.e.generationsMu.Unlock()
		entry, held := r.e.idle[sid]
		cause = entry.cause
		return held && !entry.busy && cause != nil
	})
	if !errors.Is(cause, errGenerationBusy) || !strings.Contains(cause.Error(), reason) {
		t.Fatalf("the idle check refused with %v; want errGenerationBusy naming %q", cause, reason)
	}
}

func (r *idleRig) pending(sid uuid.UUID) bool {
	r.e.generationsMu.Lock()
	defer r.e.generationsMu.Unlock()
	_, held := r.e.idle[sid]
	return held
}

func (r *idleRig) declined(t *testing.T, sid uuid.UUID, before int64) {
	t.Helper()
	testwait.Eventually(t, "an idle check to be scheduled and then decline the generation", func() bool {
		return r.scheduled.Load() > before && !r.pending(sid) && r.e.heldState(sid) != nil
	})
}

func (r *idleRig) seedRight(t *testing.T, sid uuid.UUID, gen *generation) (closeRight func()) {
	t.Helper()
	ctx := testwait.Context(t)
	reporter, err := r.e.credential()
	if err != nil {
		t.Fatal(err)
	}
	scope := launchScope{session: sid, incarnation: reporter.Incarnation, generation: gen.number, kind: "helper", instance: gen.cgroupID, call: "test:seeded"}
	request := sessionlog.LaunchRequest{
		AttemptID: scope.attempt(), LaunchKind: "helper", Generation: gen.number,
		CgroupID: gen.cgroupID, LauncherID: scope.launcher(),
	}
	if _, err := r.log.ReserveToolAttempt(ctx, sid, reporter, r.epoch, request); err != nil {
		t.Fatalf("seed a launch right of generation %d: %v", gen.number, err)
	}
	return func() {
		t.Helper()
		if err := r.log.AbortLaunchTicket(ctx, sid, reporter, request.AttemptID, request.LauncherID, "test: the seeded right closes unused"); err != nil {
			t.Fatalf("close the seeded right: %v", err)
		}
	}
}

func reaperAlive(gen *generation) bool {
	return toolwrap.Alive(gen.forker.PID, uint64(gen.forker.StartTicks))
}

func (r *idleRig) recorded(t *testing.T, sid uuid.UUID) sessionlog.ReaperState {
	t.Helper()
	head, err := r.log.Head(testwait.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	return head.Reapers[r.e.cfg.ID+"/"+r.e.incarnation]
}

func (r *idleRig) released(t *testing.T, sid uuid.UUID, gen *generation, dir string) bool {
	t.Helper()
	return !reaperAlive(gen) && !fileExists(dir) && slices.Contains(r.recorded(t, sid).Lost, gen.number)
}

func (r *idleRig) untouched(t *testing.T, what string, gen *generation, dir string) {
	t.Helper()
	if !reaperAlive(gen) || !fileExists(dir) {
		t.Fatalf("%s generation %d lost its reaper or its state directory", what, gen.number)
	}
}

func requestStopOf(t *testing.T, log *pgLog, sid uuid.UUID) int64 {
	t.Helper()
	ev, err := event.New(event.KindStopRequested, event.AuthorGateway, event.StopRequested{
		DeliveryID: "stop:" + sid.String(), Reason: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := log.AppendInput(testwait.Context(t), sid, event.Person("test-owner@example.com"), ev, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// An idle generation in the shared cgroup is released: its reaper ends, the log records the
// generation lost, its state directory goes, and the executor holds nothing for the session and
// reports no activity. The next open takes the next number. While a use holds a generation the
// same probes see nothing, which is the control for the probes.
func TestIdleSharedGenerationsRotateAndLeaveNothingHeld(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	const rotations = 4
	for want := int64(1); want <= rotations; want++ {
		gen := r.hold(t, r.sid)
		if gen.number != want || gen.scope != scopeShared {
			t.Fatalf("opened generation %d in scope %s; want %d in the shared scope", gen.number, gen.scope, want)
		}
		dir := r.stateDir(r.sid, gen)
		r.untouched(t, "a held", gen, dir)
		if r.pending(r.sid) {
			t.Fatalf("generation %d has an idle check scheduled while a use holds it", want)
		}
		r.e.releaseUse(r.sid, gen)
		testwait.Eventually(t, fmt.Sprintf("generation %d to be released", want), func() bool { return r.released(t, r.sid, gen, dir) })
	}
	testwait.Eventually(t, "the executor to hold no state and report no activity", func() bool {
		r.e.generationsMu.Lock()
		defer r.e.generationsMu.Unlock()
		return len(r.e.generations) == 0 && len(r.e.idle) == 0 && r.active.Load() == 0
	})
	if got := r.recorded(t, r.sid); got.Generation != rotations || !slices.Equal(got.Lost, []int64{1, 2, 3, 4}) {
		t.Fatalf("the log records %+v; want generation %d with every generation lost", got, rotations)
	}
}

// The next generation's number is the log's, not this process's. An executor that takes over
// the same incarnation and record directory opens the generation after the last one the log
// recorded lost. Counting from this process's memory would open generation 1, which the log
// refuses as stale.
func TestTheNextGenerationNumberComesFromTheLog(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	for range 2 {
		gen := r.hold(t, r.sid)
		dir := r.stateDir(r.sid, gen)
		r.e.releaseUse(r.sid, gen)
		testwait.Eventually(t, "the generation to be released", func() bool { return r.released(t, r.sid, gen, dir) })
	}
	incarnation := uuid.MustParse(r.e.incarnation)
	_ = r.e.Close()
	r.e = r.openIdle(r.log, incarnation)
	gen := r.hold(t, r.sid)
	if gen.number != 3 {
		t.Fatalf("the executor that took over opened generation %d; want 3, after the two the log records lost", gen.number)
	}
}

// A call's generation is released only once every launch right of the generation is closed. The
// executor closes the call's own right as a handoff before it answers the call, so nothing in the
// test closes that right; a seeded right of the same generation holds the release until it closes.
func TestARunsGenerationIsReleasedOnlyOnceItsLaunchRightsClose(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	ctx := testwait.Context(t)
	r.run("one", "sleep 0.3")
	gen, err := r.e.holdGeneration(ctx, r.sid)
	if err != nil || gen == nil {
		t.Fatalf("hold the running call's generation: %v, %v", gen, err)
	}
	dir := r.stateDir(r.sid, gen)
	if res := r.result("one"); res.Status != event.StatusOK {
		t.Fatalf("the tool did not run: %+v", res)
	}
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, "one"); !slices.Equal(rights, []string{"closed/handoff"}) {
		t.Fatalf("the call's rights are %v; want its consumed right closed as a handoff", rights)
	}
	started, ok := r.log.started(t, r.sid, "one")
	if !ok || started.Generation != 1 {
		t.Fatalf("the call started in %+v; want generation 1", started)
	}
	closeSeeded := r.seedRight(t, r.sid, gen)
	r.e.releaseUse(r.sid, gen)
	r.refused(t, r.sid, "launch rights of generation")
	if !reaperAlive(gen) || len(r.recorded(t, r.sid).Lost) > 0 {
		t.Fatal("the generation was released while a launch right of it was open")
	}
	closeSeeded()
	testwait.Eventually(t, "the generation to be released once its rights closed", func() bool { return r.released(t, r.sid, gen, dir) })
	r.run("two", "true")
	if res := r.result("two"); res.Status != event.StatusOK {
		t.Fatalf("the next call did not run: %+v", res)
	}
	if next, ok := r.log.started(t, r.sid, "two"); !ok || next.Generation != 2 {
		t.Fatalf("the next call started in %+v; want generation 2", next)
	}
}

// A live child of the reaper keeps its generation, whatever the log says.
func TestALiveHelperKeepsItsGeneration(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	ctx := testwait.Context(t)
	gen := r.hold(t, r.sid)
	dir := r.stateDir(r.sid, gen)
	child, err := r.e.LaunchHelper(ctx, Helper{
		Session: r.sid, Epoch: r.epoch, Dir: r.work, ID: "pool:0",
		Argv: []string{"/bin/sh", "-c", "exec sleep 60"}, Env: []string{"PATH=/usr/bin:/bin"}, Stdio: helperStdio(t),
	})
	if err != nil {
		t.Fatalf("LaunchHelper: %v", err)
	}
	t.Cleanup(func() {
		if toolwrap.Alive(child.PID, child.StartTicks) {
			_ = syscall.Kill(child.PID, syscall.SIGKILL)
		}
	})
	if right, err := r.log.LaunchRight(ctx, r.sid, child.Attempt); err != nil || right.State != "closed" || right.ClosedReason != "handoff" {
		t.Fatalf("the helper's right is %+v (%v); want it closed as a handoff by LaunchHelper", right, err)
	}
	r.e.releaseUse(r.sid, gen)
	r.refused(t, r.sid, "live child")
	r.untouched(t, "a helper's", gen, dir)
	if err := syscall.Kill(child.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the generation to be released once its helper ended", func() bool { return r.released(t, r.sid, gen, dir) })
}

// A call's handoff that the log took but whose answer was lost is kept to close again, and the
// kept close holds the call's generation. The follower reads the right closed and sends the
// result. The idle release then drops that kept close before it retires the generation, so no
// close keeps a retired generation in memory. The test holds the generation from before the Run,
// so no idle release can drop the close before the test reads it.
func TestAnIdleReleaseDropsAKeptCloseTheLogAlreadyTook(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	ctx := testwait.Context(t)
	asked := refuseCallHandoffs(r.rig, func(n int32) error {
		if n == 1 {
			return errLostAfterCommit
		}
		return nil
	})
	gen := r.hold(t, r.sid)
	dir := r.stateDir(r.sid, gen)
	r.run("one", "sleep 0.3")
	if res := r.result("one"); res.Status != event.StatusOK {
		t.Fatalf("the tool did not run: %+v", res)
	}
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, "one"); !slices.Equal(rights, []string{"closed/handoff"}) {
		t.Fatalf("the call's rights are %v; want its consumed right closed as a handoff", rights)
	}
	// The control: the lost answer left its close kept, holding the generation.
	testwait.Eventually(t, "the close whose answer was lost to be kept", func() bool { return keptCloses(r.rig) == 1 })
	if n := asked.Load(); n != 1 {
		t.Fatalf("the log was asked for %d handoffs; want the one whose answer was lost", n)
	}
	r.e.releaseUse(r.sid, gen)
	testwait.Eventually(t, "the generation to be released", func() bool { return r.released(t, r.sid, gen, dir) })
	if kept := keptCloses(r.rig); kept != 0 {
		t.Fatalf("the executor still keeps %d closes after it released the generation they held", kept)
	}
}

// A close taken out of the kept set to be tried again holds its generation while the log answers
// it. The log refuses the helper's handoff, so its close is kept. Each subtest then takes that
// close through one entry point, and the log commits the handoff and holds its answer. While it
// is held the right reads closed and nothing is kept, and a release must still be refused. Once
// the answer is lost, the generation is released with no close kept.
func TestAnIdleReleaseWaitsForACloseBeingTried(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		try  func(ctx context.Context, r *idleRig, attempt uuid.UUID)
	}{
		{name: "a_retry_of_the_kept_closes", try: func(ctx context.Context, r *idleRig, _ uuid.UUID) {
			r.e.settleCloses(ctx, r.sid, true)
		}},
		{name: "a_settle_of_the_attempt", try: func(ctx context.Context, r *idleRig, attempt uuid.UUID) {
			_, _ = r.e.settleRight(ctx, r.sid, attempt)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newIdleRig(t, nil)
			ctx := testwait.Context(t)
			answer := make(chan struct{})
			var asked atomic.Int32
			r.log.setFailClose(func(reason, detail string) error {
				if reason != "handoff" || !strings.HasPrefix(detail, "helper ") {
					return nil
				}
				switch asked.Add(1) {
				case 1:
					return errHandoffRefused
				case 2:
					return lostAfterCommitUntil{answer: answer}
				}
				return nil
			})
			gen := r.hold(t, r.sid)
			dir := r.stateDir(r.sid, gen)
			child, err := r.e.LaunchHelper(ctx, Helper{
				Session: r.sid, Epoch: r.epoch, Dir: r.work, ID: "pool:0",
				Argv: []string{"/bin/sh", "-c", "exec sleep 60"}, Env: []string{"PATH=/usr/bin:/bin"}, Stdio: helperStdio(t),
			})
			if err != nil {
				t.Fatalf("LaunchHelper: %v", err)
			}
			if err := syscall.Kill(child.PID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the reaper to hold no live child", func() bool {
				live, err := gen.launcher.Live()
				return err == nil && !live
			})
			if kept := keptCloses(r.rig); kept != 1 {
				t.Fatalf("the executor keeps %d closes after the log refused the helper's handoff; want 1", kept)
			}
			tried := make(chan struct{})
			go func() {
				defer close(tried)
				tc.try(ctx, r, child.Attempt)
			}()
			testwait.Eventually(t, "the log to commit the handoff while its answer is held", func() bool {
				right, err := r.log.LaunchRight(ctx, r.sid, child.Attempt)
				return err == nil && right.State == "closed"
			})
			if kept := keptCloses(r.rig); kept != 0 {
				t.Fatalf("the executor keeps %d closes while one is being tried; want none", kept)
			}
			if err := r.e.releaseGeneration(r.sid, gen, false, false); !errors.Is(err, errGenerationBusy) || !strings.Contains(err.Error(), "being tried") {
				t.Fatalf("a release while the close was being tried answered %v; want errGenerationBusy naming the close being tried", err)
			}
			if err := r.e.releaseGeneration(r.sid, gen, false, true); !errors.Is(err, errGenerationBusy) || !strings.Contains(err.Error(), "being tried") {
				t.Fatalf("a draining release while the close was being tried answered %v; want errGenerationBusy naming the close being tried", err)
			}
			r.e.retireDrained(r.sid, gen)
			if !reaperAlive(gen) || r.e.heldState(r.sid) == nil {
				t.Fatalf("a stop retired generation %d while a close of it was being tried", gen.number)
			}
			close(answer)
			select {
			case <-tried:
			case <-ctx.Done():
				t.Fatal("the close being tried did not return")
			}
			r.e.releaseUse(r.sid, gen)
			testwait.Eventually(t, "the generation to be released", func() bool { return r.released(t, r.sid, gen, dir) })
			if kept := keptCloses(r.rig); kept != 0 {
				t.Fatalf("the executor still keeps %d closes after it released the generation they held", kept)
			}
		})
	}
}

// A panic in a retry after it took the kept closes, here while the log lists the open rights,
// puts every close it had not settled back and ends their counts. Neither the closes nor the
// generation they hold is lost to the panic, and the generation stays releasable once its
// rights close.
func TestAPanicInARetryKeepsItsClosesAndEndsTheirCounts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	log := &panicsListingRights{Log: r.log}
	r.reopenWith(log)
	gen := &generation{number: 1}
	const kept = 2
	for i := range kept {
		r.e.closes.keep(ticketClose{session: r.sid, gen: gen, attempt: uuid.New(), launcher: uuid.New(),
			what: fmt.Sprintf("call panicked-%d", i)})
	}
	log.armed.Store(true)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the log's panic did not reach the retry; this case shows nothing")
			}
		}()
		r.e.retryCloses(testwait.Context(t), r.sid)
	}()
	if n := keptCloses(r); n != kept {
		t.Fatalf("%d closes are kept after the retry panicked; want all %d put back", n, kept)
	}
	r.e.closes.mu.Lock()
	trying := r.e.closes.trying[gen]
	r.e.closes.mu.Unlock()
	if trying != 0 {
		t.Fatalf("%d closes still count as being tried after the retry panicked; want none", trying)
	}
}

type panicsListingRights struct {
	Log
	armed atomic.Bool
}

func (l *panicsListingRights) OpenLaunchTickets(ctx context.Context, sid uuid.UUID, executorID string, incarnation uuid.UUID) ([]sessionlog.OpenTicket, error) {
	if l.armed.CompareAndSwap(true, false) {
		panic("test: the log panics while it lists the open rights")
	}
	return l.Log.OpenLaunchTickets(ctx, sid, executorID, incarnation)
}

type lossRefusingLog struct {
	*pgLog
	refuse atomic.Bool
}

func (l *lossRefusingLog) AppendEvidence(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event) (int64, error) {
	if ev.Kind == event.KindProcessesLost && l.refuse.Load() {
		return 0, errors.New("test: the log refuses the loss")
	}
	return l.pgLog.AppendEvidence(ctx, sid, reporter, ev)
}

type evidenceRefusingLog struct {
	*pgLog
	refuse func(event.ProcessesEnded) error
}

func (l *evidenceRefusingLog) AppendEvidence(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event) (int64, error) {
	if ev.Kind == event.KindProcessesEnded {
		body, err := event.Decode[event.ProcessesEnded](ev.Body)
		if err != nil {
			return 0, err
		}
		if err := l.refuse(body); err != nil {
			return 0, err
		}
	}
	return l.pgLog.AppendEvidence(ctx, sid, reporter, ev)
}

// A reaper that ended before the log recorded its generation lost leaves the loss owed. The next
// generation cannot open until the loss is recorded, and then it opens as the next number.
func TestALossTheLogRefusesIsOwedAndBlocksTheNextGeneration(t *testing.T) {
	t.Parallel()
	refusing := &lossRefusingLog{}
	refusing.refuse.Store(true)
	r := newIdleRig(t, func(p *pgLog) Log {
		refusing.pgLog = p
		return refusing
	})
	ctx := testwait.Context(t)
	gen := r.hold(t, r.sid)
	dir := r.stateDir(r.sid, gen)
	r.e.releaseUse(r.sid, gen)
	testwait.Eventually(t, "the reaper to end with its loss owed", func() bool {
		s := r.e.heldState(r.sid)
		if s == nil {
			return false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.owed && !reaperAlive(gen)
	})
	if lost := r.recorded(t, r.sid).Lost; len(lost) != 0 {
		t.Fatalf("the log records %v lost while it refused every loss", lost)
	}
	if _, err := r.e.OpenGeneration(ctx, r.sid, r.epoch); !errors.Is(err, errLossOwed) {
		t.Fatalf("the next generation opened with its predecessor's loss owed: %v; want errLossOwed", err)
	}
	refusing.refuse.Store(false)
	key, err := r.e.OpenGeneration(ctx, r.sid, r.epoch)
	if err != nil || key.Generation != 2 {
		t.Fatalf("the next generation after the loss was recorded: %+v, %v; want generation 2", key, err)
	}
	if lost := r.recorded(t, r.sid).Lost; !slices.Contains(lost, 1) {
		t.Fatalf("the log records %v lost; want generation 1", lost)
	}
	if fileExists(dir) {
		t.Fatal("the ended reaper's state directory is still there")
	}
}

// After idle releases a stop still owes this incarnation's evidence and the shared scope still
// refuses to give any, so only a fence can settle it, as with no release. An incarnation whose
// generation was released and that holds none is answered as owing, without recreating the
// released reaper's directory. Each release touches only its own reaper: another session's
// generation and the live one stay as they were.
func TestAStopAfterIdleReleasesOwesEvidenceAndTouchesOnlyThoseReapers(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	ctx := testwait.Context(t)
	lostOnly := r.log.session(t, evalTemp(t))
	bystander := r.log.session(t, evalTemp(t))
	kept := r.hold(t, bystander)
	keptDir := r.stateDir(bystander, kept)
	dirs := map[uuid.UUID]string{}
	for _, sid := range []uuid.UUID{r.sid, lostOnly} {
		gen := r.hold(t, sid)
		dirs[sid] = r.stateDir(sid, gen)
		r.e.releaseUse(sid, gen)
		testwait.Eventually(t, "generation 1 to be released", func() bool { return r.released(t, sid, gen, dirs[sid]) })
	}
	live := r.hold(t, r.sid)
	if live.number != 2 {
		t.Fatalf("the generation after the release is %d; want 2", live.number)
	}
	liveDir := r.stateDir(r.sid, live)
	r.untouched(t, "the other session's", kept, keptDir)

	request := requestStopOf(t, r.log, r.sid)
	status, err := r.log.StopStatus(ctx, r.sid)
	if err != nil {
		t.Fatal(err)
	}
	var owed []string
	for _, o := range owedHere(status, r.e.cfg.ID) {
		owed = append(owed, fmt.Sprintf("%s/%d lost=%t", o.Incarnation.Incarnation, o.Generation, o.Lost))
	}
	slices.Sort(owed)
	if want := []string{r.e.incarnation + "/1 lost=true", r.e.incarnation + "/2 lost=false"}; !slices.Equal(owed, want) {
		t.Fatalf("the stop owes %v; want %v: this incarnation's released generation as lost and its live one", owed, want)
	}
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); !errors.Is(err, ErrSharedCgroup) {
		t.Fatalf("EndProcesses answered %v for a shared incarnation with a lost and a live generation; want ErrSharedCgroup", err)
	}
	if err := r.completeStop(t, request); err == nil {
		t.Fatal("the stop completed with no evidence")
	}
	r.e.releaseUse(r.sid, live)
	r.refused(t, r.sid, "a stop is pending")
	r.untouched(t, "a stopping session's", live, liveDir)
	r.untouched(t, "the other session's", kept, keptDir)

	other := requestStopOf(t, r.log, lostOnly)
	outcomes, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: lostOnly, RequestSeq: other})
	if err != nil || len(outcomes) != 1 || outcomes[0].Status != command.OutcomeLost {
		t.Fatalf("EndProcesses for an incarnation whose only generation was released: %+v, %v; want it owing as lost", outcomes, err)
	}
	if fileExists(dirs[lostOnly]) {
		t.Fatal("answering the stop made the released reaper's state directory again")
	}
	r.untouched(t, "the other session's", kept, keptDir)
	r.untouched(t, "the live", live, liveDir)
}

// A delegated generation is never recorded lost. One whose instance the executor cannot read, here
// one with no pinned instance, is refused and retried before the log is asked for a challenge: it
// keeps its reaper and its state directory, and the log records neither a loss nor a drain. The
// delegated drain in TestLostIncarnationRecovery is the control that an idle check drains one it
// can read.
func TestADelegatedGenerationIsKeptWhileIdle(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	gen := r.hold(t, r.sid)
	dir := r.stateDir(r.sid, gen)
	t.Cleanup(func() { _ = endReaper(gen) })
	s := r.e.heldState(r.sid)
	s.mu.Lock()
	gen.scope = scopeDelegated
	s.mu.Unlock()
	r.e.releaseUse(r.sid, gen)
	r.refused(t, r.sid, "pinned no instance")
	r.untouched(t, "an idle delegated", gen, dir)
	if lost := r.recorded(t, r.sid).Lost; len(lost) != 0 {
		t.Fatalf("a delegated generation was recorded lost: %v", lost)
	}
	if drained := r.recorded(t, r.sid).DrainedGeneration; drained != 0 {
		t.Fatalf("a delegated generation the executor could not read was recorded drained: %d", drained)
	}
}

func newDelegatedIdleRig(t *testing.T, root string, wrap func(*pgLog) Log) *idleRig {
	t.Helper()
	base := newRigWithCgroup(t, root)
	_ = base.e.Close()
	r := &idleRig{rig: base, cgroupRoot: base.e.cfg.CgroupRoot}
	r.evidence = EvidenceReaper
	var l Log = r.log
	if wrap != nil {
		l = wrap(r.log)
	}
	r.e = r.openIdle(l, uuid.Nil)
	return r
}

func (r *idleRig) drained(t *testing.T, sid uuid.UUID, gen *generation, dir string) bool {
	t.Helper()
	return !reaperAlive(gen) && !fileExists(dir) && r.e.heldState(sid) == nil &&
		r.recorded(t, sid).DrainedGeneration == gen.number
}

func (r *idleRig) runIdle(t *testing.T, call, command string) *generation {
	t.Helper()
	gen := r.hold(t, r.sid)
	if gen == nil || gen.scope != scopeDelegated || gen.instance == nil {
		t.Fatalf("hold call %s's generation: %+v; want a delegated one with its instance", call, gen)
	}
	r.run(call, command)
	if res := r.result(call); res.Status != event.StatusOK {
		t.Fatalf("call %s did not run: %+v", call, res)
	}
	if started, ok := r.log.started(t, r.sid, call); !ok || started.Generation != gen.number || started.CgroupID != gen.cgroupID {
		t.Fatalf("call %s started as %+v; want generation %d in instance %d", call, started, gen.number, gen.cgroupID)
	}
	return gen
}

func (r *idleRig) releaseRun(t *testing.T, call string, gen *generation) {
	t.Helper()
	if rights := r.log.LaunchTicketsForTest(t, testwait.Context(t), r.sid, call); !slices.Equal(rights, []string{"closed/handoff"}) {
		t.Fatalf("call %s's rights are %v; want its consumed right closed as a handoff", call, rights)
	}
	r.e.releaseUse(r.sid, gen)
}

func idleDelegatedGenerationsDrain(t *testing.T, root string) {
	t.Helper()
	r := newDelegatedIdleRig(t, root, nil)
	first := r.runIdle(t, "one", "sleep 0.3")
	firstDir := r.stateDir(r.sid, first)
	r.releaseRun(t, "one", first)
	testwait.Eventually(t, "generation 1 to drain", func() bool { return r.drained(t, r.sid, first, firstDir) })
	leafRemoved(t, first)

	second := r.hold(t, r.sid)
	t.Cleanup(func() { _ = endReaper(second) })
	if second.number != 2 || second.scope != scopeDelegated || second.instance == nil || second.cgroupID == first.cgroupID {
		t.Fatalf("the generation after the drain is %d in scope %s, instance %d; want 2 in a new delegated instance", second.number, second.scope, second.cgroupID)
	}
	secondDir := r.stateDir(r.sid, second)
	stray := startInCgroup(t, second.instance.Path())
	r.e.releaseUse(r.sid, second)
	r.refused(t, r.sid, "instance still holds a process")
	r.untouched(t, "a populated", second, secondDir)
	if !fileExists(second.instance.Path()) {
		t.Fatalf("generation 2's cgroup leaf %s is gone while a process holds it; only a drained generation's leaf goes", second.instance.Path())
	}
	if again := r.runIdle(t, "two", "true"); again != second {
		t.Fatalf("a call after the refused drain ran in generation %d; want generation 2, neither sealed nor challenged", again.number)
	}
	if err := syscall.Kill(stray, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "generation 2's instance to read empty once the stray ended", func() bool {
		empty, err := second.instance.Empty()
		return err == nil && empty
	})
	r.releaseRun(t, "two", second)
	testwait.Eventually(t, "generation 2 to drain once its instance is empty", func() bool { return r.drained(t, r.sid, second, secondDir) })
	leafRemoved(t, second)

	own := func(b event.ProcessesEnded) string { return b.Incarnation.Incarnation.String() }
	ended := events(t, r.log, r.sid, event.KindProcessesEnded, own, r.e.incarnation)
	if len(ended) != 2 {
		t.Fatalf("the log holds %d processes_ended of this incarnation; want one per drained generation", len(ended))
	}
	for i, gen := range []*generation{first, second} {
		got := ended[i]
		if got.Generation != gen.number || got.CgroupID != gen.cgroupID || got.Scope != string(scopeDelegated) ||
			got.RequestSeq != 0 || got.DrainID == nil {
			t.Fatalf("the evidence for generation %d is %+v; want its instance %d in the delegated scope under an idle challenge", gen.number, got, gen.cgroupID)
		}
	}
	if lost := events(t, r.log, r.sid, event.KindProcessesLost, func(event.ProcessesLost) string { return "" }, ""); len(lost) != 0 {
		t.Fatalf("the log holds %d processes_lost; a delegated generation is drained, never lost", len(lost))
	}
	if got := r.recorded(t, r.sid); len(got.Lost) != 0 || got.DrainedGeneration != 2 {
		t.Fatalf("the log records %+v; want generation 2 drained and nothing lost", got)
	}
	third := r.hold(t, r.sid)
	t.Cleanup(func() { _ = endReaper(third) })
	if third.number != 3 || third.scope != scopeDelegated || third.cgroupID == second.cgroupID {
		t.Fatalf("the generation after two drains is %d in scope %s, instance %d; want 3 in a new delegated instance", third.number, third.scope, third.cgroupID)
	}
}

func leafRemoved(t *testing.T, gen *generation) {
	t.Helper()
	leaf := gen.instance.Path()
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond,
		fmt.Sprintf("drained generation %d's cgroup leaf %s to be removed", gen.number, leaf),
		func() bool { return !fileExists(leaf) })
}

func idleDrainOutlivesItsReaper(t *testing.T, root string) {
	t.Helper()
	var doomed atomic.Pointer[generation]
	r := newDelegatedIdleRig(t, root, func(p *pgLog) Log {
		return &reaperKillingLog{pgLog: p, doomed: &doomed}
	})
	first := r.runIdle(t, "one", "true")
	doomed.Store(first)
	r.releaseRun(t, "one", first)
	testwait.Eventually(t, "generation 1 to be recorded lost once its reaper died after the challenge", func() bool {
		return slices.Contains(r.recorded(t, r.sid).Lost, first.number) && r.e.heldState(r.sid) == nil
	})
	if doomed.Load() != nil {
		t.Fatal("the log never committed an idle challenge; this case shows nothing")
	}
	if reaperAlive(first) {
		t.Fatalf("generation 1's reaper %d is alive; the test killed it after the challenge", first.forker.PID)
	}
	second := r.hold(t, r.sid)
	t.Cleanup(func() { _ = endReaper(second) })
	if second.number != 2 || second.cgroupID == first.cgroupID {
		t.Fatalf("the generation after the lost drain is %d in instance %d; want 2 in a new instance", second.number, second.cgroupID)
	}
}

type reaperKillingLog struct {
	*pgLog
	doomed *atomic.Pointer[generation]
}

func (l *reaperKillingLog) ConfirmIdle(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, number int64) (sessionlog.Drain, error) {
	drain, err := l.pgLog.ConfirmIdle(ctx, sid, reporter, number)
	if gen := l.doomed.Load(); err == nil && gen != nil && gen.number == number && l.doomed.CompareAndSwap(gen, nil) {
		_ = gen.reaper.Process.Kill()
		for deadline := time.Now().Add(5 * time.Second); reaperAlive(gen) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return drain, err
}

func TestADrainedReaperIsTakenForGoneOnlyOnCertainEvidence(t *testing.T) {
	const thisBoot, otherBoot = "8c6f3a0e-3b5d-4e44-9a7c-1d2e3f405162", "1f0e2d3c-4b5a-4968-8776-a5b4c3d2e1f0"
	const noProcess = 1<<22 + 1
	put := func(t *testing.T, path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type proc struct {
		root   string
		forker sessionlog.Forker
	}
	status := func(state string, start int) func(*testing.T, *proc) {
		return func(t *testing.T, p *proc) {
			put(t, filepath.Join(p.root, strconv.Itoa(p.forker.PID), "stat"),
				fmt.Sprintf("%d (legion-toolreap) %s%s %d\n", p.forker.PID, state, strings.Repeat(" 0", 18), start))
		}
	}
	unproven := func(edit func(*testing.T, *proc)) func(*testing.T, *proc) {
		return func(t *testing.T, p *proc) {
			p.forker.PID = noProcess
			edit(t, p)
		}
	}
	bootRead := func(data string) func(*testing.T, *proc) {
		return unproven(func(t *testing.T, p *proc) { put(t, filepath.Join(p.root, "sys", "kernel", "random", "boot_id"), data) })
	}
	remove := func(parts ...string) func(*testing.T, *proc) {
		return func(t *testing.T, p *proc) {
			if err := os.Remove(filepath.Join(append([]string{p.root}, parts...)...)); err != nil {
				t.Fatal(err)
			}
		}
	}
	thread := 0
	if tasks, err := os.ReadDir("/proc/self/task"); err == nil {
		for _, task := range tasks {
			if tid, err := strconv.Atoi(task.Name()); err == nil && tid != os.Getpid() && (thread == 0 || tid < thread) {
				thread = tid
			}
		}
	}
	if thread == 0 {
		t.Fatal("this test process shows no thread but its leader; the thread case shows nothing")
	}
	cases := []struct {
		name        string
		edit        func(*testing.T, *proc)
		gone, known bool
	}{
		{"a_running_reaper_is_not_gone", status("S", 777), false, true},
		{"an_exited_reaper_awaiting_its_parent_is_gone", status("Z", 777), true, true},
		{"a_pid_a_later_process_took_is_gone", status("S", 778), true, true},
		{"a_pid_the_kernel_has_no_process_at_is_gone", unproven(func(*testing.T, *proc) {}), true, true},
		{"a_live_pid_that_proc_hides_stays_pending", func(*testing.T, *proc) {}, false, false},
		{"an_unreadable_status_stays_pending", func(t *testing.T, p *proc) {
			if err := os.MkdirAll(filepath.Join(p.root, strconv.Itoa(p.forker.PID), "stat"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"a_partial_status_stays_pending", func(t *testing.T, p *proc) {
			put(t, filepath.Join(p.root, strconv.Itoa(p.forker.PID), "stat"), fmt.Sprintf("%d (legion-toolreap) S 1", p.forker.PID))
		}, false, false},
		{"a_pid_the_kernel_refuses_to_open_stays_pending", func(t *testing.T, p *proc) {
			p.forker.PID = thread
			status("S", 778)(t, p)
		}, false, false},
		{"an_unconfirmed_proc_numbering_stays_pending", func(t *testing.T, p *proc) {
			status("S", 778)(t, p)
			remove("self", "fdinfo")(t, p)
			if err := os.Mkdir(filepath.Join(p.root, "self", "fdinfo"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"a_blank_boot_read_stays_pending", bootRead(""), false, false},
		{"a_truncated_boot_read_stays_pending", bootRead(thisBoot[:13]), false, false},
		{"a_boot_read_that_names_no_boot_stays_pending", bootRead("boot-a\n"), false, false},
		{"an_unreadable_boot_stays_pending", unproven(remove("sys", "kernel", "random", "boot_id")), false, false},
		{"a_reaper_recorded_under_another_boot_stays_pending", unproven(func(_ *testing.T, p *proc) { p.forker.BootID = otherBoot }), false, false},
		{"a_recorded_boot_that_names_no_boot_stays_pending", unproven(func(_ *testing.T, p *proc) { p.forker.BootID = "boot-a" }), false, false},
		{"another_pid_namespace_stays_pending", unproven(func(_ *testing.T, p *proc) { p.forker.PIDNamespace++ }), false, false},
		{"an_unreadable_pid_namespace_stays_pending", unproven(remove("self", "ns", "pid")), false, false},
		{"an_identity_without_its_start_stays_pending", unproven(func(_ *testing.T, p *proc) { p.forker.StartTicks = 0 }), false, false},
		{"an_identity_without_its_namespace_stays_pending", unproven(func(_ *testing.T, p *proc) { p.forker.PIDNamespace = 0 }), false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := proc{root: t.TempDir()}
			put(t, filepath.Join(p.root, "sys", "kernel", "random", "boot_id"), thisBoot+"\n")
			put(t, filepath.Join(p.root, "self", "ns", "pid"), "")
			if err := os.Symlink("/proc/self/fdinfo", filepath.Join(p.root, "self", "fdinfo")); err != nil {
				t.Fatal(err)
			}
			var ns unix.Stat_t
			if err := unix.Stat(filepath.Join(p.root, "self", "ns", "pid"), &ns); err != nil {
				t.Fatal(err)
			}
			p.forker = sessionlog.Forker{PID: os.Getpid(), StartTicks: 777, BootID: thisBoot, PIDNamespace: ns.Ino}
			tc.edit(t, &p)
			gone, err := forkerGone(p.root, p.forker)
			if gone != tc.gone || (err == nil) != tc.known {
				t.Fatalf("forkerGone = %v, %v; want gone %v with the evidence known %v", gone, err, tc.gone, tc.known)
			}
		})
	}
}

func TestAStartedReaperIsGoneOnlyOnceItsExitIsWaitable(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "read line; exit 0")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	gen := &generation{reaper: cmd, forker: sessionlog.Forker{PID: cmd.Process.Pid}}
	if gone, err := reaperExited(gen); gone || err != nil {
		t.Fatalf("a running reaper reads gone %v (%v); want running", gone, err)
	}
	named := &generation{reaper: cmd, forker: sessionlog.Forker{PID: cmd.Process.Pid + 1}}
	if gone, err := reaperExited(named); gone || err == nil {
		t.Fatalf("a reaper the log names by another pid reads gone %v (%v); want its exit unknown", gone, err)
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the started reaper's exit to be waitable", func() bool {
		gone, err := reaperExited(gen)
		return gone && err == nil
	})
	if !gen.markCollected() {
		t.Fatal("the reaper was marked collected before its parent collected it")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the exit check collected the reaper itself: %v", err)
	}
	asked := 0
	reused := func(int) (bool, error) {
		asked++
		return true, nil
	}
	if gone, err := gen.childExited(reused); gone || err == nil || asked != 0 {
		t.Fatalf("a collected reaper reads gone %v (%v) after %d waits on its pid; want its exit unknown with no wait on a pid another process may hold", gone, err, asked)
	}
}

type refusedIdleAnswer struct {
	*idleRig
	first     *generation
	challenge uuid.UUID
	proceed   func()
}

func newRefusedIdleAnswer(t *testing.T, root string) *refusedIdleAnswer {
	t.Helper()
	return newRefusedIdleAnswerThen(t, root, nil)
}

func newRefusedIdleAnswerThen(t *testing.T, root string, later func() error) *refusedIdleAnswer {
	t.Helper()
	var refused atomic.Bool
	failing, held := make(chan uuid.UUID, 1), make(chan struct{})
	r := newDelegatedIdleRig(t, root, func(p *pgLog) Log {
		return &evidenceRefusingLog{pgLog: p, refuse: func(body event.ProcessesEnded) error {
			switch {
			case body.RequestSeq != 0 || body.DrainID == nil:
				return nil
			case refused.CompareAndSwap(false, true):
				failing <- *body.DrainID
				<-held
				return errors.New("test: the log refuses the first idle answer")
			case later != nil:
				return later()
			default:
				return nil
			}
		}}
	})
	var once sync.Once
	a := &refusedIdleAnswer{idleRig: r, proceed: func() { once.Do(func() { close(held) }) }}
	t.Cleanup(a.proceed)

	a.first = r.hold(t, r.sid)
	t.Cleanup(func() { _ = endReaper(a.first) })
	if a.first.scope != scopeDelegated || a.first.instance == nil {
		t.Fatalf("the held generation is %+v; want a delegated one with its instance", a.first)
	}
	r.e.releaseUse(r.sid, a.first)
	a.challenge = testwait.Receive(t, "the first idle answer of generation 1 to reach the log", failing)
	return a
}

func (a *refusedIdleAnswer) startCall(t *testing.T, call string) <-chan error {
	t.Helper()
	cmd := a.command(call, shellArgs{Command: "true"})
	head, err := a.log.Head(testwait.Context(t), a.sid)
	if err != nil {
		t.Fatal(err)
	}
	if head.OpenTurn == 0 && len(head.OpenCalls) == 0 {
		t.Fatalf("call %s's plan left no turn or call open; the log-based idle check must have a reason to refuse", call)
	}
	ran := make(chan error, 1)
	go func() { ran <- a.e.Run(testwait.Context(t), cmd) }()
	return ran
}

func (a *refusedIdleAnswer) ranNext(t *testing.T, call string, ran <-chan error, why string) {
	t.Helper()
	if err := testwait.ReceiveWithin(t, 10*time.Second, "call "+call+"'s run", why, ran); err != nil {
		t.Fatalf("run call %s: %v", call, err)
	}
	if res := a.result(call); res.Status != event.StatusOK {
		t.Fatalf("call %s did not run: %+v", call, res)
	}
	if next, err := a.e.holdGeneration(testwait.Context(t), a.sid); err == nil && next != nil {
		t.Cleanup(func() { _ = endReaper(next) })
	}
	if started, ok := a.log.started(t, a.sid, call); !ok || started.Generation != a.first.number+1 {
		t.Fatalf("call %s started as %+v; want generation %d, after generation %d drained", call, started, a.first.number+1, a.first.number)
	}
}

func (a *refusedIdleAnswer) answeredOnce(t *testing.T) {
	t.Helper()
	if got := a.recorded(t, a.sid); got.DrainedGeneration < a.first.number || len(got.Lost) != 0 {
		t.Fatalf("the log records %+v; want generation %d drained and nothing lost", got, a.first.number)
	}
	key := func(b event.ProcessesEnded) string {
		return fmt.Sprintf("%s/%d", b.Incarnation.Incarnation, b.Generation)
	}
	ended := events(t, a.log, a.sid, event.KindProcessesEnded, key, fmt.Sprintf("%s/%d", a.e.incarnation, a.first.number))
	if len(ended) != 1 || ended[0].RequestSeq != 0 || ended[0].DrainID == nil || *ended[0].DrainID != a.challenge {
		t.Fatalf("the log holds the evidence %+v for generation %d; want one idle answer to the refused challenge %s", ended, a.first.number, a.challenge)
	}
	if reaperAlive(a.first) {
		t.Fatalf("generation %d kept its reaper after its drain", a.first.number)
	}
}

func failedIdleAnswerIsRetriedWhileACallWaits(t *testing.T, root string) {
	t.Helper()
	a := newRefusedIdleAnswer(t, root)
	ran := a.startCall(t, "two")
	a.proceed()
	a.ranNext(t, "two", ran, "the call waited on the failed idle drain for ever")
	a.answeredOnce(t)
	leafRemoved(t, a.first)
}

func sweepRetryFinishesARefusedIdleAnswer(t *testing.T, root string) {
	t.Helper()
	a := newRefusedIdleAnswer(t, root)
	ctx := testwait.Context(t)
	turn, err := event.New(event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	turn.Epoch = a.epoch
	if _, err := a.log.Write(ctx, a.sid, a.epoch, turn); err != nil {
		t.Fatal(err)
	}
	openTurn := func() int {
		head, err := a.log.Head(ctx, a.sid)
		if err != nil {
			t.Fatal(err)
		}
		return head.OpenTurn
	}
	if got := openTurn(); got != 1 {
		t.Fatalf("the log's open turn is %d; want turn 1 open, so the log-based idle check refuses", got)
	}
	a.proceed()
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the idle sweep's retry to finish generation 1's drain while turn 1 is open", func() bool {
		return a.e.heldState(a.sid) == nil && a.recorded(t, a.sid).DrainedGeneration == a.first.number
	})
	a.answeredOnce(t)
	leafRemoved(t, a.first)
	if got := openTurn(); got != 1 {
		t.Fatalf("the log's open turn is %d after the drain; want turn 1 still open, as it was for every retry", got)
	}
}

func waitingCallFinishesARefusedIdleAnswer(t *testing.T, root string) {
	t.Helper()
	a := newRefusedIdleAnswer(t, root)
	parked, resume := a.armSweepPause(t)
	a.proceed()
	testwait.Receive(t, "the idle sweep to park after the refused answer", parked)
	ran := a.startCall(t, "two")
	a.ranNext(t, "two", ran, "with the idle sweep parked, only the waiting call can finish the drain")
	a.answeredOnce(t)
	resume()
	leafRemoved(t, a.first)
}

func sweepFinishesADrainACancelledCallFailed(t *testing.T, root string) {
	t.Helper()
	var second atomic.Bool
	reached, refuse := make(chan struct{}), make(chan struct{})
	var once sync.Once
	refuseNow := func() { once.Do(func() { close(refuse) }) }
	a := newRefusedIdleAnswerThen(t, root, func() error {
		if !second.CompareAndSwap(false, true) {
			return nil
		}
		close(reached)
		<-refuse
		return errors.New("test: the log refuses the waiting call's idle answer")
	})
	t.Cleanup(refuseNow)
	dir := a.stateDir(a.sid, a.first)
	parked, resume := a.armSweepPause(t)
	a.proceed()
	testwait.Receive(t, "the idle sweep to park after the refused answer", parked)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	opened := make(chan error, 1)
	go func() {
		_, err := a.e.openGeneration(ctx, a.e.sessionState(a.sid), a.sid, a.epoch)
		opened <- err
	}()
	testwait.Receive(t, "the waiting call's own idle answer to reach the log", reached)
	if !a.pending(a.sid) {
		t.Fatal("the draining generation has no idle entry while the waiting call answers; the sweep has no entry to drop")
	}
	resume()
	testwait.Eventually(t, "the idle sweep to find the waiting call's drain and drop its entry", func() bool { return !a.pending(a.sid) })
	cancel()
	refuseNow()
	if err := testwait.Receive(t, "the cancelled call to give up its wait", opened); !errors.Is(err, context.Canceled) {
		t.Fatalf("the waiting call answered %v; want its cancellation", err)
	}
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond,
		"the idle sweep to finish generation 1's drain after the waiting call's answer failed and the call gave up",
		func() bool { return a.drained(t, a.sid, a.first, dir) })
	a.answeredOnce(t)
	leafRemoved(t, a.first)
}

func sealedGenerationIsHiddenAfterAFailedStopReport(t *testing.T, root string) {
	t.Helper()
	var refusing atomic.Bool
	refusing.Store(true)
	r := newDelegatedIdleRig(t, root, func(p *pgLog) Log {
		return &evidenceRefusingLog{pgLog: p, refuse: func(body event.ProcessesEnded) error {
			if body.RequestSeq != 0 && refusing.Load() {
				return errors.New("test: the log refuses the stop's report")
			}
			return nil
		}}
	})
	ctx := testwait.Context(t)
	first := r.hold(t, r.sid)
	t.Cleanup(func() { _ = endReaper(first) })
	if got := r.e.currentGeneration(r.sid); got != first {
		t.Fatalf("before the stop the session's generation is %+v; want the held generation %d", got, first.number)
	}

	request := r.requestStop(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); err == nil {
		t.Fatal("EndProcesses answered no error; the log refused the stop's report")
	}
	if got := r.e.currentGeneration(r.sid); got != nil {
		t.Fatalf("after a failed stop report the session's generation is %d; a sealed generation is never handed out", got.number)
	}
	if _, err := r.e.HelperGeneration(r.sid); !errors.Is(err, ErrNoHelperGeneration) {
		t.Fatalf("a helper lookup after a failed stop report answered %v; want ErrNoHelperGeneration", err)
	}
	if held, err := r.e.holdGeneration(ctx, r.sid); err != nil || held != nil {
		t.Fatalf("a hold after a failed stop report took %+v, %v; want no generation", held, err)
	}

	r.e.releaseUse(r.sid, first)
	refusing.Store(false)
	r.endStop(t, request)
	if reaperAlive(first) {
		t.Fatalf("generation %d kept its reaper after the stop drained it", first.number)
	}
	leafRemoved(t, first)
	r.drainedNotLost(t, r.e.incarnation, first.number)
	next := r.runIdle(t, "two", "true")
	t.Cleanup(func() { _ = endReaper(next) })
	if next.number != first.number+1 || next.cgroupID == first.cgroupID {
		t.Fatalf("the call after the stop ran in generation %d, instance %d; want generation %d in a new instance", next.number, next.cgroupID, first.number+1)
	}
}

func (r *rig) ranTrue(t *testing.T, call string) *generation {
	t.Helper()
	r.run(call, `true`)
	if res := r.result(call); res.Status != event.StatusOK {
		t.Fatalf("call %s did not run: %+v", call, res)
	}
	gen := r.e.currentGeneration(r.sid)
	if gen == nil || gen.scope != scopeDelegated || gen.instance == nil || gen.reaper == nil {
		t.Fatalf("call %s ran in generation %+v; want a delegated one with its instance and its own reaper", call, gen)
	}
	t.Cleanup(func() { _ = endReaper(gen) })
	started, ok := r.log.started(t, r.sid, call)
	if !ok || started.ExecutorIncarnation != r.e.incarnation || started.Generation != gen.number || started.CgroupID != gen.cgroupID {
		t.Fatalf("call %s started as %+v; want generation %d of incarnation %s in instance %d", call, started, gen.number, r.e.incarnation, gen.cgroupID)
	}
	return gen
}

func (r *rig) endStop(t *testing.T, request int64) {
	t.Helper()
	outcomes, err := r.e.EndProcesses(testwait.Context(t), command.EndProcesses{Session: r.sid, RequestSeq: request})
	if err != nil || len(outcomes) != 1 || outcomes[0].Status != command.OutcomeEnded {
		t.Fatalf("EndProcesses answered %+v, %v; want this incarnation ended", outcomes, err)
	}
	if err := r.completeStop(t, request); err != nil {
		t.Fatalf("the stop did not complete on the evidence the executor appended: %v", err)
	}
}

func (r *rig) reaperRecord(t *testing.T, incarnation string) sessionlog.ReaperState {
	t.Helper()
	head, err := r.log.Head(testwait.Context(t), r.sid)
	if err != nil {
		t.Fatal(err)
	}
	return head.Reapers[r.e.cfg.ID+"/"+incarnation]
}

func (r *rig) drainedNotLost(t *testing.T, incarnation string, number int64) {
	t.Helper()
	if got := r.reaperRecord(t, incarnation); got.DrainedGeneration != number || len(got.Lost) != 0 {
		t.Fatalf("the log records %+v for incarnation %s; want generation %d drained and nothing lost", got, incarnation, number)
	}
	own := func(b event.ProcessesLost) string { return b.Incarnation.Incarnation.String() }
	if lost := events(t, r.log, r.sid, event.KindProcessesLost, own, incarnation); len(lost) != 0 {
		t.Fatalf("the log holds %+v for incarnation %s; a drained generation is never lost", lost, incarnation)
	}
}

func (r *rig) awaiting(t *testing.T, incarnation string) []sessionlog.EvidenceWait {
	t.Helper()
	status, err := r.log.StopStatus(testwait.Context(t), r.sid)
	if err != nil {
		t.Fatal(err)
	}
	var owed []sessionlog.EvidenceWait
	for _, wait := range status.AwaitingEvidence {
		if wait.Incarnation.Incarnation.String() == incarnation {
			owed = append(owed, wait)
		}
	}
	return owed
}

func stopDrainsTheHeldGeneration(t *testing.T, root string) {
	t.Helper()
	r := newRigWithCgroup(t, root)
	first := r.ranTrue(t, "one")
	firstDir := reaperStateDir(r.dir, r.sid, uuid.MustParse(r.e.incarnation), first.number)
	r.endStop(t, r.requestStop(t))
	if reaperAlive(first) || fileExists(firstDir) {
		t.Fatalf("generation %d kept its reaper or its state directory after the stop drained it", first.number)
	}
	next := r.ranTrue(t, "two")
	if next.number != first.number+1 || next.cgroupID == first.cgroupID {
		t.Fatalf("the call after the stop ran in generation %d, instance %d; want generation %d in a new instance", next.number, next.cgroupID, first.number+1)
	}
	r.drainedNotLost(t, r.e.incarnation, first.number)
}

func droppedStateReadsTheDrain(t *testing.T, root string) {
	t.Helper()
	r := newRigWithCgroup(t, root)
	first := r.ranTrue(t, "one")
	held, err := r.e.holdGeneration(testwait.Context(t), r.sid)
	if err != nil || held != first {
		t.Fatalf("hold call one's generation: %+v, %v; want generation %d", held, err, first.number)
	}
	r.endStop(t, r.requestStop(t))
	s := r.e.heldState(r.sid)
	if s == nil {
		t.Fatal("the stop's drain dropped the session's state; it keeps the state with no generation")
	}
	s.mu.Lock()
	kept, uses, dead := s.gen, s.uses, s.dead
	r.e.dropStateLocked(r.sid, s)
	s.mu.Unlock()
	if dead || kept != nil || uses != 0 {
		t.Fatalf("after the stop drained generation %d the state holds %+v with %d uses (dead %v); want no generation and no use", first.number, kept, uses, dead)
	}
	next := r.generation()
	t.Cleanup(func() { _ = endReaper(next) })
	if next.number != first.number+1 || next.cgroupID == first.cgroupID {
		t.Fatalf("a fresh state opened generation %d in instance %d; want generation %d in a new instance", next.number, next.cgroupID, first.number+1)
	}
	r.e.releaseUse(r.sid, held)
	fresh := r.e.heldState(r.sid)
	fresh.mu.Lock()
	uses = fresh.uses
	fresh.mu.Unlock()
	if uses != 1 {
		t.Fatalf("a late release of the drained generation left the next one with %d uses; want its own one", uses)
	}
	r.drainedNotLost(t, r.e.incarnation, first.number)
}

func restartAfterAStopKeepsTheEarlierDebt(t *testing.T, root string) {
	t.Helper()
	r := newRigWithCgroup(t, root)
	subtree := r.e.cfg.CgroupRoot
	earlier := r.e.incarnation
	first := r.ranTrue(t, "one")
	r.endStop(t, r.requestStop(t))
	owing := r.ranTrue(t, "two")
	if owing.number != first.number+1 {
		t.Fatalf("the call after the stop ran in generation %d; want %d", owing.number, first.number+1)
	}
	_ = r.e.Close()
	record := r.reaperRecord(t, earlier)
	owed := r.awaiting(t, earlier)
	if record.Generation != owing.number || record.DrainedGeneration != first.number || len(record.Lost) != 0 ||
		len(owed) != 1 || owed[0].Generation != owing.number || owed[0].Lost {
		t.Fatalf("the earlier incarnation is recorded as %+v and owes %+v; want generation %d owing, %d drained, nothing lost",
			record, owed, owing.number, first.number)
	}

	r.e = r.open()
	r.e.cfg.CgroupRoot = subtree
	if r.e.incarnation == earlier {
		t.Fatalf("the replacement registered the earlier incarnation %s again", earlier)
	}
	if replacement := r.ranTrue(t, "three"); replacement.number != 1 {
		t.Fatalf("the replacement's first call ran in generation %d; want 1 under its own incarnation", replacement.number)
	}
	if after := r.reaperRecord(t, earlier); !reflect.DeepEqual(after, record) {
		t.Fatalf("the replacement's call changed the earlier incarnation's record from %+v to %+v", record, after)
	}
	if after := r.awaiting(t, earlier); !slices.Equal(after, owed) {
		t.Fatalf("the replacement's call changed what the earlier incarnation owes from %+v to %+v", owed, after)
	}
}

// quietLog hides the session log's notice feed from the executor, so that no notice moves an
// idle entry while a test drives its checks by hand.
type quietLog struct {
	Log
}

func quietFeed(p *pgLog) Log { return quietLog{Log: p} }

// takeDue marks the session's entry as taken by the sweep, as dueIdle does, and answers the work
// the sweep would hand to a check.
func (r *idleRig) takeDue(t *testing.T, sid uuid.UUID) idleWork {
	t.Helper()
	r.e.generationsMu.Lock()
	defer r.e.generationsMu.Unlock()
	entry, held := r.e.idle[sid]
	if !held {
		t.Fatalf("session %s has no idle entry to take", sid)
	}
	entry.busy = true
	r.e.idle[sid] = entry
	return idleWork{session: sid, due: entry.due}
}

// pauseSweep holds the idle sweep at the start of its next tick, before it takes any due entry,
// until resume is called. It parks the sweep in its retry of leftover state directories.
func (r *idleRig) pauseSweep(t *testing.T) (resume func()) {
	t.Helper()
	parked, resume := r.armSweepPause(t)
	select {
	case <-parked:
	case <-testwait.Context(t).Done():
		t.Fatal("the idle sweep never reached its next tick")
	}
	return resume
}

func (r *idleRig) armSweepPause(t *testing.T) (parked <-chan struct{}, resume func()) {
	t.Helper()
	const mark = "test: the paused sweep"
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	resume = func() { once.Do(func() { close(release) }) }
	t.Cleanup(resume)
	r.e.removeDir = func(dir string) error {
		if dir != mark {
			return os.RemoveAll(dir)
		}
		close(reached)
		<-release
		return nil
	}
	r.e.generationsMu.Lock()
	r.e.leftovers = map[string]leftoverKind{mark: leftoverTree}
	r.e.generationsMu.Unlock()
	return reached, resume
}

// A check acts only on the entry it was taken for. A use taken and released after the sweep took
// the entry replaces it, and the old check leaves the generation to the new entry's deadline.
// Control: a check taken for the new entry releases the same generation.
func TestAQueuedCheckLeavesAReplacedEntryAlone(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, quietFeed)
	gen := r.hold(t, r.sid)
	dir := r.stateDir(r.sid, gen)
	t.Cleanup(func() { _ = endReaper(gen) })
	s := r.e.heldState(r.sid)
	due := time.Now()
	r.e.generationsMu.Lock()
	r.e.idle[r.sid] = idleEntry{due: due, busy: true}
	r.e.generationsMu.Unlock()
	s.mu.Lock()
	s.uses--
	r.e.scheduleIdle(r.sid, time.Hour, true)
	s.mu.Unlock()

	r.e.idleCheck(idleWork{session: r.sid, due: due})
	r.untouched(t, "a generation whose entry was replaced", gen, dir)
	if held := r.e.currentGeneration(r.sid); held != gen || !r.pending(r.sid) {
		t.Fatalf("the session holds %+v with an entry pending %t; want generation %d kept and pending", held, r.pending(r.sid), gen.number)
	}

	r.e.idleCheck(r.takeDue(t, r.sid))
	if !r.released(t, r.sid, gen, dir) {
		t.Fatal("a check taken for the current entry did not release the idle generation")
	}
}

// A notice that arrives while a check is running is kept: the check's retry comes at the idle
// interval and counts as activity, as the notice would have made it, not as an inactive back-off.
func TestANoticeDuringACheckKeepsItsRetryActive(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, quietFeed)
	gen := r.hold(t, r.sid)
	dir := r.stateDir(r.sid, gen)
	closeSeeded := r.seedRight(t, r.sid, gen)
	s := r.e.heldState(r.sid)
	s.mu.Lock()
	s.uses--
	s.mu.Unlock()
	due := time.Now()
	r.e.generationsMu.Lock()
	r.e.idle[r.sid] = idleEntry{due: due, wait: idleRetryCap, busy: true}
	r.e.generationsMu.Unlock()
	before := r.scheduled.Load()
	resume := r.pauseSweep(t)

	r.e.nudgeIdle(r.sid)
	r.e.idleCheck(idleWork{session: r.sid, due: due})
	r.e.generationsMu.Lock()
	entry, held := r.e.idle[r.sid]
	r.e.generationsMu.Unlock()
	if !held || entry.busy || !entry.active || entry.wait != idleForTest || r.scheduled.Load() != before+1 {
		t.Fatalf("after a notice during the check the entry is %+v (held %t, %d schedules); want an active retry after %s, scheduled once",
			entry, held, r.scheduled.Load()-before, idleForTest)
	}
	if !errors.Is(entry.cause, errGenerationBusy) || !strings.Contains(entry.cause.Error(), "launch rights of generation") {
		t.Fatalf("the check refused with %v; want the seeded launch right", entry.cause)
	}
	resume()
	closeSeeded()
	testwait.Eventually(t, "the generation to be released once its right closed", func() bool { return r.released(t, r.sid, gen, dir) })
}

// A state directory whose removal fails is removed on a later sweep rather than left behind. The
// retry removes only that generation's state. The session's reaper working directory goes with
// the generation, and once the next generation has opened it is that generation's: a retry that
// runs after the next reaper started leaves it, and the reaper, in place.
func TestAStateDirectoryThatCouldNotBeRemovedIsRetried(t *testing.T) {
	t.Parallel()
	r := newIdleRig(t, nil)
	var failed atomic.Bool
	opened := make(chan struct{})
	var openOnce sync.Once
	open := func() { openOnce.Do(func() { close(opened) }) }
	t.Cleanup(open)
	r.e.removeDir = func(dir string) error {
		if failed.CompareAndSwap(false, true) {
			return errors.New("test: the first removal fails")
		}
		<-opened
		return os.RemoveAll(dir)
	}
	gen := r.hold(t, r.sid)
	dir, work := r.stateDir(r.sid, gen), reaperDir(r.dir, r.sid)
	r.e.releaseUse(r.sid, gen)
	testwait.Eventually(t, "the first removal of the state directory to fail", failed.Load)
	testwait.Eventually(t, "the generation to be recorded lost with its working directory removed", func() bool {
		return !reaperAlive(gen) && !fileExists(work) && slices.Contains(r.recorded(t, r.sid).Lost, gen.number)
	})
	if !fileExists(dir) {
		t.Fatal("the state directory whose removal failed is gone before any retry")
	}

	next := r.hold(t, r.sid)
	t.Cleanup(func() { _ = endReaper(next) })
	open()
	testwait.Eventually(t, "the state directory to be removed on a retry", func() bool { return !fileExists(dir) })
	testwait.Eventually(t, "the retry to finish", func() bool {
		r.e.generationsMu.Lock()
		defer r.e.generationsMu.Unlock()
		return len(r.e.leftovers) == 0
	})
	if next.number != gen.number+1 || !reaperAlive(next) || !fileExists(work) || !fileExists(r.stateDir(r.sid, next)) {
		t.Fatalf("after the retry generation %d (want %d) has a live reaper %t, working directory %t and state %t",
			next.number, gen.number+1, reaperAlive(next), fileExists(work), fileExists(r.stateDir(r.sid, next)))
	}
}

// A generation's cgroup directory whose rmdir failed is retried by an rmdir of that directory
// alone, never by a recursive removal, which would also remove every cgroup below it. A child
// directory stands for such a cgroup: while it is there, each retry leaves it and the directory in
// place and keeps the directory queued; once it is gone, a retry removes the directory and ends
// its retries, and the root above it stays.
func TestACgroupDirectoryIsRetriedOnlyByAnRmdirOfItself(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	root := t.TempDir()
	r.e.cfg.CgroupRoot = root
	reporter, err := r.e.credential()
	if err != nil {
		t.Fatal(err)
	}
	const number = 1
	dir := generationCgroup(root, r.sid, reporter.Incarnation, number)
	below := filepath.Join(dir, "below")
	if err := os.MkdirAll(below, 0o755); err != nil {
		t.Fatal(err)
	}
	queued := func() (leftoverKind, bool) {
		r.e.generationsMu.Lock()
		defer r.e.generationsMu.Unlock()
		kind, held := r.e.leftovers[dir]
		return kind, held
	}

	r.e.removeGenerationCgroup(r.sid, number)
	if kind, held := queued(); !held || kind != leftoverCgroup || !fileExists(below) {
		t.Fatalf("after its rmdir failed the directory is queued %t as kind %d, with the child kept %t; want it queued as a cgroup and the child kept",
			held, kind, fileExists(below))
	}
	for range 2 {
		r.e.retryLeftovers()
		if _, held := queued(); !held || !fileExists(below) {
			t.Fatalf("a retry of %s kept the child %t and the directory queued %t; want both, as an rmdir of a directory with a child fails",
				dir, fileExists(below), held)
		}
	}
	if err := os.Remove(below); err != nil {
		t.Fatal(err)
	}
	r.e.retryLeftovers()
	if _, held := queued(); held || fileExists(dir) || !fileExists(root) {
		t.Fatalf("once empty the directory is kept %t and queued %t, and the root kept %t; want the directory removed and no longer queued, and the root kept",
			fileExists(dir), held, fileExists(root))
	}
}
