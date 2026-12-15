package coretest_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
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

// wakeTasks are the worker's delivery tasks that a wake named, in delivery's order, and for each
// whether it carries an open deliver obligation of its own.
func wakeTasks(p *pair) (ids []string, owed []bool) {
	for _, u := range p.d.Tasks {
		if u.Agent != impl || !strings.HasPrefix(u.ID, "wait:") {
			continue
		}
		ids = append(ids, u.ID)
		subject := impl + "/" + u.ID
		owed = append(owed, slices.ContainsFunc(p.d.Owed, func(o delivery.Owed) bool {
			return o.Kind == delivery.KindDeliver && o.Subject == subject && o.Carrier == subject
		}))
	}
	return ids, owed
}

// catching makes the pair's failures errors that the case returns, so a control can see them.
func catching(p *pair, err *error) func() {
	p.failf = func(format string, args ...any) { panic(caught{fmt.Sprintf(format, args...)}) }
	return func() {
		if r := recover(); r != nil {
			c, ok := r.(caught)
			if !ok {
				panic(r)
			}
			*err = errors.New(c.msg)
		}
	}
}

// TestTwoWakesOfOneWaitAreTwoOwedTasks: the running worker declares wait w1 and is woken at its work
// point, and does so again a cycle later, while the first wake's task still waits behind the running
// task. Each wake stays in delivery as its own task with its own open deliver obligation.
func TestTwoWakesOfOneWaitAreTwoOwedTasks(t *testing.T) {
	t.Parallel()
	if err := wokenTwice(t, nil); err != nil {
		t.Fatal(err)
	}
}

// TestTheTwoWakesCaseCatchesAWakeTakenAsARepeat is its control: a router that gives the second wake
// the first wake's task leaves delivery one task and one obligation, and must fail the case.
func TestTheTwoWakesCaseCatchesAWakeTakenAsARepeat(t *testing.T) {
	t.Parallel()
	first := ""
	plant := func(e delivery.Event) (delivery.Event, bool) {
		if e.Kind == delivery.EventTaskReady && strings.HasPrefix(e.TaskReady.Task, "wait:") {
			if first == "" {
				first = e.TaskReady.Task
			}
			e.TaskReady.Task = first
		}
		return e, true
	}
	err := wokenTwice(t, plant)
	if err == nil {
		t.Fatal("the case passed with both wakes routed as one task; it cannot see a wake delivery takes as a repeat")
	}
	t.Logf("caught: %v", err)
}

func wokenTwice(t *testing.T, plant func(delivery.Event) (delivery.Event, bool)) (err error) {
	p := startedWorker(t)
	p.plant = plant
	defer catching(p, &err)()
	p.ext = nil
	for n := range 2 {
		at := core.Time(10_000 + n*120_000)
		p.sessions(sessions.NewWaitDeclared(at, sessions.WaitDeclared{Agent: impl, Wait: "w1", Run: "run-1", For: 60_000}))
		open := p.sessionsEffect(sessions.EffectOpen).Open
		p.sessions(sessions.NewWorkPoint(at+60_000, open.Kind, open.Subject, open.Episode))
	}
	ids, owed := wakeTasks(p)
	if want := []string{"wait:" + impl + "/w1:1", "wait:" + impl + "/w1:2"}; !slices.Equal(ids, want) {
		return fmt.Errorf("the worker's wake tasks are %q, want %q", ids, want)
	}
	for i, ok := range owed {
		if !ok {
			return fmt.Errorf("wake task %q carries no open deliver obligation of its own", ids[i])
		}
	}
	for _, u := range p.d.Tasks {
		if u.Agent == impl && u.ID == task && u.Phase != delivery.TaskRunning {
			return fmt.Errorf("the task %q is %s, want %s: the wakes must wait behind it", task, u.Phase, delivery.TaskRunning)
		}
		if u.Agent == impl && strings.HasPrefix(u.ID, "wait:") && u.Phase != delivery.TaskQueued {
			return fmt.Errorf("wake task %q is %s, want %s behind the running task", u.ID, u.Phase, delivery.TaskQueued)
		}
	}
	return nil
}

// TestAStoppedWaitIsWokenOnceItsStopEnds: the worker declares w1, its task is stopped, and its fresh
// session ends the wait at its Until. The wait stays owed and due, and no wake task comes while the
// task is stopped; clearing the stop wakes it once, as one task with one deliver obligation.
func TestAStoppedWaitIsWokenOnceItsStopEnds(t *testing.T) {
	t.Parallel()
	if err := stoppedWaitWakesOnce(t, nil); err != nil {
		t.Fatal(err)
	}
}

// TestTheStoppedWaitCaseCatchesAWakeLeftUnowed is its control: a router that drops the unblocking
// facts leaves the wake task with no deliver obligation, and must fail the case.
func TestTheStoppedWaitCaseCatchesAWakeLeftUnowed(t *testing.T) {
	t.Parallel()
	plant := func(e delivery.Event) (delivery.Event, bool) {
		return e, !(e.Kind == delivery.EventFacts && e.At == 71_000)
	}
	err := stoppedWaitWakesOnce(t, plant)
	if err == nil {
		t.Fatal("the case passed with the unblocking facts dropped; it cannot see a wake task left with no obligation")
	}
	t.Logf("caught: %v", err)
}

func stoppedWaitWakesOnce(t *testing.T, plant func(delivery.Event) (delivery.Event, bool)) (err error) {
	p := startedWorker(t)
	p.plant = plant
	defer catching(p, &err)()
	p.ext = nil
	desired := func(at core.Time, stopped bool) sessions.Event {
		return sessions.NewDesired(at, sessions.Desired{Agent: impl, Issue: issue, Role: "implementer", Backend: "omp",
			Profile: "implementer", Wants: []sessions.Want{{Reason: sessions.ReasonStep, Ref: "a/2"}}, TaskStopped: stopped})
	}
	p.sessions(sessions.NewWaitDeclared(10_000, sessions.WaitDeclared{Agent: impl, Wait: "w1", Run: "run-1", For: 60_000}))
	p.sessionsEffect(sessions.EffectOpen)
	p.sessions(desired(20_000, true))
	p.sessions(sessions.NewWaitEnded(70_000, sessions.WaitEnded{Agent: impl, Cause: sessions.WaitEndedFresh}))
	if len(p.s.Waits) != 1 || !p.s.Waits[0].Due || p.s.Waits[0].Episode == 0 {
		return fmt.Errorf("after the fresh session at the wait's Until, the waits are %+v, want w1 due and owed", p.s.Waits)
	}
	if ids, _ := wakeTasks(p); len(ids) != 0 {
		return fmt.Errorf("the stopped worker got wake tasks %q", ids)
	}
	p.sessions(desired(71_000, false))
	ids, owed := wakeTasks(p)
	if len(p.s.Waits) != 0 || len(ids) != 1 || !owed[0] {
		return fmt.Errorf("after the stop ended: waits %+v, wake tasks %q, each owed %v; want no wait and one owed wake task",
			p.s.Waits, ids, owed)
	}
	return nil
}

// obligationKey identifies one entry of the modeled obligation table.
type obligationKey struct {
	kind    string
	subject string
	episode int64
}

// TestWorkflowAndDeliveryNoticesOfOneNameStayDistinct models the composed step's obligation table:
// the workflow core's notice for task "a" of LEG-7 and a delivery notice named "LEG-7/a" open two
// entries, and delivery's carriage, at the end of the turn that showed the notice, ends only its
// own. The workflow Open is generated here, with the same episode as delivery's, since each core
// numbers its episodes independently; the delivery Open and NoticeCarried come from the delivery
// core. It does not exercise the real composed table or the workflow core, neither of which is in
// this package.
func TestWorkflowAndDeliveryNoticesOfOneNameStayDistinct(t *testing.T) {
	t.Parallel()
	if err := noticeProducersStayDistinct(t, false); err != nil {
		t.Fatal(err)
	}
}

// TestNoticeProducersCaseCatchesUnqualifiedSubjects is the case's control: with both producers'
// subjects unqualified, as before the shared constructors, the two opens are one table entry.
func TestNoticeProducersCaseCatchesUnqualifiedSubjects(t *testing.T) {
	t.Parallel()
	err := noticeProducersStayDistinct(t, true)
	if err == nil || !strings.Contains(err.Error(), "became 1 table entries") {
		t.Fatalf("the case passed with unqualified subjects: %v", err)
	}
}

func noticeProducersStayDistinct(t *testing.T, unqualified bool) error {
	const workflowTask = "a"
	notice := issue + "/" + workflowTask
	subject := func(s string) string {
		if unqualified {
			return notice
		}
		return s
	}
	p := startedWorker(t)
	p.ext = nil
	p.delivery(delivery.NewNoticeReady(10_000, delivery.NoticeReady{Notice: notice, To: impl, Issue: issue}))
	opened := p.deliveryEffect(delivery.EffectOpen).Open
	if want := core.DeliveryNoticeSubject(impl, notice); opened.Subject != want {
		return fmt.Errorf("delivery opened subject %q, want %q", opened.Subject, want)
	}
	workflowEntry := obligationKey{"notice", subject(core.WorkflowNoticeSubject(issue, workflowTask)), opened.Episode}
	table := map[obligationKey]bool{
		workflowEntry: true,
		{opened.Kind, subject(opened.Subject), opened.Episode}: true,
	}
	if len(table) != 2 {
		return fmt.Errorf("two independent producer opens became %d table entries: %+v", len(table), table)
	}

	publish := p.deliveryEffect(delivery.EffectPublish)
	p.delivery(delivery.NewPublished(10_100, publish.ID, delivery.PublishAccepted))
	p.delivery(delivery.NewNoticeShown(10_200, delivery.NoticeShown{
		Agent:   publish.Publish.Recipient,
		Launch:  publish.Publish.Launch,
		Notice:  notice,
		Attempt: publish.Publish.Attempt,
	}))
	isCarried := func(f any) bool {
		e, ok := f.(delivery.Effect)
		return ok && e.Kind == delivery.EffectNoticeCarried
	}
	if n := p.count(isCarried); n != 0 {
		return fmt.Errorf("notice_shown carried the notice %d times before its turn ended", n)
	}
	p.delivery(delivery.NewTurnEnded(10_300, delivery.Turn{Agent: publish.Publish.Recipient, Launch: publish.Publish.Launch,
		Obs: delivery.Obs{Conn: 1, Frame: 3}}))
	carried := p.deliveryEffect(delivery.EffectNoticeCarried).NoticeCarried
	if carried.Subject != opened.Subject || carried.Episode != opened.Episode {
		return fmt.Errorf("carriage reported %q/%d, want %q/%d", carried.Subject, carried.Episode, opened.Subject, opened.Episode)
	}
	delete(table, obligationKey{"notice", subject(carried.Subject), carried.Episode})
	if len(table) != 1 || !table[workflowEntry] {
		return fmt.Errorf("after delivery's carriage the table is %+v, want the workflow notice alone", table)
	}
	return nil
}
