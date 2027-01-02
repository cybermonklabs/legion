//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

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
	active    atomic.Int64
	scheduled atomic.Int64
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
		IdleRelease: idleForTest,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = e.Close() })
	if incarnation == uuid.Nil {
		incarnation, err = r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Registration{
			Executor: sessionlog.Executor{ID: e.cfg.ID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
			HostRef:  rigHost, Evidence: EvidenceFenceOnly, RecordDirID: uuid.New(),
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
			if err := r.e.releaseGeneration(r.sid, gen, false); !errors.Is(err, errGenerationBusy) || !strings.Contains(err.Error(), "being tried") {
				t.Fatalf("a release while the close was being tried answered %v; want errGenerationBusy naming the close being tried", err)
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

// A delegated generation is never recorded lost: idle, it is kept with its reaper and its state
// directory. The shared-scope cases above, with the same rig, are the control that an idle check
// would have released it.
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
	before := r.scheduled.Load()
	r.e.releaseUse(r.sid, gen)
	r.declined(t, r.sid, before)
	r.untouched(t, "an idle delegated", gen, dir)
	if lost := r.recorded(t, r.sid).Lost; len(lost) != 0 {
		t.Fatalf("a delegated generation was recorded lost: %v", lost)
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
	const mark = "test: the paused sweep"
	parked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	resume = func() { once.Do(func() { close(release) }) }
	t.Cleanup(resume)
	r.e.removeDir = func(dir string) error {
		if dir != mark {
			return os.RemoveAll(dir)
		}
		close(parked)
		<-release
		return nil
	}
	r.e.generationsMu.Lock()
	r.e.leftovers = map[string]struct{}{mark: {}}
	r.e.generationsMu.Unlock()
	select {
	case <-parked:
	case <-testwait.Context(t).Done():
		t.Fatal("the idle sweep never reached its next tick")
	}
	return resume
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
