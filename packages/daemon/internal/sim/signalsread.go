package sim

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is what a run reads of the five signals of the spec's R11 at each of its passes.
// Every value is computed by the signals' own definitions (internal/signals), which the daemon
// and the simulator share, over two sources: the run's own state, for the signals that are made
// of the work the run is doing — the share of its slot holders standing idle and the wait of
// its own merge queues — and the window's recorded series for the rest, the provider's minutes,
// the memory guard's kills and the asks of the project. A signal the window records nowhere
// gives no reading, and a reading no window holds holds no start (signals.Value.Recorded).

// Signals is what a run read of the signals at one pass. A rule reads it while it decides the
// pass, before anything the pass answers has been applied, so every reading of one pass is a
// reading of one moment. The zero value reads nothing: every signal is unrecorded and no
// crossing is due, which is what a rule asked outside a run reads.
type Signals struct {
	run *run
	at  time.Time
}

// Value is the signal name's value at the pass, unrecorded where the window records that signal
// nowhere there, which holds no start whatever limit a rule sets on it.
func (s Signals) Value(name string) signals.Value {
	if s.run == nil {
		return signals.Value{}
	}
	return s.run.signals.value(s.run, name, s.at)
}

// Setbacks is each moment the memory guard killed a process of the project, with how many it
// killed there, in time order: what the back-off's allowance folds (signals.Allowance).
func (s Signals) Setbacks() []signals.Setback {
	if s.run == nil {
		return nil
	}
	return s.run.signals.setbacks
}

// Next is the next moment after the pass at which the signal name would cross limit if no new
// fact came, and whether one is due: the moment a rule that admits by signals asks for a pass
// at, so that a start held only by a signal is made when the signal falls.
func (s Signals) Next(name string, limit float64) (time.Time, bool) {
	if s.run == nil {
		return time.Time{}, false
	}
	return s.run.signals.next(s.run, name, s.at, limit)
}

// askFact is one event of an ask as the approvals signal folds it: the moment the record gives
// it, and the event itself.
type askFact struct {
	at    time.Time
	event signals.AskEvent
}

// signalsRun is the window's record of the signals as one run reads it: where the window holds
// each signal, the provider's minutes and how far they reach, the memory guard's kills, the
// asks and the fold they are applied to, and the waits of the merge queues the run itself has
// made.
type signalsRun struct {
	// coverage is where the window holds each signal, one entry for each signal a limit can
	// name: a signal the window records nowhere is held nowhere.
	coverage map[string]signals.Coverage
	// series is the provider's minutes as the headroom reads them, and through the last moment
	// they reach.
	series  signals.Series
	through time.Time
	// kills is the moment of each kill of the memory guard, in order, and setbacks the same
	// kills folded to one entry a moment, which the back-off reads.
	kills    []time.Time
	setbacks []signals.Setback
	// asks is each event of an ask in time order, read how many of them the fold has applied,
	// and approvals the fold itself.
	asks      []askFact
	read      int
	approvals signals.ApprovalState
	// assignees is the project's default assignee over time and assignee the one the window
	// names where it holds no course of them: the person an ask must wait on to be counted.
	assignees []window.AssigneeAt
	assignee  string
	// waits is one entry for each stay of a pull request in a merge queue of the run, which the
	// queue signal reads: the run adds one as an entry joins a queue and ends it as it leaves.
	waits []signals.Wait
	// unrecorded is each signal the window records nowhere, in R11's order.
	unrecorded []string
}

// newSignalsRun reads w's record of the signals into the state a run reads them from.
func newSignalsRun(w window.Window) *signalsRun {
	s := &signalsRun{
		coverage:  make(map[string]signals.Coverage, len(signals.Names())),
		assignees: w.DefaultAssignees,
		assignee:  w.DefaultAssignee,
	}
	for _, name := range signals.Names() {
		s.coverage[name] = coverageOf(w.Signals.Recorded[name])
		if len(w.Signals.Recorded[name]) == 0 || (name == signals.Provider && len(w.Signals.Provider) == 0) {
			s.unrecorded = append(s.unrecorded, name)
		}
	}
	s.series, s.through = providerSeries(w.Signals.Provider, s.coverage[signals.Provider])
	for _, kill := range w.Signals.Kills {
		s.kills = append(s.kills, kill.At)
		if last := len(s.setbacks) - 1; last >= 0 && s.setbacks[last].At.Equal(kill.At) {
			s.setbacks[last].Count++
			continue
		}
		s.setbacks = append(s.setbacks, signals.Setback{At: kill.At, Count: 1})
	}
	slices.SortFunc(s.kills, time.Time.Compare)
	slices.SortStableFunc(s.setbacks, func(a, b signals.Setback) int { return a.At.Compare(b.At) })
	for _, ask := range w.Signals.Asks {
		s.asks = append(s.asks, askFact{at: ask.Opened, event: signals.AskEvent{
			Kind: signals.AskOpened, Ask: ask.ID, Issue: ask.Issue, AskedOfSet: true, AskedOf: ask.AskedOf,
		}})
		if ask.Answered.IsZero() {
			continue
		}
		s.asks = append(s.asks, askFact{at: ask.Answered, event: signals.AskEvent{
			Kind: signals.AskAnswered, Ask: ask.ID, Issue: ask.Issue,
		}})
	}
	slices.SortStableFunc(s.asks, func(a, b askFact) int { return a.at.Compare(b.at) })
	return s
}

// coverageOf is where the window holds a signal, from the spans it records it over: a signal
// with no span is held nowhere, and each edge of a span is a moment the reading changes at.
func coverageOf(spans []window.Span) signals.Coverage {
	if len(spans) == 0 {
		return signals.Coverage{Held: func(time.Time) bool { return false }}
	}
	coverage := signals.Coverage{
		Held: func(at time.Time) bool {
			return slices.ContainsFunc(spans, func(span window.Span) bool { return span.Holds(at) })
		},
		Edges: make([]time.Time, 0, 2*len(spans)),
	}
	for _, span := range spans {
		coverage.Edges = append(coverage.Edges, span.From, span.To)
	}
	return coverage
}

// providerSeries is the window's provider minutes as the headroom reads them, and the start of
// the last minute they hold: a minute the window does not hold, and one outside the record of
// the signal, is one the series answers no.
func providerSeries(minutes []window.ProviderMinute, coverage signals.Coverage) (signals.Series, time.Time) {
	held := make(map[time.Time]signals.Minute, len(minutes))
	var through time.Time
	for _, minute := range minutes {
		read := signals.Minute{Uncached: minute.Uncached}
		if minute.Limit != nil {
			read.Limit = *minute.Limit
		}
		held[minute.Minute] = read
		if minute.Minute.After(through) {
			through = minute.Minute
		}
	}
	return func(start time.Time) (signals.Minute, bool) {
		minute, holds := held[start]
		if !holds || (coverage.Held != nil && !coverage.Held(start)) {
			return signals.Minute{}, false
		}
		return minute, true
	}, through
}

// value is the signal name's value at at, over the run's own state and the window's series.
func (s *signalsRun) value(r *run, name string, at time.Time) signals.Value {
	coverage := s.coverage[name]
	switch name {
	case signals.Idle:
		holders, idle := r.idleHolders()
		return signals.IdleAt(coverage, holders, idle, at, signals.DefaultIdleAfter)
	case signals.Queue:
		return signals.QueueAt(coverage, s.waits, at)
	case signals.Provider:
		return signals.ProviderAt(s.series, at)
	case signals.Kills:
		return signals.KillsAt(coverage, s.kills, at)
	case signals.Approvals:
		s.foldAsks(at)
		if coverage.Held != nil && !coverage.Held(at) {
			return signals.Value{}
		}
		return signals.Value{Recorded: true, Value: float64(len(s.approvals.Waiting()))}
	}
	return signals.Value{}
}

// next is the next moment after at at which the signal name would cross limit with no new fact.
// An ask opens and is answered only at a fact of the window, each of which makes a pass of its
// own, so the approvals signal crosses at no moment of its own and asks for no pass.
func (s *signalsRun) next(r *run, name string, at time.Time, limit float64) (time.Time, bool) {
	coverage := s.coverage[name]
	switch name {
	case signals.Idle:
		holders, idle := r.idleHolders()
		return signals.IdleNext(coverage, holders, idle, at, signals.DefaultIdleAfter, limit)
	case signals.Queue:
		return signals.QueueNext(coverage, s.waits, at, limit)
	case signals.Provider:
		return signals.ProviderNext(s.series, at, s.through, limit)
	case signals.Kills:
		return signals.KillsNext(coverage, s.kills, at, limit)
	}
	return time.Time{}, false
}

// foldAsks applies to the approvals fold each event of an ask the record dates at or before at,
// in time order, and sets the project's default assignee in force there: the asks the signal
// counts are the open ones that wait on that person (signals.ApprovalState.Waiting). A run's
// moments never go back, so each event is applied once.
func (s *signalsRun) foldAsks(at time.Time) {
	for s.read < len(s.asks) && !s.asks[s.read].at.After(at) {
		s.approvals.ApplyAsk(s.asks[s.read].event)
		s.read++
	}
	assignee := inForce(s.assignees, at, func(a window.AssigneeAt) (time.Time, string) { return a.At, a.Assignee })
	if assignee == "" {
		assignee = s.assignee
	}
	s.approvals.SetDefaultAssignee(assignee)
}

// queued records the start of one stay of a pull request in a merge queue of the run, which the
// queue signal reads, and answers where the run must mark its end (left).
func (s *signalsRun) queued(at time.Time) int {
	s.waits = append(s.waits, signals.Wait{Added: at})
	return len(s.waits) - 1
}

// left ends the stay the run began at place; a stay the run never ends stands at the end of its
// record, which the queue signal reads as a wait still running.
func (s *signalsRun) left(place int, at time.Time) {
	if place >= 0 && place < len(s.waits) {
		s.waits[place].Left = at
	}
}
