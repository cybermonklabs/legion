//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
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
	active atomic.Int64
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
		Activity: func(delta int) { r.active.Add(int64(delta)) }, IdleRelease: idleForTest,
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

func (r *idleRig) declined(t *testing.T, sid uuid.UUID) {
	t.Helper()
	if !r.pending(sid) {
		t.Fatal("releasing the last use scheduled no idle check")
	}
	testwait.Eventually(t, "an idle check to decline the generation", func() bool {
		return !r.pending(sid) && r.e.heldState(sid) != nil
	})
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

func (r *idleRig) closeRight(t *testing.T, sid uuid.UUID, gen *generation, kind, call string, child sessionlog.Forker) {
	t.Helper()
	ctx := testwait.Context(t)
	reporter, err := r.e.credential()
	if err != nil {
		t.Fatal(err)
	}
	open, err := r.log.OpenGenerationTickets(ctx, sid, reporter.Incarnation, gen.number)
	if err != nil {
		t.Fatal(err)
	}
	if open == 0 {
		return
	}
	scope := launchScope{session: sid, incarnation: reporter.Incarnation, generation: gen.number, kind: kind, instance: gen.cgroupID, call: call}
	if err := r.log.HandoffLaunchTicket(ctx, sid, reporter, scope.attempt(), scope.launcher(),
		"test: the handoff the executor makes once the reaper reports the child", child); err != nil {
		t.Fatalf("close the %s right of %s: %v", kind, call, err)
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
// executor does not yet close a consumed call right; the test closes it as that handoff will, and
// only while it is still open, so the case holds once the executor closes it itself.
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
	started, ok := r.log.started(t, r.sid, "one")
	if !ok || started.Generation != 1 {
		t.Fatalf("the call started in %+v; want generation 1", started)
	}
	reporter, err := r.e.credential()
	if err != nil {
		t.Fatal(err)
	}
	open, err := r.log.OpenGenerationTickets(ctx, r.sid, reporter.Incarnation, gen.number)
	if err != nil {
		t.Fatal(err)
	}
	r.e.releaseUse(r.sid, gen)
	if open > 0 {
		r.refused(t, r.sid, "launch rights of generation")
		if !reaperAlive(gen) || len(r.recorded(t, r.sid).Lost) > 0 {
			t.Fatal("the generation was released while its call's launch right was open")
		}
		r.closeRight(t, r.sid, gen, "call", "one", sessionlog.Forker{PID: started.PID})
	}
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
	r.closeRight(t, r.sid, gen, "helper", "helper:pool:0", sessionlog.Forker{PID: child.PID, StartTicks: int64(child.StartTicks)})
	r.e.releaseUse(r.sid, gen)
	r.refused(t, r.sid, "live child")
	r.untouched(t, "a helper's", gen, dir)
	if err := syscall.Kill(child.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the generation to be released once its helper ended", func() bool { return r.released(t, r.sid, gen, dir) })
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
	owed := owedHere(status, r.e.cfg.ID)
	if len(owed) != 1 || owed[0].Incarnation.Incarnation.String() != r.e.incarnation || !owed[0].Lost {
		t.Fatalf("the stop owes %+v; want this incarnation, with a lost generation", owed)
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
	r.e.releaseUse(r.sid, gen)
	r.declined(t, r.sid)
	r.untouched(t, "an idle delegated", gen, dir)
	if lost := r.recorded(t, r.sid).Lost; len(lost) != 0 {
		t.Fatalf("a delegated generation was recorded lost: %v", lost)
	}
}
