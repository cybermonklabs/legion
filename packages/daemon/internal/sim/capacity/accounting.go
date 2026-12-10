package capacity

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
)

// The verdicts of a budget's accounting (API-contract v18's accounting output): pass, fail, and
// incomplete, which satisfies no passing check.
const (
	VerdictPass       = "pass"
	VerdictFail       = "fail"
	VerdictIncomplete = "incomplete"
)

// The windows of a budget's peaks: the busiest rolling 60 minutes and its reset windows, against
// its primary hourly limit; content-creating requests' busiest minute and 60 minutes, against its
// content limits.
const (
	hourWindow   = time.Hour
	minuteWindow = time.Minute
)

// The bound of a webhook cancel's calls (webhookBound) per the event that makes it: the queue's
// replacement of a group is its merge_group checks_requested, its removal of one its destroyed.
var webhookEvents = map[string]string{"group_replaced": "merge_group checks_requested", "group_removed": "merge_group destroyed"}

// TargetLoad says whether a run plays at target load, candidate mode under the arrival manifest's
// multiplicity; every other run (recorded-schedule mode, and the simulated modes under
// multiplicity one) plays at recorded load.
func TargetLoad(mode string, manifestMultiplicity bool) bool {
	return mode == modeCandidate && manifestMultiplicity
}

// SimulatedCancel is one run cancel a capacity run requested (run_cancel_requested): its
// repository and attempt, the act of the cancellation policy that made it, why, when, and its
// effective stop, the latest stop it gave a job of the attempt (its request where it stopped none).
type SimulatedCancel struct {
	Repository string
	Attempt    string
	Act        string
	Reason     string
	At         time.Time
	Stop       time.Time
}

// AccountingInputs is what one run's accounting reads: its mode and load, the replay span
// [From, End) whose coverage each background caller's observations are held to, the cohort
// [CohortFrom, CohortEnd) the reader App's windows lie in, each job instance's traced
// contribution, each cancel the run requested, each reason the run's own play is incomplete that
// leaves every budget incomplete (a group whose selection is incomplete among them, whose requests
// are then unknown; a traced request's own gap is its contribution's, ContributionGap), the
// background and limit manifests, the cancellation policy, the installation the trace bindings'
// reader identity names as the dedicated shared reader ("" where none does), and the population
// of copies the run played, which an open_copy_per_hour caller's target-load count reads.
type AccountingInputs struct {
	Mode                  string
	Target                bool
	From, End             time.Time
	CohortFrom, CohortEnd time.Time
	Contributions         []TraceContribution
	Cancels               []SimulatedCancel
	RunGaps               []string
	Background            BackgroundManifest
	Limits                LimitManifest
	Cancellation          CancellationPolicy
	ReaderInstallation    string
	Population            Population
}

// Accounting is one run's API accounting (API-contract v18's accounting output): each shared
// budget, in budget order; at target load, the reader App's windows; the mode report's entry of
// each caller whose target-load contribution rests on a model, in budget and caller order; and each
// background caller whose observed events the run played at their observed instants, in the
// manifest's order, which the comparison holds to the manifest's own (task cr-compare).
type Accounting struct {
	Budgets []BudgetAccounting
	Reader  []ReaderWindow
	Modeled []ModeEntry
	Played  []PlayedCaller
}

// PlayedCaller is one background caller the accounting played as observed: its id, its budget,
// and the observed events it played, each at its observed instant.
type PlayedCaller struct {
	CallerID string
	Budget   BudgetKey
	Events   []ObservedEvent
}

// ModeEntry is the entry of a modeled caller in the stream's mode report (task cr-compare copies
// it): the caller, its budget, the model its count rests on as API-contract v18 states it
// (ModelEnvelope), and Measured, false, since a model is no measured bound.
type ModeEntry struct {
	CallerID  string
	Budget    BudgetKey
	Statement string
	Measured  bool
}

// BudgetAccounting is one shared budget's accounting: its raw and free requests, its charged REST
// units, GraphQL points, unknown requests and bounded units apart; its busiest rolling 60 minutes,
// its reset-window peaks (the busiest rolling hour as their bound where no reset was observed), its
// content-creating requests' busiest minute and 60 minutes (nil where none is known); the limits
// that apply; its cancellation calls in its busiest rolling 60 minutes; each bounded contribution
// with its basis; each background caller's coverage of the replay span; each missing contribution,
// named; the callers whose target-load contribution rests on the open_copy_per_hour model (an
// empty list where none does) and the busiest hour and reset windows with those callers left out
// (nil where there are none); and its verdicts, the modeled callers included: the primary
// comparison's, the content comparison's, and the budget's own, incomplete where any part is.
type BudgetAccounting struct {
	Budget                         BudgetKey
	RawRequests                    int64
	FreeRequests                   int64
	ChargedRESTUnits               int64
	GraphQLPoints                  int64
	UnknownRequests                int64
	BoundedUnits                   int64
	RollingPeak                    Peak
	ResetWindowPeaks               []Peak
	ResetPhaseKnown                bool
	ContentMinutePeak              Peak
	ContentHourPeak                Peak
	Limits                         ApplicableLimits
	CancellationCalls              int64
	Bounded                        []BoundedContribution
	Callers                        []CallerCoverage
	MissingContributions           []MissingContribution
	ModeledCallers                 []string
	RollingPeakWithoutModeled      *Peak
	ResetWindowPeaksWithoutModeled []Peak
	PrimaryVerdict                 string
	ContentVerdict                 string
	Verdict                        string
}

// BoundedContribution is one contribution a budget holds as a bound, never as observed: its
// source, the interval [Start, End) it may fall anywhere in (Start alone for an instant), its
// units, and its basis.
type BoundedContribution struct {
	Source     string
	Start, End time.Time
	Units      int64
	Basis      string
}

// Peak is the units a window [Start, End) holds, observed and bounded together (Units), and the
// modeled callers' count in it, an exact fraction (nil where no modeled caller counts); a peak of
// no units has no window.
type Peak struct {
	Start, End time.Time
	Units      int64
	Modeled    *big.Rat
}

// Total is the peak's units with its modeled count, exactly.
func (p Peak) Total() *big.Rat {
	total := new(big.Rat).SetInt64(p.Units)
	if p.Modeled != nil {
		total.Add(total, p.Modeled)
	}
	return total
}

// over says whether the peak is above num/den of limit.
func (p Peak) over(limit, num, den int64) bool {
	return new(big.Rat).Mul(p.Total(), big.NewRat(den, 1)).Cmp(big.NewRat(limit*num, 1)) > 0
}

// Ceil is the peak's total, rounded up to a whole unit: a peak is never rounded down.
func (p Peak) Ceil() int64 {
	total := p.Total()
	n := new(big.Int).Quo(total.Num(), total.Denom())
	if !total.IsInt() {
		n.Add(n, big.NewInt(1))
	}
	return n.Int64()
}

// UnitsText is the peak's total as text: whole units, or the exact fraction of a modeled count.
func (p Peak) UnitsText() string {
	return p.Total().RatString()
}

// Ratio is the peak's share of limit, in percent to one decimal.
func (p Peak) Ratio(limit int64) string {
	if limit == 0 {
		return "no limit"
	}
	share, _ := new(big.Rat).Mul(p.Total(), big.NewRat(100, limit)).Float64()
	return fmt.Sprintf("%.1f%%", share)
}

// ApplicableLimits is a budget's lowest authoritative primary hourly limit (the limit manifest's
// primary limit and each reset observation's, the lowest of them) and its content minute and hour
// limits, each nil where unknown.
type ApplicableLimits struct {
	PrimaryHourly *int64
	ContentMinute *int64
	ContentHour   *int64
}

// CallerCoverage is one background caller's coverage of the replay span (CoverageOver).
type CallerCoverage struct {
	CallerID string
	Spans    []CoverageSpan
}

// MissingContribution is one source a budget's accounting lacks or holds only as a lower bound,
// and why; Content is true where it leaves only the content comparison incomplete.
type MissingContribution struct {
	Source  string
	Reason  string
	Content bool
}

// ledger gathers one budget's contributions: its points and bounds, its modeled terms over the
// population's open spans, and what it lacks.
type ledger struct {
	a       BudgetAccounting
	points  []unitPoint
	bounds  []unitBound
	terms   []openTerm
	spans   []openSpan
	sources int
	missing []MissingContribution
}

// unitPoint is units charged at one instant: toward the primary limit (proven or bounded), the
// content-creating requests among them, and the cancellation calls among them.
type unitPoint struct {
	at                     time.Time
	units, content, cancel int64
}

// unitBound is a bounded contribution over [start, end): its units toward the primary limit, its
// content-creating units, separately placed, and the cancellation calls among its units.
type unitBound struct {
	start, end             time.Time
	units, content, cancel int64
}

// accountant is the ledger of every budget of one accounting, what every budget lacks, what each
// budget lacks that a contribution counted under a key that is not exclusive may have charged, the
// population's open spans, the mode report's entries of the modeled callers, and the callers
// played as observed.
type accountant struct {
	ledgers  map[BudgetKey]*ledger
	every    []MissingContribution
	reaching []reachingMissing
	reasons  map[BudgetKey]string // base attribution reasons for nonexclusive keys
	spans    []openSpan
	sources  int
	modeled  []ModeEntry
	played   []PlayedCaller
}

// reachingMissing is what each budget lacks that a contribution counted under key, which is not
// exclusive, may have charged (BudgetKey.mayCharge).
type reachingMissing struct {
	key     BudgetKey
	missing MissingContribution
}

func (a *accountant) ledger(k BudgetKey) *ledger {
	if a.ledgers[k] == nil {
		a.ledgers[k] = &ledger{a: BudgetAccounting{Budget: k, ModeledCallers: []string{}}, spans: a.spans, sources: a.sources}
	}
	return a.ledgers[k]
}

// reach keeps m missing from each budget that a contribution counted under k may have charged,
// where k is not exclusive, and says whether it is not. Account adds m to each such ledger, k's own
// among them, once every ledger is made, since a budget made later may have been charged too. m's
// reason gains why k gives no exclusive budget: its owner is unknown, or it names no rate resource.
func (a *accountant) reach(k BudgetKey, m MissingContribution) bool {
	if k.exclusive() {
		return false
	}
	why := a.reasons[k]
	if why == "" {
		if k.OwnerKind == "unknown" {
			why = fmt.Sprintf("its budget %s has no known owner, so any budget its job could reach may hold its charge", k)
		} else {
			why = fmt.Sprintf("its budget names no rate resource, so any resource of %s %s may hold its charge", k.OwnerKind, k.OwnerID)
		}
		if a.reasons == nil {
			a.reasons = make(map[BudgetKey]string)
		}
		a.reasons[k] = why
	}
	if m.Reason != "" {
		why = m.Reason + "; " + why
	}
	m.Reason = why
	a.reaching = append(a.reaching, reachingMissing{key: k, missing: m})
	return true
}

// charge is one observed contribution's charge as its record gives it: its class, its proven
// units (charged units, or a GraphQL query's cost) and its justified upper bound, each nil where
// unknown.
type charge struct {
	class        string
	units, bound *int64
}

// observe takes in one observed contribution: requests at at, of its charge, content-creating as
// content says (nil where unknown), cancellation calls where cancel holds. Its raw and free requests
// and its proven units are counted, a charge not proven but bounded by its upper bound is counted as
// bounded units, and an unknown charge with no bound leaves the budget incomplete; an unknown charge
// class leaves it incomplete even where it is bounded, its bound counted apart. A null content
// classification leaves the content comparison incomplete.
func (l *ledger) observe(source string, at time.Time, requests int64, c charge, content *bool, cancel bool) {
	l.a.RawRequests += requests
	p := unitPoint{at: at}
	if cancel {
		p.cancel = requests
	}
	switch {
	case c.class == ChargeFree:
		l.a.FreeRequests += requests
	case c.class == ChargeUnknown:
		l.a.UnknownRequests += requests
		l.miss(source, "its charge class is unknown, so what it charges is not known")
		if c.bound != nil {
			l.a.BoundedUnits += *c.bound
			p.units = *c.bound
		}
	case c.units != nil && c.class == ChargeChargedGraphQL:
		l.a.GraphQLPoints += *c.units
		p.units = *c.units
	case c.units != nil:
		l.a.ChargedRESTUnits += *c.units
		p.units = *c.units
	case c.bound != nil:
		l.a.BoundedUnits += *c.bound
		p.units = *c.bound
	default:
		l.a.UnknownRequests += requests
		l.miss(source, "its charge is neither proven nor bounded")
	}
	switch {
	case content == nil:
		l.missContent(source, "its content classification is unknown")
	case *content:
		p.content = requests
	}
	l.points = append(l.points, p)
}

// bounded takes in a bounded contribution of units at at, never presented as observed: cancel
// holds where they are cancellation calls, and content is its content-creating units, nil where
// not known.
func (l *ledger) bounded(at time.Time, units int64, content *int64, cancel int64) {
	l.a.BoundedUnits += units
	p := unitPoint{at: at, units: units, cancel: cancel}
	if content != nil {
		p.content = *content
	}
	l.points = append(l.points, p)
}

func (l *ledger) miss(source, reason string) {
	l.missing = append(l.missing, MissingContribution{Source: source, Reason: reason})
}

func (l *ledger) missContent(source, reason string) {
	l.missing = append(l.missing, MissingContribution{Source: source, Reason: reason, Content: true})
}

// Account is one run's API accounting. Each traced request is taken in at its placed instant and
// each bounded page as bounded units, each under its own budget key alone; each incomplete
// contribution is named in the budgets it leaves incomplete, a job with no trace in every budget.
// A traced request, bound, contribution gap, background caller or webhook cancel whose key is not
// exclusive, an unknown owner or a null rate resource, is missing from each budget it may have
// charged (reach): no unit of it moves to another budget. Complete observations of a fixed caller
// with no calls prove it contributes nothing. Each background caller is combined into its budget
// (playBackground), the webhook canceller's caller aside, and each webhook cancel the run
// requested gives its calls (playCancels). At target load the reader App's windows are read and
// checked (ReaderWindows), and a traced request charged to the reader installation is counted only
// through a result window. Each budget's peaks, limits and verdicts follow (settle).
func Account(in AccountingInputs) (Accounting, error) {
	a := &accountant{ledgers: map[BudgetKey]*ledger{}}
	var windows []ReaderWindow
	if in.Target {
		a.spans, a.sources = in.Population.openSpans(in.From, in.End)
		var err error
		if windows, err = ReaderWindows(in.Background, in.CohortFrom, in.CohortEnd, in.ReaderInstallation); err != nil {
			return Accounting{}, err
		}
	}
	reader := ""
	if len(windows) > 0 {
		reader = windows[0].Budget.OwnerID
	}
	for _, c := range in.Contributions {
		for _, g := range c.Gaps {
			gap := MissingContribution{Source: "instance " + c.Instance, Reason: g.Reason}
			if len(g.Budgets) == 0 {
				a.every = append(a.every, gap)
			}
			for _, k := range g.Budgets {
				if l := a.ledger(k); !a.reach(k, gap) {
					l.missing = append(l.missing, gap)
				}
			}
		}
		for _, p := range c.Requests {
			k := p.Request.Budget()
			source := fmt.Sprintf("request %d of trace %s (instance %s)", p.RequestSeq, p.TraceID, c.Instance)
			a.reach(k, MissingContribution{Source: source})
			if reader != "" && k.OwnerKind == "app_installation" && k.OwnerID == reader {
				if !slices.ContainsFunc(windows, func(w ReaderWindow) bool { return w.Results() && w.Budget == k && w.covers(p.At) }) {
					a.ledger(k).miss(source, fmt.Sprintf("it is charged to the reader installation at %s, where it is counted only through a result window, and none covers it", stamp(p.At)))
				}
				continue
			}
			units := p.Request.GraphQLCost
			if units == nil {
				units = p.Request.ChargedUnits
			}
			a.ledger(k).observe(source, p.At, 1, charge{class: p.Request.ChargeClass, units: units, bound: p.Request.ChargeUpperBound}, p.Request.ContentCreation, false)
		}
		for _, b := range c.Bounds {
			k := b.Request.Budget()
			l := a.ledger(k)
			source := ""
			if !k.exclusive() || b.Request.ContentCreation == nil {
				source = fmt.Sprintf("the bounded pages of trace %s at %s (instance %s)", b.TraceID, stamp(b.At), c.Instance)
			}
			a.reach(k, MissingContribution{Source: source})
			var content *int64
			switch created := b.Request.ContentCreation; {
			case created == nil:
				l.missContent(source, "the route's content classification is unknown")
			case *created:
				content = &b.Requests
			default:
				content = new(int64)
			}
			l.bounded(b.At, b.Units, content, 0)
		}
	}
	for _, gap := range in.RunGaps {
		a.every = append(a.every, MissingContribution{Source: "the run", Reason: gap + ", so the requests of work it did not play are unknown"})
	}
	a.playBackground(in)
	a.playCancels(in)
	out := Accounting{Reader: windows, Modeled: a.modeled, Played: a.played}
	for _, k := range slices.SortedFunc(maps.Keys(a.ledgers), compareBudgets) {
		l := a.ledgers[k]
		for _, r := range a.reaching {
			if r.key.mayCharge(k) {
				l.missing = append(l.missing, r.missing)
			}
		}
		l.missing = append(l.missing, a.every...)
		out.Budgets = append(out.Budgets, l.settle(in.Limits))
	}
	slices.SortFunc(out.Modeled, func(x, y ModeEntry) int {
		return cmp.Or(compareBudgets(x.Budget, y.Budget), strings.Compare(x.CallerID, y.CallerID))
	})
	return out, nil
}

// playBackground combines each background caller into its budget by its load relation. At
// recorded load every caller plays its observed events at their observed instants, whatever its
// relation, and no bound is played; a caller of unknown relation leaves its budget incomplete, and
// so does one whose coverage of the replay span is not complete, named with each span and gap, its
// events a lower bound. The reader App's windows take no part at recorded load. At target load a
// fixed caller plays its observed events; an arrival-driven caller follows its arrival_mapping
// (arrivalDriven); a bounded caller's bound is placed where it raises each peak most, its
// content-creating units apart (an unknown count leaves the content comparison incomplete); and an
// unknown caller leaves its budget incomplete. Coverage changes no target-load count. A caller
// whose key is not exclusive is missing from every budget it may have charged, unless complete
// observations over the replay span prove a fixed caller made no calls; a modeled zero proves
// nothing about attribution. The caller whose per-call records the cancellation policy names as
// the webhook canceller's plays its records, as cancellation calls, in recorded-schedule mode
// alone, whose cancels are the recorded ones; in a simulated mode it is skipped, and its calls
// come from the cancels the run makes (playCancels).
func (a *accountant) playBackground(in AccountingInputs) {
	m := in.Background
	canceller := ""
	if in.Cancellation.CancellerCaller != nil {
		canceller = *in.Cancellation.CancellerCaller
	}
	for _, c := range m.Callers {
		reader := strings.HasPrefix(c.CallerID, ReaderReadingPrefix) || strings.HasPrefix(c.CallerID, ReaderResultsPrefix)
		cancels := c.CallerID == canceller
		if cancels && in.Mode != modeRecordedSchedule || reader && !in.Target {
			continue
		}
		k := c.Budget()
		l := a.ledger(k)
		source := "background caller " + c.CallerID
		spans := c.CoverageOver(m.SourceDigest, in.From, in.End)
		l.a.Callers = append(l.a.Callers, CallerCoverage{CallerID: c.CallerID, Spans: spans})
		if c.LoadRelation == RelationUnknown {
			l.miss(source, "its load_relation is unknown, which prevents a pass")
		}
		if !k.exclusive() {
			provenZero := c.LoadRelation == RelationFixed && len(spans) > 0 &&
				!slices.ContainsFunc(spans, func(s CoverageSpan) bool { return s.Status != CoverageStatusComplete }) &&
				!slices.ContainsFunc(c.ObservedEvents, func(ev ObservedEvent) bool {
					return ev.RequestCount > 0 && !ev.At.Before(in.From) && ev.At.Before(in.End)
				})
			if !provenZero {
				a.reach(k, MissingContribution{Source: source})
			}
		}
		if !in.Target {
			a.play(l, source, c, cancels)
			if why := Uncovered(spans); why != "" {
				l.miss(source, "its observed events are a lower bound: "+why)
			}
			continue
		}
		switch c.LoadRelation {
		case RelationFixed:
			a.play(l, source, c, false)
		case RelationArrivalDriven:
			a.arrivalDriven(l, source, c, in.Population.Multiplicity)
		case RelationBounded:
			b := unitBound{start: c.Bound.Interval.Start, end: c.Bound.Interval.End, units: c.Bound.Value}
			if n, known := c.ContentUnits(); known {
				b.content = n
			} else {
				l.missContent(source, "its content_creating_units is not known, so its content comparison is incomplete")
			}
			l.bound(source, b, c.Bound.Justification)
		}
	}
}

// arrivalDriven takes in an arrival-driven caller at target load by its arrival_mapping
// (API-contract v18). With open_copy_per_hour each 60-minute interval and each reset window takes
// per_unit × m × the sum, over the population's sources, of the longest time in hours any one copy
// of the source is open within the interval widened by window_seconds on each side (openCounter),
// m the highest number of copies the ready-arrival manifest gives one source, and its content rate
// is counted the same way for the content hour, a nonzero one leaving the content-minute comparison
// incomplete and an unknown one the content comparison; the count rests on a model, so the caller
// is listed in modeled_callers and its mode-report entry states ModelEnvelope, not measured. With
// cancellation_policy nothing is placed: the cancellation policy plays the caller (playBackground
// skips the caller the policy names), and one the policy does not name is missing. A missing or
// malformed mapping leaves the budget incomplete, naming the caller.
func (a *accountant) arrivalDriven(l *ledger, source string, c BackgroundCaller, multiplicity int64) {
	mapping := c.ArrivalMapping
	switch {
	case mapping == nil:
		l.miss(source, "it is arrival_driven with no arrival_mapping, so its target-load contribution is not known")
		return
	case mapping.Problem != "":
		l.miss(source, mapping.Problem+", so its target-load contribution is not known")
		return
	case mapping.Unit == UnitCancellationPolicy:
		l.miss(source, "its arrival_mapping's unit is cancellation_policy, and the cancellation policy does not name it (capacity policies --canceller-caller), so no policy plays its calls")
		return
	case multiplicity < 1:
		l.miss(source, "the run gives no population of copies, so its open_copy_per_hour count is not known")
		return
	case mapping.PerUnit > math.MaxInt64/multiplicity || mapping.WindowSeconds > int64(math.MaxInt64/time.Second):
		l.miss(source, fmt.Sprintf("its per_unit times m %d, or its window_seconds, is past what the replay counts exactly, so its target-load contribution is not known", multiplicity))
		return
	}
	term := openTerm{rate: mapping.PerUnit * multiplicity, widen: time.Duration(mapping.WindowSeconds) * time.Second}
	switch rate := mapping.ContentCreatingPerUnit; {
	case rate == nil:
		l.missContent(source, "its content_creating_per_unit is null, so its content comparison is incomplete")
	case *rate > 0:
		term.contentRate = new(*rate * multiplicity)
		l.missContent(source, "its content_creating_per_unit is not zero, which gives no bound for any one minute, so the content-minute comparison is incomplete")
	default:
		term.contentRate = new(int64(0))
	}
	l.terms = append(l.terms, term)
	l.a.ModeledCallers = append(l.a.ModeledCallers, c.CallerID)
	a.modeled = append(a.modeled, ModeEntry{CallerID: c.CallerID, Budget: c.Budget(), Statement: ModelEnvelope, Measured: false})
}

// bound takes in a bounded contribution over an interval, with its basis.
func (l *ledger) bound(source string, b unitBound, basis string) {
	l.a.BoundedUnits += b.units
	l.bounds = append(l.bounds, b)
	l.a.Bounded = append(l.a.Bounded, BoundedContribution{Source: source, Start: b.start, End: b.end, Units: b.units, Basis: basis})
}

// play plays the caller's observed events at their observed instants into its ledger, as
// cancellation calls where cancels holds, and keeps them as the caller's played events.
func (a *accountant) play(l *ledger, source string, c BackgroundCaller, cancels bool) {
	l.events(source, c.ObservedEvents, cancels)
	a.played = append(a.played, PlayedCaller{CallerID: c.CallerID, Budget: c.Budget(), Events: c.ObservedEvents})
}

// events plays a caller's observed events at their observed instants, as cancellation calls
// where cancels holds.
func (l *ledger) events(source string, events []ObservedEvent, cancels bool) {
	for _, ev := range events {
		l.observe(source, ev.At, ev.RequestCount, charge{class: ev.ChargeClass, units: ev.ChargedUnits, bound: ev.ChargeUpperBound}, ev.ContentCreation, cancels)
	}
}

// Uncovered names each span of a caller's coverage that is not complete, with its gaps; "" where
// every span is complete. The accounting and the comparison name a caller's gaps by it.
func Uncovered(spans []CoverageSpan) string {
	var parts []string
	for _, s := range spans {
		if s.Status == CoverageStatusComplete {
			continue
		}
		part := fmt.Sprintf("[%s, %s) is %s", stamp(s.Start), stamp(s.End), s.Status)
		for _, g := range s.Gaps {
			part += fmt.Sprintf(", missing [%s, %s): %s", stamp(g.Start), stamp(g.End), g.Reason)
		}
		if s.Reason != "" {
			part += " (" + s.Reason + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// playCancels gives each webhook cancel the run requested its calls under the cancellation
// policy, which carries cybermonklabs/legion#7310's per-event bound, since v9 per-call records
// carry no per-cancel grouping. The calls charge only the input budget of the caller the policy
// names (canceller_caller) and the background manifest holds. A key that is not exclusive leaves
// each budget it may have charged missing that cancel's contribution, whether bounded or not.
// Where the policy names no caller, or one the manifest does not hold, no declared input gives the
// budget they charge, so they are charged to none and leave every budget of the run incomplete,
// named with the count of cancels. In recorded-schedule mode the held caller's per-call records
// are the calls of the recorded cancels (playBackground plays them at their recorded times), and
// the cancels add nothing. Otherwise each cancel takes the per-event bound, all its calls (Calls)
// on that caller's budget, bounded, never observed, with the basis WebhookCallsBasis, inside that
// cancel's own call interval, from its request to its effective stop, where it raises each peak
// most; the bound states no count of content-creating calls, which leaves the content comparison
// incomplete. An act whose calls are not bounded leaves that caller's budget incomplete. The
// started, removal and dequeued acts' calls are their own jobs' traces, and GitHub's concurrency
// cancel makes none.
func (a *accountant) playCancels(in AccountingInputs) {
	var cancels []SimulatedCancel
	for _, c := range in.Cancels {
		if c.Act == ActWebhook {
			cancels = append(cancels, c)
		}
	}
	if len(cancels) == 0 {
		return
	}
	id := in.Cancellation.CancellerCaller
	caller, held := BackgroundCaller{}, false
	if id != nil {
		caller, held = in.Background.Caller(*id)
	}
	if !held {
		why := "the cancellation policy names no canceller_caller"
		if id != nil {
			why = fmt.Sprintf("the cancellation policy's canceller_caller %s is no caller of the background manifest", *id)
		}
		a.every = append(a.every, MissingContribution{Source: "the webhook canceller's calls", Reason: fmt.Sprintf("%s, so no declared caller gives the budget "+
			"that the calls of %d cancels charge: they are charged to no budget, and any budget may hold them", why, len(cancels))})
		return
	}
	if in.Mode == modeRecordedSchedule {
		return
	}
	i := slices.IndexFunc(in.Cancellation.Acts, func(act CancelActPolicy) bool { return act.Act == ActWebhook })
	var calls CancelCalls
	if i >= 0 {
		calls = in.Cancellation.Acts[i].APICalls
	}
	k := caller.Budget()
	l := a.ledger(k)
	unboundedReason := ""
	if calls.Status != CallsBounded || calls.Bound == nil {
		unboundedReason = fmt.Sprintf("the cancellation policy holds no bound of its act's calls, so the calls of %d cancels are not known", len(cancels))
	}
	for _, c := range cancels {
		source := fmt.Sprintf("the webhook canceller's calls for the cancel of %s at %s", c.Attempt, stamp(c.At))
		a.reach(k, MissingContribution{Source: source})
		if unboundedReason != "" {
			l.miss(source, unboundedReason)
			continue
		}
		event := webhookEvents[c.Reason]
		j := slices.IndexFunc(calls.Bound.PerEvent, func(b EventBound) bool { return b.Event == event })
		if j < 0 {
			l.miss(source, fmt.Sprintf("the policy's bound names no %q event, so the cancel's calls are not bounded", event))
			continue
		}
		units := int64(calls.Bound.PerEvent[j].Calls)
		b := unitBound{start: c.At, end: maxInstant(c.Stop, c.At), units: units, cancel: units}
		if n := calls.Bound.ContentCount; n != nil {
			b.content = int64(*n)
		} else {
			l.missContent(source, "the per-event bound of cybermonklabs/legion#7310 states no count of content-creating calls, so the content comparison is incomplete")
		}
		l.bound(source, b, WebhookCallsBasis+", so each cancel takes the per-event bound of "+calls.Bound.Source)
	}
}

// settle is the budget's accounting: its peaks over its contributions and its modeled callers'
// counts (peak), and, where it has modeled callers, the same peaks without them; the limits the
// limit manifest gives it; and its verdicts, the modeled callers included. The primary comparison
// fails where its busiest rolling 60 minutes or a reset window uses more than 80% of its lowest
// authoritative primary hourly limit (the API budget's 80% criterion), and the content comparison
// where a content-creating peak passes its limit. An unknown limit that a comparison requires, an
// unknown contribution or charge, and a lower bound leave a comparison incomplete, its peaks then a
// lower bound: a comparison whose known peaks already fail a known limit fails all the same
// (API-record contract v42), and one that does not is incomplete, never a pass. The budget's
// verdict fails where either comparison fails, and is incomplete where neither fails and either is
// incomplete.
func (l *ledger) settle(limits LimitManifest) BudgetAccounting {
	out := l.a
	primary := func(p unitPoint) int64 { return p.units }
	content := func(p unitPoint) int64 { return p.content }
	bprimary := func(b unitBound) int64 { return b.units }
	bcontent := func(b unitBound) int64 { return b.content }
	primaryRate := func(t openTerm) int64 { return t.rate }
	contentRate := func(t openTerm) int64 { return *cmp.Or(t.contentRate, new(int64(0))) }
	out.RollingPeak = l.peak(primary, bprimary, primaryRate, hourWindow)
	out.ContentMinutePeak = busiest(l.points, content, l.bounds, bcontent, minuteWindow)
	out.ContentHourPeak = l.peak(content, bcontent, contentRate, hourWindow)
	var without *Peak
	if len(l.terms) > 0 {
		without = new(busiest(l.points, primary, l.bounds, bprimary, hourWindow))
		out.RollingPeakWithoutModeled = without
	}
	if out.RollingPeak.Total().Sign() > 0 {
		for _, p := range l.points {
			if !p.at.Before(out.RollingPeak.Start) && p.at.Before(out.RollingPeak.End) {
				out.CancellationCalls += p.cancel
			}
		}
		for _, b := range l.bounds {
			if b.meets(out.RollingPeak.Start, out.RollingPeak.End) {
				out.CancellationCalls += b.cancel
			}
		}
	}
	i := slices.IndexFunc(limits.Budgets, func(b LimitBudget) bool { return b.Budget() == out.Budget })
	if i >= 0 {
		b := limits.Budgets[i]
		out.Limits = ApplicableLimits{PrimaryHourly: b.PrimaryHourlyLimit, ContentMinute: b.ContentMinuteLimit, ContentHour: b.ContentHourLimit}
		resets := slices.Clone(b.ResetObservations)
		slices.SortFunc(resets, func(x, y ResetObservation) int { return x.ResetAt.Compare(y.ResetAt) })
		for j, r := range resets {
			if out.Limits.PrimaryHourly == nil || r.Limit < *out.Limits.PrimaryHourly {
				limit := r.Limit
				out.Limits.PrimaryHourly = &limit
			}
			if j > 0 && r.ResetAt.Equal(resets[j-1].ResetAt) {
				continue
			}
			window := held(l.points, primary, l.bounds, r.ResetAt.Add(-hourWindow), r.ResetAt)
			if without != nil {
				out.ResetWindowPeaksWithoutModeled = append(out.ResetWindowPeaksWithoutModeled, window)
			}
			out.ResetWindowPeaks = append(out.ResetWindowPeaks, l.withModeled(window, primaryRate))
		}
		out.ResetPhaseKnown = len(out.ResetWindowPeaks) > 0
	}
	if !out.ResetPhaseKnown {
		out.ResetWindowPeaks = []Peak{out.RollingPeak}
		if without != nil {
			out.ResetWindowPeaksWithoutModeled = []Peak{*without}
		}
	}
	out.MissingContributions = slices.Clone(l.missing)
	budget := out.Budget.String()
	if i < 0 {
		out.MissingContributions = append(out.MissingContributions, MissingContribution{Source: "the limit manifest", Reason: "it names no limits of budget " + budget})
	} else if out.Limits.PrimaryHourly == nil {
		out.MissingContributions = append(out.MissingContributions, MissingContribution{Source: "the limit manifest", Reason: "its primary hourly limit of budget " + budget + " is unknown"})
	}
	contentKnown := !slices.ContainsFunc(out.MissingContributions, func(m MissingContribution) bool { return m.Content })
	for _, c := range []struct {
		peak  Peak
		limit *int64
		name  string
	}{{out.ContentMinutePeak, out.Limits.ContentMinute, "minute"}, {out.ContentHourPeak, out.Limits.ContentHour, "hour"}} {
		if c.limit == nil && (c.peak.Total().Sign() > 0 || !contentKnown) {
			out.MissingContributions = append(out.MissingContributions, MissingContribution{Source: "the limit manifest", Content: true,
				Reason: fmt.Sprintf("its content %s limit of budget %s is unknown, and the budget's content-creating requests are not known to be none", c.name, budget)})
		}
	}
	primaryFail := false
	if limit := out.Limits.PrimaryHourly; limit != nil {
		for _, p := range append([]Peak{out.RollingPeak}, out.ResetWindowPeaks...) {
			primaryFail = primaryFail || p.over(*limit, 4, 5)
		}
	}
	contentFail := out.Limits.ContentMinute != nil && out.ContentMinutePeak.over(*out.Limits.ContentMinute, 1, 1) ||
		out.Limits.ContentHour != nil && out.ContentHourPeak.over(*out.Limits.ContentHour, 1, 1)
	out.PrimaryVerdict = verdictOf(slices.ContainsFunc(out.MissingContributions, func(m MissingContribution) bool { return !m.Content }), primaryFail)
	out.ContentVerdict = verdictOf(len(out.MissingContributions) > 0, contentFail)
	out.Verdict = verdictOf(len(out.MissingContributions) > 0, primaryFail || contentFail)
	return out
}

// peak is the busiest window of length over the ledger's contributions (busiest) with each
// modeled term's count added at the rate rate gives it for this metric. Where no term counts, it is
// busiest's peak. Else it is the exact maximum over every window start at nanosecond resolution,
// the earliest of the starts that hold it, found by a sweep over the breakpoints of every term: the
// contributions' count is a step function of the start and each term's count is convex between two
// breakpoints of its own (openCounter.breakpoints), so the maximum lies at a breakpoint or a
// nanosecond before one.
func (l *ledger) peak(weight func(unitPoint) int64, bweight func(unitBound) int64, rate func(openTerm) int64, length time.Duration) Peak {
	var terms []openTerm
	for _, t := range l.terms {
		if rate(t) > 0 {
			terms = append(terms, t)
		}
	}
	if len(terms) == 0 {
		return busiest(l.points, weight, l.bounds, bweight, length)
	}
	deltas := stepDeltas(l.points, weight, l.bounds, bweight, length)
	counters := make([]*openCounter, len(terms))
	var starts []time.Time
	for _, d := range deltas {
		starts = append(starts, d.at, d.at.Add(-time.Nanosecond))
	}
	for i, t := range terms {
		counters[i] = newOpenCounter(l.spans, l.sources, t.widen, length)
		for _, at := range counters[i].breakpoints() {
			starts = append(starts, at, at.Add(-time.Nanosecond))
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	starts = slices.CompactFunc(starts, time.Time.Equal)
	scale := new(big.Int).Set(modeledScale)
	var best Peak
	bestTotal := new(big.Int)
	steps, j := int64(0), 0
	for _, at := range starts {
		for ; j < len(deltas) && !deltas[j].at.After(at); j++ {
			steps += deltas[j].w
		}
		modeled := new(big.Int)
		for i, t := range terms {
			modeled.Add(modeled, new(big.Int).Mul(big.NewInt(rate(t)), big.NewInt(int64(counters[i].at(at)))))
		}
		total := new(big.Int).Add(new(big.Int).Mul(big.NewInt(steps), scale), modeled)
		if total.Cmp(bestTotal) > 0 {
			bestTotal = total
			best = Peak{Start: at, End: at.Add(length), Units: steps, Modeled: new(big.Rat).SetFrac(modeled, scale)}
		}
	}
	return best
}

// withModeled is window with each modeled term's count over it added at the rate rate gives it;
// where no term counts, window as it is, as peak leaves busiest's peak.
func (l *ledger) withModeled(window Peak, rate func(openTerm) int64) Peak {
	modeled, counts := new(big.Int), false
	for _, t := range l.terms {
		if r := rate(t); r > 0 {
			open := newOpenCounter(l.spans, l.sources, t.widen, window.End.Sub(window.Start)).at(window.Start)
			modeled.Add(modeled, new(big.Int).Mul(big.NewInt(r), big.NewInt(int64(open))))
			counts = true
		}
	}
	if counts {
		window.Modeled = new(big.Rat).SetFrac(modeled, modeledScale)
	}
	return window
}

// verdictOf is a comparison's verdict: fail where its known part already fails, a missing
// contribution notwithstanding; else incomplete where one is missing; else pass.
func verdictOf(incomplete, fail bool) string {
	switch {
	case fail:
		return VerdictFail
	case incomplete:
		return VerdictIncomplete
	}
	return VerdictPass
}

// busiest is the busiest window of the given length over a budget's contributions, a half-open
// [start, start+length) over their instants at nanosecond resolution: each point weighs what
// weight gives it inside the window that holds its instant, and each bound all of what bweight
// gives it inside every window that meets its interval, since a bound may fall wholly at any
// instant of it, the worst for this metric, never spread. Of the starts that hold the most, those
// of the earliest run of them, the peak's is the first instant of a point or a bound's start among
// them, else the latest.
func busiest(points []unitPoint, weight func(unitPoint) int64, bounds []unitBound, bweight func(unitBound) int64, length time.Duration) Peak {
	deltas := stepDeltas(points, weight, bounds, bweight, length)
	var best Peak
	var lo, hi time.Time
	var current int64
	for i := 0; i < len(deltas); {
		at := deltas[i].at
		for ; i < len(deltas) && deltas[i].at.Equal(at); i++ {
			current += deltas[i].w
		}
		if current > best.Units && i < len(deltas) {
			best.Units, lo, hi = current, at, deltas[i].at.Add(-time.Nanosecond)
		}
	}
	if best.Units == 0 {
		return Peak{}
	}
	start := hi
	within := func(t time.Time) bool { return !t.Before(lo) && t.Before(start) }
	for _, p := range points {
		if weight(p) != 0 && within(p.at) {
			start = p.at
		}
	}
	for _, b := range bounds {
		if bweight(b) != 0 && within(b.start) {
			start = b.start
		}
	}
	best.Start, best.End = start, start.Add(length)
	return best
}

// delta is a change of a window's count at a start: the count of a window starting at t is the
// sum of the deltas at or before t.
type delta struct {
	at time.Time
	w  int64
}

// stepDeltas are the changes, in order of their starts, of the count a window of length holds of
// the points (weighed by weight, each in every window that holds its instant) and the bounds
// (weighed by bweight, each in every window that meets its interval).
func stepDeltas(points []unitPoint, weight func(unitPoint) int64, bounds []unitBound, bweight func(unitBound) int64, length time.Duration) []delta {
	var deltas []delta
	add := func(lo, hi time.Time, w int64) {
		if w != 0 {
			deltas = append(deltas, delta{lo, w}, delta{hi.Add(time.Nanosecond), -w})
		}
	}
	for _, p := range points {
		add(p.at.Add(-length+time.Nanosecond), p.at, weight(p))
	}
	for _, b := range bounds {
		end := b.end.Add(-time.Nanosecond)
		if !b.end.After(b.start) {
			end = b.start
		}
		add(b.start.Add(-length+time.Nanosecond), end, bweight(b))
	}
	slices.SortFunc(deltas, func(x, y delta) int { return x.at.Compare(y.at) })
	return deltas
}

// held is the units [start, end) holds: each point inside it, and each bound whose interval meets
// it, whole.
func held(points []unitPoint, weight func(unitPoint) int64, bounds []unitBound, start, end time.Time) Peak {
	p := Peak{Start: start, End: end}
	for _, pt := range points {
		if !pt.at.Before(start) && pt.at.Before(end) {
			p.Units += weight(pt)
		}
	}
	for _, b := range bounds {
		if b.meets(start, end) {
			p.Units += b.units
		}
	}
	return p
}

// meets says whether the bound may fall in [start, end): its interval meets it, or, for a bound of
// one instant, holds that instant.
func (b unitBound) meets(start, end time.Time) bool {
	return b.start.Before(end) && (b.end.After(start) || b.end.Equal(b.start) && !b.start.Before(start))
}
