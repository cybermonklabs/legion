// Package quiet decides when the pod of a quiet Legion issue goes to sleep, or its actor suspends, and wakes it.
//
// An issue is quiet while each of its agents has reported no turn, no compaction and nothing still to send, each
// agent's gate is open, and nothing else holds it (an agent waits for its own job, the daemon's one read
// OwnJobPods). The decision keeps no scan: each issue has at most one quiet timer, armed when the issue becomes quiet
// and stopped by the next sign of work. An agent's state report, a change of the own-job read, a wake, a confirmed
// open, and one new try after a suspend that was called off arm or stop it. When the timer fires after the quiet
// period, the decision takes the owner's steps, each recorded or confirmed before the next:
//
//  1. It records the transition (IssueSleeper.RecordIssueSleep).
//  2. It closes turn admission on each agent's launcher, and calls the suspend off when an agent is in a turn, runs
//     a job, has a job's result or a turn still to take, waits for its own job, has an end of a turn, a declared wait
//     or a report still to send, or when the launcher has work of its own.
//  3. It releases each agent's roles and registration: the programs beside the agent leave, and no agent program
//     stops.
//  4. It reads each agent's admission again, with the earliest deadline of its declared waits, and calls the suspend
//     off when a gate is not closed and released, when input came since the close, or when the deadline is too close.
//  5. It puts the issue to sleep (IssueSleeper.SleepIssue) with that deadline. Right before the runtime's suspend, it
//     checks again that no wake, report of work, hold or change of the agents came, and that the pod or actor to
//     suspend is the one its agents run in.
//
// A suspend that is called off records that the issue runs, and then each agent of the issue owes an open, which
// also starts the programs beside the agent again: the decision sends it at once, again at the agent's reports, and
// again after a wait, until the launcher confirms it. A suspend whose outcome is not known wakes the issue: it does
// not count as running until the runtime confirms a resume. A wake that comes during a transition is not applied
// then: Wake answers ErrInTransition, and the caller keeps the wake unacknowledged, so it comes again. A wake before
// the runtime's suspend calls the suspend off. When the issue went to sleep all the same, the decision wakes it at
// once, and the wake that comes again finds it awake. An issue that sleeps with a deadline is woken DeadlineLead
// before it. Until Boot has read what the runtime recorded, Wake answers ErrNotRead and no timer runs.
package quiet

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Period is Legion's quiet period.
const Period = 10 * time.Minute

// transitionBound bounds the admission orders of a transition: the close, the release and the status. The suspend
// itself runs until the runtime answers or the decision ends.
const transitionBound = 15 * time.Minute

// orderBound bounds one open.
const orderBound = 2 * time.Minute

// retryWait is the wait before the next try of an open or a resume that failed.
const retryWait = 30 * time.Second

// DeadlineLead is how long before the earliest deadline of an issue that sleeps the decision wakes it: the resume
// starts 60 to 75 seconds before the deadline.
const DeadlineLead = 75 * time.Second

// DeadlineRoom is the shortest sleep worth a suspend: an issue whose wake for its deadline would come sooner after
// the suspend stays awake.
const DeadlineRoom = 5 * time.Minute

var (
	// ErrInTransition says that a transition of the issue runs: the wake must stay unacknowledged and come again.
	ErrInTransition = errors.New("the issue is in a transition to sleep or from it")
	// ErrNotRead says that the decision has not read what the runtime recorded of the issues that sleep: the wake must
	// stay unacknowledged and come again.
	ErrNotRead = errors.New("the issues recorded asleep are not read yet")
	// ErrClosed says that the decision ended before Boot took what it read: nothing is started from the read.
	ErrClosed = errors.New("the quiet decision has ended")
)

// Agent is one agent run of an issue, as its launcher last reported it. Connection counts the launcher connections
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
	// a suspend. An issue with an agent that does not never sleeps.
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
	// Admit gives the admission orders. When it is also a runtime.ReleaseTaker, an agent whose launcher does not
	// take the orders of a suspend holds its issue awake.
	Admit runtime.AgentAdmitter
	// Hold names what holds the issue awake beside its agents' reports, such as an agent that waits for its own
	// job; it is empty when nothing does.
	Hold func(issue string) string
	// Fence, when set, names a change of the issue's agents that the reports have not brought yet: a launcher of the
	// issue that runs an agent that is not in agents, or an agent of agents whose launcher no longer runs it. It is
	// empty when there is none. The decision asks it right before the suspend.
	Fence  func(issue string, agents []Agent) string
	Timers Timers
	// Now is the clock of the deadlines; time.Now when nil.
	Now   func() time.Time
	NewID func() string
	Log   *slog.Logger
}

// Decider is the quiet decision of the daemon's issues.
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
	closing
	sleeping
	asleep
	waking
)

func (p phase) String() string {
	return [...]string{"awake", "closing", "sleeping", "asleep", "waking"}[p]
}

// timer is one timer of an issue. armed counts each arm and stop, so a callback that fires after its timer was armed
// again or stopped does nothing.
type timer struct {
	stop  func() bool
	armed uint64
}

type issue struct {
	agents map[claim.Token]Report
	phase  phase
	// quiet is the timer of the quiet period. later is the one other timer, which the phase picks: the next try of an
	// open while awake, the wake for the deadline while asleep, the next try of a resume while waking.
	quiet, later timer
	// interrupted says that a wake, a sign of work or a change of the agents came during the transition: it is called
	// off before the suspend, or the issue is woken at once after it.
	interrupted bool
	// retried says that the one new try after a suspend that was called off is used, and stalled that it was called
	// off again after it: no timer is armed until the next report or change of a hold.
	retried, stalled bool
	// snapshot has the agents that the transition started with.
	snapshot []Agent
	// owesOpen says that each agent of the issue owes an open since a resume or a suspend that was called off, until
	// its launcher confirms one (opened); opening has the opens on their way.
	owesOpen        bool
	opened, opening map[claim.Token]bool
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

// Ready is closed once Boot has read what is recorded: wakes and timers are let in from then on.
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

// Wait waits for each transition and order that runs now.
func (d *Decider) Wait() { d.running.Wait() }

func (d *Decider) issue(name string) *issue {
	is := d.issues[name]
	if is == nil {
		is = &issue{agents: map[claim.Token]Report{}, opened: map[claim.Token]bool{}, opening: map[claim.Token]bool{}}
		d.issues[name] = is
	}
	return is
}

// Told takes an agent's report.
func (d *Decider) Told(report Report) {
	name, ok := report.Token.Issue()
	if !ok {
		return
	}
	if taker, ok := d.cfg.Admit.(runtime.ReleaseTaker); ok && report.Admits && !taker.TakesRelease(report.Token, report.PodUID) {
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
		if !d.resumedBy(is, report.Agent) {
			break
		}
		// An agent of an issue recorded asleep reports on a later connection: something else resumed it, and it runs.
		is.phase = awake
		d.stopTimer(&is.later)
		d.owe(is)
		d.goRun(func() {
			if err := d.cfg.Sleeper.MarkIssueAwake(d.life, name); err != nil {
				d.cfg.Log.Warn("quiet: an agent reports from an issue recorded asleep, and the record that it runs failed", "issue", name, "error", err)
			}
		})
	case closing, sleeping:
		if report.Busy || !report.Admits || !slices.Contains(is.snapshot, report.Agent) {
			is.interrupted = true
		}
	}
	d.sendOpens(name, is)
	d.consider(name, is)
}

// resumedBy says whether a report of agent shows that an issue recorded asleep runs: the agent was not in the
// transition that put it to sleep, or it reports on a later connection than then. A report that the launcher sent
// before the suspend and that is read after it shows nothing. d.mu is held.
func (d *Decider) resumedBy(is *issue, agent Agent) bool {
	i := slices.IndexFunc(is.snapshot, func(each Agent) bool { return each.Token == agent.Token })
	return i < 0 || agent.Connection > is.snapshot[i].Connection || agent.PodUID != is.snapshot[i].PodUID
}

// Gone forgets an agent whose run ended, as its launcher on agent's pod and connection says. A report of another pod,
// or of a connection that a later one replaced, changes nothing.
func (d *Decider) Gone(agent Agent) {
	name, ok := agent.Token.Issue()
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
	if is.phase == closing || is.phase == sleeping {
		is.interrupted = true
	}
	if len(is.agents) == 0 && is.phase == awake && is.later.stop == nil {
		d.stopTimer(&is.quiet)
		delete(d.issues, name)
		return
	}
	d.consider(name, is)
}

// HoldChanged takes a change of what holds the issue awake beside its agents' reports.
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

// Wake applies a wake for the issue: it resumes an issue that sleeps, and starts the quiet period of an awake one
// again. During a transition it answers ErrInTransition and applies nothing, and a transition before its suspend
// is called off. Before Boot has read what is recorded, it answers ErrNotRead, and once Close began, ErrClosed. It
// answers nil once the runtime has confirmed the resume and recorded it.
func (d *Decider) Wake(ctx context.Context, name string) error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return fmt.Errorf("%w: a wake of %s waits for the next daemon", ErrClosed, name)
	}
	if !d.booted {
		d.mu.Unlock()
		return fmt.Errorf("%w: a wake of %s waits for them", ErrNotRead, name)
	}
	is := d.issue(name)
	switch p := is.phase; p {
	case closing, sleeping, waking:
		is.interrupted = true
		d.mu.Unlock()
		return fmt.Errorf("%w: %s is %s", ErrInTransition, name, p)
	case awake:
		d.stopTimer(&is.quiet)
		d.consider(name, is)
		d.mu.Unlock()
		return nil
	}
	is.phase = waking
	d.stopTimer(&is.later)
	d.mu.Unlock()
	if err := d.resume(ctx, name, is); err != nil {
		d.mu.Lock()
		if is.phase == waking {
			is.phase = asleep
			d.armDeadline(name, is)
		}
		d.mu.Unlock()
		return err
	}
	return nil
}

// resume wakes an issue in the phase waking. Once the runtime has confirmed and recorded the resume, the issue is
// awake, and each of its agents owes an open. On an error the phase stays waking, for the caller to decide.
func (d *Decider) resume(ctx context.Context, name string, is *issue) error {
	if err := d.cfg.Sleeper.WakeIssue(ctx, name); err != nil {
		return fmt.Errorf("wake %s: %w", name, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	is.phase, is.interrupted, is.deadline = awake, false, time.Time{}
	d.stopTimer(&is.later)
	d.owe(is)
	d.sendOpens(name, is)
	d.consider(name, is)
	d.cfg.Log.Info("quiet: the issue is awake again", "issue", name)
	return nil
}

// resumeInside wakes an issue in the phase waking that no wake asked for: a transition that did not end, a suspend
// whose outcome is not known, a wake that came during the suspend, or a deadline. It tries again after a wait until
// the resume is confirmed or the decision ends.
func (d *Decider) resumeInside(name string, is *issue) {
	err := d.resume(d.life, name, is)
	if err == nil {
		return
	}
	d.cfg.Log.Warn("quiet: the issue did not wake; it is tried again", "issue", name, "in", retryWait, "error", err)
	d.mu.Lock()
	defer d.mu.Unlock()
	if is.phase == waking {
		d.arm(name, is, &is.later, retryWait, func() { d.goRun(func() { d.resumeInside(name, is) }) })
	}
}

// Boot reads what is recorded, and lets wakes and timers in: an issue asleep stays asleep until a wake or its
// deadline, and a transition that did not end is ended by a resume, which is tried until it is confirmed. The
// agents' launchers report again once they reconnect, and each report arms the issue's timer as before.
func (d *Decider) Boot(ctx context.Context) error {
	sleeps, err := d.cfg.Sleeper.IssueSleeps(ctx)
	if err != nil {
		return fmt.Errorf("read the issues recorded asleep: %w", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosed
	}
	for _, sleep := range sleeps {
		name := sleep.Issue
		is := d.issue(name)
		d.stopTimer(&is.quiet)
		switch {
		case sleep.Transition != "":
			is.phase = waking
			d.cfg.Log.Warn("quiet: a transition to sleep did not end before the daemon started; the issue is woken", "issue", name, "transition", sleep.Transition)
			d.goRun(func() { d.resumeInside(name, is) })
		case len(is.agents) > 0:
			// Its agents reported before the read: something resumed it, and it runs.
			is.phase = awake
			d.owe(is)
			d.goRun(func() {
				if err := d.cfg.Sleeper.MarkIssueAwake(d.life, name); err != nil {
					d.cfg.Log.Warn("quiet: an issue recorded asleep runs, and the record that it runs failed", "issue", name, "error", err)
				}
			})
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
		d.sendOpens(name, is)
		d.consider(name, is)
	}
	return nil
}

// Phase is the issue's phase, for tests and the log.
func (d *Decider) Phase(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.issue(name).phase.String()
}

// Armed says whether the issue's quiet timer runs.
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

// arm arms t to run f after wait. f runs with d.mu held and must not block, and only while is is still the issue of
// its name and t was not armed again or stopped. d.mu is held.
func (d *Decider) arm(name string, is *issue, t *timer, wait time.Duration, f func()) {
	d.stopTimer(t)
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

// quietNow says whether the issue is quiet: it has agents, each admits orders, reports no work and owes no open, and
// nothing holds it. d.mu is held.
func (d *Decider) quietNow(name string, is *issue) bool {
	if len(is.agents) == 0 {
		return false
	}
	for token, report := range is.agents {
		if report.Busy || !report.Admits || is.owesOpen && !is.opened[token] {
			return false
		}
	}
	return d.cfg.Hold(name) == ""
}

// consider arms the issue's quiet timer when the issue is awake and quiet and no timer runs, and stops it otherwise.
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

// fire starts a transition of an issue that stayed quiet for the quiet period. d.mu is held.
func (d *Decider) fire(name string, is *issue) {
	if is.phase != awake || !d.quietNow(name, is) {
		return
	}
	is.phase, is.interrupted = closing, false
	is.owesOpen, is.opened = false, map[claim.Token]bool{}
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

func (d *Decider) transition(name string, is *issue, agents []Agent) {
	ctx, cancel := context.WithTimeout(d.life, transitionBound)
	defer cancel()
	id := d.cfg.NewID()
	log := d.cfg.Log.With("issue", name, "transition", id)
	if err := d.cfg.Sleeper.RecordIssueSleep(ctx, name, id); err != nil {
		d.callOff(name, is, nil, false, fmt.Sprintf("the transition could not be recorded: %v", err))
		return
	}
	order := func(agent Agent, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error) {
		return d.cfg.Admit.AgentAdmission(ctx, agent.Token, agent.PodUID, agent.Generation, op)
	}
	var closed []Agent
	for _, agent := range agents {
		closed = append(closed, agent)
		status, err := order(agent, shimwire.AdmissionOpClose)
		if err != nil {
			d.callOff(name, is, closed, true, fmt.Sprintf("%s did not close its admission: %v", agent.Token, err))
			return
		}
		if why := busy(status); why != "" {
			d.callOff(name, is, closed, true, fmt.Sprintf("%s: %s", agent.Token, why))
			return
		}
	}
	for _, agent := range agents {
		if _, err := order(agent, shimwire.AdmissionOpRelease); err != nil {
			d.callOff(name, is, closed, true, fmt.Sprintf("%s did not release its roles and registration: %v", agent.Token, err))
			return
		}
	}
	var deadline time.Time
	for _, agent := range agents {
		status, err := order(agent, shimwire.AdmissionOpStatus)
		why := busy(status)
		switch {
		case err != nil:
			why = fmt.Sprintf("it did not answer the status: %v", err)
		case why == "" && (!status.Closed || !status.Released):
			why = fmt.Sprintf("its gate is not closed with its roles given back (closed %t, released %t)", status.Closed, status.Released)
		}
		if why != "" {
			d.callOff(name, is, closed, true, fmt.Sprintf("%s: %s", agent.Token, why))
			return
		}
		if at := status.EarliestDeadline; !at.IsZero() && (deadline.IsZero() || at.Before(deadline)) {
			deadline = at
		}
	}
	if !deadline.IsZero() {
		if sleep := deadline.Sub(d.cfg.Now()) - DeadlineLead; sleep < DeadlineRoom {
			d.callOff(name, is, closed, true, fmt.Sprintf("the earliest deadline %s is too close: the issue would sleep %s, less than %s",
				deadline.UTC().Format(time.RFC3339), sleep.Round(time.Second), DeadlineRoom))
			return
		}
	}
	err := d.cfg.Sleeper.SleepIssue(d.life, name, runtime.SleepOrder{Transition: id, Deadline: deadline, Proceed: d.proceed(name, is, agents)})
	switch {
	case errors.Is(err, runtime.ErrSleepRefused):
		d.callOff(name, is, closed, true, fmt.Sprintf("the issue did not go to sleep: %v", err))
		return
	case err != nil:
		log.Error("quiet: it is not known whether the issue went to sleep; it is woken, and counts as awake once the resume is confirmed", "error", err)
		d.mu.Lock()
		is.phase = waking
		d.mu.Unlock()
		d.resumeInside(name, is)
		return
	}
	d.mu.Lock()
	is.phase, is.deadline = asleep, deadline
	woken := is.interrupted
	if woken {
		is.phase = waking
	} else {
		d.armDeadline(name, is)
	}
	d.mu.Unlock()
	log.Info("quiet: the issue went to sleep", "deadline", deadline)
	if woken {
		log.Info("quiet: a wake or a sign of work came while the issue went to sleep; it is woken at once")
		d.resumeInside(name, is)
	}
}

// proceed is the last check before the runtime's suspend of the issue's pod or actor podUID: no wake, report of work
// or change of the agents came since the transition started (each sets interrupted), no hold stands, no launcher runs
// an agent that the reports have not brought (Fence), and the agents run in podUID. It puts the issue in
// the phase sleeping, so a wake after it is applied after the suspend.
func (d *Decider) proceed(name string, is *issue, agents []Agent) func(podUID string) error {
	return func(podUID string) error {
		var why string
		if d.cfg.Fence != nil {
			why = d.cfg.Fence(name, agents)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		switch {
		case why != "":
		case is.interrupted:
			why = "a wake, a report of work or a change of the agents came during the transition"
		case d.cfg.Hold(name) != "":
			why = "a hold came during the release: " + d.cfg.Hold(name)
		case d.life.Err() != nil:
			why = "the decision ends"
		case slices.ContainsFunc(agents, func(agent Agent) bool { return agent.PodUID != podUID }):
			why = fmt.Sprintf("the agents do not all run in %s, which the runtime would suspend", podUID)
		}
		if why != "" {
			return errors.New(why)
		}
		is.phase = sleeping
		return nil
	}
}

// callOff ends a transition before its suspend: it records that the issue runs, and then each agent of the issue
// owes an open, which also starts the programs beside it again. It tries once more after the quiet period.
func (d *Decider) callOff(name string, is *issue, closed []Agent, recorded bool, why string) {
	d.cfg.Log.Info("quiet: the suspend is called off", "issue", name, "why", why)
	if recorded {
		if err := d.cfg.Sleeper.MarkIssueAwake(d.life, name); err != nil {
			d.cfg.Log.Warn("quiet: the record that the issue runs failed; the next boot ends the transition", "issue", name, "error", err)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	is.phase, is.interrupted = awake, false
	if len(closed) > 0 {
		d.owe(is)
		d.sendOpens(name, is)
	}
	if is.retried {
		is.stalled = true
	}
	is.retried = true
	d.consider(name, is)
}

// owe makes each agent of the issue owe an open. d.mu is held.
func (d *Decider) owe(is *issue) {
	is.owesOpen, is.opened = true, map[claim.Token]bool{}
}

// sendOpens sends an open to each agent of an awake issue that owes one and has none on its way. d.mu is held.
func (d *Decider) sendOpens(name string, is *issue) {
	if !is.owesOpen || is.phase != awake {
		return
	}
	for token, report := range is.agents {
		if !report.Admits || is.opened[token] || is.opening[token] {
			continue
		}
		is.opening[token] = true
		agent := report.Agent
		d.goRun(func() { d.open(name, is, agent) })
	}
}

// open opens the agent's admission. A failed open goes again at the agent's next report, and after a wait.
func (d *Decider) open(name string, is *issue, agent Agent) {
	ctx, cancel := context.WithTimeout(d.life, orderBound)
	_, err := d.cfg.Admit.AgentAdmission(ctx, agent.Token, agent.PodUID, agent.Generation, shimwire.AdmissionOpOpen)
	cancel()
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(is.opening, agent.Token)
	if err == nil {
		is.opened[agent.Token] = true
		d.consider(name, is)
		return
	}
	d.cfg.Log.Info("quiet: the open of an agent's admission failed; it goes again", "issue", name, "agent", agent.Token, "in", retryWait, "error", err)
	if d.issues[name] == is && is.phase == awake && is.later.stop == nil {
		d.arm(name, is, &is.later, retryWait, func() { d.sendOpens(name, is) })
	}
}

// armDeadline arms the wake of an issue that sleeps for its deadline, DeadlineLead before it. d.mu is held.
func (d *Decider) armDeadline(name string, is *issue) {
	if is.deadline.IsZero() {
		return
	}
	d.arm(name, is, &is.later, max(0, is.deadline.Sub(d.cfg.Now())-DeadlineLead), func() {
		if is.phase != asleep {
			return
		}
		is.phase = waking
		d.cfg.Log.Info("quiet: the earliest deadline of the issue comes; it is woken", "issue", name, "deadline", is.deadline)
		d.goRun(func() { d.resumeInside(name, is) })
	})
}
