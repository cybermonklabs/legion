package compare

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// hour is the length of a rolling window and of a reset window, in nanoseconds.
const hour = int64(time.Hour)

// API is the stream's API group. In every mode: the floor check of each anchored line of the raw
// reference files, and the translation check of the replay templates against their own raw
// reference (translationRows). Then, against the recorded observations (none given leaves the
// group incomplete): in recorded-schedule mode each replayed request and response instant against
// its raw instant, one to one (instantRows); and in every mode each budget's use (budgetRows). The
// raw instants come from the reference files alone (Resolve), each budget, owner and charge from
// the recorded observations, matched by trace and request sequence, and no instant from an
// exported offset, I + d, the stream's own accounting or the replay's totals.
func API(in Inputs, s Stream) (Group, error) {
	g := Group{Name: GroupAPI}
	if len(in.MissingInputs) > 0 {
		g.Rows = append(g.Rows, Row{Class: "api use of the capacity run", Verdict: VerdictIncomplete,
			Reason: fmt.Sprintf("the capacity run was given none of its request inputs (%s), so no budget's use is compared; a capacity run's api_projection is full, "+
				"and its missing evidence is never relabelled not_requested", strings.Join(in.MissingInputs, ", "))})
		g.settle()
		return g, nil
	}
	templates, err := Resolve(in.Templates.Reference, in.Capacity)
	if err != nil {
		return Group{}, fmt.Errorf("the trace reference (--trace-reference): %w", err)
	}
	g.Rows = append(g.Rows, floorRows("trace reference", templates)...)
	g.Rows = append(g.Rows, translationRows(in.Templates, templates)...)
	if in.Recorded == nil {
		g.Rows = append(g.Rows, Row{Class: "api use against the recorded observations", Verdict: VerdictIncomplete,
			Reason: "no recorded observations were given (--recorded-observations, --recorded-observation-bindings, --recorded-reference), so no budget's use is compared with the record"})
		g.settle()
		return g, nil
	}
	recorded, err := Resolve(in.Recorded.Reference, in.Capacity)
	if err != nil {
		return Group{}, fmt.Errorf("the recorded reference (--recorded-reference): %w", err)
	}
	if in.Recorded.Reference.Digest != in.Templates.Reference.Digest {
		g.Rows = append(g.Rows, floorRows("recorded reference", recorded)...)
	}
	if s.Mode == modeRecordedSchedule {
		g.Rows = append(g.Rows, instantRows(*in.Recorded, recorded, s)...)
	}
	g.Rows = append(g.Rows, budgetRows(in, recorded, s)...)
	g.settle()
	return g, nil
}

// floorRows fail each anchored line of a reference whose floor_us(W + (O - M) + m) is not the
// stored timestamp it reports, naming the line.
func floorRows(name string, r Resolved) []Row {
	var rows []Row
	for _, ev := range r.Events {
		if ev.Floor != "" {
			rows = append(rows, Row{Class: fmt.Sprintf("%s %s: floor check", name, r.Reference.lineName(ev.Index)), Verdict: VerdictFail, Reason: ev.Floor})
		}
	}
	return rows
}

// translationRows are the translation check of an export against its own raw reference (task
// cr-compare's translation check, in every mode): every request and response of a source_job trace
// has a line, and every line of such a trace an event, an event with no line failing as invented and
// a line with no event as dropped; and for each event with both an I + d (I from its binding, d the
// export's offset) and a raw instant, I + d equals the raw instant exactly, before any flooring.
// An unbounded trace's events, and those of a job whose raw timing is incomplete, are not counted as
// mismatches: they leave the job incomplete, named.
func translationRows(t Observations, r Resolved) []Row {
	var rows []Row
	bindings := map[string]capacity.TraceBinding{}
	for _, b := range t.Bindings.Jobs {
		bindings[b.TraceID] = b
	}
	exported, unbounded := map[EventKey]bool{}, map[string]bool{}
	for _, job := range t.Manifest.Jobs {
		type event struct {
			key    EventKey
			offset *int64
		}
		var events []event
		requests := slices.Clone(job.Requests)
		slices.SortFunc(requests, func(a, b capacity.TraceRequest) int { return cmp.Compare(a.RequestSeq, b.RequestSeq) })
		for _, q := range requests {
			events = append(events, event{EventKey{job.TraceID, q.RequestSeq, EventRequest}, q.OffsetNS})
			if q.ResponseOffsetNS != nil {
				events = append(events, event{EventKey{job.TraceID, q.RequestSeq, EventResponse}, q.ResponseOffsetNS})
			}
		}
		for _, ev := range events {
			exported[ev.key] = true
		}
		rule, why := job.Rule()
		if rule != capacity.SelectionSourceJob {
			unbounded[job.TraceID] = true
			rows = append(rows, Row{Class: "translation of trace " + job.TraceID, Verdict: VerdictIncomplete,
				Reason: fmt.Sprintf("its trace is unbounded (%s), so the I + d of its events is not checked and its job's timing is incomplete", why)})
			continue
		}
		binding, rawJob := bindings[job.TraceID], r.Jobs[job.TraceID]
		for _, ev := range events {
			line, held := r.Event(ev.key)
			var recorded, replayed *int64
			if held && line.Known {
				recorded = new(line.Instant)
			}
			if ev.offset != nil && binding.InventoryJobStartedAt != nil {
				replayed = new(binding.InventoryJobStartedAt.UnixNano() + *ev.offset)
			}
			row := valueRow("translation of "+ev.key.String(), UnitNanoseconds, recorded, replayed)
			switch {
			case !held:
				row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the export holds it, and its raw reference holds no line of it: an invented %s", ev.key.Event)
			case ev.offset == nil:
				row.Verdict, row.Reason = VerdictIncomplete, "the export gives it no derived offset, so its I + d is not known"
			case replayed == nil:
				row.Verdict, row.Reason = VerdictIncomplete, "its binding names no inventory origin I, so its I + d is not known"
			case rawJob != nil && len(rawJob.Incomplete) > 0:
				row.Verdict, row.Reason = VerdictIncomplete, fmt.Sprintf("the raw timing of the job of trace %s is incomplete: %s", job.TraceID, strings.Join(rawJob.Incomplete, "; "))
			case recorded == nil:
				row.Verdict, row.Reason = VerdictIncomplete, r.Reference.lineName(line.Index)+" "+line.Why
			case *recorded != *replayed:
				row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("I + d = %s + %d ns = %d ns, and %s gives its raw instant %d ns", stamp(*binding.InventoryJobStartedAt),
					*ev.offset, *replayed, r.Reference.lineName(line.Index), *recorded)
			default:
				row.Verdict = VerdictPass
			}
			rows = append(rows, row)
		}
	}
	for _, ev := range r.Events {
		if exported[ev.Key] || unbounded[ev.Key.TraceID] {
			continue
		}
		row := Row{Class: "translation of " + ev.Key.String(), Unit: UnitNanoseconds, Verdict: VerdictFail,
			Reason: fmt.Sprintf("%s holds it, and the export holds no such event: a dropped %s", r.Reference.lineName(ev.Index), ev.Key.Event)}
		if ev.Known {
			row.Recorded = new(ev.Instant)
		}
		rows = append(rows, row)
	}
	return rows
}

// instantRows are recorded-schedule mode's one-to-one match of each replayed request and response
// instant with its raw instant, by trace, request sequence and event: a replayed event with no
// reference line fails as invented traffic; a reference line with no replayed event fails as dropped
// traffic where its trace is source_job and is incomplete where it is unbounded; an event whose job's
// raw timing is incomplete is incomplete; and each other event passes exactly where both instants
// are one, each named.
func instantRows(rec Observations, r Resolved, s Stream) []Row {
	rules, whys := map[string]string{}, map[string]string{}
	for _, job := range rec.Manifest.Jobs {
		rules[job.TraceID], whys[job.TraceID] = job.Rule()
	}
	var order []EventKey
	plays := map[EventKey][]StreamRequest{}
	for _, q := range s.Requests {
		key := q.Key()
		if len(plays[key]) == 0 {
			order = append(order, key)
		}
		plays[key] = append(plays[key], q)
	}
	var rows []Row
	for _, key := range order {
		played := plays[key]
		line, held := r.Event(key)
		var recorded *int64
		if held && line.Known {
			recorded = new(line.Instant)
		}
		row := valueRow("replayed "+key.String(), UnitNanoseconds, recorded, new(played[0].At.UnixNano()))
		job := r.Jobs[key.TraceID]
		switch {
		case len(played) > 1:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream plays it %d times, and the record holds it once", len(played))
		case !held:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream plays it at %s, and the recorded reference holds no line of it: invented traffic", stamp(played[0].At))
		case job != nil && len(job.Incomplete) > 0:
			row.Verdict, row.Reason = VerdictIncomplete, fmt.Sprintf("the raw timing of the job of trace %s is incomplete: %s", key.TraceID, strings.Join(job.Incomplete, "; "))
		case recorded == nil:
			row.Verdict, row.Reason = VerdictIncomplete, r.Reference.lineName(line.Index)+" "+line.Why
		case *recorded != *row.Replayed:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream plays it at %d ns, and %s gives its raw instant %d ns", *row.Replayed, r.Reference.lineName(line.Index),
				*recorded)
		default:
			row.Verdict = VerdictPass
		}
		rows = append(rows, row)
	}
	for _, ev := range r.Events {
		if len(plays[ev.Key]) > 0 {
			continue
		}
		row := Row{Class: "replayed " + ev.Key.String(), Unit: UnitNanoseconds}
		if ev.Known {
			row.Recorded = new(ev.Instant)
		}
		switch rule, known := rules[ev.Key.TraceID]; {
		case !known:
			row.Verdict, row.Reason = VerdictIncomplete, fmt.Sprintf("%s holds it, and the recorded observations hold no trace %s, so whether the replay could place it is not known",
				r.Reference.lineName(ev.Index), ev.Key.TraceID)
		case rule == capacity.SelectionSourceJob:
			row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("%s holds it, and the stream plays no such event: dropped traffic", r.Reference.lineName(ev.Index))
		default:
			row.Verdict, row.Reason = VerdictIncomplete, fmt.Sprintf("%s holds it, and its trace is unbounded (%s), so the replay cannot place it", r.Reference.lineName(ev.Index),
				whys[ev.Key.TraceID])
		}
		rows = append(rows, row)
	}
	return rows
}

// point is units charged at one integer epoch-nanosecond instant.
type point struct {
	at, units int64
}

// busiest is the most units any half-open window [t, t + 60 minutes) holds of points, membership
// decided on their integer instants before any flooring, with the accounting's boundary convention.
func busiest(points []point) int64 {
	sorted := slices.Clone(points)
	slices.SortFunc(sorted, func(a, b point) int { return cmp.Compare(a.at, b.at) })
	var best, sum int64
	j := 0
	for i := range sorted {
		for ; j < len(sorted) && sorted[j].at < sorted[i].at+hour; j++ {
			sum += sorted[j].units
		}
		best = max(best, sum)
		sum -= sorted[i].units
	}
	return best
}

// held is the units points hold in [start, end).
func held(points []point, start, end int64) int64 {
	var n int64
	for _, p := range points {
		if p.at >= start && p.at < end {
			n += p.units
		}
	}
	return n
}

// requestUnits is what a traced request charges its budget's primary limit as its record gives it,
// or why that is not known: a free request none, a GraphQL query its cost, a request its proven
// units, else its justified upper bound; an unknown charge class, or a charge neither proven nor
// bounded, is not known.
func requestUnits(r capacity.TraceRequest) (int64, string) {
	switch {
	case r.ChargeClass == capacity.ChargeFree:
		return 0, ""
	case r.ChargeClass == capacity.ChargeUnknown:
		return 0, "its charge class is unknown"
	case r.ChargeClass == capacity.ChargeChargedGraphQL && r.GraphQLCost != nil:
		return *r.GraphQLCost, ""
	case r.ChargedUnits != nil:
		return *r.ChargedUnits, ""
	case r.ChargeUpperBound != nil:
		return *r.ChargeUpperBound, ""
	}
	return 0, "its charge is neither proven nor bounded"
}

// eventUnits is what a background caller's observed event charges, or why that is not known, by the
// same rule.
func eventUnits(ev capacity.ObservedEvent) (int64, string) {
	switch {
	case ev.ChargeClass == capacity.ChargeFree:
		return 0, ""
	case ev.ChargeClass == capacity.ChargeUnknown:
		return 0, "its charge class is unknown"
	case ev.ChargedUnits != nil:
		return *ev.ChargedUnits, ""
	case ev.ChargeUpperBound != nil:
		return *ev.ChargeUpperBound, ""
	}
	return 0, "its charge is neither proven nor bounded"
}

// reader says whether a caller is one of the reader App's windows, ten-times target-load inputs
// that take no part in a recorded-load comparison, on either side.
func reader(caller string) bool {
	return strings.HasPrefix(caller, capacity.ReaderReadingPrefix) || strings.HasPrefix(caller, capacity.ReaderResultsPrefix)
}

// budgetSide is one budget's use on one side: its trace-sourced requests at their instants, why the
// trace part is not complete, and each background caller of it.
type budgetSide struct {
	trace   []point
	why     []string
	named   map[string]bool
	callers []*callerSide
}

func (b *budgetSide) miss(reason string) {
	if !b.named[reason] {
		b.named[reason] = true
		b.why = append(b.why, reason)
	}
}

// callerSide is one background caller of a budget: its observed events with their units and why
// they are not its exact contribution (coverage of the span that is not complete, a charge not
// known), and the events the stream played of it with their units.
type callerSide struct {
	id           string
	held         bool
	observed     []capacity.ObservedEvent
	points       []point
	why          []string
	replayed     []capacity.ObservedEvent
	replayPoints []point
}

// budgetRows are each budget's rows: its trace part (the trace-sourced requests' busiest rolling 60
// minutes and each reset window, the raw side from the recorded reference's instants, the replayed
// from the stream's requests), each background caller's replayed events against the background
// manifest's observed ones, its combined use (the raw trace part with every caller's observed
// events, against the combined use the run's own accounting gives, background included), and each
// bounded contribution the stream holds, reported. The reader App's windows take no part. A raw use
// whose instants, charges or coverage are not complete leaves its rows incomplete, naming each gap:
// a job whose join is not unambiguous counts its raw instants and leaves its budgets incomplete,
// since the replay cannot place it. The mode's rule (judge) decides each compared row.
func budgetRows(in Inputs, r Resolved, s Stream) []Row {
	raws, replays := map[capacity.BudgetKey]*budgetSide{}, map[capacity.BudgetKey]*budgetSide{}
	side := func(sides map[capacity.BudgetKey]*budgetSide, k capacity.BudgetKey) *budgetSide {
		if sides[k] == nil {
			sides[k] = &budgetSide{named: map[string]bool{}}
		}
		return sides[k]
	}
	traced := map[EventKey]bool{}
	for _, job := range in.Recorded.Manifest.Jobs {
		rule, ruleWhy := job.Rule()
		rawJob := r.Jobs[job.TraceID]
		for _, q := range job.Requests {
			b := side(raws, q.Budget())
			key := EventKey{job.TraceID, q.RequestSeq, EventRequest}
			traced[key] = true
			units, why := requestUnits(q)
			if why != "" {
				b.miss(fmt.Sprintf("%s: %s", key, why))
			}
			switch ev, found := r.Event(key); {
			case !found:
				b.miss(fmt.Sprintf("%s has no line in the recorded reference, so its raw instant is not known", key))
			case !ev.Known:
				b.miss(fmt.Sprintf("%s has no raw instant: %s %s", key, r.Reference.lineName(ev.Index), ev.Why))
			default:
				b.trace = append(b.trace, point{ev.Instant, units})
			}
			if rule != capacity.SelectionSourceJob {
				join := ""
				if rawJob != nil && rawJob.Join != JoinUnambiguous {
					join = ", whose inventory join is " + rawJob.Join + ","
				}
				b.miss(fmt.Sprintf("the job of trace %s%s counts its raw instants in this use, and the replay cannot place it: its trace is unbounded (%s)", job.TraceID, join, ruleWhy))
			}
			if rawJob != nil && len(rawJob.Incomplete) > 0 {
				b.miss(fmt.Sprintf("the raw timing of the job of trace %s is incomplete: %s", job.TraceID, strings.Join(rawJob.Incomplete, "; ")))
			}
		}
	}
	var global []string
	for _, ev := range r.Events {
		if ev.Key.Event == EventRequest && !traced[ev.Key] {
			global = append(global, fmt.Sprintf("%s holds %s, which the recorded observations do not hold, so its budget and charge are not known",
				r.Reference.lineName(ev.Index), ev.Key))
		}
	}
	callers := map[string]*callerSide{}
	readers := map[capacity.BudgetKey]bool{}
	for _, c := range in.Background.Callers {
		if reader(c.CallerID) {
			readers[c.Budget()] = true
			continue
		}
		cs := &callerSide{id: c.CallerID, held: true, observed: c.ObservedEvents}
		for _, ev := range c.ObservedEvents {
			units, why := eventUnits(ev)
			if why != "" {
				cs.why = append(cs.why, fmt.Sprintf("background caller %s's event at %s: %s", c.CallerID, stamp(ev.At), why))
			}
			cs.points = append(cs.points, point{ev.At.UnixNano(), units})
		}
		if gaps := capacity.Uncovered(c.CoverageOver(in.Background.SourceDigest, s.From, s.End)); gaps != "" {
			cs.why = append(cs.why, fmt.Sprintf("background caller %s's coverage of [%s, %s) is not complete, so its observed events are a lower bound: %s", c.CallerID,
				stamp(s.From), stamp(s.End), gaps))
		}
		b := side(raws, c.Budget())
		b.callers = append(b.callers, cs)
		callers[c.CallerID] = cs
	}
	for _, q := range s.Requests {
		if q.Event != EventRequest {
			continue
		}
		b := side(replays, q.Request.Budget())
		units, why := requestUnits(q.Request)
		if why != "" {
			b.miss(fmt.Sprintf("replayed %s: %s", q.Key(), why))
		}
		b.trace = append(b.trace, point{q.At.UnixNano(), units})
	}
	for _, a := range s.Background {
		if reader(a.CallerID) {
			continue
		}
		cs := callers[a.CallerID]
		if cs == nil {
			cs = &callerSide{id: a.CallerID}
			callers[a.CallerID] = cs
			b := side(raws, a.Budget)
			b.callers = append(b.callers, cs)
		}
		units, _ := eventUnits(a.Event)
		cs.replayed = append(cs.replayed, a.Event)
		cs.replayPoints = append(cs.replayPoints, point{a.Event.At.UnixNano(), units})
	}
	budgets := map[capacity.BudgetKey]StreamBudget{}
	for _, b := range s.Budgets {
		budgets[b.Budget] = b
	}
	keys := slices.Collect(maps.Keys(raws))
	for k := range replays {
		if raws[k] == nil {
			keys = append(keys, k)
		}
	}
	for k := range budgets {
		if raws[k] == nil && replays[k] == nil && !readers[k] {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b capacity.BudgetKey) int {
		return cmp.Or(strings.Compare(a.OwnerKind, b.OwnerKind), strings.Compare(a.OwnerID, b.OwnerID), strings.Compare(a.Resource, b.Resource))
	})
	var rows []Row
	for _, k := range keys {
		rawSide, replaySide := side(raws, k), side(replays, k)
		resets := resetsOf(in.Limits, k)
		traceWhy := slices.Concat(global, rawSide.why, replaySide.why)
		windows := func(prefix string, recorded, replayed []point, why []string) {
			row := valueRow(fmt.Sprintf("api %s %s busiest 60 minutes", k, prefix), UnitUnits, new(busiest(recorded)), new(busiest(replayed)))
			judge(&row, s.Mode, why)
			rows = append(rows, row)
			for _, reset := range resets {
				start, end := reset-hour, reset
				row := valueRow(fmt.Sprintf("api %s %s reset window [%s, %s)", k, prefix, stamp(time.Unix(0, start)), stamp(time.Unix(0, end))), UnitUnits,
					new(held(recorded, start, end)), new(held(replayed, start, end)))
				judge(&row, s.Mode, why)
				rows = append(rows, row)
			}
		}
		windows("trace part", rawSide.trace, replaySide.trace, traceWhy)
		combined := slices.Clone(rawSide.trace)
		combinedWhy := slices.Clone(traceWhy)
		for _, cs := range rawSide.callers {
			rows = append(rows, callerRow(k, cs, s.Mode))
			combined = append(combined, cs.points...)
			combinedWhy = append(combinedWhy, cs.why...)
		}
		b, accounted := budgets[k]
		row := valueRow(fmt.Sprintf("api %s combined busiest 60 minutes", k), UnitUnits, new(busiest(combined)), new(b.RollingPeak.Ceil()))
		judge(&row, s.Mode, combinedWhy)
		rows = append(rows, row)
		for _, reset := range resets {
			start, end := reset-hour, reset
			var replayed *int64
			switch i := slices.IndexFunc(b.ResetWindowPeaks, func(p capacity.Peak) bool { return p.End.UnixNano() == end }); {
			case !accounted:
				replayed = new(int64(0))
			case b.ResetPhaseKnown && i >= 0:
				replayed = new(b.ResetWindowPeaks[i].Ceil())
			}
			row := valueRow(fmt.Sprintf("api %s combined reset window [%s, %s)", k, stamp(time.Unix(0, start)), stamp(time.Unix(0, end))), UnitUnits,
				new(held(combined, start, end)), replayed)
			judge(&row, s.Mode, combinedWhy)
			rows = append(rows, row)
		}
		for _, bound := range b.Bounded {
			rows = append(rows, Row{Class: fmt.Sprintf("api %s bounded contribution: %s", k, bound.Source), Unit: UnitUnits, Replayed: new(bound.Units),
				Verdict: VerdictReported, Reason: fmt.Sprintf("a bound over [%s, %s) (%s): it enters the limit comparison and stands in for no raw evidence", stamp(bound.Start),
					stamp(bound.End), bound.Basis)})
		}
	}
	return rows
}

// resetsOf is each distinct reset the limit manifest observed of budget k, in order, as integer
// epoch nanoseconds: the end of each reset window [reset - 60 minutes, reset).
func resetsOf(limits capacity.LimitManifest, k capacity.BudgetKey) []int64 {
	var resets []int64
	for _, b := range limits.Budgets {
		if b.Budget() != k {
			continue
		}
		for _, r := range b.ResetObservations {
			resets = append(resets, r.ResetAt.UnixNano())
		}
	}
	slices.Sort(resets)
	return slices.Compact(resets)
}

// callerRow is one background caller's row: its requests observed against those the stream played.
// In recorded-schedule mode a caller whose coverage of the span is complete must be played exactly
// as observed, every event at its instant, and any difference fails, a caller dropped from the
// replay among them; one whose coverage is not complete is incomplete, naming its gaps, its observed
// events a lower bound. In simulated historical mode a difference is reported by its size and sign,
// not failed, since the trace-part and combined floors decide; in candidate mode it is reported. A
// caller the stream plays and the manifest does not hold is no caller of the record.
func callerRow(k capacity.BudgetKey, cs *callerSide, mode string) Row {
	count := func(events []capacity.ObservedEvent) int64 {
		var n int64
		for _, ev := range events {
			n += ev.RequestCount
		}
		return n
	}
	row := valueRow(fmt.Sprintf("api %s background caller %s", k, cs.id), UnitRequests, new(count(cs.observed)), new(count(cs.replayed)))
	switch {
	case !cs.held && mode == modeRecordedSchedule:
		row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream plays background caller %s, which the background manifest does not hold", cs.id)
	case !cs.held:
		row.Verdict, row.Reason = VerdictReported, fmt.Sprintf("the stream plays background caller %s, which the background manifest does not hold", cs.id)
	case mode == modeCandidate:
		row.Verdict, row.Reason = VerdictReported, "candidate mode reports a caller's use beside the record's, with no equality claim"
	case len(cs.why) > 0:
		row.Verdict, row.Reason = VerdictIncomplete, strings.Join(cs.why, "; ")
	case sameEvents(cs.observed, cs.replayed):
		row.Verdict = VerdictPass
	case mode == modeRecordedSchedule && len(cs.replayed) == 0:
		row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("background caller %s is fully covered, and the stream plays none of its %d observed events: it has no replayed counterpart",
			cs.id, len(cs.observed))
	case mode == modeRecordedSchedule:
		row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("background caller %s's replayed events are not its observed ones: %s", cs.id, firstDifference(cs.observed, cs.replayed))
	default:
		row.Verdict, row.Reason = VerdictReported, fmt.Sprintf("background caller %s's replayed events differ from its observed ones (%s), which simulated historical mode reports", cs.id,
			firstDifference(cs.observed, cs.replayed))
	}
	return row
}

// eventKey is an observed event as two sides compare it: its instant, its requests and its charge.
func eventKey(ev capacity.ObservedEvent) string {
	return fmt.Sprintf("%s %d requests %s units %s bound %s", stamp(ev.At), ev.RequestCount, ev.ChargeClass, int64Text(ev.ChargedUnits), int64Text(ev.ChargeUpperBound))
}

func sortedEvents(events []capacity.ObservedEvent) []string {
	keys := make([]string, len(events))
	for i, ev := range events {
		keys[i] = eventKey(ev)
	}
	slices.Sort(keys)
	return keys
}

func sameEvents(a, b []capacity.ObservedEvent) bool {
	return slices.Equal(sortedEvents(a), sortedEvents(b))
}

// firstDifference names the first event, in order, that one side holds more often than the other.
func firstDifference(observed, replayed []capacity.ObservedEvent) string {
	counts := map[string]int{}
	for _, key := range sortedEvents(observed) {
		counts[key]++
	}
	for _, key := range sortedEvents(replayed) {
		counts[key]--
	}
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		switch n := counts[key]; {
		case n > 0:
			return "the event at " + key + " is observed and not replayed"
		case n < 0:
			return "the event at " + key + " is replayed and not observed"
		}
	}
	return "their events differ"
}

func int64Text(v *int64) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(*v)
}

// judge sets the verdict of a compared row of a budget's use under mode: candidate mode reports it,
// with no equality or floor claim; a raw use that is not complete (why) leaves it incomplete; else
// recorded-schedule mode passes exactly where the two sides are equal and fails every other
// difference, an excess included, and simulated historical mode fails a replayed use below the raw
// one and reports an excess.
func judge(row *Row, mode string, why []string) {
	switch {
	case mode == modeCandidate:
		row.Verdict, row.Reason = VerdictReported, "candidate mode reports the raw use beside the candidate's, with no equality or floor claim"
		if len(why) > 0 {
			row.Reason += "; the raw use is not complete: " + strings.Join(why, "; ")
		}
	case len(why) > 0:
		row.Verdict, row.Reason = VerdictIncomplete, strings.Join(why, "; ")
	case row.Replayed == nil:
		row.Verdict, row.Reason = VerdictFail, "the stream's accounting gives no such window"
	case *row.Difference == 0:
		row.Verdict = VerdictPass
	case mode == modeRecordedSchedule:
		row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream's %d is not the raw %d", *row.Replayed, *row.Recorded)
	case *row.Difference < 0:
		row.Verdict, row.Reason = VerdictFail, fmt.Sprintf("the stream's %d is below the raw %d", *row.Replayed, *row.Recorded)
	default:
		row.Verdict, row.Reason = VerdictReported, fmt.Sprintf("the stream's %d is %d above the raw %d, an excess the mode reports", *row.Replayed, *row.Difference, *row.Recorded)
	}
}
