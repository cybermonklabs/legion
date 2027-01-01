// Package quiet decides when the pod of a quiet Legion issue goes to sleep, or its actor suspends, and wakes it.
//
// An issue is quiet while each of its agents has reported no turn, no compaction and no end of a turn still to
// send, and nothing else holds it (an agent waits for its own job, the daemon's one read OwnJobPods). The decision
// keeps no scan: each issue has at most one timer, armed when the issue becomes quiet and stopped by the next sign
// of work. An agent's state report, a change of the own-job read, a wake, and one new try after a suspend that was
// called off arm or stop it. When the timer fires after the quiet period, the decision takes the owner's steps, each
// recorded or confirmed before the next:
//
//  1. It records the transition (IssueSleeper.RecordIssueSleep).
//  2. It closes turn admission on each agent's launcher, and calls the suspend off when an agent is in a turn, runs
//     a job, has a job's result or a turn still to take, or has an end of a turn, a declared wait or a report still
//     to send.
//  3. It releases each agent's roles and registration: the programs beside the agent leave, and no agent program
//     stops.
//  4. It reads each agent's admission again, and calls the suspend off when input came since the close, or a wake
//     came for the issue.
//  5. It puts the issue to sleep (IssueSleeper.SleepIssue).
//
// A suspend that is called off opens admission again, which also starts the programs beside the agent again, and
// records that the issue runs. A wake that comes during a transition is not applied then: Wake answers
// ErrInTransition, and the caller keeps the wake unacknowledged, so it comes again. A wake before step 5 calls the
// suspend off. When the issue went to sleep all the same, the decision wakes it at once, and the wake that comes
// again finds it awake.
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

// transitionBound bounds a whole transition: the releases, the suspend and the orders that call it off.
const transitionBound = 15 * time.Minute

// ErrInTransition says that a transition of the issue runs: the wake must stay unacknowledged and come again.
var ErrInTransition = errors.New("the issue is in a transition to sleep or from it")

// Agent is one agent run of an issue, as its launcher last reported it.
type Agent struct {
	Token      claim.Token
	PodUID     string
	Generation uint64
}

// Report is what an agent's launcher reported of it.
type Report struct {
	Agent
	// Busy says that the agent is in a turn or a compaction, or has an end of a turn still to send.
	Busy bool
	// Admits says that the launcher runs the agent as an agent run, which takes admission orders. An issue with an
	// agent that does not never sleeps.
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
	Admit   runtime.AgentAdmitter
	// Hold names what holds the issue awake beside its agents' reports, such as an agent that waits for its own
	// job; it is empty when nothing does.
	Hold   func(issue string) string
	Timers Timers
	NewID  func() string
	Log    *slog.Logger
}

// Decider is the quiet decision of the daemon's issues.
type Decider struct {
	cfg     Config
	life    context.Context
	end     context.CancelFunc
	running sync.WaitGroup

	mu     sync.Mutex
	issues map[string]*issue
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

type issue struct {
	agents map[claim.Token]Report
	phase  phase
	stop   func() bool
	armed  uint64
	// interrupted says that a wake or a sign of work came during the transition: it is called off before the
	// suspend, or the issue is woken at once after it.
	interrupted bool
	// retried says that the one new try after a suspend that was called off is used; the next report or change of
	// a hold gives it back.
	retried bool
	// reopen has each agent that still needs the open that ends a transition: it is sent at the agent's next
	// report. reopenAll does the same, once, for every agent of the issue that reports: after a boot found the
	// transition unfinished, or after something else woke an issue recorded asleep. reopened has the agents that
	// got that open.
	reopen    map[claim.Token]bool
	reopenAll bool
	reopened  map[claim.Token]bool
}

// New starts a decision. Close ends it.
func New(cfg Config) *Decider {
	if cfg.Period <= 0 {
		cfg.Period = Period
	}
	if cfg.Timers == nil {
		cfg.Timers = realTimers{}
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
	return &Decider{cfg: cfg, life: life, end: end, issues: map[string]*issue{}}
}

// Close stops every timer and waits for what runs.
func (d *Decider) Close() {
	d.end()
	d.mu.Lock()
	for _, is := range d.issues {
		d.disarm(is)
	}
	d.mu.Unlock()
	d.running.Wait()
}

// Wait waits for each transition and order that runs now.
func (d *Decider) Wait() { d.running.Wait() }

func (d *Decider) issue(name string) *issue {
	is := d.issues[name]
	if is == nil {
		is = &issue{agents: map[claim.Token]Report{}, reopen: map[claim.Token]bool{}, reopened: map[claim.Token]bool{}}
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
	d.mu.Lock()
	defer d.mu.Unlock()
	is := d.issue(name)
	is.agents[report.Token] = report
	is.retried = false
	switch {
	case is.phase == asleep:
		// An agent of an issue recorded asleep reports: something else resumed it, and it runs.
		is.phase = awake
		is.reopenAll = true
		d.goRun(func() {
			if err := d.cfg.Sleeper.MarkIssueAwake(d.life, name); err != nil {
				d.cfg.Log.Warn("quiet: an agent reports from an issue recorded asleep, and the record that it runs failed", "issue", name, "error", err)
			}
		})
	case is.phase == closing && (report.Busy || !report.Admits):
		is.interrupted = true
	}
	if is.phase == awake && (is.reopen[report.Token] || is.reopenAll && !is.reopened[report.Token]) {
		delete(is.reopen, report.Token)
		is.reopened[report.Token] = true
		d.goRun(func() { d.open(name, report.Agent) })
	}
	d.consider(name, is)
}

// Gone forgets an agent whose run ended.
func (d *Decider) Gone(token claim.Token) {
	name, ok := token.Issue()
	if !ok {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	is := d.issue(name)
	delete(is.agents, token)
	delete(is.reopen, token)
	if len(is.agents) == 0 && is.phase == awake && len(is.reopen) == 0 && !is.reopenAll {
		d.disarm(is)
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
	is.retried = false
	if is.phase == closing && d.cfg.Hold(name) != "" {
		is.interrupted = true
	}
	d.consider(name, is)
}

// Wake applies a wake for the issue: it resumes an issue that sleeps, and starts the quiet period of an awake one
// again. During a transition it answers ErrInTransition and applies nothing, and a transition before its suspend
// is called off. It answers nil once the resume is recorded.
func (d *Decider) Wake(ctx context.Context, name string) error {
	d.mu.Lock()
	is := d.issue(name)
	switch is.phase {
	case closing, sleeping, waking:
		is.interrupted = true
		d.mu.Unlock()
		return fmt.Errorf("%w: %s is %s", ErrInTransition, name, is.phase)
	case awake:
		d.disarm(is)
		d.consider(name, is)
		d.mu.Unlock()
		return nil
	}
	is.phase = waking
	d.mu.Unlock()
	return d.resume(ctx, name)
}

// resume wakes an issue in the phase waking, and opens admission on each of its agents.
func (d *Decider) resume(ctx context.Context, name string) error {
	err := d.cfg.Sleeper.WakeIssue(ctx, name)
	d.mu.Lock()
	is := d.issue(name)
	if err != nil {
		is.phase = asleep
		d.mu.Unlock()
		return fmt.Errorf("wake %s: %w", name, err)
	}
	is.phase, is.interrupted = awake, false
	agents := d.agentsOf(is)
	d.consider(name, is)
	d.mu.Unlock()
	d.cfg.Log.Info("quiet: the issue is awake again", "issue", name)
	for _, agent := range agents {
		d.goRun(func() { d.open(name, agent) })
	}
	return nil
}

// Boot reads what is recorded: an issue asleep stays asleep until a wake, and a transition that did not end is
// called off, which also wakes the issue if it went to sleep. The agents' launchers report again once they
// reconnect, and each report arms the issue's timer as before.
func (d *Decider) Boot(ctx context.Context) error {
	sleeps, err := d.cfg.Sleeper.IssueSleeps(ctx)
	if err != nil {
		return fmt.Errorf("read the issues recorded asleep: %w", err)
	}
	for _, sleep := range sleeps {
		d.mu.Lock()
		is := d.issue(sleep.Issue)
		d.disarm(is)
		if sleep.Transition == "" {
			is.phase = asleep
			d.mu.Unlock()
			continue
		}
		is.phase, is.reopenAll = waking, true
		d.mu.Unlock()
		d.cfg.Log.Warn("quiet: a transition to sleep did not end before the daemon started; the issue is woken", "issue", sleep.Issue, "transition", sleep.Transition)
		name := sleep.Issue
		d.goRun(func() {
			if err := d.resume(d.life, name); err != nil {
				d.cfg.Log.Error("quiet: the issue of a transition that did not end could not be woken", "issue", name, "error", err)
			}
		})
	}
	return nil
}

// Phase is the issue's phase, for tests and the log.
func (d *Decider) Phase(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.issue(name).phase.String()
}

// Armed says whether the issue's timer runs.
func (d *Decider) Armed(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.issue(name).stop != nil
}

func (d *Decider) goRun(f func()) {
	d.running.Add(1)
	go func() {
		defer d.running.Done()
		f()
	}()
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

// quietNow says whether the issue is quiet: it has agents, each admits orders and reports no work, and nothing
// holds it. d.mu is held.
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

// consider arms the issue's timer when it is awake and quiet and no timer runs, and stops it otherwise. d.mu is
// held.
func (d *Decider) consider(name string, is *issue) {
	if is.phase != awake || !d.quietNow(name, is) || d.life.Err() != nil {
		d.disarm(is)
		return
	}
	if is.stop != nil {
		return
	}
	is.armed++
	armed := is.armed
	is.stop = d.cfg.Timers.AfterFunc(d.cfg.Period, func() { d.fire(name, armed) })
}

func (d *Decider) disarm(is *issue) {
	if is.stop != nil {
		is.stop()
		is.stop = nil
	}
	is.armed++
}

func (d *Decider) fire(name string, armed uint64) {
	d.mu.Lock()
	is := d.issue(name)
	if is.armed != armed || is.phase != awake || d.life.Err() != nil {
		d.mu.Unlock()
		return
	}
	is.stop = nil
	if !d.quietNow(name, is) {
		d.mu.Unlock()
		return
	}
	is.phase, is.interrupted = closing, false
	is.reopenAll, is.reopened = false, map[claim.Token]bool{}
	agents := d.agentsOf(is)
	d.running.Add(1)
	d.mu.Unlock()
	defer d.running.Done()
	d.transition(name, agents)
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
	case status.InputSinceClose:
		return "input came since the close"
	}
	return ""
}

func (d *Decider) transition(name string, agents []Agent) {
	ctx, cancel := context.WithTimeout(d.life, transitionBound)
	defer cancel()
	id := d.cfg.NewID()
	log := d.cfg.Log.With("issue", name, "transition", id)
	if err := d.cfg.Sleeper.RecordIssueSleep(ctx, name, id); err != nil {
		d.callOff(name, nil, false, fmt.Sprintf("the transition could not be recorded: %v", err))
		return
	}
	var closed []Agent
	for _, agent := range agents {
		closed = append(closed, agent)
		status, err := d.cfg.Admit.AgentAdmission(ctx, agent.Token, agent.PodUID, agent.Generation, shimwire.AdmissionOpClose)
		if err != nil {
			d.callOff(name, closed, true, fmt.Sprintf("%s did not close its admission: %v", agent.Token, err))
			return
		}
		if why := busy(status); why != "" {
			d.callOff(name, closed, true, fmt.Sprintf("%s: %s", agent.Token, why))
			return
		}
	}
	for _, agent := range agents {
		if _, err := d.cfg.Admit.AgentAdmission(ctx, agent.Token, agent.PodUID, agent.Generation, shimwire.AdmissionOpRelease); err != nil {
			d.callOff(name, closed, true, fmt.Sprintf("%s did not release its roles and registration: %v", agent.Token, err))
			return
		}
	}
	for _, agent := range agents {
		status, err := d.cfg.Admit.AgentAdmission(ctx, agent.Token, agent.PodUID, agent.Generation, shimwire.AdmissionOpStatus)
		if err != nil {
			d.callOff(name, closed, true, fmt.Sprintf("%s did not answer the status: %v", agent.Token, err))
			return
		}
		if why := busy(status); why != "" {
			d.callOff(name, closed, true, fmt.Sprintf("%s: %s", agent.Token, why))
			return
		}
	}
	d.mu.Lock()
	is := d.issue(name)
	if is.interrupted || d.cfg.Hold(name) != "" || d.life.Err() != nil {
		d.mu.Unlock()
		d.callOff(name, closed, true, "a wake, a report of work or a hold came during the release")
		return
	}
	is.phase = sleeping
	d.mu.Unlock()
	if err := d.cfg.Sleeper.SleepIssue(ctx, name, id); err != nil {
		d.callOff(name, closed, true, fmt.Sprintf("the issue did not go to sleep: %v", err))
		return
	}
	d.mu.Lock()
	is.phase = asleep
	woken := is.interrupted
	if woken {
		is.phase = waking
	}
	d.mu.Unlock()
	log.Info("quiet: the issue went to sleep")
	if woken {
		log.Info("quiet: a wake came while the issue went to sleep; it is woken at once")
		if err := d.resume(ctx, name); err != nil {
			log.Error("quiet: the issue did not wake after a wake that came while it went to sleep", "error", err)
		}
	}
}

// callOff ends a transition before its suspend: it opens admission on each agent that was closed, which also
// starts the programs beside it again, records that the issue runs, and tries once more after the quiet period.
func (d *Decider) callOff(name string, closed []Agent, recorded bool, why string) {
	d.cfg.Log.Info("quiet: the suspend is called off", "issue", name, "why", why)
	for _, agent := range closed {
		d.open(name, agent)
	}
	if recorded {
		if err := d.cfg.Sleeper.MarkIssueAwake(d.life, name); err != nil {
			d.cfg.Log.Warn("quiet: the record that the issue runs failed; the next boot ends the transition", "issue", name, "error", err)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	is := d.issue(name)
	is.phase, is.interrupted = awake, false
	if !is.retried {
		is.retried = true
		d.consider(name, is)
	}
}

// open opens the agent's admission, or keeps it for the agent's next report when its launcher does not answer.
func (d *Decider) open(name string, agent Agent) {
	ctx, cancel := context.WithTimeout(d.life, transitionBound)
	defer cancel()
	if _, err := d.cfg.Admit.AgentAdmission(ctx, agent.Token, agent.PodUID, agent.Generation, shimwire.AdmissionOpOpen); err != nil {
		d.cfg.Log.Info("quiet: the open waits for the agent's next report", "issue", name, "agent", agent.Token, "error", err)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.issue(name).reopen[agent.Token] = true
	}
}
