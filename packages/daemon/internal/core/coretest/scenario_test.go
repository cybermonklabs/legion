package coretest_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// pair runs both cores as the composed step would route them: an event to its core, then each
// cross-core effect as the other core's event at the same time, until neither emits one. It keeps
// the external effects and the obligation effects of both, in order.
type pair struct {
	t     *testing.T
	failf func(format string, args ...any)
	sl    sessions.Limits
	dl    delivery.Limits
	s     sessions.State
	d     delivery.State
	ext   []any
	// plant, when set, rewrites each delivery event the pair is about to apply.
	plant func(delivery.Event) (delivery.Event, bool)
}

const maxRounds = 64

func (p *pair) sessions(e sessions.Event) {
	p.t.Helper()
	p.route([]sessions.Event{e}, nil)
}

func (p *pair) delivery(e delivery.Event) {
	p.t.Helper()
	p.route(nil, []delivery.Event{e})
}

func (p *pair) route(toS []sessions.Event, toD []delivery.Event) {
	p.t.Helper()
	for round := 0; len(toS)+len(toD) > 0; round++ {
		if round == maxRounds {
			p.failf("the cores still exchange effects after %d rounds", maxRounds)
		}
		var nextS []sessions.Event
		var nextD []delivery.Event
		for _, e := range toS {
			var out []sessions.Effect
			p.s, out = sessions.Step(p.sl, p.s, e)
			for _, f := range out {
				if d, ok := sessionsToDelivery(e.At, f); ok {
					nextD = append(nextD, d)
					continue
				}
				p.ext = append(p.ext, f)
			}
		}
		for _, e := range toD {
			if p.plant != nil {
				var keep bool
				if e, keep = p.plant(e); !keep {
					continue
				}
			}
			var out []delivery.Effect
			p.d, out = delivery.Step(p.dl, p.d, e)
			for _, f := range out {
				if s, ok := deliveryToSessions(e.At, f); ok {
					nextS = append(nextS, s)
					continue
				}
				p.ext = append(p.ext, f)
			}
		}
		toS, toD = nextS, nextD
	}
}

func sessionsToDelivery(at core.Time, f sessions.Effect) (delivery.Event, bool) {
	switch f.Kind {
	case sessions.EffectUp:
		return delivery.NewUp(at, delivery.Up{Agent: f.Up.Agent, Launch: f.Up.Launch, Abandoned: f.Up.Abandoned}), true
	case sessions.EffectDown:
		return delivery.NewDown(at, delivery.Down{Agent: f.Down.Agent, Launch: f.Down.Launch, Cause: f.Down.Cause, OOM: f.Down.OOM, Cut: f.Down.Cut}), true
	case sessions.EffectFacts:
		x := f.Facts.Facts
		return delivery.NewFacts(at, f.Facts.Agent, delivery.Facts{
			Launch: x.Launch, Ready: x.Ready, Sendable: x.Sendable, Recipient: x.Recipient, Blocked: x.Blocked,
			Frozen: x.Frozen, Controller: x.Controller, Owner: x.Owner, Owners: x.Owners, Waiting: x.Waiting, Role: x.Role,
		}), true
	case sessions.EffectTell:
		return delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: f.Tell.Notice, To: f.Tell.To, Issue: f.Tell.Issue, Cause: f.Tell.Cause}), true
	case sessions.EffectWake:
		return delivery.NewTaskReady(at, delivery.TaskReady{Task: f.Wake.Task, Agent: f.Wake.Agent, Run: f.Wake.Run, Wait: f.Wake.Wait}), true
	}
	return delivery.Event{}, false
}

func deliveryToSessions(at core.Time, f delivery.Effect) (sessions.Event, bool) {
	switch f.Kind {
	case delivery.EffectNeed:
		return sessions.NewNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectNoNeed:
		return sessions.NewNoNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectReplace:
		r := f.Replace
		return sessions.NewReplace(at, sessions.ReplaceAsked{Agent: r.Agent, Launch: r.Launch, When: r.When, Reason: r.Reason}), true
	case delivery.EffectFail:
		return sessions.NewFail(at, sessions.Fail{Agent: f.Fail.Agent, Launch: f.Fail.Launch, Cause: f.Fail.Cause}), true
	case delivery.EffectProgress:
		return sessions.NewProgress(at, f.Agent), true
	case delivery.EffectWork:
		w := f.Work
		return sessions.NewWork(at, f.Agent, sessions.Work{Busy: w.Busy, Owes: w.Owes, Queued: w.Queued, Quiet: w.Quiet}), true
	case delivery.EffectWaitEnded:
		w := f.WaitEnded
		return sessions.NewWaitEnded(at, sessions.WaitEnded{Agent: w.Agent, Cause: w.Cause, Task: w.Task}), true
	}
	return sessions.Event{}, false
}

// take removes and returns the first kept effect the match accepts; the test fails when none does.
func (p *pair) take(what string, match func(any) bool) any {
	p.t.Helper()
	for i, f := range p.ext {
		if match(f) {
			p.ext = append(p.ext[:i:i], p.ext[i+1:]...)
			return f
		}
	}
	p.failf("no %s among the effects:\n%s", what, describe(p.ext))
	return nil
}

func (p *pair) sessionsEffect(kind sessions.EffectKind) sessions.Effect {
	p.t.Helper()
	return p.take(string(kind), func(f any) bool {
		e, ok := f.(sessions.Effect)
		return ok && e.Kind == kind
	}).(sessions.Effect)
}

func (p *pair) deliveryEffect(kind delivery.EffectKind) delivery.Effect {
	p.t.Helper()
	return p.take(string(kind), func(f any) bool {
		e, ok := f.(delivery.Effect)
		return ok && e.Kind == kind
	}).(delivery.Effect)
}

func (p *pair) count(match func(any) bool) int {
	n := 0
	for _, f := range p.ext {
		if match(f) {
			n++
		}
	}
	return n
}

func describe(fs []any) string {
	s := ""
	for _, f := range fs {
		switch e := f.(type) {
		case sessions.Effect:
			s += fmt.Sprintf("  sessions %d %s\n", e.ID, e.Kind)
		case delivery.Effect:
			s += fmt.Sprintf("  delivery %d %s\n", e.ID, e.Kind)
		}
	}
	return s
}

const (
	issue = "LEG-7"
	arch  = "LEG-7/architect"
	impl  = "LEG-7/implementer"
	pod   = "pod-leg-7"
	task  = "outbox:41"
)

// startedWorker drives an implementer on an open step of an admitted issue to ready, and its task
// into a running turn.
func startedWorker(t *testing.T) *pair {
	t.Helper()
	p := &pair{t: t, failf: t.Fatalf, sl: sessions.Defaults(), dl: delivery.Defaults()}
	at := core.Time(1_000)
	p.sessions(sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: issue, Status: sessions.Workflow, Rank: 1, Owners: []string{arch}, Pod: pod}))
	p.sessions(sessions.NewAdmitted(at, issue, 1))
	p.sessions(sessions.NewPodSeen(at, sessions.PodSeen{Issue: issue, Pod: pod, PodUID: "uid-1", Volume: "vol-1"}))
	p.sessions(sessions.NewDesired(at, sessions.Desired{
		Agent: impl, Issue: issue, Role: "implementer", Backend: "omp", Profile: "implementer",
		Wants: []sessions.Want{{Reason: sessions.ReasonStep, Ref: "a/2"}},
	}))
	start := p.sessionsEffect(sessions.EffectStartSession)
	at += 100
	p.sessions(sessions.NewSpawned(at, sessions.Spawned{Effect: start.ID, Pod: pod, PodUID: "uid-1"}))
	p.sessions(sessions.NewRegistered(at, sessions.Registered{Agent: impl, Launch: start.StartSession.Launch, Session: "s-1", Profile: "implementer", Plugin: 1 << 30, Born: at}))
	p.sessions(sessions.NewReady(at, impl, start.StartSession.Launch))
	p.delivery(delivery.NewTaskReady(at, delivery.TaskReady{Task: task, Agent: impl, Run: "run-1", Role: "implementer", Entry: 1}))
	p.prompted(at, start.StartSession.Launch, 1, true)
	return p
}

// prompted answers the task's render and prompt and starts its turn on launch, with obs frame f.
// Its evidence that the task reached the worker is the close of the deliver obligation the send
// carried; the first start of a task also emits task_started.
func (p *pair) prompted(at core.Time, launch, frame int64, first bool) {
	p.t.Helper()
	render := p.deliveryEffect(delivery.EffectRender)
	p.delivery(delivery.NewRendered(at, delivery.Rendered{Effect: render.ID, Digest: "d-1"}))
	prompt := p.deliveryEffect(delivery.EffectPrompt)
	if prompt.Prompt.Task != task {
		p.failf("the prompt names task %q, want %q", prompt.Prompt.Task, task)
	}
	p.delivery(delivery.NewConnected(at, delivery.Connected{Agent: impl, Launch: launch, Conn: 1}))
	p.delivery(delivery.NewPromptAnswer(at, delivery.PromptAnswer{Effect: prompt.ID, Obs: delivery.Obs{Conn: 1, Frame: frame}, Outcome: delivery.AnswerAccepted}))
	p.delivery(delivery.NewTurnStarted(at, delivery.Turn{Agent: impl, Launch: launch, Obs: delivery.Obs{Conn: 1, Frame: frame + 1}}))
	closed := p.deliveryEffect(delivery.EffectClose)
	if closed.Close.Kind != delivery.KindDeliver || closed.Close.Subject != impl+"/"+task || closed.Close.Outcome != "started" {
		p.failf("the turn closed %+v, want the deliver obligation of %q as started", closed.Close, impl+"/"+task)
	}
	if first {
		p.deliveryEffect(delivery.EffectTaskStarted)
	}
}

// replacePod runs a pod replacement of the issue to its end, answering each pod effect as done.
func (p *pair) replacePod(at core.Time) {
	p.t.Helper()
	p.sessions(sessions.NewReplacePod(at, issue, "a person asked"))
	at += p.sl.DrainBound
	p.sessions(sessions.NewTick(at))
	freeze := p.sessionsEffect(sessions.EffectFreezePod)
	p.sessions(sessions.NewBegin(at, freeze.ID))
	p.sessions(sessions.NewFrozen(at, sessions.Frozen{Effect: freeze.ID, OK: true}))
	save := p.sessionsEffect(sessions.EffectSaveWork)
	p.sessions(sessions.NewBegin(at, save.ID))
	p.sessions(sessions.NewSaved(at, sessions.Saved{Effect: save.ID, OK: true, Manifest: []sessions.SavedCopy{{Copy: "", Ref: "legion-saved/LEG-7/leg-7", Commit: "c1"}}}))
	stop := p.sessionsEffect(sessions.EffectStopSession)
	p.sessions(sessions.NewStopped(at, stop.ID, sessions.StopStopped))
	release := p.sessionsEffect(sessions.EffectReleasePod)
	p.sessions(sessions.NewBegin(at, release.ID))
	p.sessions(sessions.NewReleased(at, sessions.Released{Effect: release.ID, Outcome: sessions.ReleaseReleased}))
	restore := p.sessionsEffect(sessions.EffectRestoreWork)
	p.sessions(sessions.NewBegin(at, restore.ID))
	p.sessions(sessions.NewRestored(at, sessions.Restored{Effect: restore.ID, OK: true, Pod: pod, PodUID: "uid-2", Volume: "vol-2"}))
	drop := p.sessionsEffect(sessions.EffectDropSaved)
	p.sessions(sessions.NewBegin(at, drop.ID))
	p.sessions(sessions.NewDropped(at, drop.ID))
}

// TestAPodReplacementOnAnOpenStepEndsWithTheWorkerWorkingAgain drives an implementer whose task is
// in a turn through a pod replacement, with no backstop event: only the cores' own events and the
// results of their effects. The worker ends relaunched, sent its interrupted task again under the
// same task id, and in a turn of it.
func TestAPodReplacementOnAnOpenStepEndsWithTheWorkerWorkingAgain(t *testing.T) {
	t.Parallel()
	if err := replacementEndsWorking(t, nil); err != nil {
		t.Fatal(err)
	}
}

// TestThePodReplacementCaseCatchesALostRequeue is the case's control: a delivery that drops the
// sessions core's down effect must fail it. Without the down the cut turn's task is not taken back
// as interrupted: only its stale result deadline sends the old invocation again, with no new render.
func TestThePodReplacementCaseCatchesALostRequeue(t *testing.T) {
	t.Parallel()
	plant := func(e delivery.Event) (delivery.Event, bool) { return e, e.Kind != delivery.EventDown }
	if err := replacementEndsWorking(t, plant); err == nil {
		t.Fatal("the case passed with the down effect dropped; it cannot see an interrupted task the replacement does not take back")
	}
}

// caught carries a failure of the case out of the helpers, so a control can see it as an error.
type caught struct{ msg string }

func replacementEndsWorking(t *testing.T, plant func(delivery.Event) (delivery.Event, bool)) (err error) {
	p := startedWorker(t)
	p.plant = plant
	p.failf = func(format string, args ...any) { panic(caught{fmt.Sprintf(format, args...)}) }
	defer func() {
		if r := recover(); r != nil {
			c, ok := r.(caught)
			if !ok {
				panic(r)
			}
			err = errors.New(c.msg)
		}
	}()
	p.ext = nil
	p.replacePod(10_000)
	at := core.Time(10_000) + p.sl.DrainBound + 1_000
	starts := 0
	for _, f := range p.ext {
		if e, ok := f.(sessions.Effect); ok && e.Kind == sessions.EffectStartSession {
			starts++
		}
	}
	if starts != 1 {
		return fmt.Errorf("the replacement emitted %d start_session effects, want 1 relaunch:\n%s", starts, describe(p.ext))
	}
	start := p.sessionsEffect(sessions.EffectStartSession)
	p.sessions(sessions.NewSpawned(at, sessions.Spawned{Effect: start.ID, Pod: pod, PodUID: "uid-2"}))
	p.sessions(sessions.NewRegistered(at, sessions.Registered{Agent: impl, Launch: start.StartSession.Launch, Session: "s-1", Profile: "implementer", Plugin: 1 << 30, Born: at}))
	p.sessions(sessions.NewReady(at, impl, start.StartSession.Launch))
	renders := p.count(func(f any) bool { e, ok := f.(delivery.Effect); return ok && e.Kind == delivery.EffectRender })
	if renders != 1 {
		return fmt.Errorf("after the relaunch's ready delivery emitted %d renders, want 1 (the interrupted task sent again):\n%s", renders, describe(p.ext))
	}
	p.prompted(at, start.StartSession.Launch, 1, false)
	for _, x := range p.d.Sessions {
		if x.Agent == impl && x.Activity != delivery.ActivityTurn {
			return fmt.Errorf("the worker's activity is %q, want %q", x.Activity, delivery.ActivityTurn)
		}
	}
	return nil
}
