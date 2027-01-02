package actors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type recoveryOwners struct {
	*fakeOwners
	recMu    sync.Mutex
	recs     map[string]Recovery
	onRecord func(Sleep, Recovery)
	// failPhase fails the next write of a recovery whose sleep is in that phase, as a daemon cut
	// before the write does; failed counts the writes it failed.
	failPhase string
	failed    int
}

func (o *recoveryOwners) Recovery(ctx context.Context, uid string) (Owner, Sleep, Recovery, error) {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	f := o.fakeOwners
	f.mu.Lock()
	row := f.byUID(uid)
	if row == nil || row.closed {
		f.mu.Unlock()
		return Owner{}, Sleep{}, Recovery{}, fmt.Errorf("%w: %s", ErrNoOwner, uid)
	}
	owner, sleep := row.Owner, f.sleeps[uid]
	f.mu.Unlock()
	rec := o.recs[uid]
	rec.Template = owner.Template
	rec.Restarts, rec.TemplateUIDs = slices.Clone(rec.Restarts), maps.Clone(rec.TemplateUIDs)
	return owner, sleep, rec, nil
}

func (o *recoveryOwners) RecordRecovery(ctx context.Context, uid string, revision int64, sleep Sleep, rec Recovery) (Owner, error) {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	if o.failPhase != "" && sleep.Phase == o.failPhase {
		o.failPhase = ""
		o.failed++
		return Owner{}, errors.New("the owner store did not take the write")
	}
	owner, err := o.fakeOwners.RecordSleep(ctx, uid, revision, sleep)
	if err != nil {
		return Owner{}, err
	}
	rec.Restarts, rec.TemplateUIDs = slices.Clone(rec.Restarts), maps.Clone(rec.TemplateUIDs)
	o.recs[uid] = rec
	if o.onRecord != nil {
		o.onRecord(sleep, rec)
	}
	if rec.Template == "" {
		return owner, nil
	}
	f := o.fakeOwners
	f.mu.Lock()
	defer f.mu.Unlock()
	if row := f.byUID(uid); row != nil && !row.closed {
		row.Template = rec.Template
		return row.Owner, nil
	}
	return owner, nil
}

func (o *recoveryOwners) recoveryOf(uid string) Recovery {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	rec := o.recs[uid]
	rec.Restarts, rec.TemplateUIDs = slices.Clone(rec.Restarts), maps.Clone(rec.TemplateUIDs)
	return rec
}

func (o *recoveryOwners) put(uid string, sleep Sleep, change func(*Recovery)) {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	rec := o.recs[uid]
	change(&rec)
	o.recs[uid] = rec
	o.setSleep(uid, sleep)
}

func (o *recoveryOwners) failNext(phase string) {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	o.failPhase = phase
}

func (o *recoveryOwners) failures() int {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	return o.failed
}

func (o *recoveryOwners) watch(record func(Sleep, Recovery)) {
	o.recMu.Lock()
	defer o.recMu.Unlock()
	o.onRecord = record
}

type stopProofSpy struct {
	mu        sync.Mutex
	stopped   StopSource
	finished  time.Time
	heartbeat bool
	reads     int
	drainEnds time.Time
}

func (p *stopProofSpy) Locate(_ context.Context, activation string, placement substrate.Placement) (Worker, error) {
	return Worker{Activation: activation, Placement: placement, NodeUID: "uid-of-" + placement.Node, Instance: "instance-of-" + placement.Node, InstanceID: 7}, nil
}

func (p *stopProofSpy) Stopped(_ context.Context, worker Worker) (StopSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	if p.heartbeat && !p.finished.IsZero() && worker.Finished.Equal(p.finished) {
		return StopKubelet, nil
	}
	return p.stopped, nil
}

func (p *stopProofSpy) DrainEnds(context.Context, Worker) (time.Time, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.drainEnds, nil
}

func (p *stopProofSpy) readCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

func (p *stopProofSpy) kubeletAfter(finished time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finished = finished
}

func (p *stopProofSpy) beat() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.heartbeat = true
}

func (p *stopProofSpy) confirm(source StopSource) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = source
}

type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func newRecoveryRig(t *testing.T, opts ...func(*Options)) (*rig, *recoveryOwners, *stopProofSpy) {
	t.Helper()
	proof := &stopProofSpy{}
	var owners *recoveryOwners
	g := newRig(t, append([]func(*Options){func(o *Options) {
		owners = &recoveryOwners{fakeOwners: o.Owners.(*fakeOwners), recs: map[string]Recovery{}}
		o.Owners = owners
		o.StopProof = proof
	}}, opts...)...)
	g.keepChildren = true
	return g, owners, proof
}

func spawnTester(t *testing.T, g *rig, owners *recoveryOwners) Owner {
	t.Helper()
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	actor := g.owner(testIssue)
	if worker := owners.recoveryOf(actor.UID).Worker; worker.Activation == "" || worker.PodUID == "" || worker.Template != issueTemplate {
		t.Fatalf("the spawn recorded no worker of the actor's activation: %+v", worker)
	}
	untilBoots(t, g, 1)
	return actor
}

func spawnSaved(t *testing.T, g *rig, owners *recoveryOwners) Owner {
	t.Helper()
	actor := spawnTester(t, g, owners)
	owners.put(actor.UID, owners.sleepOf(actor.UID), func(rec *Recovery) { rec.Snapshot = issueTemplate })
	return actor
}

func wake(g *rig, actor Owner) error {
	_, err := g.r.SettleIssue(g.ctx, actor.UID, true)
	return err
}

func boots(t *testing.T, g *rig) []string {
	t.Helper()
	data, err := os.ReadFile(g.boots)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' })
}

func untilBootedOn(t *testing.T, g *rig, template string) {
	t.Helper()
	untilTrue(t, "the latest boot of the actor on its template "+template, func() bool {
		all := boots(t, g)
		return len(all) > 0 && strings.HasSuffix(all[len(all)-1], " "+template)
	})
}

func untilBoots(t *testing.T, g *rig, want int) {
	t.Helper()
	untilTrue(t, "the actor's process count", func() bool { return len(boots(t, g)) >= want })
	time.Sleep(300 * time.Millisecond)
	if got := boots(t, g); len(got) != want {
		t.Fatalf("the actor's template started %d processes (%v), want %d", len(got), got, want)
	}
}

func untilTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lifecycleCalls(g *rig, from int) []string {
	var out []string
	for _, call := range g.callLog()[from:] {
		if !strings.HasPrefix(call, "SuspendActor") {
			out = append(out, call)
		}
	}
	return out
}

func alertsOf(g *rig, kind string) []string {
	var out []string
	for _, alert := range g.alerts.all() {
		if strings.HasPrefix(alert, kind+" ") {
			out = append(out, alert)
		}
	}
	return out
}

func suspendAsleep(t *testing.T, g *rig, owners *recoveryOwners, actor Owner, saved bool) {
	t.Helper()
	suspended, err := g.client.SuspendActor(g.ctx, refOf(actor))
	if err != nil {
		t.Fatal(err)
	}
	if suspended.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s after its suspend, not suspended", suspended.State)
	}
	owners.put(actor.UID, Sleep{Suspended: true}, func(rec *Recovery) {
		rec.Saved, rec.Version, rec.Snapshot = saved, suspended.Version, suspended.Template
	})
	link := g.r.links.Link(actor.UID, actor.UID)
	if link == nil {
		t.Fatal("the actor has no launcher link to cut")
	}
	link.Close()
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
}

func lastRestart(t *testing.T, rec Recovery) Restart {
	t.Helper()
	if len(rec.Restarts) == 0 {
		t.Fatal("the record holds no restart")
	}
	return rec.Restarts[len(rec.Restarts)-1]
}

// The owner reverts a crashed actor only once its old worker is confirmed stopped: crash events,
// worker losses and wakes before that send no RevertActor and raise the stop alert. Once the stop
// can be confirmed, the owner's own retry reads it with no later event, and the actor starts cold on
// its twin template with the restart recorded.
func TestACrashedActorIsRevertedOnlyAfterItsOldWorkerIsConfirmedStopped(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	actor := spawnSaved(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	crashAt(t, g, actor)
	for range 3 {
		if err := g.r.ActorCrashed(g.ctx, actor.UID, "the worker stopped", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := g.r.WorkerGone(g.ctx, WorkerLoss{PodUID: worker.PodUID}); err != nil {
			t.Fatal(err)
		}
		_ = wake(g, actor)
		untilTrue(t, "the recovery's steps", g.r.recoveries.idle)
	}
	if calls := slices.DeleteFunc(g.callLog(), func(call string) bool { return call != "RevertActor" }); len(calls) != 0 {
		t.Fatalf("%d RevertActor calls went out before the old worker was confirmed stopped", len(calls))
	}
	if alerts := alertsOf(g, "actor-stop-unconfirmed"); len(alerts) == 0 {
		t.Fatalf("no actor-stop-unconfirmed alert; alerts: %q", g.alerts.all())
	}
	if phase := owners.sleepOf(actor.UID).Phase; phase != PhaseConfirming {
		t.Fatalf("the actor's transition is in phase %q, not %q", phase, PhaseConfirming)
	}
	from := len(g.callLog())
	proof.confirm(StopCompute)
	untilRecovered(t, g, owners, actor, from)
	rec := owners.recoveryOf(actor.UID)
	if restart := lastRestart(t, rec); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
	if rec.Worker.Template != issueColdTemplate || rec.Worker.Activation == worker.Activation {
		t.Fatalf("the recorded worker %+v is not a new activation of %s", rec.Worker, issueColdTemplate)
	}
	untilBoots(t, g, 2)
}

// A worker loss records the end that the event's pod object showed, as progress of the kubelet's
// proof, and the owner reads the stop again with backoff. Once the node's heartbeat follows that
// end, the kubelet's proof, which needs the recorded end since the pod object is gone, confirms the
// stop with no later event, and the actor starts cold.
func TestAWorkerLossRecordsThePodsEndAndTheStopIsReadAgainWithNoEvent(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	actor := spawnSaved(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	crashAt(t, g, actor)
	finished := time.Date(2027, 1, 1, 21, 0, 0, 0, time.UTC)
	proof.kubeletAfter(finished)
	if err := g.r.WorkerGone(g.ctx, WorkerLoss{PodUID: worker.PodUID, Finished: finished}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the pod's end recorded with the recovery", func() bool {
		return owners.recoveryOf(actor.UID).Worker.Finished.Equal(finished) && owners.sleepOf(actor.UID).Phase == PhaseConfirming
	})
	reads := proof.readCount()
	untilTrue(t, "two more reads of the stop with no event", func() bool { return proof.readCount() >= reads+2 })
	from := len(g.callLog())
	if calls := slices.DeleteFunc(g.callLog(), func(call string) bool { return call != "RevertActor" }); len(calls) != 0 {
		t.Fatalf("%d RevertActor calls went out before the node's heartbeat followed the pod's end", len(calls))
	}
	proof.beat()
	untilRecovered(t, g, owners, actor, from)
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseWorkerGone || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseWorkerGone)
	}
}

// The owner places a crash event by Agent Substrate's own clock. The recorded worker's Started is
// Agent Substrate's time of the write that set the activation running, not the daemon's clock, which
// here runs an hour ahead. An event written at that time or later, by Agent Substrate's clock, is of
// that activation and starts its recovery. An event that comes
// while the record holds a cold resume is held, since the activation that resume starts is not yet
// recorded. A node deletion of the recorded node's name and another UID is of another node, and
// starts no recovery.
func TestACrashIsPlacedByAgentSubstratesClockAndANodeByItsUID(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.Now = func() time.Time { return time.Now().Add(time.Hour) } })
	actor := spawnTester(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	if worker.Started.IsZero() || worker.NodeUID == "" || worker.Worker == "" || worker.Epoch != 1 {
		t.Fatalf("the spawn recorded no start, node UID, Worker or epoch for the worker of its activation: %+v", worker)
	}
	if worker.Started.After(time.Now()) {
		t.Fatalf("the worker's Started %v is after Agent Substrate's clock %v: it came from the daemon's clock", worker.Started, time.Now())
	}
	if err := g.r.WorkerGone(g.ctx, WorkerLoss{Node: worker.Node, NodeUID: "uid-of-an-earlier-node"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if sleep := owners.sleepOf(actor.UID); sleep.Transition != "" {
		t.Fatalf("the deletion of another node of the same name recorded the transition %+v", sleep)
	}
	resuming := Sleep{Transition: newTransition("cold", CauseCrashed, actor.UID, time.Now()), Phase: PhaseColdResuming}
	owners.put(actor.UID, resuming, func(*Recovery) {})
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "a crash during a resume", worker.Started); !errors.Is(err, ErrCrashHeld) {
		t.Fatalf("a crash event during a cold resume answered %v, not ErrCrashHeld", err)
	}
	if sleep := owners.sleepOf(actor.UID); sleep.Transition != resuming.Transition || sleep.Phase != resuming.Phase {
		t.Fatalf("a held crash event changed the record to %+v", sleep)
	}
	owners.put(actor.UID, Sleep{}, func(*Recovery) {})
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	if sleep := owners.sleepOf(actor.UID); sleep.Phase != PhaseConfirming {
		t.Fatalf("a crash event written after the activation's start by Agent Substrate's clock recorded %+v, not its recovery", sleep)
	}
}

// A recovery whose lifecycle call is held holds up no other actor. While the first actor's
// RevertActor is held, with its lock, a node loss that names both actors' node starts the second
// actor cold, and the first finishes once its call is answered.
func TestARecoveryHeldOnOneActorHoldsUpNoOtherActor(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	first := spawnTester(t, g, owners)
	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	second := g.owner(otherIssue)
	untilBoots(t, g, 2)
	const shared = "uid-of-the-shared-node"
	for _, actor := range []Owner{first, second} {
		owners.put(actor.UID, Sleep{}, func(rec *Recovery) { rec.Worker.NodeUID, rec.Snapshot = shared, issueTemplate })
		crashAt(t, g, actor)
	}
	release := make(chan struct{})
	g.mu.Lock()
	g.holdRevert[first.UID] = release
	g.mu.Unlock()
	released := false
	t.Cleanup(func() {
		if !released {
			close(release)
		}
	})
	if err := g.r.ActorCrashed(g.ctx, first.UID, "the node went", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the first actor's RevertActor, held", func() bool { return slices.Contains(g.callLog(), "RevertActor") })
	gone := make(chan error, 1)
	go func() { gone <- g.r.WorkerGone(g.ctx, WorkerLoss{Node: "shared", NodeUID: shared}) }()
	untilTrue(t, "the second actor's cold start while the first is held", func() bool {
		return owners.recoveryOf(second.UID).Worker.Template == issueColdTemplate && owners.sleepOf(second.UID).Transition == ""
	})
	if err := <-gone; err != nil {
		t.Fatal(err)
	}
	if template := owners.recoveryOf(first.UID).Worker.Template; template == issueColdTemplate {
		t.Fatal("the first actor started cold while its RevertActor was held")
	}
	released = true
	close(release)
	untilTrue(t, "the first actor's cold start once its call is answered", func() bool {
		return owners.recoveryOf(first.UID).Worker.Template == issueColdTemplate && owners.sleepOf(first.UID).Transition == ""
	})
}

// At the daemon's start the sweep takes the loss of a recorded worker that its look finds gone, as
// a watch event does, and a look that finds the worker present starts nothing.
func TestTheBootSweepTakesTheLossOfAWorkerThatWentWhileNoDaemonWatched(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	actor := spawnSaved(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	var looked []string
	present := func(w Worker) (WorkerLoss, bool) {
		looked = append(looked, w.PodUID)
		return WorkerLoss{}, false
	}
	if err := g.r.SweepWorkers(g.ctx, present); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(looked, []string{worker.PodUID}) {
		t.Fatalf("the sweep looked at the workers %q, want the recorded %q", looked, worker.PodUID)
	}
	time.Sleep(300 * time.Millisecond)
	if sleep := owners.sleepOf(actor.UID); sleep.Transition != "" {
		t.Fatalf("a sweep that found the worker present recorded %+v", sleep)
	}
	crashAt(t, g, actor)
	gone := func(w Worker) (WorkerLoss, bool) { return WorkerLoss{PodUID: w.PodUID}, w.PodUID == worker.PodUID }
	if err := g.r.SweepWorkers(g.ctx, gone); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the recovery the sweep recorded", func() bool { return owners.sleepOf(actor.UID).Phase == PhaseConfirming })
	from := len(g.callLog())
	proof.confirm(StopCompute)
	untilRecovered(t, g, owners, actor, from)
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseWorkerGone {
		t.Fatalf("the restart record is %+v, want one caused by %q", restart, CauseWorkerGone)
	}
}

// A crash in a live worker, which no kubelet, Compute Engine or Worker epoch confirms, recovers once
// PID 1 of the recorded activation answers on the actor's link that it ended every other process.
// While PID 1 ends none, the actor stays stopped and the owner asks again.
func TestACrashInALiveWorkerRecoversOncePIDOneEndsTheActivationsProcesses(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnSaved(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	g.mu.Lock()
	g.keepChildren = true
	g.mu.Unlock()
	crashAt(t, g, actor)
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "a probe timed out", time.Now()); err != nil {
		t.Fatal(err)
	}
	asked := func() []string {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.endChildren[actor.UID])
	}
	untilTrue(t, "two asks of PID 1", func() bool { return len(asked()) >= 2 })
	if calls := slices.DeleteFunc(g.callLog(), func(call string) bool { return call != "RevertActor" }); len(calls) != 0 {
		t.Fatalf("%d RevertActor calls went out while PID 1 ended no process", len(calls))
	}
	from := len(g.callLog())
	g.mu.Lock()
	g.keepChildren = false
	g.mu.Unlock()
	untilRecovered(t, g, owners, actor, from)
	for _, activation := range asked() {
		if activation != worker.Activation {
			t.Fatalf("the owner asked PID 1 to end the processes of activation %s, not the recorded %s", activation, worker.Activation)
		}
	}
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
}

// A drain's suspend ends when the worker's drain ends, as the worker pod's deletion gives it, not
// 30 minutes after PID 1's notice. An actor not saved by then goes to recovery and starts cold
// once its old worker is confirmed stopped.
func TestADrainsSuspendEndsWithTheWorkersDrainAndTheActorRecovers(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	actor := spawnSaved(t, g, owners)
	activation := owners.recoveryOf(actor.UID).Worker.Activation
	drainBy := time.Now().Add(time.Second)
	proof.mu.Lock()
	proof.drainEnds = drainBy
	proof.mu.Unlock()
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	g.mu.Lock()
	g.holdSuspend = hold
	pid1 := g.pid1[actor.UID]
	g.mu.Unlock()
	if err := pid1.WriteFrame(shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: activation}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the actor in recovery after the drain's end", func() bool { return owners.sleepOf(actor.UID).Phase == PhaseConfirming })
	if got := owners.recoveryOf(actor.UID).Worker.DrainBy; !got.Equal(drainBy) {
		t.Fatalf("the owner recorded the drain's end as %v, not %v from the worker pod's deletion", got, drainBy)
	}
	g.mu.Lock()
	deadlines := slices.Clone(g.suspendDeadlines)
	g.mu.Unlock()
	if len(deadlines) == 0 {
		t.Fatal("the drain called no SuspendActor")
	}
	for _, deadline := range deadlines {
		if !deadline.Equal(drainBy) {
			t.Fatalf("SuspendActor ran under the deadline %v, not the drain's end %v", deadline, drainBy)
		}
	}
	if !slices.ContainsFunc(g.alerts.all(), func(alert string) bool { return strings.HasPrefix(alert, "actor-drain-unsaved ") }) {
		t.Fatalf("no actor-drain-unsaved alert; alerts: %q", g.alerts.all())
	}
	crashAt(t, g, actor)
	from := len(g.callLog())
	proof.confirm(StopKubelet)
	untilRecovered(t, g, owners, actor, from)
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseDrain || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseDrain)
	}
	noReads(t, g, actor, "the drain and its recovery")
}

// A daemon that starts while a record holds a drain's suspend finishes the suspend inside the
// drain, and after the drain's end calls no suspend and recovers the actor.
func TestADaemonThatStartsMidDrainSuspendsInsideTheDrainAndRecoversAfterIt(t *testing.T) {
	t.Parallel()
	midDrain := func(t *testing.T, drainBy time.Time) (*rig, *recoveryOwners, Owner, int) {
		g, owners, _ := newRecoveryRig(t)
		actor := spawnTester(t, g, owners)
		from := len(g.callLog())
		owners.put(actor.UID, Sleep{Transition: newTransition("drain", CauseDrain, actor.UID, time.Now()), Phase: PhaseDrainSuspending},
			func(rec *Recovery) { rec.Worker.DrainBy = drainBy })
		if err := g.r.SweepWorkers(g.ctx, func(Worker) (WorkerLoss, bool) { return WorkerLoss{}, false }); err != nil {
			t.Fatal(err)
		}
		return g, owners, actor, from
	}
	t.Run("inside the drain", func(t *testing.T) {
		g, owners, actor, from := midDrain(t, time.Now().Add(time.Minute))
		untilTrue(t, "the drain's suspend finished and the actor resumed", func() bool {
			sleep := owners.sleepOf(actor.UID)
			return !sleep.Suspended && sleep.Transition == "" && slices.Contains(g.callLog()[from:], "ResumeActor")
		})
		calls := g.callLog()[from:]
		if suspend, resume := slices.Index(calls, "SuspendActor"), slices.Index(calls, "ResumeActor"); suspend < 0 || suspend > resume || slices.Contains(calls, "RevertActor") {
			t.Fatalf("the drain called %q, want a suspend and then a warm resume", calls)
		}
		if reads := g.reads.Load(); reads != 0 {
			t.Fatalf("the drain read the actor's state %d times", reads)
		}
	})
	t.Run("after the drain", func(t *testing.T) {
		g, owners, actor, from := midDrain(t, time.Now().Add(-time.Minute))
		untilTrue(t, "the actor in recovery", func() bool { return owners.sleepOf(actor.UID).Phase == PhaseConfirming })
		if slices.Contains(g.callLog()[from:], "SuspendActor") {
			t.Fatalf("the owner called SuspendActor after the drain's end: %q", g.callLog()[from:])
		}
		if reads := g.reads.Load(); reads != 0 {
			t.Fatalf("the drain read the actor's state %d times", reads)
		}
	})
}

func crashAt(t *testing.T, g *rig, actor Owner) {
	t.Helper()
	if _, err := g.ate.Crash(&ateapi.ObjectRef{Atespace: actor.Atespace, Name: actor.Name}, actor.UID); err != nil {
		t.Fatal(err)
	}
}

func untilRecovered(t *testing.T, g *rig, owners *recoveryOwners, actor Owner, from int) {
	t.Helper()
	want := []string{"RevertActor", "UpdateActor " + issueColdTemplate, "ResumeActor"}
	untilTrue(t, "the cold start", func() bool {
		return len(lifecycleCalls(g, from)) >= len(want) && owners.sleepOf(actor.UID).Transition == ""
	})
	if got := lifecycleCalls(g, from); !slices.Equal(got, want) {
		t.Fatalf("the recovery called %q, want %q", got, want)
	}
	untilBootedOn(t, g, issueColdTemplate)
	if reads := g.reads.Load(); reads != 0 {
		t.Fatalf("the recovery read actor state %d times, want none", reads)
	}
}

func TestASuspendWhoseSaveIsNotConfirmedResumesColdOnTheTwinTemplate(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, false)
	from := len(g.callLog())
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	if got, want := lifecycleCalls(g, from), []string{"RevertActor", "UpdateActor " + issueColdTemplate, "ResumeActor"}; !slices.Equal(got, want) {
		t.Fatalf("the wake called %q, want %q", got, want)
	}
	rec := owners.recoveryOf(actor.UID)
	if restart := lastRestart(t, rec); restart.Cause != CauseUnconfirmedSave || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseUnconfirmedSave)
	}
	if rec.Worker.Template != issueColdTemplate {
		t.Fatalf("the actor runs on template %q, not the twin %q", rec.Worker.Template, issueColdTemplate)
	}
	untilBoots(t, g, 2)
}

func TestADeadAgentIsStartedOnlyAfterItsLauncherAnswersTheStop(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	spawnTester(t, g, owners)
	token := g.spec(testIssue, claim.RoleTester, 2).Claim
	hold := make(chan struct{})
	g.mu.Lock()
	g.holdStop = hold
	g.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2))
		done <- err
	}()
	untilTrue(t, "the stop of generation 1 at the launcher", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.ContainsFunc(g.commands[token], func(frame shimwire.Frame) bool {
			_, stop := frame.(shimwire.LauncherStop)
			return stop
		})
	})
	time.Sleep(500 * time.Millisecond)
	if _, started := g.launcherStart(token, 2); started {
		t.Fatal("generation 2 was started before the launcher answered the stop of generation 1")
	}
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, started := g.launcherStart(token, 2); !started {
		t.Fatal("generation 2 was not started after the launcher answered the stop")
	}
}

func TestFailedAgentStartsAlertAfterFifteenMinutesAndEachRestartIsRecorded(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := &testClock{at: start}
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.Now = clock.now })
	actor := spawnTester(t, g, owners)
	g.refuseStart.Store(true)
	starts := []struct {
		after  time.Duration
		alerts int
	}{{0, 0}, {5 * time.Minute, 0}, {15*time.Minute - 10*time.Second, 0}, {15 * time.Minute, 1}, {20 * time.Minute, 1}}
	for i, step := range starts {
		clock.set(start.Add(step.after))
		generation := uint64(i + 2)
		if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, generation)); err == nil {
			t.Fatalf("the start of generation %d succeeded, and the launcher refused it", generation)
		}
		if alerts := alertsOf(g, "actor-agent-failed-starts"); len(alerts) != step.alerts {
			t.Fatalf("after failed starts for %s there are %d failed-starts alerts (%q), want %d", step.after, len(alerts), alerts, step.alerts)
		}
	}
	var restarts []Restart
	for _, restart := range owners.recoveryOf(actor.UID).Restarts {
		if restart.Cause == CauseAgentExited {
			restarts = append(restarts, restart)
		}
	}
	if len(restarts) != len(starts) {
		t.Fatalf("the record holds %d agent restarts for %d starts: %+v", len(restarts), len(starts), restarts)
	}
	for i, restart := range restarts {
		if restart.Generation != uint64(i+2) || !restart.Failed || restart.Role == "" {
			t.Fatalf("agent restart %d is %+v", i, restart)
		}
	}
}

// The failed-starts alert comes 15 minutes after the first failed start that the owner record
// holds, with no start after it, and a daemon that starts again takes that first failed start
// from the record.
func TestTheFailedStartsAlertComesOnItsOwnAndAfterARestartFromTheRecord(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := &testClock{at: start}
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.Now = clock.now })
	spawnTester(t, g, owners)
	g.refuseStart.Store(true)
	for i, after := range []time.Duration{0, FailedStartsAlertAfter - 300*time.Millisecond} {
		clock.set(start.Add(after))
		if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, uint64(i+2))); err == nil {
			t.Fatalf("the start of generation %d succeeded, and the launcher refused it", i+2)
		}
	}
	if alerts := alertsOf(g, "actor-agent-failed-starts"); len(alerts) != 0 {
		t.Fatalf("a failed-starts alert before 15 minutes: %q", alerts)
	}
	untilTrue(t, "the failed-starts alert with no later start", func() bool { return len(alertsOf(g, "actor-agent-failed-starts")) == 1 })
	g.r.stopFailedStarts()
	if err := g.r.watchRecordedFailedStarts(g.ctx); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the failed-starts alert after a restart", func() bool { return len(alertsOf(g, "actor-agent-failed-starts")) == 2 })
	if alerts := alertsOf(g, "actor-agent-failed-starts"); !strings.Contains(alerts[1], start.Format(time.RFC3339)) {
		t.Fatalf("the alert after the restart names no first failed start at %s: %q", start.Format(time.RFC3339), alerts[1])
	}
}

func TestADrainSuspendsTheActorAndResumesTheSameProcess(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	activation := owners.recoveryOf(actor.UID).Worker.Activation
	g.mu.Lock()
	pid1 := g.pid1[actor.UID]
	g.mu.Unlock()
	from := len(g.callLog())
	if err := pid1.WriteFrame(shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: activation}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the drain taken", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Contains(g.drains[actor.UID], "drain-1")
	})
	untilTrue(t, "the actor resumed after the drain", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return !sleep.Suspended && sleep.Transition == "" && slices.Contains(g.callLog()[from:], "ResumeActor")
	})
	calls := g.callLog()[from:]
	if suspend, resume := slices.Index(calls, "SuspendActor"), slices.Index(calls, "ResumeActor"); suspend < 0 || suspend > resume {
		t.Fatalf("the drain called %q, want a suspend and then a resume", calls)
	}
	if slices.Contains(calls, "RevertActor") || slices.ContainsFunc(calls, func(call string) bool { return strings.HasPrefix(call, "UpdateActor") }) {
		t.Fatalf("the drain of a saved actor started it cold: %q", calls)
	}
	untilBoots(t, g, 1)
	noReads(t, g, actor, "the drain and its resume")
}

// The records of one drain name what a reader needs to order the drain and tie it to Agent Substrate: the activation that
// the drain stops, when PID 1 got its SIGTERM and when the owner took the notice; when SuspendActor answered and the
// snapshot that a resume restores; and the activation that the resume started. Each record names the actor's UID and the
// drain's transition.
//
// Controls (run first): the resume starts a new activation, and the save makes a snapshot past every snapshot from before
// the drain, so a record of the old activation or of an older snapshot fails.
func TestADrainRecordsItsSIGTERMItsSaveAndItsResume(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.Log = slog.New(slog.NewJSONHandler(logs, nil)) })
	actor := spawnTester(t, g, owners)
	activation := owners.recoveryOf(actor.UID).Worker.Activation
	before, ok := g.actorState(actor)
	if !ok || before.ActivationUID != activation {
		t.Fatalf("Agent Substrate holds %+v (found %t) before the drain, want activation %s", before, ok, activation)
	}
	g.mu.Lock()
	pid1 := g.pid1[actor.UID]
	g.mu.Unlock()
	signaled := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	if err := pid1.WriteFrame(shimwire.LauncherDrain{ID: "drain-1", Reason: shimwire.LauncherDrainSIGTERM, ActivationUID: activation, Signaled: signaled}); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the record of the drain's resume", func() bool {
		return len(actorRecords(t, logs, DrainResumedRecord, actor.UID)) > 0
	})
	after, ok := g.actorState(actor)
	if !ok || after.ActivationUID == "" {
		t.Fatalf("Agent Substrate holds %+v (found %t) after the drain, want a running activation", after, ok)
	}
	if after.ActivationUID == activation {
		t.Fatalf("CONTROL: the resume kept the activation %q, so a record of the old activation cannot fail", activation)
	}
	var newest int32
	for _, snap := range before.Snapshots {
		newest = max(newest, snap.Generation)
	}
	var save *substrate.Snapshot
	for _, snap := range after.Snapshots {
		if snap.Generation > newest && snap.Fidelity == substrate.FidelityMemory {
			save = &snap
		}
	}
	if save == nil || save.UUID == "" {
		t.Fatalf("CONTROL: Agent Substrate lists no memory snapshot past generation %d after the drain (%+v), so a record of an older snapshot cannot fail", newest, after.Snapshots)
	}

	notice := onlyRecord(t, logs, DrainSuspendRecord, actor.UID)
	saved := onlyRecord(t, logs, DrainSuspendedRecord, actor.UID)
	resumed := onlyRecord(t, logs, DrainResumedRecord, actor.UID)
	transition, _ := notice["transition"].(string)
	if transition == "" || saved["transition"] != transition || resumed["transition"] != transition {
		t.Errorf("the drain's records name the transitions %v, %v and %v, want one transition", notice["transition"], saved["transition"], resumed["transition"])
	}
	if notice["reason"] != shimwire.LauncherDrainSIGTERM || notice["activation"] != activation {
		t.Errorf("the record of the notice names reason %v and activation %v, want %s and %s", notice["reason"], notice["activation"], shimwire.LauncherDrainSIGTERM, activation)
	}
	sent, received := recordTime(t, notice, "signaled"), recordTime(t, notice, "received")
	if !sent.Equal(signaled) || received.Before(sent) {
		t.Errorf("the record of the notice names the SIGTERM at %s and the receipt at %s, want the SIGTERM at %s and the receipt after it", sent, received, signaled)
	}
	if at := recordTime(t, saved, "saved"); at.Before(received) {
		t.Errorf("the record of the save names %s, before the notice's receipt at %s", at, received)
	}
	if saved["activation"] != activation {
		t.Errorf("the record of the save names activation %v, want the drained activation %s", saved["activation"], activation)
	}
	snap, _ := saved["snapshot"].(map[string]any)
	if snap["uuid"] != save.UUID || snap["generation"] != float64(save.Generation) || snap["fidelity"] != "SNAPSHOT_FIDELITY_MEMORY" {
		t.Errorf("the record of the save names the snapshot %v, want the memory snapshot %s of generation %d that Agent Substrate lists", saved["snapshot"], save.UUID, save.Generation)
	}
	if resumed["before"] != activation || resumed["activation"] != after.ActivationUID || resumed["cold"] != false {
		t.Errorf("the record of the resume names activation %v after %v (cold %v), want %s after %s, not cold", resumed["activation"], resumed["before"], resumed["cold"], after.ActivationUID, activation)
	}
}

// actorRecords are the records of the JSON log logs with the message msg that name the actor's UID.
func actorRecords(t *testing.T, logs *lockedLog, msg, uid string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line is not JSON: %v: %q", err, line)
		}
		if record["msg"] == msg && record["uid"] == uid {
			out = append(out, record)
		}
	}
	return out
}

func onlyRecord(t *testing.T, logs *lockedLog, msg, uid string) map[string]any {
	t.Helper()
	records := actorRecords(t, logs, msg, uid)
	if len(records) != 1 {
		t.Fatalf("the log holds %d records %q of actor %s, want 1:\n%s", len(records), msg, uid, logs.String())
	}
	return records[0]
}

func recordTime(t *testing.T, record map[string]any, key string) time.Time {
	t.Helper()
	text, _ := record[key].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || at.IsZero() {
		t.Fatalf("the record %q names no time %s: %v", record["msg"], key, record[key])
	}
	return at
}

func TestAReleasedTemplateMovesASuspendedActorToTheCurrentTemplate(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, true)
	g.r.actors.IssueTemplate, g.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	from := len(g.callLog())
	if err := g.r.MoveReleased(g.ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := lifecycleCalls(g, from), []string{"UpdateActor " + releasedTemplate}; !slices.Equal(got, want) {
		t.Fatalf("the move called %q, want %q", got, want)
	}
	if template := g.owner(testIssue).Template; template != releasedTemplate {
		t.Fatalf("the owner record names template %q after the move, not %q", template, releasedTemplate)
	}
	if rec := owners.recoveryOf(actor.UID); rec.Owed != CauseRelease || slices.ContainsFunc(rec.Restarts, func(restart Restart) bool { return restart.Cause == CauseRelease }) {
		t.Fatalf("the move recorded %+v, want the release restart owed and none recorded while the actor sleeps", rec)
	}
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	rec := owners.recoveryOf(actor.UID)
	if rec.Worker.Template != releasedTemplate {
		t.Fatalf("the actor runs on template %q after the wake, not %q", rec.Worker.Template, releasedTemplate)
	}
	if restart := lastRestart(t, rec); restart.Cause != CauseRelease || !restart.Cold || rec.Owed != "" {
		t.Fatalf("after the wake the record holds the restart %+v and owes %q, want a cold release restart and none owed", restart, rec.Owed)
	}
	untilBoots(t, g, 2)
	if first := boots(t, g)[0]; !strings.HasSuffix(first, " "+issueTemplate) {
		t.Fatalf("the actor's first boot was %q, not on %s", first, issueTemplate)
	}
	untilBootedOn(t, g, releasedTemplate)
	noReads(t, g, actor, "the move and the wake")
}

// A suspended actor whose save is not confirmed and that a release moved resumes with ResumeActor
// alone: its snapshot was taken on another template object, so the resume restores its volumes only
// (templateReplaced), and a revert adds nothing. Control: an owner that resumes warm only after a
// confirmed save reverts it first.
func TestAMovedActorWhoseSaveIsNotConfirmedResumesWithNoRevert(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, false)
	g.r.actors.IssueTemplate, g.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	if err := g.r.MoveReleased(g.ctx); err != nil {
		t.Fatal(err)
	}
	from := len(g.callLog())
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	if got := lifecycleCalls(g, from); !slices.Equal(got, []string{"ResumeActor"}) {
		t.Fatalf("the wake of the moved actor called %q, want ResumeActor alone", got)
	}
	rec := owners.recoveryOf(actor.UID)
	if restart := lastRestart(t, rec); rec.Worker.Template != releasedTemplate || restart.Cause != CauseRelease || !restart.Cold || rec.Owed != "" {
		t.Fatalf("after the wake the record holds %+v, want the actor on %s with a cold release restart and none owed", rec, releasedTemplate)
	}
	untilBootedOn(t, g, releasedTemplate)
	noReads(t, g, actor, "the move and the wake")
}

// A release leaves a running actor on its template, and the actor's next suspend moves it to the
// released template, which its next resume boots.
func TestARunningActorMovesToTheReleasedTemplateAtItsNextSuspend(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	g.r.actors.IssueTemplate, g.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	from := len(g.callLog())
	if err := g.r.MoveReleased(g.ctx); err != nil {
		t.Fatal(err)
	}
	if calls := lifecycleCalls(g, from); len(calls) != 0 {
		t.Fatalf("the release of a template moved the running actor: %q", calls)
	}
	if _, err := g.r.Serve(g.ctx, actorrequests.OpSuspend, actor.Atespace, actor.UID, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := lifecycleCalls(g, from), []string{"UpdateActor " + releasedTemplate}; !slices.Equal(got, want) {
		t.Fatalf("the suspend called %q, want %q", got, want)
	}
	if link := g.r.links.Link(actor.UID, actor.UID); link != nil {
		link.Close()
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	untilBoots(t, g, 2)
	untilBootedOn(t, g, releasedTemplate)
	noReads(t, g, actor, "the suspend that moved the actor and the wake")
}

// A dead agent is gone, and its next generation starts, only once PID 1 itself reports that the old
// process exited: while PID 1 holds that report the owner finds the agent alive and sends its
// launcher nothing, and the next start stops no generation. The launcher refuses a start while a
// generation runs, so one process of the role runs at a time.
func TestADeadAgentIsGoneOnlyOnPIDOnesOwnExitReport(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	spawned := owners.recoveryOf(g.owner(testIssue).UID)
	if spawned.Worker.Activation == "" {
		t.Fatalf("the spawn recorded no activation: %+v", spawned)
	}
	token := loc.Claim
	report := make(chan struct{})
	g.mu.Lock()
	kill, from := g.kills[token], len(g.commands[token])
	g.mu.Unlock()
	if kill == nil {
		t.Fatalf("the rig holds no role launcher of %s", token)
	}
	kill(report)
	for range 5 {
		if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("the probe while PID 1 holds the exit report = %+v, %v, want alive", obs, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	sent := func() []shimwire.Frame {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.Clone(g.commands[token][from:])
	}
	if frames := sent(); len(frames) != 0 {
		t.Fatalf("the owner sent the launcher of the dead agent %+v before PID 1 reported its exit", frames)
	}
	close(report)
	untilTrue(t, "the agent gone after PID 1's report", func() bool {
		obs, err := g.r.Probe(g.ctx, loc)
		return err == nil && obs.Kind == runtime.Gone
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); err != nil {
		t.Fatal(err)
	}
	for _, frame := range sent() {
		if _, stop := frame.(shimwire.LauncherStop); stop {
			t.Fatalf("the owner stopped a generation after PID 1 reported the exit: %+v", sent())
		}
	}
	if _, started := g.launcherStart(token, 2); !started {
		t.Fatal("generation 2 did not start after PID 1 reported the exit of generation 1")
	}
}

// A crash event written a moment before the recorded activation's start, or with no time, names
// an earlier activation and starts no recovery; nor does the loss of a sleeping actor's old worker,
// or a crash event after its save.
func TestAStaleCrashOrTheLossOfASleepingActorsWorkerStartsNoRecovery(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	actor := spawnTester(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	if worker.Started.IsZero() {
		t.Fatalf("the spawn recorded no start for the worker of its activation: %+v", worker)
	}
	from := len(g.callLog())
	for _, at := range []time.Time{worker.Started.Add(-time.Nanosecond), {}} {
		if err := g.r.ActorCrashed(g.ctx, actor.UID, "an earlier activation", at); err != nil {
			t.Fatal(err)
		}
	}
	if calls := lifecycleCalls(g, from); len(calls) != 0 {
		t.Fatalf("a crash event from before the recorded activation called %q", calls)
	}
	if sleep := owners.sleepOf(actor.UID); sleep.Transition != "" {
		t.Fatalf("a crash event from before the recorded activation recorded the transition %+v", sleep)
	}
	suspendAsleep(t, g, owners, actor, true)
	from = len(g.callLog())
	if err := g.r.WorkerGone(g.ctx, WorkerLoss{PodUID: worker.PodUID, NodeUID: worker.NodeUID}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "a crash after the save", time.Now()); err != nil {
		t.Fatal(err)
	}
	if calls := lifecycleCalls(g, from); len(calls) != 0 {
		t.Fatalf("the loss of a sleeping actor's old worker called %q", calls)
	}
	if sleep := owners.sleepOf(actor.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("the sleeping actor's record is %+v, want it asleep with no transition", sleep)
	}
	untilBoots(t, g, 1)
}

func countCalls(calls []string, call string) int {
	n := 0
	for _, c := range calls {
		if c == call {
			n++
		}
	}
	return n
}

// A second crash with no save since the first recovery starts the actor cold on the template of the
// first recovery, which differs from the template of the latest save: the owner does not point the
// actor back at the template whose save a resume would restore.
func TestASecondCrashWithNoSaveSinceTheFirstRecoveryKeepsItsTemplate(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	actor := spawnSaved(t, g, owners)
	crashAt(t, g, actor)
	from := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the first crash", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilRecovered(t, g, owners, actor, from)
	if rec := owners.recoveryOf(actor.UID); rec.Snapshot != issueTemplate || rec.Template != issueColdTemplate {
		t.Fatalf("after the first recovery the record is %+v, want the save on %s and the template %s", rec, issueTemplate, issueColdTemplate)
	}
	crashAt(t, g, actor)
	from = len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the second crash", time.Now()); err != nil {
		t.Fatal(err)
	}
	want := []string{"RevertActor", "ResumeActor"}
	untilTrue(t, "the second cold start", func() bool {
		return len(lifecycleCalls(g, from)) >= len(want) && owners.sleepOf(actor.UID).Transition == ""
	})
	if got := lifecycleCalls(g, from); !slices.Equal(got, want) {
		t.Fatalf("the second recovery called %q, want %q", got, want)
	}
	if rec := owners.recoveryOf(actor.UID); rec.Template != issueColdTemplate || rec.Worker.Template != issueColdTemplate {
		t.Fatalf("after the second recovery the record is %+v, want the actor on %s", rec, issueColdTemplate)
	}
	untilBoots(t, g, 3)
	untilBootedOn(t, g, issueColdTemplate)
}

// A crash of an actor that has no save starts it cold on its own template: no save of it can come
// back.
func TestACrashOfAnActorWithNoSaveStartsItColdOnItsOwnTemplate(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	actor := spawnTester(t, g, owners)
	if rec := owners.recoveryOf(actor.UID); rec.Snapshot != "" {
		t.Fatalf("a new actor's record names the save template %q", rec.Snapshot)
	}
	crashAt(t, g, actor)
	from := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	want := []string{"RevertActor", "ResumeActor"}
	untilTrue(t, "the cold start", func() bool {
		return len(lifecycleCalls(g, from)) >= len(want) && owners.sleepOf(actor.UID).Transition == ""
	})
	if got := lifecycleCalls(g, from); !slices.Equal(got, want) {
		t.Fatalf("the recovery called %q, want %q", got, want)
	}
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
	untilBoots(t, g, 2)
	untilBootedOn(t, g, issueTemplate)
}

// A move that Agent Substrate refuses ends with the actor suspended on its template: the owner sends
// no RevertActor, owes no restart, and raises the actor-move-refused alert.
func TestARefusedMoveLeavesTheActorSuspendedAndRevertsNothing(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, true)
	owners.put(actor.UID, owners.sleepOf(actor.UID), func(rec *Recovery) { rec.Version = "999999" })
	g.r.actors.IssueTemplate, g.r.actors.IssueColdTemplate = releasedTemplate, releasedColdTemplate
	from := len(g.callLog())
	if err := g.r.MoveReleased(g.ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := lifecycleCalls(g, from), []string{"UpdateActor " + releasedTemplate}; !slices.Equal(got, want) {
		t.Fatalf("the refused move called %q, want %q", got, want)
	}
	if sleep := owners.sleepOf(actor.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("after the refused move the record holds %+v, want the actor asleep", sleep)
	}
	if template := g.owner(testIssue).Template; template != issueTemplate {
		t.Fatalf("after the refused move the record names the template %q, not %q", template, issueTemplate)
	}
	if rec := owners.recoveryOf(actor.UID); rec.Owed != "" {
		t.Fatalf("the refused move owes the restart %q", rec.Owed)
	}
	if alerts := alertsOf(g, "actor-move-refused"); len(alerts) != 1 {
		t.Fatalf("the refused move raised %d actor-move-refused alerts: %q", len(alerts), g.alerts.all())
	}
	noReads(t, g, actor, "the refused move")
}

// A cold start ends the roles of the actor's earlier boot: the probe of a role that started before
// it finds the role gone, so the supervisor starts it again, and the new start names the new boot.
// A warm resume keeps the boot, so the probe of the same role finds it only not connected.
func TestAColdStartEndsTheRolesOfTheEarlierBootAndAWarmResumeKeepsThem(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	actor := g.owner(testIssue)
	untilBoots(t, g, 1)
	boot := owners.recoveryOf(actor.UID).Worker.Boot
	if boot == "" || loc.Actor.Boot != boot {
		t.Fatalf("the spawn's locator names the boot %q, and the record %q", loc.Actor.Boot, boot)
	}
	suspendAsleep(t, g, owners, actor, true)
	g.r.dropLinks(actor.UID)
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	if worker := owners.recoveryOf(actor.UID).Worker; worker.Activation == boot || worker.Boot != boot {
		t.Fatalf("after the warm resume the worker is %+v, want a new activation of the boot %s", worker, boot)
	}
	if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Uncertain {
		t.Fatalf("the probe after the warm resume = %+v, %v, want uncertain", obs, err)
	}
	proof.confirm(StopCompute)
	crashAt(t, g, actor)
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilRecovered(t, g, owners, actor, from)
	cold := owners.recoveryOf(actor.UID).Worker
	if cold.Boot != cold.Activation || cold.Boot == boot {
		t.Fatalf("after the cold start the worker is %+v, want a boot of its own activation", cold)
	}
	if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Gone || !strings.Contains(obs.Detail, "started cold") {
		t.Fatalf("the probe after the cold start = %+v, %v, want gone", obs, err)
	}
	again, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2))
	if err != nil {
		t.Fatal(err)
	}
	if again.Actor.Boot != cold.Boot {
		t.Fatalf("the new start's locator names the boot %q, not %q", again.Actor.Boot, cold.Boot)
	}
	untilTrue(t, "the new generation alive", func() bool {
		obs, err := g.r.Probe(g.ctx, again)
		return err == nil && obs.Kind == runtime.Alive
	})
}

// A warm resume marks the actor's save unconfirmed in the write that records the resume, before its
// call, and keeps the actor's boot.
func TestAWarmResumeMarksTheSaveUnconfirmedBeforeItsCall(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	boot := owners.recoveryOf(actor.UID).Worker.Boot
	suspendAsleep(t, g, owners, actor, true)
	from := len(g.callLog())
	var mu sync.Mutex
	var seen []string
	owners.watch(func(sleep Sleep, rec Recovery) {
		if sleep.Phase != SleepResuming {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, fmt.Sprintf("saved %t, resumes %d", rec.Saved, countCalls(g.callLog()[from:], "ResumeActor")))
	})
	if err := wake(g, actor); err != nil {
		t.Fatal(err)
	}
	owners.watch(nil)
	mu.Lock()
	got := slices.Clone(seen)
	mu.Unlock()
	if len(got) == 0 || got[0] != "saved false, resumes 0" {
		t.Fatalf("the writes of the resume transition were %q, want the first with the save unconfirmed and no resume sent", got)
	}
	if calls := lifecycleCalls(g, from); !slices.Equal(calls, []string{"ResumeActor"}) {
		t.Fatalf("the warm resume called %q", calls)
	}
	if rec, sleep := owners.recoveryOf(actor.UID), owners.sleepOf(actor.UID); rec.Saved || rec.Worker.Boot != boot || sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("after the warm resume the record holds %+v, %+v", rec, sleep)
	}
	untilBoots(t, g, 1)
}

// The owner adopts no role over a launcher link of another activation than the one its record
// holds: it resumes the actor and waits for the link of the recorded activation. The role
// launchers of the recorded activation keep running through it, so the start goes to them; a rig
// PID 1 that started them again would race the start with their new hellos. The control is an owner
// that trusts the link of another activation: it calls no ResumeActor, and the test fails there.
func TestTheOwnerAdoptsNothingOverALinkOfAnotherActivation(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	g.rolesConnected(actor.UID)
	activation := g.owner(testIssue).Activation
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.keepRoles[actor.UID] = true
	g.mu.Unlock()
	g.launch(substrate.Actor{Ref: refOf(actor), ActivationUID: "an-earlier-activation"})
	stale := g.r.links.Link(actor.UID, actor.UID)
	if stale == nil || stale.Activation != "an-earlier-activation" {
		t.Fatalf("the rig's hello of another activation took no link: %+v", stale)
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from := len(g.callLog())
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lifecycleCalls(g, from), "ResumeActor") {
		t.Fatalf("the spawn trusted the link of another activation: it called %q", lifecycleCalls(g, from))
	}
	if !stale.Closed() {
		t.Fatal("the link of another activation is still open")
	}
	if link := g.r.links.Link(actor.UID, actor.UID); link == nil || link.Activation != activation {
		t.Fatalf("the actor's link after the spawn is %+v, want the recorded activation %s", link, activation)
	}
}

// While the recovery after a closed PID 1 link waits for its stop proof, a hello of PID 1 of the
// recorded activation proves that the activation runs and ends the recovery with no lifecycle call.
// A hello of another activation does not.
func TestAHelloOfTheRecordedActivationEndsTheRecoveryOfAClosedLink(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.LinkGrace = 100 * time.Millisecond })
	actor := spawnTester(t, g, owners)
	recorded := owners.recoveryOf(actor.UID)
	g.r.links.Link(actor.UID, actor.UID).Close()
	untilTrue(t, "the recovery of the closed link", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseLinkClosed
	})
	from := len(g.callLog())
	hello := func(activation string) {
		g.mu.Lock()
		g.launched[actor.UID] = false
		g.mu.Unlock()
		g.launch(substrate.Actor{Ref: refOf(actor), ActivationUID: activation})
	}
	hello("another-activation")
	time.Sleep(300 * time.Millisecond)
	if sleep := owners.sleepOf(actor.UID); sleep.Phase != PhaseConfirming {
		t.Fatalf("a hello of another activation ended the recovery: %+v", sleep)
	}
	hello(recorded.Worker.Activation)
	untilTrue(t, "the end of the recovery", func() bool { return owners.sleepOf(actor.UID).Transition == "" })
	if calls := lifecycleCalls(g, from); len(calls) != 0 {
		t.Fatalf("the end of the recovery called %q", calls)
	}
	if rec := owners.recoveryOf(actor.UID); len(rec.Restarts) != len(recorded.Restarts) || rec.Worker.Activation != recorded.Worker.Activation {
		t.Fatalf("after the hello the record is %+v, want the recorded activation and no restart", rec)
	}
}

// The owner records an agent's restart only once it sent the launcher's start, with the start's
// request ID, and records each request once.
func TestAnAgentRestartIsRecordedOnlyAtASentStartAndOncePerRequest(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	owners.put(actor.UID, Sleep{Transition: newTransition("recover", CauseCrashed, actor.UID, time.Now()), Phase: PhaseConfirming}, func(*Recovery) {})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 2)); !errors.Is(err, ErrStopUnconfirmed) {
		t.Fatalf("the spawn while the actor waits for its stop proof = %v, want ErrStopUnconfirmed", err)
	}
	owners.put(actor.UID, Sleep{}, func(*Recovery) {})
	g.refuseStart.Store(true)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 3)); err == nil {
		t.Fatal("the start of generation 3 succeeded, and the launcher refused it")
	}
	g.refuseStart.Store(false)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 4)); err != nil {
		t.Fatal(err)
	}
	agents := func() []Restart {
		var out []Restart
		for _, restart := range owners.recoveryOf(actor.UID).Restarts {
			if restart.Role != "" {
				out = append(out, restart)
			}
		}
		return out
	}
	got := agents()
	if len(got) != 2 || got[0].Generation != 3 || !got[0].Failed || got[1].Generation != 4 || got[1].Failed ||
		got[0].Request == "" || got[1].Request == "" || got[0].Request == got[1].Request {
		t.Fatalf("the agent restarts are %+v, want generation 3 failed and generation 4 started, each with its own request", got)
	}
	g.r.recordAgentStart(g.ctx, g.owner(testIssue), got[1].Role, 4, got[1].Request, startRan)
	if again := agents(); len(again) != 2 {
		t.Fatalf("a second write of the same request recorded %+v", again)
	}
}

// Agent Substrate's refusal of a cold resume leaves the actor stopped in a recovery whose worker names
// no activation, since the refused call may have started one: no proof of the old worker counts, and
// only PID 1 on the actor's link can prove the stop. Once it ends every process of its activation, the
// actor starts cold.
func TestARefusedColdResumeWaitsForPIDOneOfTheAttemptedActivation(t *testing.T) {
	t.Parallel()
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	actor := spawnSaved(t, g, owners)
	crashAt(t, g, actor)
	g.refuseResume.Store(true)
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the activation crashed", time.Now()); err != nil {
		t.Fatal(err)
	}
	untilTrue(t, "the recovery of the refused cold resume", func() bool {
		sleep := owners.sleepOf(actor.UID)
		return sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseFailedResume
	})
	if worker := owners.recoveryOf(actor.UID).Worker; worker.Activation != "" {
		t.Fatalf("after the refused cold resume the record names the worker %+v", worker)
	}
	untilTrue(t, "the stop alert of the attempted activation", func() bool {
		return slices.ContainsFunc(alertsOf(g, "actor-stop-unconfirmed"), func(alert string) bool { return strings.Contains(alert, string(CauseFailedResume)) })
	})
	reverts := countCalls(g.callLog(), "RevertActor")
	time.Sleep(300 * time.Millisecond)
	if now := countCalls(g.callLog(), "RevertActor"); now != reverts {
		t.Fatalf("the owner reverted the actor %d times with no proof of the stop of the attempted activation", now-reverts)
	}
	g.refuseResume.Store(false)
	g.mu.Lock()
	g.keepChildren = false
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from := len(g.callLog())
	g.launch(substrate.Actor{Ref: refOf(actor), ActivationUID: "the-attempted-activation"})
	want := []string{"RevertActor", "ResumeActor"}
	untilTrue(t, "the cold start after PID 1 ended its processes", func() bool {
		return len(lifecycleCalls(g, from)) >= len(want) && owners.sleepOf(actor.UID).Transition == ""
	})
	if got := lifecycleCalls(g, from); !slices.Equal(got, want) {
		t.Fatalf("the recovery called %q, want %q", got, want)
	}
	g.mu.Lock()
	asked := slices.Clone(g.endChildren[actor.UID])
	g.mu.Unlock()
	if !slices.Contains(asked, "the-attempted-activation") {
		t.Fatalf("the owner asked PID 1 to end the processes of %q, not of the activation on its link", asked)
	}
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseFailedResume || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseFailedResume)
	}
}

// A daemon that starts again while a cold start is recorded in its revert, after Agent Substrate
// finished that revert and its answer was lost, sends the revert again. The actor is SUSPENDED with
// no snapshot on a node, and the revert's uid guard has Agent Substrate answer it as it is, so the
// cold start goes on to the twin template. Control: the owner's revert without the uid guard is
// refused, and the owner stays in its revert.
func TestARevertThatFinishedBeforeARestartIsSentAgainAndTheColdStartGoesOn(t *testing.T) {
	t.Parallel()
	g, owners, _ := newRecoveryRig(t)
	actor := spawnSaved(t, g, owners)
	owners.put(actor.UID, Sleep{Transition: newTransition("cold", CauseCrashed, actor.UID, time.Now()), Phase: PhaseReverting}, func(*Recovery) {})
	crashAt(t, g, actor)
	if _, err := g.client.RevertActor(g.ctx, refOf(actor)); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.launched[actor.UID] = false
	g.mu.Unlock()
	from := len(g.callLog())
	if err := g.r.SweepWorkers(g.ctx, func(Worker) (WorkerLoss, bool) { return WorkerLoss{}, false }); err != nil {
		t.Fatal(err)
	}
	untilRecovered(t, g, owners, actor, from)
	if restart := lastRestart(t, owners.recoveryOf(actor.UID)); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
}
