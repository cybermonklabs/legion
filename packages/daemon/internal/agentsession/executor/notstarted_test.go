//go:build linux

package executor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Run under an epoch that is not the session's live lease is refused before anything forks,
// and it ends nothing. The call is not that Run's to end: the live holder may still run it, and
// a result written here would close the call under that holder. The reservation checks the
// lease before it checks whether the call started, so a result written on this refusal could
// even close a call that is running. The model's refused Run writes no row either, and the
// Quint replay compares the log row for row.
//
// The Run still answers ErrNotStarted, since nothing forked, and ErrFenced, which a driver reads
// as its lease lost: it then writes nothing of its own for the call either. The lease here moves
// to a successor, a real epoch the log issued, so the refused Run teaches this executor no epoch
// the log never had, and the successor then runs the call.
func TestARunUnderALeaseThatIsNotLiveEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "refused"

	r.log.lease(t, r.sid, r.epoch+1)
	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	err := r.e.Run(ctx, run)
	if err == nil {
		t.Fatal("a Run under a lease the successor took started a tool")
	}
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since nothing forked, and ErrFenced", err)
	}
	refusedEndedNothing(t, r, call)

	liveHolderRuns(t, r, run)
}

// A lease that moves after the call was admitted, while its tool is held at the gate, ends the
// same way. The fenced tool_started is refused and the tool never runs, but the call is the live
// holder's now, so the refused Run writes nothing. It keeps the proof that its gate stayed shut.
//
// The call's fork right was consumed and its helper was cloned, so the log holds the right as
// taken, and no second attempt of the call may pass it. The live holder's Run names the same
// attempt, finds the kept proof, and ends the call once, under its own live lease, as not
// started. A repeat writes no second result. The control is the log's count: a retry that
// started a second attempt or wrote again would leave two results or a run tool.
func TestALeaseThatMovesAtTheFencedStartEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "handed-off"

	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	moved := false
	r.log.mu.Lock()
	r.log.beforeStarted = func(_ context.Context, sid uuid.UUID) {
		if sid == r.sid && !moved {
			moved = true
			r.log.lease(t, r.sid, r.epoch+1)
		}
	}
	r.log.mu.Unlock()
	err := r.e.Run(ctx, run)
	r.log.mu.Lock()
	r.log.beforeStarted = nil
	r.log.mu.Unlock()
	if !moved {
		t.Fatalf("the Run answered %v before it wrote tool_started; the lease never moved at the start", err)
	}
	if err == nil {
		t.Fatal("a Run whose lease moved before its tool_started released the tool")
	}
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since the tool stayed at its gate, and ErrFenced", err)
	}
	if started, ok := r.log.started(t, r.sid, call); ok {
		t.Fatalf("the log holds the refused start %+v", started)
	}
	refusedEndedNothing(t, r, call)
	if kept, ok := r.e.keptAttempt(r.sid, call); !ok || kept.proven() == nil {
		t.Fatalf("the refused Run kept %+v, %v; want its attempt with the proof that its gate stayed shut", kept, ok)
	}

	live := run
	live.Epoch = r.epoch + 1
	for i := range 2 {
		err = r.e.Run(ctx, live)
		if i == 0 && (!errors.Is(err, command.ErrNotStarted) || errors.Is(err, sessionlog.ErrFenced)) {
			t.Fatalf("the live holder's Run of the held call answered %v; want ErrNotStarted under its own lease", err)
		}
	}
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of the held call ran")
	}
	res, n, _ := r.log.result(t, r.sid, call)
	if n != 1 || res.Status != event.StatusNotStarted {
		t.Fatalf("the log holds %d results for the call (%+v); want the live holder's one not_started", n, res)
	}
	if started, ok := r.log.started(t, r.sid, call); ok {
		t.Fatalf("the log holds a start %+v for a call whose tool never ran", started)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); ok {
		t.Fatalf("the settled call still keeps its attempt %+v", kept)
	}
}

// An executor replaced on the same host, after its predecessor's start was refused under a lease
// that moved, cannot take a new attempt of the call past the predecessor's, whose right stays
// consumed. It ends that attempt instead, under the live lease, with the proof the predecessor
// kept, and the call ends once as not started. Without the kept proof the replacement's Run
// answers that an attempt is open, with no result, which is the control.
func TestAReplacedExecutorEndsItsPredecessorsShutAttempt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "replaced"

	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	moved := false
	r.log.mu.Lock()
	r.log.beforeStarted = func(_ context.Context, sid uuid.UUID) {
		if sid == r.sid && !moved {
			moved = true
			r.log.lease(t, r.sid, r.epoch+1)
		}
	}
	r.log.mu.Unlock()
	err := r.e.Run(ctx, run)
	r.log.mu.Lock()
	r.log.beforeStarted = nil
	r.log.mu.Unlock()
	if !moved || !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the predecessor's Run answered %v (lease moved: %v); want ErrNotStarted and ErrFenced", err, moved)
	}
	refusedEndedNothing(t, r, call)

	_ = r.e.Close()
	r.e = r.open()
	live := run
	live.Epoch = r.epoch + 1
	err = r.e.Run(ctx, live)
	if !errors.Is(err, command.ErrNotStarted) || errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the replacement's Run answered %v; want ErrNotStarted under the live lease", err)
	}
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of the held call ran")
	}
	res, n, _ := r.log.result(t, r.sid, call)
	if n != 1 || res.Status != event.StatusNotStarted {
		t.Fatalf("the log holds %d results for the call (%+v); want one not_started", n, res)
	}
	if started, ok := r.log.started(t, r.sid, call); ok {
		t.Fatalf("the log holds a start %+v for a call whose tool never ran", started)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); ok {
		t.Fatalf("the settled call still keeps its attempt %+v", kept)
	}
}

// failingNotStarted refuses every tool_started with an error that is not a lease refusal and
// fails the first n not_started writes, as a log that is briefly unreachable would.
type failingNotStarted struct {
	Log
	fail atomic.Int32
}

var errInjectedStart = errors.New("injected: the log refused the tool_started")

func (l *failingNotStarted) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if len(evs) == 1 && evs[0].Kind == event.KindToolStarted {
		return nil, errInjectedStart
	}
	return l.Log.Write(ctx, sid, epoch, evs...)
}

func (l *failingNotStarted) EndNotStarted(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, epoch int64, dir string, attempt *sessionlog.NotStartedAttempt, result event.Event) (int64, bool, error) {
	if l.fail.Add(-1) >= 0 {
		return 0, false, errors.New("injected: the not_started write failed")
	}
	return l.Log.EndNotStarted(ctx, sid, reporter, epoch, dir, attempt, result)
}

// failingHandoff is failingNotStarted whose first handoffFail handoff closes of call fail too, as
// a log that is briefly unreachable would: the close is kept and the right stays consumed.
// handoffs counts every handoff of call asked for.
type failingHandoff struct {
	failingNotStarted
	call        string
	handoffFail atomic.Int32
	handoffs    atomic.Int32
}

func (l *failingHandoff) HandoffLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, child sessionlog.Forker) error {
	if detail == "call "+l.call {
		l.handoffs.Add(1)
		if l.handoffFail.Add(-1) >= 0 {
			return errors.New("injected: the log refused the handoff close")
		}
	}
	return l.Log.HandoffLaunchTicket(ctx, sid, reporter, attemptID, launcherID, detail, child)
}

// reopenWith replaces the rig's executor with one on the same directories and host that reaches
// the log through log.
func (r *rig) reopenWith(log Log) {
	r.t.Helper()
	_ = r.e.Close()
	cfg := r.e.cfg
	cfg.Log = log
	e, err := New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = e.Close() })
	inc, err := r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Registration{
		Executor:    sessionlog.Executor{ID: cfg.ID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
		HostRef:     cmp.Or(r.hostRef, rigHost),
		Evidence:    cmp.Or(r.evidence, EvidenceReaper),
		RecordDirID: uuid.New(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	e.BindRegistration(inc)
	r.e = e
}

// A not_started whose write fails leaves the call unsettled, and the Run says so rather than
// that the tool did not start. The proof that the attempt's gate stayed shut was kept before the
// record was removed, so the driver's next Run of the call, which names the same attempt and
// finds its right consumed, ends the call with that proof, once. Without the kept proof the next
// Run could only answer that the right was taken, with no result.
func TestAFailedNotStartedWriteKeepsItsProofForTheNextRun(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "write-failed"
	log := &failingNotStarted{Log: r.log}
	log.fail.Store(1)
	r.reopenWith(log)

	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	err := r.e.Run(ctx, run)
	if err == nil || errors.Is(err, command.ErrNotStarted) || !errors.Is(err, errInjectedStart) {
		t.Fatalf("the Run whose not_started failed answered %v; want the refused start, not ErrNotStarted", err)
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the failed write left %d results (%+v)", n, res)
	}
	if rec := r.record(call); rec != nil {
		t.Fatalf("the Run left the record %+v after keeping its proof", rec)
	}
	kept, ok := r.e.keptAttempt(r.sid, call)
	if !ok || kept.proven() == nil || kept.Dir != run.Dir {
		t.Fatalf("the Run kept %+v, %v; want the attempt, its workspace and the proof its gate stayed shut", kept, ok)
	}

	err = r.e.Run(ctx, run)
	if !errors.Is(err, command.ErrNotStarted) || errors.Is(err, sessionlog.ErrStarted) {
		t.Fatalf("the next Run answered %v; want ErrNotStarted, and not ErrStarted, which a driver reads as a start", err)
	}
	if fileExists(r.file("ran")) {
		t.Fatal("the tool ran")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 1 || res.Status != event.StatusNotStarted {
		t.Fatalf("the log holds %d results (%+v); want one not_started", n, res)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); ok {
		t.Fatalf("the settled call still keeps its attempt %+v", kept)
	}
}

// A follower that finds a call's record ended not started writes the result through the fenced
// door, never the unfenced one. With the kept attempt, whose right was consumed, the door takes
// it under the lease the executor last saw even after the lease moved: no other attempt can start
// past that right, which stays consumed, and the result ends the call. With no attempt the door
// needs the live lease, so the follower writes nothing until the live holder's command teaches the
// executor its epoch.
func TestAFollowerEndsARecordedNotStartedThroughTheFencedDoor(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	follow := func(call string) {
		t.Helper()
		got, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{call}})
		if err != nil || len(got.Live) != 1 {
			t.Fatalf("Reconcile answered %+v, %v; want %s live", got, err, call)
		}
	}

	const consumed = "consumed"
	stdin, _ := r.held(consumed, heldTouch, "", nil)
	attempt, launcher, err := r.e.admitLaunch(ctx, r.sid, r.epoch, consumed, r.work, r.generation())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.keepAttempt(r.sid, consumed, callAttempt{Dir: r.work, Attempt: attempt, Launcher: launcher}); err != nil {
		t.Fatal(err)
	}
	follow(consumed)
	r.log.lease(t, r.sid, r.epoch+1)
	_ = stdin.Close()
	r.requireNotStarted(consumed)
	if kept, ok := r.e.keptAttempt(r.sid, consumed); ok {
		t.Fatalf("the settled call still keeps its attempt %+v", kept)
	}

	const unclaimed = "unclaimed"
	stdin, _ = r.held(unclaimed, heldTouch, "", nil)
	follow(unclaimed)
	_ = stdin.Close()
	testwait.Eventually(t, "the record of "+unclaimed+" to end not started", func() bool {
		rec := r.record(unclaimed)
		return rec != nil && rec.Ended != ""
	})
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		_, n, _ := r.log.result(t, r.sid, unclaimed)
		return n != 0
	}) {
		t.Fatal("the follower wrote a not_started with no attempt under a lease that had moved")
	}
	if _, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: r.epoch + 1, Calls: []string{unclaimed}}); err != nil {
		t.Fatal(err)
	}
	r.requireNotStarted(unclaimed)
}

// The unfenced door never carries a not_started, and refuses it before the log sees it. Control:
// the same result goes through the fenced door.
func TestTheUnfencedDoorRefusesANotStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "unfenced"
	run := r.command(call, shellArgs{Command: `true`})
	ev, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: call, Status: event.StatusNotStarted, Result: event.TextResult("the tool did not run", true)})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.append(r.sid, ev); !errors.Is(err, sessionlog.ErrWriter) {
		t.Fatalf("the unfenced door answered %v for a not_started; want ErrWriter", err)
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the unfenced door wrote %d results (%+v)", n, res)
	}
	reporter, err := r.e.credential()
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := r.log.EndNotStarted(ctx, r.sid, reporter, r.epoch, run.Dir, nil, ev); err != nil || !inserted {
		t.Fatalf("the fenced door answered %v, %v for the same result", inserted, err)
	}
}

// A Run under a lease that moved, whose workspace directory is gone, is refused before anything
// is reserved or cloned. This executor has not seen the new lease, so its own epoch check admits
// the Run; the not_started goes through the log's fenced door, which refuses it under the lease
// that moved. The Run writes nothing, and the live holder runs the call once its directory is
// back. Without the fence, the refusal would close the live holder's planned call.
func TestAMissingWorkspaceUnderAMovedLeaseEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "no-directory"
	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	r.log.lease(t, r.sid, r.epoch+1)
	away := r.work + ".away"
	if err := os.Rename(r.work, away); err != nil {
		t.Fatal(err)
	}
	runErr := r.e.Run(ctx, run)
	if err := os.Rename(away, r.work); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(runErr, command.ErrNotStarted) || !errors.Is(runErr, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since nothing forked, and ErrFenced", runErr)
	}
	refusedEndedNothing(t, r, call)
	liveHolderRuns(t, r, run)
}

// refusedEndedNothing checks that a call refused under a lease that is not live left no trace of
// its own: no tool ran, the log holds no result for it, and no record is left behind.
func refusedEndedNothing(t *testing.T, r *rig, call string) {
	t.Helper()
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of a refused start ran")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the log holds %d results for the refused call (%+v); a lease refusal ends nothing", n, res)
	}
	if rec := r.record(call); rec != nil {
		t.Fatalf("the refused call left the record %+v", rec)
	}
}

// liveHolderRuns runs the refused call again under the live lease, which the refusal left to
// the successor. The refused Run taught this executor no epoch beyond the live one, so the
// executor admits the successor, and the call runs once and ends with one result.
func liveHolderRuns(t *testing.T, r *rig, refused command.Run) {
	t.Helper()
	live := refused
	live.Epoch = r.epoch + 1
	live.Args = json.RawMessage(`{"command":"echo ran >> ran; echo done"}`)
	if err := r.e.Run(testwait.Context(t), live); err != nil {
		t.Fatalf("the live holder's Run of the refused call answered %v", err)
	}
	if res := r.result(live.Call); res.Status != event.StatusOK || text(res) != "done\n" {
		t.Fatalf("the live holder's call ended %+v; want its own output and exit", res)
	}
	if _, n, _ := r.log.result(t, r.sid, live.Call); n != 1 {
		t.Fatalf("the log holds %d results for the call; want the live holder's one", n)
	}
	if got, err := os.ReadFile(r.file("ran")); err != nil || string(got) != "ran\n" {
		t.Fatalf("the tool ran %q (%v); want once, for the live holder", got, err)
	}
}

// A call whose not_started write failed holds its consumed right open, and a stop waits for that
// right. Reconcile ends the call with the proof the Run kept, through the fenced door: the call
// gets its one not_started, the consumed right stays consumed for the reaper-backed abort, a
// handoff or a fence, and Reconcile answers the call exited, so the driver writes no may_have_run
// for a tool that never ran. Without the settle Reconcile would answer the call missing; the
// checks before Reconcile show the state it starts in.
func TestReconcileEndsACallWithItsKeptProof(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "reconciled"
	failNotStartedOnce(t, r, call)

	out, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{call}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !slices.Equal(out.Exited, []string{call}) || len(out.Missing) != 0 || len(out.Live) != 0 {
		t.Fatalf("Reconcile answered %+v; want the call it ended exited", out)
	}
	settledOnce(t, r, call, event.StatusNotStarted, "closed/handoff")
}

// A driver that recorded may_have_run for the call, as it does for a call Reconcile answered
// missing, holds the call's one result, and a pending stop waits for the call's right. Here the
// Run's abort could not hand that right off: the log refused the handoff once, so the right is
// still consumed and its close is kept. EndProcesses tries the kept close again once it knows the
// request names the pending stop, and settles the kept proof: the right is handed off, the
// driver's result stays the call's one result, nothing more is written, and the kept attempt is
// forgotten. This rig has no delegated cgroup, so EndProcesses then refuses for the evidence, as
// in TestAStopDoesNotCompleteWithoutTheEvidence.
//
// Control, in the same test: before EndProcesses the right reads consumed and its close is kept.
// Remove retryCloses from endProcesses and the right stays consumed, failing in settledOnce.
func TestEndProcessesClosesAKeptHandoffUnderADriverResult(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "stopped-under-result"
	keptHandoffUnderDriverResult(t, r, call)
	request := r.requestStop(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); !errors.Is(err, command.ErrNoEvidence) {
		t.Fatalf("EndProcesses answered %v; want ErrNoEvidence from a rig with no delegated cgroup", err)
	}
	settledOnce(t, r, call, event.StatusMayHaveRun, "closed/handoff")
}

// A request that is not a pending stop tries no kept close. EndProcesses refuses it before it
// tries any close it keeps, so the right stays consumed and its close stays kept. Both shapes of a
// stale request are refused: one while no stop is pending, and one naming another request while a
// stop is pending.
//
// Control, in the same test: the pending request that follows does hand the right off, so the
// checks before it could see a close. Move retryCloses before pendingStop and the stale request
// hands the right off, failing in unchanged.
func TestEndProcessesTriesNoKeptCloseForARequestThatIsNotPending(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "kept-close-under-a-stale-request"
	log := keptHandoffUnderDriverResult(t, r, call)
	unchanged := func(when string) {
		t.Helper()
		if n := log.handoffs.Load(); n != 1 {
			t.Fatalf("%s, %d handoffs of the call's right were asked; want the Run's one, refused", when, n)
		}
		if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); !slices.Equal(rights, []string{"consumed"}) {
			t.Fatalf("%s, the call's rights are %v; want its one right still consumed", when, rights)
		}
		if !r.e.closes.owes(r.sid) {
			t.Fatalf("%s, the executor keeps no close for the session; want the refused handoff still kept", when)
		}
	}
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: 9999}); !errors.Is(err, ErrStaleStop) {
		t.Fatalf("EndProcesses with no stop pending answered %v; want ErrStaleStop", err)
	}
	unchanged("after a request with no stop pending")
	request := r.requestStop(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request + 1000}); !errors.Is(err, ErrStaleStop) {
		t.Fatalf("EndProcesses for another request than the pending %d answered %v; want ErrStaleStop", request, err)
	}
	unchanged("after a request other than the pending one")
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); !errors.Is(err, command.ErrNoEvidence) {
		t.Fatalf("EndProcesses for the pending request answered %v; want ErrNoEvidence from a rig with no delegated cgroup", err)
	}
	if n := log.handoffs.Load(); n < 2 {
		t.Fatalf("%d handoffs of the call's right were asked; want the Run's refused one and then the pending request's", n)
	}
	settledOnce(t, r, call, event.StatusMayHaveRun, "closed/handoff")
}

// keptHandoffUnderDriverResult runs call with a not_started and a handoff that the log each
// refuses once, so the call's right stays consumed with its close kept, and then writes the
// driver's may_have_run for the call. It answers the log that counts the handoffs.
func keptHandoffUnderDriverResult(t *testing.T, r *rig, call string) *failingHandoff {
	t.Helper()
	ctx := testwait.Context(t)
	log := &failingHandoff{failingNotStarted: failingNotStarted{Log: r.log}, call: call}
	log.fail.Store(1)
	log.handoffFail.Store(1)
	r.reopenWith(log)
	if err := r.e.Run(ctx, r.command(call, shellArgs{Command: `echo ran >> ran`})); err == nil || errors.Is(err, command.ErrNotStarted) {
		t.Fatalf("the Run whose not_started failed answered %v; want a refusal that is not settled", err)
	}
	if n := log.handoffs.Load(); n != 1 {
		t.Fatalf("the Run asked for %d handoffs of the call's right; want one, refused", n)
	}
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); !slices.Equal(rights, []string{"consumed"}) {
		t.Fatalf("the call's rights are %v after the refused handoff; want its one right still consumed", rights)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); !ok || kept.proven() == nil {
		t.Fatalf("the Run kept %+v, %v; want the attempt with the proof that its gate stayed shut", kept, ok)
	}
	mayHaveRun, err := event.New(event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: call, Status: event.StatusMayHaveRun})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.Write(ctx, r.sid, r.epoch, mayHaveRun); err != nil {
		t.Fatalf("the driver's may_have_run: %v", err)
	}
	return log
}

// A toolwrap that ends after the call's tool_started but before it confirms the release leaves a
// started call whose tool never ran: toolwrap makes its record running before it opens the gate,
// and the record still reads starting. Run ends the call with that proof through the fenced door,
// which takes only the attempt the tool_started names, and the attempt's consumed right stays
// consumed. Without the settle the call would have no result.
func TestAToolwrapThatEndsBeforeItsReleaseEndsTheCallNotStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "unreleased"

	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	var killed error
	hooked := false
	r.log.mu.Lock()
	r.log.beforeStarted = func(_ context.Context, sid uuid.UUID) {
		if sid == r.sid && !hooked {
			hooked = true
			killed = killHeld(recordPath(r.dir, r.sid, call))
		}
	}
	r.log.mu.Unlock()
	err := r.e.Run(ctx, run)
	r.log.mu.Lock()
	r.log.beforeStarted = nil
	r.log.mu.Unlock()
	if !hooked || killed != nil {
		t.Fatalf("the Run answered %v; the toolwrap was not killed before tool_started (reached: %v): %v", err, hooked, killed)
	}
	if !errors.Is(err, command.ErrNotStarted) {
		t.Fatalf("the Run answered %v; want ErrNotStarted, since the gate stayed shut", err)
	}
	if _, ok := r.log.started(t, r.sid, call); !ok {
		t.Fatal("the log holds no tool_started; this case needs a started call")
	}
	if rec := r.record(call); rec != nil {
		t.Fatalf("the Run left the record %+v", rec)
	}
	settledOnce(t, r, call, event.StatusNotStarted, "closed/handoff")
}

// An executor that closes while a call's toolwrap is held at its gate writes nothing more to the
// log and leaves the call's record and kept attempt, as a crash would. Its end of the gate closes
// with it, as a crashed process's does, so toolwrap reads the end of its input, records the call
// not started and ends, rather than holding the tool for as long as this process lives. The next
// executor on the directory ends the call from that record through the fenced door: one
// not_started, and the consumed right left consumed.
func TestAClosedExecutorLetsItsHeldToolwrapEndNotStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const call = "closed-held"
	closeAtToolStarted(t, r, call, nil)
	testwait.Eventually(t, "the toolwrap of "+call+" to read its closed gate and record the call not started", func() bool {
		rec := r.record(call)
		return rec != nil && rec.State == toolwrap.StateExited && rec.Ended == toolwrap.EndedNotStarted
	})

	r.reopenWith(r.log)
	restartSettles(t, r, call, "consumed")
}

// A crash can take a held toolwrap down before it reads the closed gate, and then its record
// stays starting. The next executor on the directory drops that dead starting record, keeping the
// proof that its gate never opened first, and ends the call with it in the background: one
// not_started, and the consumed right left consumed. Without the proof kept before the record
// goes, the restart could only forget the call and leave it with no result. The toolwrap is
// stopped before the executor closes, so it cannot read the closed gate before it is killed.
func TestARestartEndsADeadStartingCallWithItsGateProof(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const call = "crashed-held"
	closeAtToolStarted(t, r, call, func(record string) error {
		rec, err := toolwrap.ReadRecord(record)
		if err != nil || rec == nil || rec.Supervisor <= 0 {
			return fmt.Errorf("the held call's record is %+v (%v); want one that names its toolwrap", rec, err)
		}
		return syscall.Kill(rec.Supervisor, syscall.SIGSTOP)
	})
	if err := killHeld(recordPath(r.dir, r.sid, call)); err != nil {
		t.Fatal(err)
	}
	if rec := r.record(call); rec == nil || rec.State != toolwrap.StateStarting {
		t.Fatalf("the killed toolwrap left the record %+v; want its starting record", rec)
	}

	r.reopenWith(r.log)
	restartSettles(t, r, call, "consumed")
}

// A Close that begins while a Run's consumed attempt is about to get a proven no-fork answer
// keeps that proof before the Run ends, while Close still waits for the Run and the directory is
// intact. The Run leaves its starting record, which names no toolwrap, as a process that stopped
// there would, and the next executor ends the call with the kept proof: one not_started. The
// right itself is closed as an abort before the Run ends: the launch's close is detached from the
// closing Run, and the reaper proves that nothing was cloned. Without the proof kept at Close, the
// restart could only drop that record and leave the call with no result. The no-fork answer comes
// from a directory put where the call's log is opened, once the call's right is consumed.
func TestACloseKeepsTheNoForkProofOfAConsumedAttempt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "closed-no-fork"
	closing := r.e
	closed := make(chan struct{})
	blocked := logPath(r.dir, r.sid, call)
	hooked := false
	var hookErr error
	r.log.mu.Lock()
	r.log.afterConsume = func(sid uuid.UUID) {
		// The reaper's own right is consumed before the call's is reserved, so the first consume
		// that finds a right of the call is the call's.
		if sid != r.sid || hooked || len(r.log.LaunchTicketsForTest(t, ctx, r.sid, call)) == 0 {
			return
		}
		hooked = true
		if err := os.Remove(blocked); err != nil && !os.IsNotExist(err) {
			hookErr = err
		} else {
			hookErr = os.MkdirAll(filepath.Join(blocked, "not-a-log"), 0o700)
		}
		go func() {
			_ = closing.Close()
			close(closed)
		}()
		testwait.Eventually(t, "the executor to begin closing", func() bool { return closing.closed() != nil })
	}
	r.log.mu.Unlock()
	err := closing.Run(ctx, r.command(call, shellArgs{Command: `echo ran >> ran`}))
	r.log.mu.Lock()
	r.log.afterConsume = nil
	r.log.mu.Unlock()
	if !hooked || hookErr != nil || !errors.Is(err, errClosed) || !errors.Is(err, ErrNoFork) {
		t.Fatalf("the Run answered %v (closed after the consume: %v, %v); want errClosed with its no-fork cause", err, hooked, hookErr)
	}
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("Close did not return after the Run ended")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the closed Run wrote %d results (%+v)", n, res)
	}
	if kept, ok := closing.keptAttempt(r.sid, call); !ok || kept.proven() == nil {
		t.Fatalf("the closed Run kept %+v, %v; want its consumed attempt with the no-fork proof", kept, ok)
	}
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); !slices.Equal(rights, []string{"closed/abort"}) {
		t.Fatalf("call %s's rights are %v after the closed Run; want its one right closed as an abort on the reaper's proof", call, rights)
	}
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}

	r.reopenWith(r.log)
	restartSettles(t, r, call, "closed/abort")
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); !slices.Equal(rights, []string{"closed/abort"}) {
		t.Fatalf("call %s's rights are %v after the restart; want its one right still closed as the abort on the reaper's proof: the restart's proof changes nothing", call, rights)
	}
}

// An executor that lost its record directory changes nothing at the directory's path: the path
// may now name a successor's directory, which the old directory's lock does not cover. Here the
// directory is replaced, and the loss found, once a Run's right is consumed; the successor's
// directory holds a kept attempt of the same call. The Run answers errClosed with the loss and a
// no-fork cause, writes no result, and leaves the successor's kept attempt byte for byte: it
// neither keeps its own attempt or proof over it nor forgets it.
//
// The right the Run consumed is closed as an abort on its reaper's proof. The reaper aborted the
// attempt and proved that nothing was cloned under it, over the connection this executor already
// held, and the reaper keeps that record in its own directory, named by this incarnation, not in
// the record directory. So the close writes nothing at the successor's path, and a successor's
// reaper, which never held this attempt, could not have answered for it.
// TestACloseKeepsTheNoForkProofOfAConsumedAttempt is the orderly Close that keeps the proof.
func TestALostRecordDirectoryKeepsTheSuccessorsAttempt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "lost-no-fork"
	lost := r.e
	successor, err := json.Marshal(callAttempt{Dir: r.work, Attempt: uuid.New(), Launcher: uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	hooked := false
	var hookErr error
	r.log.mu.Lock()
	r.log.afterConsume = func(sid uuid.UUID) {
		if sid != r.sid || hooked || len(r.log.LaunchTicketsForTest(t, ctx, r.sid, call)) == 0 {
			return
		}
		hooked = true
		if hookErr = replaceRecordDir(r.dir, r.sid, call, successor); hookErr != nil {
			return
		}
		// The executor finds its identity gone, as its own checks would.
		if err := lost.checkIdentity(); !errors.Is(err, command.ErrRecordDirLost) {
			hookErr = fmt.Errorf("the identity check after the replacement answered %v; want the loss", err)
		}
	}
	r.log.mu.Unlock()
	err = lost.Run(ctx, r.command(call, shellArgs{Command: `echo ran >> ran`}))
	r.log.mu.Lock()
	r.log.afterConsume = nil
	r.log.mu.Unlock()
	if !hooked || hookErr != nil || !errors.Is(err, errClosed) || !errors.Is(err, command.ErrRecordDirLost) || !errors.Is(err, ErrNoFork) {
		t.Fatalf("the Run answered %v (directory replaced after the consume: %v, %v); want errClosed with the loss and a no-fork cause", err, hooked, hookErr)
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the lost Run wrote %d results (%+v)", n, res)
	}
	if got, err := os.ReadFile(attemptPath(r.dir, r.sid, call)); err != nil || string(got) != string(successor) {
		t.Fatalf("the successor's kept attempt reads %q (%v) after the lost Run; want %q, unchanged", got, err, successor)
	}
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); !slices.Equal(rights, []string{"closed/abort"}) {
		t.Fatalf("call %s's rights are %v after the lost Run; want its one right closed as an abort on the reaper's proof", call, rights)
	}

	// The close answers for the Run's own generation and its exact attempt. The call's one right is
	// the lost incarnation's, in the generation the Run held, and it closed on that reaper's proof
	// for that attempt; that reaper's record holds the attempt aborted and never cloned.
	rows := r.log.LaunchTicketRowsForTest(t, ctx, r.sid, call)
	if len(rows) != 1 || rows[0].Incarnation.String() != lost.incarnationID() {
		t.Fatalf("call %s's rights are %+v; want its one right, taken by the lost incarnation %s", call, rows, lost.incarnationID())
	}
	right := rows[0]
	var gen *generation
	if s := lost.heldState(r.sid); s != nil {
		s.mu.Lock()
		gen = s.gen
		s.mu.Unlock()
	}
	if gen == nil || gen.launcher == nil || gen.number != right.Generation {
		t.Fatalf("the lost executor holds generation %+v; want the generation %d its right was taken in", gen, right.Generation)
	}
	if want := "the reaper aborted attempt " + right.AttemptID.String() + " and proved that no clone was made under it"; !strings.Contains(right.Detail, want) {
		t.Fatalf("the right closed with %q; want the reaper's proof for its own attempt, %q", right.Detail, want)
	}
	if at, err := attemptIn(gen.launcher, right.AttemptID); err != nil || at.State != reaper.StateAborted || at.Cloned {
		t.Fatalf("generation %d's reaper holds attempt %s as %+v (%v); want it aborted and never cloned", gen.number, right.AttemptID, at, err)
	}

	// A reaper that never held the attempt cannot answer for it, and asking it writes nothing. It
	// is a real reaper bound to a real instance that is not the generation's: the root cgroup. It
	// answers for a claim of its own through the same noForkProof, so the call can succeed on it.
	// For the lost Run's attempt, noForkProof reads the reaper's record first and finds no claim,
	// so it never sends the abort that would leave a tombstone. Control: an abort sent to that
	// reaper directly does leave one, and its record lists it, so the check could see one.
	if held, err := gen.launcher.Instance(); err != nil || held != gen.cgroupID || held == rootCgroupID {
		t.Fatalf("generation %d's reaper is bound to instance %d (%v); want its own instance %d, not the root cgroup", gen.number, held, err, gen.cgroupID)
	}
	other := unrelatedReaper(t, lost, right.Generation, rootCgroupID)
	if held, err := other.Instance(); err != nil || held != rootCgroupID {
		t.Fatalf("the unrelated reaper is bound to instance %d (%v); want the root cgroup %d", held, err, rootCgroupID)
	}
	own := uuid.New()
	if err := other.Claim(own); err != nil {
		t.Fatalf("the unrelated reaper's own claim: %v", err)
	}
	if at, err := attemptIn(other, own); err != nil || at.State != reaper.StateClaimed {
		t.Fatalf("the unrelated reaper holds its own claim %s as %+v (%v); want it claimed", own, at, err)
	}
	if proof, err := noForkProof(other, own, "its own claim"); err != nil || !strings.Contains(proof, own.String()) {
		t.Fatalf("the unrelated reaper's proof for its own claim answered %q, %v; want the proof for %s", proof, err, own)
	}
	if _, err := noForkProof(other, right.AttemptID, "asked of a reaper that never held the attempt"); !errors.Is(err, reaper.ErrNoClaim) {
		t.Fatalf("the unrelated reaper's proof for the lost Run's attempt answered %v; want ErrNoClaim", err)
	}
	if heldByReaper(t, other, right.AttemptID) {
		t.Fatalf("asking the unrelated reaper left a record of attempt %s", right.AttemptID)
	}
	if err := other.Abort(right.AttemptID); err != nil {
		t.Fatalf("the control abort: %v", err)
	}
	if !heldByReaper(t, other, right.AttemptID) {
		t.Fatalf("the control abort left no record of attempt %s, so the check before it could not see one", right.AttemptID)
	}
}

// rootCgroupID is the kernel's identity for the root cgroup v2. It is a real instance, and never
// the one a session's generation runs in.
const rootCgroupID = 1

// unrelatedReaper starts a reaper of generation under a root, session and incarnation of its
// own, bound to instance, so it shares no socket or record with e's reapers and has held none of
// their attempts. It binds the instance by its identity alone, as a shared-scope generation does,
// and pins nothing.
func unrelatedReaper(t *testing.T, e *Executor, generation int64, instance uint64) *reaper.Client {
	t.Helper()
	path, err := e.reaperPath()
	if err != nil {
		t.Fatal(err)
	}
	socket, err := socketPath(t.TempDir(), uuid.New(), uuid.New(), generation)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(filepath.Dir(socket))) })
	args := []string{"--socket", socket, "--generation", strconv.FormatInt(generation, 10)}
	if e.cfg.TrustReadOnlyUnmapped {
		args = append(args, "--trust-read-only-unmapped")
	}
	cmd := exec.Command(path, args...)
	cmd.Env = []string{}
	cmd.Dir = t.TempDir()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	client, err := dialReaper(socket, generation, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Bind(instance, ""); err != nil {
		t.Fatal(err)
	}
	return client
}

// heldByReaper reports whether the reaper's record lists the attempt at all, a tombstone included.
func heldByReaper(t *testing.T, c *reaper.Client, attempt uuid.UUID) bool {
	t.Helper()
	held, err := c.Attempts()
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(held, func(a reaper.Attempt) bool { return a.AttemptID == attempt })
}

// The identity check finds a record directory replaced before it, but the directory can also be
// replaced after the check passes, before the file operation it guards. Here the replacement
// happens at exactly that point, once for a keep and once for a drop: the path then names a
// successor's directory, which holds a kept attempt of the same call. The successor's attempt
// stays byte for byte, and the keep or the drop lands in this executor's own directory, now moved
// aside, because both work beneath the directory descriptor this executor holds.
func TestAKeptAttemptChangesOnlyTheHeldDirectoryWhenThePathIsReplacedAfterTheCheck(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"keep", "drop"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			const call = "replaced-after-check"
			if err := os.MkdirAll(sessionDir(r.dir, r.sid), 0o700); err != nil {
				t.Fatal(err)
			}
			mine := callAttempt{Dir: r.work, Attempt: uuid.New(), Launcher: uuid.New()}
			if op == "drop" {
				if err := r.e.keepAttempt(r.sid, call, mine); err != nil {
					t.Fatal(err)
				}
			}
			successor, err := json.Marshal(callAttempt{Dir: r.work, Attempt: uuid.New(), Launcher: uuid.New()})
			if err != nil {
				t.Fatal(err)
			}
			replaced := 0
			var replaceErr error
			r.e.afterIdentityCheck = func() {
				if replaced++; replaced == 1 {
					replaceErr = replaceRecordDir(r.dir, r.sid, call, successor)
				}
			}
			switch op {
			case "keep":
				if err := r.e.keepAttempt(r.sid, call, mine); err != nil {
					t.Fatalf("the keep after the replacement answered %v; want it kept in the held directory", err)
				}
			case "drop":
				r.e.dropAttempt(r.sid, call)
			}
			r.e.afterIdentityCheck = nil
			if replaced != 1 || replaceErr != nil {
				t.Fatalf("the directory was replaced %d times after the identity check (%v); want once", replaced, replaceErr)
			}
			if got, err := os.ReadFile(attemptPath(r.dir, r.sid, call)); err != nil || string(got) != string(successor) {
				t.Fatalf("the successor's kept attempt reads %q (%v) after the %s; want %q, unchanged", got, err, op, successor)
			}
			own, err := os.ReadFile(attemptPath(r.dir+".lost", r.sid, call))
			switch op {
			case "keep":
				want, marshalErr := json.Marshal(mine)
				if marshalErr != nil || err != nil || string(own) != string(want) {
					t.Fatalf("the held directory keeps %q (%v); want this executor's attempt %q", own, err, want)
				}
			case "drop":
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the held directory still keeps %q (%v); want this executor's attempt forgotten", own, err)
				}
			}
		})
	}
}

// replaceRecordDir moves the record directory dir away and puts a successor's in its place. The
// successor's holds attempt as call's kept attempt, and a directory where call's log is opened, so
// a start of call through the old executor fails before anything is cloned.
func replaceRecordDir(dir string, session uuid.UUID, call string, attempt []byte) error {
	if err := os.Rename(dir, dir+".lost"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(logPath(dir, session, call), "not-a-log"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(attemptPath(dir, session, call), attempt, 0o600)
}

// closeAtToolStarted runs call and closes the executor while the call's tool_started is in
// flight, so the write fails as the executor closes, never before. atClose, when given, runs first
// with the path of the call's record. It checks that the Run answered errClosed, that the log got
// no result, that the call's admitted attempt is still kept, with no proof yet, and that the closed
// executor still holds the Run's use of the session's generation.
func closeAtToolStarted(t *testing.T, r *rig, call string, atClose func(record string) error) {
	t.Helper()
	ctx := testwait.Context(t)
	closing := r.e
	closed := make(chan struct{})
	hooked := false
	var hookErr error
	r.log.mu.Lock()
	r.log.beforeStarted = func(write context.Context, sid uuid.UUID) {
		if sid != r.sid || hooked {
			return
		}
		hooked = true
		if atClose != nil {
			hookErr = atClose(recordPath(r.dir, r.sid, call))
		}
		go func() {
			_ = closing.Close()
			close(closed)
		}()
		// The write's context ends once the executor's does.
		select {
		case <-write.Done():
		case <-ctx.Done():
		}
	}
	r.log.mu.Unlock()
	err := closing.Run(ctx, r.command(call, shellArgs{Command: `echo ran >> ran`}))
	r.log.mu.Lock()
	r.log.beforeStarted = nil
	r.log.mu.Unlock()
	if !hooked || hookErr != nil || !errors.Is(err, errClosed) {
		t.Fatalf("the Run answered %v (closed at tool_started: %v, %v); want errClosed", err, hooked, hookErr)
	}
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("Close did not return after the Run ended")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the closed Run wrote %d results (%+v)", n, res)
	}
	if kept, ok := closing.keptAttempt(r.sid, call); !ok || kept.Attempt == uuid.Nil || kept.proven() != nil {
		t.Fatalf("the closed Run kept %+v, %v; want its admitted attempt, with no proof yet", kept, ok)
	}
	s := closing.heldState(r.sid)
	if s == nil {
		t.Fatal("the closed executor dropped the session's generation state")
	}
	s.mu.Lock()
	uses := s.uses
	s.mu.Unlock()
	if uses < 1 {
		t.Fatalf("the closed executor holds %d uses of the session's generation; want the Run's use kept, as a closing executor releases nothing", uses)
	}
}

// restartSettles waits for the rig's reopened executor to end call from what the closed one left,
// and checks that it ended once, not started, with its record gone and its one right reading
// right. The restart's not_started closes no consumed right: a right the closed Run left consumed
// stays "consumed" for the adoption, the drain or a fence.
func restartSettles(t *testing.T, r *rig, call string, right string) {
	t.Helper()
	testwait.Eventually(t, "the restarted executor to end "+call+" not started", func() bool {
		_, n, _ := r.log.result(t, r.sid, call)
		_, kept := r.e.keptAttempt(r.sid, call)
		return n > 0 && !kept && r.record(call) == nil
	})
	settledOnce(t, r, call, event.StatusNotStarted, right)
}

// A Run that names a directory other than the session's workspace is refused when the log is
// asked for the call's right, before anything is reserved or cloned. It answers ErrNotStarted
// saying the workspace changed, writes no result, since the fenced door takes a not_started only
// for the session's workspace, and leaves the call no right and no kept attempt. Control: the
// same call in the session's workspace then runs.
func TestARunInAnotherDirectoryReservesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "moved-away"
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	moved := run
	moved.Dir = other
	err = r.e.Run(ctx, moved)
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrWorkspaceChanged) || !strings.Contains(err.Error(), "workspace changed") {
		t.Fatalf("the Run in another directory answered %v; want ErrNotStarted saying the workspace changed", err)
	}
	if fileExists(filepath.Join(other, "ran")) {
		t.Fatal("the tool ran in the other directory")
	}
	refusedEndedNothing(t, r, call)
	if rights := r.log.LaunchTicketsForTest(t, ctx, r.sid, call); len(rights) != 0 {
		t.Fatalf("the refused Run left the call the rights %v; want none", rights)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); ok {
		t.Fatalf("the refused Run kept %+v", kept)
	}

	if err := r.e.Run(ctx, run); err != nil {
		t.Fatalf("the Run in the session's workspace answered %v", err)
	}
	if res := r.result(call); res.Status != event.StatusOK {
		t.Fatalf("the call ended %+v; want it run in the session's workspace", res)
	}
}

// failNotStartedOnce runs call on an executor whose first not_started write fails, and checks
// the state that leaves: no result, no record, the kept attempt with the proof that its gate
// stayed shut, and the attempt's right handed off to the helper the reaper made, which the Run
// aborted. The log never closes a consumed right on the gate's proof.
func failNotStartedOnce(t *testing.T, r *rig, call string) {
	t.Helper()
	log := &failingNotStarted{Log: r.log}
	log.fail.Store(1)
	r.reopenWith(log)
	if err := r.e.Run(testwait.Context(t), r.command(call, shellArgs{Command: `echo ran >> ran`})); err == nil || errors.Is(err, command.ErrNotStarted) {
		t.Fatalf("the Run whose not_started failed answered %v; want a refusal that is not settled", err)
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the failed write left %d results (%+v)", n, res)
	}
	if rec := r.record(call); rec != nil {
		t.Fatalf("the Run left the record %+v", rec)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); !ok || kept.proven() == nil {
		t.Fatalf("the Run kept %+v, %v; want the attempt with the proof that its gate stayed shut", kept, ok)
	}
	if rights := r.log.LaunchTicketsForTest(t, testwait.Context(t), r.sid, call); !slices.Equal(rights, []string{"closed/handoff"}) {
		t.Fatalf("the call's rights are %v; want its one right handed off to the aborted helper", rights)
	}
}

// settledOnce checks that the call ended once, with the status given, that its one right reads
// right, that no tool ran, and that no attempt is still kept for it. A Run that aborted the helper
// handed the right off ("closed/handoff"); a launch refused before any clone closed it as an abort
// on the reaper's proof ("closed/abort"); a right a Run left consumed stays consumed, since a
// not_started does not close a consumed right.
func settledOnce(t *testing.T, r *rig, call string, status event.ResultStatus, right string) {
	t.Helper()
	if fileExists(r.file("ran")) {
		t.Fatal("the tool ran")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 1 || res.Status != status {
		t.Fatalf("the log holds %d results for the call (%+v); want one %s", n, res, status)
	}
	if rights := r.log.LaunchTicketsForTest(t, testwait.Context(t), r.sid, call); !slices.Equal(rights, []string{right}) {
		t.Fatalf("the call's rights are %v; want its one right %s", rights, right)
	}
	if kept, ok := r.e.keptAttempt(r.sid, call); ok {
		t.Fatalf("the settled call still keeps its attempt %+v", kept)
	}
}

// killHeld kills the toolwrap a call's record names, and its held group, and waits until the
// toolwrap is gone. It answers an error rather than failing, so a log hook can call it.
func killHeld(path string) error {
	rec, err := toolwrap.ReadRecord(path)
	if err != nil || rec == nil || rec.Supervisor <= 0 {
		return fmt.Errorf("the held call's record is %+v (%v); want one that names its toolwrap", rec, err)
	}
	_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
	if rec.PGID > 0 {
		_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
	}
	for deadline := time.Now().Add(10 * time.Second); toolwrap.Alive(rec.Supervisor, rec.SupervisorStart); {
		if time.Now().After(deadline) {
			return fmt.Errorf("toolwrap %d outlived its SIGKILL", rec.Supervisor)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}
