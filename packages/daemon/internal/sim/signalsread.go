package sim

import (
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is what a run reads of the five signals of the spec's R11 at each of its passes.
// Every value is computed by the signals' own definitions (internal/signals), which the daemon
// and the simulator share. Idle share and queue waits follow the run's work.
// Provider tokens and kills replay the record unless Options.Load supplies
// fitted rates on simulated flight, and a run models only the ones its rule
// can read (startLoad). Asks keep their recorded openings and
// share sampled answers with modeled person waits. Recorded coverage and
// provider limits remain settings. Missing readings hold no start.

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
//
// A run reads the signals at every pass, and its moments never go back, so it keeps what a
// reading at a later moment can still read and the answers no fact since has moved: the waits
// that can still count (recent), the next crossing of the queue's signal and of the provider's
// (crossing), and the count of the asks the approvals signal counts. Every value and crossing
// is still the one the signals' own definitions give at the run's moment.
type signalsRun struct {
	// coverage is where the window holds each signal, one entry for each signal a limit can
	// name: a signal the window records nowhere is held nowhere.
	coverage map[string]signals.Coverage
	// series is the provider's minutes as the headroom reads them, and through the last moment
	// they reach. modeledProvider says the minutes from the load's start hold the fitted load's
	// tokens (loadRun.tokensAt) in place of the record's, and changes is, by the location of a
	// reading's moment, each boundary at which a minute's recorded settings differ from those of
	// the minute before it there (settingChanges).
	series          signals.Series
	through         time.Time
	modeledProvider bool
	changes         map[*time.Location][]time.Time
	// kills is the moment of each kill of the memory guard, in order, which the kills signal
	// reads.
	kills []time.Time
	// load is the causal fitted source, nil for recorded replay or a known
	// signal-free rule that cannot read either modeled signal. Its model
	// leaves out each process the rule cannot read (startLoad).
	load *loadRun
	// asks is each event of an ask in time order, read how many of them the fold has applied,
	// and folded each ask as the events applied so far leave it (signals.NextAsk).
	asks   []askFact
	read   int
	folded map[string]signals.Ask
	// assignees is the project's default assignee over time and assignee the one the window
	// names where it holds no course of them: the person an ask must wait on to be counted.
	assignees []window.AssigneeAt
	assignee  string
	// waiting is how many of the folded asks wait on assigned, the default assignee the fold
	// was last given: the count the approvals signal reads, kept as each event and each new
	// assignee moves it.
	waiting  int
	assigned string
	// waits is one entry for each stay of a pull request in a merge queue of the run, which the
	// queue signal reads: the run adds one as an entry joins a queue and ends it as it leaves.
	waits []signals.Wait
	// recent is the place in waits of each stay a reading at the run's moment or later can
	// read: each that stands, and each that ended within the span the queue signal counts exits
	// over (signals.QueueExitSpan) before the run's last reading. A stay that ended before that
	// span counts at no later moment, and adds no moment a crossing is looked for at, so the
	// signal reads the same with it left out. reading is those stays as the signal reads them.
	recent  []int
	reading []signals.Wait
	// queueNext and providerNext are the last answers of the next crossing of the queue's
	// signal and of the provider's.
	queueNext    crossing
	providerNext crossing
	// unrecorded is each signal the window records nowhere, in R11's order.
	unrecorded []string
}

// crossing is the last answer of a signal's next crossing of limit: the moment it was read at,
// and the crossing it gave, due or not. It is still the answer at a later moment before that
// crossing where nothing the signal reads has changed since (holds): with the facts it reads
// standing as they were, the signal's reading turns only at the moments its own crossing looks
// at, so a later moment before the crossing reads as the moment it was read at, and finds the
// same first turn after it.
type crossing struct {
	read  bool
	from  time.Time
	limit float64
	at    time.Time
	due   bool
}

// holds says whether the answer stands at at, for limit.
func (c *crossing) holds(at time.Time, limit float64) bool {
	return c.read && c.limit == limit && !at.Before(c.from) && (!c.due || at.Before(c.at))
}

// keep keeps the answer read at from for limit, and answers it.
func (c *crossing) keep(from time.Time, limit float64, at time.Time, due bool) (time.Time, bool) {
	*c = crossing{read: true, from: from, limit: limit, at: at, due: due}
	return at, due
}

// newSignalsRun reads the signals after the run has sampled its answers, so every consumer
// sees the same close. The flattened series keeps its recorded openings and assignees.
func newSignalsRun(r *run) *signalsRun {
	w := r.w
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
		// Only kills strictly before From are initial rolling-count state.
		// Modeled kills replace outcomes at From and throughout the reach.
		if r.load == nil || kill.At.Before(w.From) {
			s.kills = append(s.kills, kill.At)
		}
	}
	slices.SortFunc(s.kills, time.Time.Compare)
	if r.load != nil {
		s.startLoad(r)
	}
	var seen map[string]bool
	add := func(id, issue, askedOf string, opened, recordedAnswer time.Time) {
		if seen[id] {
			return
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		seen[id] = true
		s.asks = append(s.asks, askFact{at: opened, event: signals.AskEvent{
			Kind: signals.AskOpened, Ask: id, Issue: issue, AskedOfSet: true, AskedOf: askedOf,
		}})
		if answered := r.answeredAt(id, recordedAnswer); !answered.IsZero() {
			s.asks = append(s.asks, askFact{at: answered, event: signals.AskEvent{
				Kind: signals.AskAnswered, Ask: id, Issue: issue,
			}})
		}
	}
	for _, ask := range w.Signals.Asks {
		add(ask.ID, ask.Issue, ask.AskedOf, ask.Opened, ask.Answered)
	}
	// Handwritten windows need not repeat their issue asks in the flattened series.
	for _, key := range r.keys {
		for _, ask := range w.Issues[key].Asks {
			add(ask.ID, key, ask.AskedOf, ask.Opened, ask.Answered)
		}
	}
	slices.SortStableFunc(s.asks, func(a, b askFact) int { return a.at.Compare(b.at) })
	return s
}

// startLoad starts the fitted load of a modeled run for each signal its rule can read
// (readsLoad). The run's own copy of the model gives a zero rate to a process that no reading
// of the rule can observe, so that process makes no token bucket or kill draw. The kill draws
// have a stream of their own (DrawKill), so a kill process left out moves no other draw. The
// rates a forecast reports read the fitted models, not this copy.
func (s *signalsRun) startLoad(r *run) {
	provider, kills := readsLoad(r)
	if !provider && !kills {
		return
	}
	model := *r.load
	if !provider {
		model.Tokens = 0
	}
	if !kills {
		model.Kills = 0
	}
	s.load = newLoadRun(model, r.w.From, r.inFlight, r.draws.of(DrawKill))
	s.load.kills = s.kills
	if !provider {
		return
	}
	// Include the boundary that first reads beyond the final available
	// minute. Its missing reading can release a modeled provider hold.
	// Leave recorded replay's existing deadline reach unchanged.
	if !s.through.IsZero() {
		s.through = s.through.Add(2 * time.Minute)
	}
	recorded := s.series
	s.modeledProvider, s.changes = true, settingChanges(r.w.Signals.Provider, recorded)
	s.series = func(start time.Time) (signals.Minute, bool) {
		minute, held := recorded(start)
		if held && !start.Before(s.load.from) {
			minute.Uncached = s.load.tokensAt(start, r.flying)
		}
		return minute, held
	}
}

// readsLoad says which modeled signal the run's rule can read. A rule of the simulator's own
// reads a signal only where it admits by signals and sets a limit on that signal
// (slotRule.snapshot, NextDeadline). A caller's own rule can read either signal.
func readsLoad(r *run) (provider, kills bool) {
	if !r.shaped {
		return true, true
	}
	if r.rule.signals == signals.Off {
		return false, false
	}
	_, provider = r.rule.limits[signals.Provider]
	_, kills = r.rule.limits[signals.Kills]
	return provider, kills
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

// settingChanges is, for each location a reading's moment can be in, each minute boundary in
// that location, in order, at which the headroom reads a minute whose recorded settings differ
// from those of the minute before it: read holds one of the two minutes and not the other, or
// holds both with different limits. read is the series providerSeries gives, so a missing
// minute, a minute whose start the coverage does not hold, a removed limit, the later of two
// entries of one minute and the missing minute after the last one count as the headroom reads
// them. The series holds a minute only for a start equal to the recorded one, location included
// (its map compares time.Time values), so a reading whose moment is in one location reads only
// the minutes recorded in that location, and each location has boundaries of its own. In one
// location, only a minute the window holds there, or the minute after one, can have other
// settings than the minute before it.
func settingChanges(minutes []window.ProviderMinute, read signals.Series) map[*time.Location][]time.Time {
	starts := map[*time.Location][]time.Time{}
	for _, minute := range minutes {
		start := minute.Minute.Truncate(time.Minute)
		in := start.Location()
		starts[in] = append(starts[in], start, start.Add(time.Minute))
	}
	changes := make(map[*time.Location][]time.Time, len(starts))
	for in, each := range starts {
		slices.SortFunc(each, time.Time.Compare)
		var boundaries []time.Time
		for _, start := range slices.CompactFunc(each, time.Time.Equal) {
			before, heldBefore := read(start.Add(-time.Minute))
			minute, held := read(start)
			if held != heldBefore || minute.Limit != before.Limit {
				boundaries = append(boundaries, start.Add(time.Minute))
			}
		}
		changes[in] = boundaries
	}
	return changes
}

// value is the signal name's value at at, over the run's own state and the window's series.
func (s *signalsRun) value(r *run, name string, at time.Time) signals.Value {
	coverage := s.coverage[name]
	switch name {
	case signals.Idle:
		holders, idle := r.idleHolders()
		return signals.IdleAt(coverage, holders, idle, at, signals.DefaultIdleAfter)
	case signals.Queue:
		return signals.QueueAt(coverage, s.recentWaits(at), at)
	case signals.Provider:
		return signals.ProviderAt(s.series, at)
	case signals.Kills:
		return signals.KillsAt(coverage, s.kills, at)
	case signals.Approvals:
		s.foldAsks(at)
		if coverage.Held != nil && !coverage.Held(at) {
			return signals.Value{}
		}
		return signals.Value{Recorded: true, Value: float64(s.waiting)}
	}
	return signals.Value{}
}

// next is the next moment after at at which the signal name would cross limit with no new fact.
// An ask opens and closes at the same recorded or sampled moments scheduleFacts uses for
// PassWaitStart/End, so approvals needs no separate deadline.
//
// The queue's crossing stands until a stay begins or ends. The replay provider
// reads fixed recorded minutes. A modeled provider projects unchanged current
// flight and finds ProviderNext's crossing at fewer boundaries
// (modeledProviderNext), and every flight change invalidates its cached
// crossing. It never uses a future finish or other future run outcome.
func (s *signalsRun) next(r *run, name string, at time.Time, limit float64) (time.Time, bool) {
	coverage := s.coverage[name]
	switch name {
	case signals.Idle:
		holders, idle := r.idleHolders()
		return signals.IdleNext(coverage, holders, idle, at, signals.DefaultIdleAfter, limit)
	case signals.Queue:
		if s.queueNext.holds(at, limit) {
			return s.queueNext.at, s.queueNext.due
		}
		moment, due := signals.QueueNext(coverage, s.crossingWaits(at, limit), at, limit)
		return s.queueNext.keep(at, limit, moment, due)
	case signals.Provider:
		// The series holds a minute only for a start in the location it was recorded in
		// (settingChanges), so a crossing read at a moment in one location stands only for a
		// later moment in that same location.
		if s.providerNext.holds(at, limit) && s.providerNext.from.Location() == at.Location() {
			return s.providerNext.at, s.providerNext.due
		}
		var moment time.Time
		var due bool
		if s.modeledProvider {
			moment, due = s.modeledProviderNext(at, limit)
		} else {
			moment, due = signals.ProviderNext(s.series, at, s.through, limit)
		}
		return s.providerNext.keep(at, limit, moment, due)
	case signals.Kills:
		return signals.KillsNext(coverage, s.kills, at, limit)
	}
	return time.Time{}, false
}

// modeledProviderNext is signals.ProviderNext over the modeled series, read at fewer
// boundaries. Each minute after the one the load's clock stands in holds the projected tokens of
// a whole minute at the current flight (loadRun.tokensAt). So from steady, the first boundary
// that reads such a minute, the headroom can change its binding only at a boundary whose minute
// has other recorded settings than the minute before it (changes). The walk reads each boundary
// up to steady, which are the first two boundaries after at when the load's clock stands at at.
// After steady it reads only the boundaries of changes in at's own location: ProviderNext reads
// each boundary in that location, and a boundary of changes is the same value as the boundary
// ProviderNext reads at that moment. It stops at through, and it reads and compares each
// boundary as ProviderNext does (ProviderAt, Value.Binds).
func (s *signalsRun) modeledProviderNext(at time.Time, limit float64) (time.Time, bool) {
	now := signals.ProviderAt(s.series, at).Binds(limit)
	first := at.Truncate(time.Minute).Add(time.Minute)
	steady := s.load.at.Truncate(time.Minute).Add(2 * time.Minute)
	if steady.Before(first) {
		steady = first
	}
	for boundary := first; !boundary.After(steady) && !boundary.After(s.through); boundary = boundary.Add(time.Minute) {
		if signals.ProviderAt(s.series, boundary).Binds(limit) != now {
			return boundary, true
		}
	}
	changes := s.changes[at.Location()]
	after := sort.Search(len(changes), func(i int) bool { return changes[i].After(steady) })
	for _, boundary := range changes[after:] {
		if boundary.After(s.through) {
			break
		}
		if signals.ProviderAt(s.series, boundary).Binds(limit) != now {
			return boundary, true
		}
	}
	return time.Time{}, false
}

// foldAsks applies to the approvals fold each event of an ask the record dates at or before at,
// in time order, and sets the project's default assignee in force there: the asks the signal
// counts are the open ones that wait on that person (signals.WaitsOnDefault). A run's
// moments never go back, so each event is applied once, and the count moves by the one ask
// each event changes; a new default assignee counts every ask again.
func (s *signalsRun) foldAsks(at time.Time) {
	for s.read < len(s.asks) && !s.asks[s.read].at.After(at) {
		event := s.asks[s.read].event
		s.read++
		before, known := s.folded[event.Ask]
		after, changed := signals.NextAsk(before, known, event)
		if !changed {
			continue
		}
		if known && s.counts(before) {
			s.waiting--
		}
		if s.counts(after) {
			s.waiting++
		}
		if s.folded == nil {
			s.folded = make(map[string]signals.Ask)
		}
		s.folded[event.Ask] = after
	}
	assignee := inForce(s.assignees, at, func(a window.AssigneeAt) (time.Time, string) { return a.At, a.Assignee })
	if assignee == "" {
		assignee = s.assignee
	}
	if assignee != s.assigned {
		s.assigned, s.waiting = assignee, 0
		for _, ask := range s.folded {
			if s.counts(ask) {
				s.waiting++
			}
		}
	}
}

// counts says whether the approvals signal counts ask under the default assignee the fold was
// last given: it is open, waits on a person, and that person is the default assignee
// (signals.WaitsOnDefault). A run gives no issue an assignee of its own, so an ask waits on the
// person it is asked of, else on the default assignee.
func (s *signalsRun) counts(ask signals.Ask) bool {
	return ask.Waits() && signals.WaitsOnDefault(ask.AskedOf, "", s.assigned)
}

// queued records the start of one stay of a pull request in a merge queue of the run, which the
// queue signal reads, and answers where the run must mark its end (left).
func (s *signalsRun) queued(at time.Time) int {
	s.waits = append(s.waits, signals.Wait{Added: at})
	s.recent = append(s.recent, len(s.waits)-1)
	s.queueNext.read = false
	return len(s.waits) - 1
}

// left ends the stay the run began at place; a stay the run never ends stands at the end of its
// record, which the queue signal reads as a wait still running.
func (s *signalsRun) left(place int, at time.Time) {
	if place >= 0 && place < len(s.waits) {
		s.waits[place].Left = at
		s.queueNext.read = false
	}
}

// recentWaits is the stays a reading of the queue's signal at at or later can read (recent),
// in the order they began: it lets go of each stay that ended before the span the signal counts
// exits over before at.
func (s *signalsRun) recentWaits(at time.Time) []signals.Wait {
	gone := at.Add(-signals.QueueExitSpan)
	s.recent = slices.DeleteFunc(s.recent, func(place int) bool {
		left := s.waits[place].Left
		return !left.IsZero() && !left.After(gone)
	})
	s.reading = s.reading[:0]
	for _, place := range s.recent {
		s.reading = append(s.reading, s.waits[place])
	}
	return s.reading
}

// crossingWaits is the stays the queue signal's next crossing of limit after at reads: those of
// recentWaits, or only those that still stand where the exits of the span cannot move the
// signal at any later moment. That is so where every stay that ended there waited less than the
// limit: the exits then hold a median under the limit at every later moment, since they only
// leave the span. It is so too where a stay still standing has waited the limit already: its
// wait only grows, so the signal binds at every later moment the record holds it. Either way
// the signal binds exactly where the stays standing reach the limit and the record holds it,
// so the moments an exit leaves the span at turn nothing, and the crossing is the one the stays
// still standing give.
func (s *signalsRun) crossingWaits(at time.Time, limit float64) []signals.Wait {
	recent := s.recentWaits(at)
	exitsUnder, reached := true, false
	for _, wait := range recent {
		if wait.Left.IsZero() {
			reached = reached || at.Sub(wait.Added).Hours() >= limit
		} else if !(wait.Left.Sub(wait.Added).Hours() < limit) {
			exitsUnder = false
		}
	}
	if !exitsUnder && !reached {
		return recent
	}
	return slices.DeleteFunc(recent, func(wait signals.Wait) bool { return !wait.Left.IsZero() })
}
