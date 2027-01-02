// Package quiet decides when the actor of a quiet Legion issue, or the project's controller actor, suspends, and
// resumes it.
//
// An actor is quiet while each of its agents has reported no turn, no compaction and nothing still to send, and
// nothing else holds it (an agent waits for its own job, the daemon's one read OwnJobPods). The decision keeps no
// scan: each actor has at most one quiet timer, armed when the actor becomes quiet and stopped by the next sign of
// work. An agent's state report, a change of the own-job read, a wake, and one new try after a suspend that was
// called off arm or stop it. When the timer fires after the quiet period, the decision gives the runtime one order
// (IssueSleeper.SleepIssue), which the runtime carries out under the actor's lock, each step recorded in the actor's
// owner record before it starts:
//
//  1. It closes turn admission on each agent's launcher. The decision calls the suspend off when an agent is in a
//     turn, runs a job, has a job's result or a turn still to take, waits for its own job, has an end of a turn, a
//     declared wait or a report still to send, or when the launcher has work of its own.
//  2. It releases each agent's roles and registration: the programs beside the agent leave, and no agent program
//     stops.
//  3. It reads every configured slot of the actor again. The decision calls the suspend off when a slot runs an
//     agent that the transition did not close, an agent runs another generation or connection than it reported, a
//     gate is not closed and released, input came since the close, a wake, a report of work or a hold came, or the
//     earliest deadline is too close.
//  4. It suspends the actor, with that deadline.
//
// A suspend that is called off, or that Agent Substrate refused, ends with the actor running, and the runtime opens
// each agent that it closed until the agent's launcher confirms the open; the record keeps the opens owed until then.
// A wake is written into the owner record in the wake's own transaction (ResumeOwed), so it survives a daemon that
// stops: the decision applies it once the transaction commits, and a wake during a transition either calls the
// suspend off or resumes the actor at once after it. An actor that sleeps with a deadline is resumed DeadlineLead
// before it. The decision keeps what the owner records hold of each actor that sleeps or is in a transition, by the
// actor's UID, and it reads them again at Boot: a transition that did not end is settled by the runtime.
package quiet

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Period is Legion's quiet period.
const Period = 10 * time.Minute

// transitionBound bounds one order of the runtime: a suspend with its closes, releases and call, or a settle with a
// resume and its opens. A call that is not answered by then is settled again.
const transitionBound = 15 * time.Minute

// retryWait is the wait before the next try of a settle that failed.
const retryWait = 30 * time.Second

// DeadlineLead is how long before the earliest deadline of an actor that sleeps the decision resumes it: the resume
// starts 60 to 75 seconds before the deadline.
const DeadlineLead = 75 * time.Second

// DeadlineRoom is the shortest sleep worth a suspend: an actor whose resume for its deadline would come sooner after
// the suspend stays awake.
const DeadlineRoom = 5 * time.Minute

// ErrClosed says that the decision ended before Boot took what it read: nothing is started from the read.
var ErrClosed = errors.New("the quiet decision has ended")

// Agent is one agent run of an actor, as its launcher last reported it. Connection counts the launcher connections
// of the daemon: a later connection has a larger one.
type Agent struct {
	Token      claim.Token
	PodUID     string
	Generation uint64
	Connection uint64
}

// Report is what an agent's launcher reported of it.
type Report struct {
	Agent
	// Busy says that the agent is in a turn or a compaction, or has an end of a turn, a declared wait or a report
	// still to send.
	Busy bool
	// Admits says that the launcher runs the agent as an agent run that the daemon ordered, which takes the orders of
	// a suspend. An actor with an agent that does not never sleeps.
	Admits bool
}

// Timers arms one-shot timers. The stop function says whether it stopped the timer before it fired.
type Timers interface {
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realTimers struct{}

func (realTimers) AfterFunc(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }

// Config is what the decision needs.
type Config struct {
	// Period is the quiet period; Period when zero.
	Period  time.Duration
	Sleeper runtime.IssueSleeper
	// Release, when set, says whether an agent's launcher takes the orders of a suspend: an agent whose launcher does
	// not holds its actor awake.
	Release runtime.ReleaseTaker
	// Hold names what holds the actor of the key awake beside its agents' reports, such as an agent that waits for
	// its own job; it is empty when nothing does.
	Hold   func(key string) string
	Timers Timers
	// Now is the clock of the deadlines; time.Now when nil.
	Now   func() time.Time
	NewID func() string
	Log   *slog.Logger
}

// Decider is the quiet decision of the daemon's actors.
type Decider struct {
	cfg     Config
	life    context.Context
	end     context.CancelFunc
	running sync.WaitGroup

	mu     sync.Mutex
	issues map[string]*issue
	booted bool
	// closed says that Close began: after it no work starts and no timer is armed, also from a boot read that was on
	// its way.
	closed bool
	// ready is closed once Boot has read what is recorded.
	ready chan struct{}
}

type phase int

const (
	awake phase = iota
	// closing: the runtime closes, releases and reads the agents, before the record holds the suspend.
	closing
	// sleeping: the record holds the suspend, and the runtime calls it.
	sleeping
	asleep
	// waking: the runtime settles the actor's record, and resumes the actor when it is owed.
	waking
)

func (p phase) String() string {
	return [...]string{"awake", "closing", "sleeping", "asleep", "waking"}[p]
}

// timer is one timer of an actor. armed counts each arm and stop, so a callback that fires after its timer was armed
// again or stopped does nothing.
type timer struct {
	stop  func() bool
	armed uint64
}

type issue struct {
	agents map[claim.Token]Report
	phase  phase
	// uid is the UID of the actor, from its owner record.
	uid string
	// quiet is the timer of the quiet period. later is the one other timer, which the phase picks: the resume for the
	// deadline while asleep, the next try of a settle while waking.
	quiet, later timer
	// interrupted says that a wake, a sign of work or a change of the agents came during the transition: it is called
	// off before the suspend, or the actor is resumed at once after it.
	interrupted bool
	// resumeOwed says that a wake came while the actor was waking: it is resumed once the settle ends with it asleep.
	resumeOwed bool
	// retried says that the one new try after a suspend that was called off is used, and stalled that it was called
	// off again after it: no timer is armed until the next report or change of a hold.
	retried, stalled bool
	// snapshot has the agents that the transition started with.
	snapshot []Agent
	// deadline is the earliest deadline recorded with the sleep.
	deadline time.Time
}

// New starts a decision. Close ends it.
func New(cfg Config) *Decider {
	if cfg.Period <= 0 {
		cfg.Period = Period
	}
	if cfg.Timers == nil {
		cfg.Timers = realTimers{}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = rand.Text
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Hold == nil {
		cfg.Hold = func(string) string { return "" }
	}
	life, end := context.WithCancel(context.Background())
	return &Decider{cfg: cfg, life: life, end: end, issues: map[string]*issue{}, ready: make(chan struct{})}
}

// Ready is closed once Boot has read what is recorded: timers are let in from then on.
func (d *Decider) Ready() <-chan struct{} { return d.ready }

// Close stops every timer and waits for what runs. Once it began, no work starts and no timer is armed.
func (d *Decider) Close() {
	d.end()
	d.mu.Lock()
	d.closed = true
	for _, is := range d.issues {
		d.stopTimer(&is.quiet)
		d.stopTimer(&is.later)
	}
	d.mu.Unlock()
	d.running.Wait()
}

// Wait waits for each order of the runtime that runs now.
func (d *Decider) Wait() { d.running.Wait() }

func (d *Decider) issue(name string) *issue {
	is := d.issues[name]
	if is == nil {
		is = &issue{agents: map[claim.Token]Report{}}
		d.issues[name] = is
	}
	return is
}

// Told takes an agent's report.
func (d *Decider) Told(report Report) {
	name, ok := runtime.QuietKey(report.Token)
	if !ok {
		return
	}
	if d.cfg.Release != nil && report.Admits && !d.cfg.Release.TakesRelease(report.Token, report.PodUID) {
		report.Admits = false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	is := d.issue(name)
	if prior, known := is.agents[report.Token]; known && prior.PodUID == report.PodUID && report.Connection < prior.Connection {
		return // A report of a connection that a later one replaced.
	}
	is.agents[report.Token] = report
	is.retried, is.stalled = false, false
	switch is.phase {
	case asleep:
		if d.resumedBy(is, report.Agent) {
			// An agent of an actor recorded asleep reports on a later connection: something else may have resumed
			// it. The record says whether it runs.
			d.cfg.Log.Info("quiet: an agent of an actor recorded asleep reports; its record is read again", "key", name, "uid", is.uid, "agent", report.Token)
			d.settle(name, is, false)
		}
	case closing:
		if report.Busy || !report.Admits || !slices.Contains(is.snapshot, report.Agent) {
			is.interrupted = true
		}
	case sleeping:
		if report.Busy {
			is.interrupted = true
		}
	}
	d.consider(name, is)
}

// resumedBy says whether a report of agent may show that an actor recorded asleep runs: the agent was not in the
// transition that put it to sleep, or it reports on a later connection than then. A report that the launcher sent
// before the suspend and that is read after it shows nothing. d.mu is held.
func (d *Decider) resumedBy(is *issue, agent Agent) bool {
	i := slices.IndexFunc(is.snapshot, func(each Agent) bool { return each.Token == agent.Token })
	return i < 0 || agent.Connection > is.snapshot[i].Connection || agent.PodUID != is.snapshot[i].PodUID
}

// Gone forgets an agent whose run ended, as its launcher on agent's pod and connection says. A report of another pod,
// or of a connection that a later one replaced, changes nothing.
func (d *Decider) Gone(agent Agent) {
	name, ok := runtime.QuietKey(agent.Token)
	if !ok {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	is := d.issues[name]
	if is == nil {
		return
	}
	prior, known := is.agents[agent.Token]
	if !known || prior.PodUID != agent.PodUID || prior.Connection > agent.Connection {
		return
	}
	delete(is.agents, agent.Token)
	if is.phase == closing {
		is.interrupted = true
	}
	if len(is.agents) == 0 && is.phase == awake && is.later.stop == nil {
		d.stopTimer(&is.quiet)
		delete(d.issues, name)
		return
	}
	d.consider(name, is)
}

// HoldChanged takes a change of what holds the actor of the key awake beside its agents' reports.
func (d *Decider) HoldChanged(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	is := d.issue(name)
	is.retried, is.stalled = false, false
	if (is.phase == closing || is.phase == sleeping) && d.cfg.Hold(name) != "" {
		is.interrupted = true
	}
	d.consider(name, is)
}

// Wake applies a wake of the actor of the key, once the wake's transaction has written it into the owner record:
// owed says that the record held the actor suspended or in a transition then, and owes its resume (ResumeOwed). An
// awake actor starts its quiet period again, unless its record owes a resume, as after a suspend that the decision
// did not make. A transition before its suspend is called off; one whose suspend runs resumes the actor at once after
// it. An actor asleep is resumed, and the resume is tried until the runtime confirms it. Before Boot the wake changes
// nothing here: Boot reads the resume that the record owes.
func (d *Decider) Wake(name string, owed bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || !d.booted {
		return
	}
	is := d.issue(name)
	switch is.phase {
	case awake:
		if owed {
			d.cfg.Log.Info("quiet: a wake of an actor whose record owes a resume; the runtime settles it", "key", name, "uid", is.uid)
			d.settleKey(name, is)
			return
		}
		d.stopTimer(&is.quiet)
		d.consider(name, is)
	case closing, sleeping:
		is.interrupted = true
	case waking:
		is.resumeOwed = true
	case asleep:
		d.cfg.Log.Info("quiet: a wake of an actor asleep; it is resumed", "key", name, "uid", is.uid)
		d.settle(name, is, true)
	}
}

// settle puts the actor in the phase waking, and asks the runtime to finish what its record holds, and to resume it
// when resume is set or the record owes a resume. d.mu is held.
func (d *Decider) settle(name string, is *issue, resume bool) {
	is.phase = waking
	d.stopTimer(&is.quiet)
	d.stopTimer(&is.later)
	d.goRun(func() { d.settleInside(name, is, resume) })
}

// settleKey settles the actor of a key whose UID the decision does not hold yet: it reads the UID from the owner
// records first. A key that no record holds suspended or in a transition runs. d.mu is held.
func (d *Decider) settleKey(name string, is *issue) {
	if is.uid != "" {
		d.settle(name, is, true)
		return
	}
	is.phase = waking
	d.stopTimer(&is.quiet)
	d.goRun(func() {
		sleeps, err := d.cfg.Sleeper.IssueSleeps(d.life)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.issues[name] != is || is.phase != waking {
			return
		}
		if err != nil {
			d.cfg.Log.Warn("quiet: the owner records could not be read for a wake; it is tried again", "key", name, "in", retryWait, "error", err)
			d.arm(name, is, &is.later, retryWait, func() { d.settleKey(name, is) })
			return
		}
		for _, sleep := range sleeps {
			if sleep.Key == name {
				is.uid = sleep.UID
				d.settle(name, is, true)
				return
			}
		}
		d.apply(name, is, runtime.IssueSleep{Key: name}, false)
	})
}

// settleInside runs one settle, and tries again after retryWait until it ends or the decision ends. A record that no
// longer names a live actor drops the actor from the decision.
func (d *Decider) settleInside(name string, is *issue, resume bool) {
	d.mu.Lock()
	resume = resume || is.resumeOwed
	is.resumeOwed = false
	uid := is.uid
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(d.life, transitionBound)
	sleep, err := d.cfg.Sleeper.SettleIssue(ctx, uid, resume)
	cancel()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.issues[name] != is {
		return
	}
	switch {
	case errors.Is(err, runtime.ErrNoActor):
		d.cfg.Log.Info("quiet: the owner record no longer names the actor; the decision forgets it", "key", name, "uid", uid, "error", err)
		d.stopTimer(&is.quiet)
		d.stopTimer(&is.later)
		delete(d.issues, name)
		return
	case err != nil:
		d.cfg.Log.Warn("quiet: the settle of an actor failed; it is tried again", "key", name, "uid", uid, "resume", resume, "in", retryWait, "error", err)
		is.resumeOwed = is.resumeOwed || resume
		d.arm(name, is, &is.later, retryWait, func() { d.goRun(func() { d.settleInside(name, is, false) }) })
		return
	}
	d.apply(name, is, sleep, false)
}

// apply takes what the record holds after an order of the runtime. calledOff says that it ends a suspend that was
// called off, which counts toward the one new try. d.mu is held.
func (d *Decider) apply(name string, is *issue, sleep runtime.IssueSleep, calledOff bool) {
	if sleep.UID != "" {
		is.uid = sleep.UID
	}
	switch {
	case sleep.Transition != "":
		d.cfg.Log.Warn("quiet: the record of the actor holds a transition that did not end; the runtime settles it", "key", name, "uid", is.uid,
			"transition", sleep.Transition, "phase", sleep.Phase)
		is.resumeOwed = is.resumeOwed || is.interrupted
		is.interrupted = false
		d.settle(name, is, false)
	case sleep.Asleep:
		is.phase, is.deadline = asleep, sleep.Deadline
		if is.interrupted || is.resumeOwed || sleep.ResumeOwed {
			d.cfg.Log.Info("quiet: a wake or a sign of work came while the actor went to sleep; it is resumed at once", "key", name, "uid", is.uid)
			is.interrupted, is.resumeOwed = false, false
			d.settle(name, is, true)
			return
		}
		d.armDeadline(name, is)
	default:
		is.phase, is.interrupted, is.resumeOwed, is.deadline = awake, false, false, time.Time{}
		d.stopTimer(&is.later)
		if calledOff {
			if is.retried {
				is.stalled = true
			}
			is.retried = true
		}
		d.consider(name, is)
	}
}

// Boot reads what the owner records hold, and lets timers in: an actor asleep stays asleep until a wake or its
// deadline, one whose record owes a resume is resumed, and a transition that did not end is settled by the runtime,
// tried until it ends. The agents' launchers report again once they reconnect, and each report arms the actor's timer
// as before.
func (d *Decider) Boot(ctx context.Context) error {
	sleeps, err := d.cfg.Sleeper.IssueSleeps(ctx)
	if err != nil {
		return fmt.Errorf("read the actors recorded asleep: %w", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	for _, sleep := range sleeps {
		name := sleep.Key
		is := d.issue(name)
		is.uid = sleep.UID
		d.stopTimer(&is.quiet)
		switch {
		case sleep.Transition != "":
			d.cfg.Log.Warn("quiet: a transition did not end before the daemon started; the runtime settles it", "key", name, "uid", sleep.UID,
				"transition", sleep.Transition, "phase", sleep.Phase)
			d.settle(name, is, false)
		case sleep.ResumeOwed || len(is.agents) > 0:
			// A wake came, or its agents reported before the read: the settle resumes it, or reads that it runs.
			d.settle(name, is, false)
		default:
			is.phase, is.deadline = asleep, sleep.Deadline
			d.armDeadline(name, is)
		}
	}
	if !d.booted {
		d.booted = true
		close(d.ready)
	}
	for name, is := range d.issues {
		d.consider(name, is)
	}
	return nil
}

// Phase is the actor's phase, for tests and the log.
func (d *Decider) Phase(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.issue(name).phase.String()
}

// Armed says whether the actor's quiet timer runs.
func (d *Decider) Armed(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.issue(name).quiet.stop != nil
}

// goRun runs f on its own, unless Close began. d.mu is held.
func (d *Decider) goRun(f func()) {
	if d.closed {
		return
	}
	d.running.Add(1)
	go func() {
		defer d.running.Done()
		f()
	}()
}

// arm arms t to run f after wait. f runs with d.mu held and must not block, and only while is is still the actor of
// its key and t was not armed again or stopped. d.mu is held.
func (d *Decider) arm(name string, is *issue, t *timer, wait time.Duration, f func()) {
	d.stopTimer(t)
	if d.closed {
		return
	}
	armed := t.armed
	t.stop = d.cfg.Timers.AfterFunc(wait, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.issues[name] != is || t.armed != armed || d.life.Err() != nil {
			return
		}
		t.stop = nil
		f()
	})
}

func (d *Decider) stopTimer(t *timer) {
	if t.stop != nil {
		t.stop()
		t.stop = nil
	}
	t.armed++
}

func (d *Decider) agentsOf(is *issue) []Agent {
	agents := make([]Agent, 0, len(is.agents))
	for _, report := range is.agents {
		agents = append(agents, report.Agent)
	}
	slices.SortFunc(agents, func(a, b Agent) int {
		switch {
		case a.Token < b.Token:
			return -1
		case a.Token > b.Token:
			return 1
		}
		return 0
	})
	return agents
}

// quietNow says whether the actor is quiet: it has agents, each admits orders and reports no work, and nothing holds
// it. d.mu is held.
func (d *Decider) quietNow(name string, is *issue) bool {
	if len(is.agents) == 0 {
		return false
	}
	for _, report := range is.agents {
		if report.Busy || !report.Admits {
			return false
		}
	}
	return d.cfg.Hold(name) == ""
}

// consider arms the actor's quiet timer when the actor is awake and quiet and no timer runs, and stops it otherwise.
// d.mu is held.
func (d *Decider) consider(name string, is *issue) {
	if !d.booted || is.phase != awake || is.stalled || !d.quietNow(name, is) || d.life.Err() != nil {
		d.stopTimer(&is.quiet)
		return
	}
	if is.quiet.stop != nil {
		return
	}
	d.arm(name, is, &is.quiet, d.cfg.Period, func() { d.fire(name, is) })
}

// fire starts a transition of an actor that stayed quiet for the quiet period. d.mu is held.
func (d *Decider) fire(name string, is *issue) {
	if is.phase != awake || !d.quietNow(name, is) {
		return
	}
	is.phase, is.interrupted, is.resumeOwed = closing, false, false
	is.snapshot = d.agentsOf(is)
	agents := is.snapshot
	d.goRun(func() { d.transition(name, is, agents) })
}

// busy says what in the status holds the agent awake, or nothing.
func busy(status shimwire.LauncherAdmissionStatus) string {
	switch {
	case status.TurnOpen:
		return "a turn is open"
	case status.JobsRunning:
		return "a background job runs"
	case status.ResultWaiting:
		return "the result of a job waits to go in"
	case status.WorkOwed:
		return "a turn is owed"
	case status.EndsUnsent:
		return "the end of a turn is still to send"
	case status.WaitsUnsent:
		return "a declared wait is still to send"
	case status.ReportsUnsent:
		return "a saved report is still to send"
	case status.OwnJobWait:
		return "the agent waits for its own job"
	case status.LauncherWork != "":
		return "the launcher has work of its own: " + status.LauncherWork
	case status.InputSinceClose:
		return "input came since the close"
	}
	return ""
}

// transition gives the runtime the order to suspend the actor, with the checks of each step, and takes what the
// record holds after it.
func (d *Decider) transition(name string, is *issue, agents []Agent) {
	ctx, cancel := context.WithTimeout(d.life, transitionBound)
	defer cancel()
	id := d.cfg.NewID()
	suspend := make([]runtime.SuspendAgent, 0, len(agents))
	for _, agent := range agents {
		suspend = append(suspend, runtime.SuspendAgent{Token: agent.Token, Generation: agent.Generation, Connection: agent.Connection})
	}
	order := runtime.SleepOrder{
		Transition: id,
		Agents:     suspend,
		Closed: func(_ runtime.SuspendAgent, status shimwire.LauncherAdmissionStatus) error {
			if why := busy(status); why != "" {
				return errors.New(why)
			}
			return d.stillQuiet(name, is)
		},
		Final: func(uid string, slots []runtime.SlotAnswer) (time.Time, error) {
			return d.final(name, is, agents, uid, slots)
		},
		Armed: func(deadline time.Time) {
			d.mu.Lock()
			defer d.mu.Unlock()
			is.phase, is.deadline = sleeping, deadline
		},
	}
	sleep, err := d.cfg.Sleeper.SleepIssue(ctx, name, order)
	log := d.cfg.Log.With("key", name, "transition", id)
	switch {
	case err == nil:
		log.Info("quiet: the actor went to sleep", "uid", sleep.UID, "deadline", sleep.Deadline)
	case errors.Is(err, runtime.ErrSleepRefused):
		log.Info("quiet: the suspend is called off", "uid", sleep.UID, "why", err)
	default:
		log.Error("quiet: the suspend did not end; the runtime settles what its record holds", "uid", sleep.UID, "error", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.issues[name] != is {
		return
	}
	d.apply(name, is, sleep, err != nil && sleep.Transition == "" && !sleep.Asleep)
}

// stillQuiet says why the transition is called off: a wake, a report of work or a change of the agents came since it
// started (each sets interrupted), a hold stands, or the decision ends.
func (d *Decider) stillQuiet(name string, is *issue) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case is.interrupted:
		return errors.New("a wake, a report of work or a change of the agents came during the transition")
	case d.cfg.Hold(name) != "":
		return errors.New("a hold came during the transition: " + d.cfg.Hold(name))
	case d.life.Err() != nil:
		return errors.New("the decision ends")
	}
	return nil
}

// final is the last check before the runtime records the suspend, over the answer of every configured slot of the
// actor uid once its agents are released: each slot runs only an agent that the transition closed, on the generation
// and connection that its report had, with its gate closed and released and nothing to do; every agent of the
// transition runs in uid; nothing in stillQuiet calls the suspend off; and the earliest deadline leaves room for a
// sleep. It answers that deadline.
func (d *Decider) final(name string, is *issue, agents []Agent, uid string, slots []runtime.SlotAnswer) (time.Time, error) {
	closed := map[claim.Token]Agent{}
	for _, agent := range agents {
		if agent.PodUID != uid {
			return time.Time{}, fmt.Errorf("%s runs in %s, not in the actor %s that the runtime would suspend", agent.Token, agent.PodUID, uid)
		}
		closed[agent.Token] = agent
	}
	var deadline time.Time
	for _, slot := range slots {
		agent, ok := closed[slot.Token]
		switch {
		case !ok && slot.Generation != 0:
			return time.Time{}, fmt.Errorf("the launcher of %s runs generation %d, which the transition did not close", slot.Token, slot.Generation)
		case !ok:
			continue
		case slot.Generation != agent.Generation || slot.Connection != agent.Connection:
			return time.Time{}, fmt.Errorf("the launcher of %s runs generation %d on connection %d, not generation %d on connection %d that the transition closed",
				slot.Token, slot.Generation, slot.Connection, agent.Generation, agent.Connection)
		}
		delete(closed, slot.Token)
		if why := busy(slot.Status); why != "" {
			return time.Time{}, fmt.Errorf("%s: %s", slot.Token, why)
		}
		if !slot.Status.Closed || !slot.Status.Released {
			return time.Time{}, fmt.Errorf("%s: its gate is not closed with its roles given back (closed %t, released %t)",
				slot.Token, slot.Status.Closed, slot.Status.Released)
		}
		if at := slot.Status.EarliestDeadline; !at.IsZero() && (deadline.IsZero() || at.Before(deadline)) {
			deadline = at
		}
	}
	if len(closed) > 0 {
		return time.Time{}, fmt.Errorf("%s is in no slot of the actor %s", slices.Sorted(maps.Keys(closed))[0], uid)
	}
	if err := d.stillQuiet(name, is); err != nil {
		return time.Time{}, err
	}
	if !deadline.IsZero() {
		if sleep := deadline.Sub(d.cfg.Now()) - DeadlineLead; sleep < DeadlineRoom {
			return time.Time{}, fmt.Errorf("the earliest deadline %s is too close: the actor would sleep %s, less than %s",
				deadline.UTC().Format(time.RFC3339), sleep.Round(time.Second), DeadlineRoom)
		}
	}
	return deadline, nil
}

// armDeadline arms the resume of an actor that sleeps for its deadline, DeadlineLead before it: at once when that
// time has passed, as after a suspend that took long. d.mu is held.
func (d *Decider) armDeadline(name string, is *issue) {
	if is.deadline.IsZero() {
		return
	}
	d.arm(name, is, &is.later, max(0, is.deadline.Sub(d.cfg.Now())-DeadlineLead), func() {
		if is.phase != asleep {
			return
		}
		d.cfg.Log.Info("quiet: the earliest deadline of the actor comes; it is resumed", "key", name, "uid", is.uid, "deadline", is.deadline)
		d.settle(name, is, true)
	})
}
