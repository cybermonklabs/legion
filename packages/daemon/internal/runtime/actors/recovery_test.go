package actors

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type recoveryOwners struct {
	*sleepOwners
	recs map[string]Recovery
}

func (o *recoveryOwners) Recovery(ctx context.Context, uid string) (Owner, Sleep, Recovery, error) {
	owner, ok, err := o.ByUID(ctx, uid)
	if err != nil || !ok {
		return Owner{}, Sleep{}, Recovery{}, errors.Join(ErrNoOwner, err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	rec := o.recs[uid]
	rec.Template = owner.Template
	return owner, o.sleeps[uid], rec, nil
}

func (o *recoveryOwners) RecordRecovery(ctx context.Context, uid string, revision int64, sleep Sleep, rec Recovery) (Owner, error) {
	owner, err := o.RecordSleep(ctx, uid, revision, sleep)
	if err != nil {
		return Owner{}, err
	}
	o.mu.Lock()
	if o.recs == nil {
		o.recs = map[string]Recovery{}
	}
	rec.Restarts = slices.Clone(rec.Restarts)
	o.recs[uid] = rec
	o.mu.Unlock()
	if rec.Template == "" {
		return owner, nil
	}
	f := o.fakeOwners
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.rows {
		if !row.closed && row.UID == uid {
			row.Template = rec.Template
			return row.Owner, nil
		}
	}
	return owner, nil
}

func (o *recoveryOwners) recoveryOf(uid string) Recovery {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.recs[uid]
}

func (o *recoveryOwners) put(uid string, sleep Sleep, change func(*Recovery)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	rec := o.recs[uid]
	change(&rec)
	o.recs[uid] = rec
	o.sleeps[uid] = sleep
}

type stopProofSpy struct {
	mu      sync.Mutex
	stopped StopSource
}

func (p *stopProofSpy) Locate(_ context.Context, activation string, placement substrate.Placement) (Worker, error) {
	return Worker{Activation: activation, Placement: placement, Instance: "instance-of-" + placement.Node, InstanceID: 7}, nil
}

func (p *stopProofSpy) Stopped(context.Context, Worker) (StopSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped, nil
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
		owners = &recoveryOwners{sleepOwners: &sleepOwners{fakeOwners: o.Owners.(*fakeOwners), sleeps: map[string]Sleep{}}, recs: map[string]Recovery{}}
		o.Owners = owners
		o.StopProof = proof
	}}, opts...)...)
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

func boots(t *testing.T, g *rig) []string {
	t.Helper()
	data, err := os.ReadFile(g.boots)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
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
	owners.put(actor.UID, Sleep{Suspended: true}, func(rec *Recovery) { rec.Saved, rec.Version = saved, suspended.Version })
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

func TestACrashedActorIsRevertedOnlyAfterItsOldWorkerIsConfirmedStopped(t *testing.T) {
	g, owners, proof := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	if _, err := g.ate.Crash(&ateapi.ObjectRef{Atespace: actor.Atespace, Name: actor.Name}, actor.UID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := g.r.ActorCrashed(g.ctx, actor.UID, "the worker stopped", time.Now()); !errors.Is(err, ErrStopUnconfirmed) {
			t.Fatalf("a crash with no confirmed stop answered %v, not ErrStopUnconfirmed", err)
		}
		if err := g.r.WorkerGone(g.ctx, worker.PodUID, worker.Node); err != nil {
			t.Fatal(err)
		}
		_ = g.r.WakeIssue(g.ctx, testIssue)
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
	proof.confirm(StopCompute)
	from := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "the worker stopped", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, want := lifecycleCalls(g, from), []string{"RevertActor", "UpdateActor " + issueColdTemplate, "ResumeActor"}; !slices.Equal(got, want) {
		t.Fatalf("the recovery called %q, want %q", got, want)
	}
	rec := owners.recoveryOf(actor.UID)
	if restart := lastRestart(t, rec); restart.Cause != CauseCrashed || !restart.Cold {
		t.Fatalf("the restart record is %+v, want a cold restart caused by %q", restart, CauseCrashed)
	}
	if rec.Worker.Template != issueColdTemplate || rec.Worker.Activation == worker.Activation {
		t.Fatalf("the recorded worker %+v is not a new activation of %s", rec.Worker, issueColdTemplate)
	}
	if sleep := owners.sleepOf(actor.UID); sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("the record still holds a transition after the recovery: %+v", sleep)
	}
	untilBoots(t, g, 2)
}

func TestASuspendWhoseSaveIsNotConfirmedResumesColdOnTheTwinTemplate(t *testing.T) {
	g, owners, _ := newRecoveryRig(t)
	actor := spawnTester(t, g, owners)
	suspendAsleep(t, g, owners, actor, false)
	from := len(g.callLog())
	if err := g.r.WakeIssue(g.ctx, testIssue); err != nil {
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
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := &testClock{at: start}
	g, owners, _ := newRecoveryRig(t, func(o *Options) { o.Now = clock.now })
	actor := spawnTester(t, g, owners)
	g.refuseStart.Store(true)
	starts := []struct {
		after  time.Duration
		alerts int
	}{{0, 0}, {5 * time.Minute, 0}, {15*time.Minute - time.Second, 0}, {15 * time.Minute, 1}, {20 * time.Minute, 1}}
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

func TestADrainSuspendsTheActorAndResumesTheSameProcess(t *testing.T) {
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
}

func TestAReleasedTemplateMovesASuspendedActorToTheCurrentTemplate(t *testing.T) {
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
	if err := g.r.WakeIssue(g.ctx, testIssue); err != nil {
		t.Fatal(err)
	}
	if rec := owners.recoveryOf(actor.UID); rec.Worker.Template != releasedTemplate {
		t.Fatalf("the actor runs on template %q after the wake, not %q", rec.Worker.Template, releasedTemplate)
	}
	untilBoots(t, g, 2)
}

func TestAStaleCrashOrTheLossOfASleepingActorsWorkerStartsNoRecovery(t *testing.T) {
	g, owners, proof := newRecoveryRig(t)
	proof.confirm(StopCompute)
	actor := spawnTester(t, g, owners)
	worker := owners.recoveryOf(actor.UID).Worker
	if worker.Since.IsZero() {
		t.Fatalf("the spawn recorded no time for the worker of its activation: %+v", worker)
	}
	from := len(g.callLog())
	if err := g.r.ActorCrashed(g.ctx, actor.UID, "an earlier activation", worker.Since.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if calls := lifecycleCalls(g, from); len(calls) != 0 {
		t.Fatalf("a crash event from before the recorded activation called %q", calls)
	}
	if sleep := owners.sleepOf(actor.UID); sleep.Transition != "" {
		t.Fatalf("a crash event from before the recorded activation recorded the transition %+v", sleep)
	}
	suspendAsleep(t, g, owners, actor, true)
	from = len(g.callLog())
	if err := g.r.WorkerGone(g.ctx, worker.PodUID, worker.Node); err != nil {
		t.Fatal(err)
	}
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
