package capacity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The budgets of the accounting fixtures: acme/widgets' repository token on its core and GraphQL
// resources, a controller's App installation, the webhook canceller's App installation, which the
// request fixtures' installation callers name too, and the dedicated shared reader's installation.
var (
	widgetsCore    = BudgetKey{OwnerKind: "actions_repository", OwnerID: widgetsRepo, Resource: "core"}
	widgetsGraphQL = BudgetKey{OwnerKind: "actions_repository", OwnerID: widgetsRepo, Resource: "graphql"}
	controllerCore = BudgetKey{OwnerKind: "app_installation", OwnerID: "200000002", Resource: "core"}
	cancellerCore  = BudgetKey{OwnerKind: "app_installation", OwnerID: "100000002", Resource: "core"}
	readerCore     = BudgetKey{OwnerKind: "app_installation", OwnerID: "100000001", Resource: "core"}
	readerGraphQL  = BudgetKey{OwnerKind: "app_installation", OwnerID: "100000001", Resource: "graphql"}
)

// The fixtures' week: 2026-11-23 (day 1) to 2026-11-30, the replay span and the cohort both.
var (
	weekFrom = utc("2026-11-23T00:00:00Z")
	weekEnd  = utc("2026-11-30T00:00:00Z")
)

// day is clock (hh:mm:ss, fractions allowed) of day n of the week.
func day(n int, clock string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, fmt.Sprintf("2026-11-%02dT%sZ", 22+n, clock))
	if err != nil {
		panic(err)
	}
	return at
}

// request is a traced GET charged to k, of charge class class with its proven units and upper bound
// (each nil where unknown) and its content classification.
func request(k BudgetKey, class string, units, bound *int64, content *bool) TraceRequest {
	r := TraceRequest{APIHost: "api.github.com", BudgetOwnerID: k.OwnerID, BudgetOwnerKind: k.OwnerKind, ChargeClass: class, ChargedUnits: units,
		ChargeUpperBound: bound, ContentCreation: content, Method: "GET", RateResource: new(k.Resource), RequestCount: 1, Route: "/repos/acme/widgets/pulls/5"}
	if bound != nil {
		r.ChargeBasis = new("GitHub's documented rate limit calculation")
	}
	return r
}

// rest is a traced REST read charged one unit to k, creating no content.
func rest(k BudgetKey) TraceRequest {
	return request(k, ChargeChargedREST, new(int64(1)), nil, new(false))
}

// played is one instance's complete contribution: r at each instant given.
func played(instance string, r TraceRequest, instants ...time.Time) TraceContribution {
	c := TraceContribution{Instance: instance, Status: ContributionComplete}
	for i, at := range instants {
		c.Requests = append(c.Requests, PlacedRequest{TraceID: "trace-" + instance, RequestSeq: int64(i + 1), At: at, Request: r})
	}
	return c
}

// every is n instants from first, step apart.
func every(first time.Time, n int, step time.Duration) []time.Time {
	out := make([]time.Time, n)
	for i := range out {
		out[i] = first.Add(time.Duration(i) * step)
	}
	return out
}

// limitOf is k's limits: a primary hourly limit, content minute and hour limits (nil unknown) and
// reset observations.
func limitOf(k BudgetKey, primary int64, minute, hour *int64, resets ...ResetObservation) LimitBudget {
	return LimitBudget{BudgetOwnerID: k.OwnerID, BudgetOwnerKind: k.OwnerKind, RateResource: new(k.Resource), PrimaryHourlyLimit: &primary,
		ContentMinuteLimit: minute, ContentHourLimit: hour, ResetObservations: append([]ResetObservation{}, resets...)}
}

func limits(budgets ...LimitBudget) LimitManifest {
	return LimitManifest{Budgets: budgets, ProducerRevision: "limits", SchemaVersion: 1, SourceDigest: "sha256:" + strings.Repeat("3", 64)}
}

// recordedLoad and targetLoad are the accounting inputs of a recorded-load and a target-load run over
// the week.
func recordedLoad() AccountingInputs {
	return AccountingInputs{Mode: modeRecordedSchedule, From: weekFrom, End: weekEnd, CohortFrom: weekFrom, CohortEnd: weekEnd}
}

func targetLoad() AccountingInputs {
	return AccountingInputs{Mode: modeCandidate, Target: true, From: weekFrom, End: weekEnd, CohortFrom: weekFrom, CohortEnd: weekEnd}
}

func accounted(t *testing.T, in AccountingInputs) Accounting {
	t.Helper()
	a, err := Account(in)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func budgetIn(t *testing.T, a Accounting, k BudgetKey) BudgetAccounting {
	t.Helper()
	i := slices.IndexFunc(a.Budgets, func(b BudgetAccounting) bool { return b.Budget == k })
	if i < 0 {
		t.Fatalf("the accounting holds no budget %s: %+v", k, a.Budgets)
	}
	return a.Budgets[i]
}

// peakIs fails t unless p is units in [start, start + length).
func peakIs(t *testing.T, what string, p Peak, start time.Time, length time.Duration, units int64) {
	t.Helper()
	if p.Units != units || !p.Start.Equal(start) || !p.End.Equal(start.Add(length)) {
		t.Errorf("%s is %d in [%s, %s), want %d in [%s, %s)", what, p.Units, stamp(p.Start), stamp(p.End), units, stamp(start), stamp(start.Add(length)))
	}
}

// missing says whether b names a missing contribution whose source or reason holds says.
func missing(b BudgetAccounting, says string) bool {
	return slices.ContainsFunc(b.MissingContributions, func(m MissingContribution) bool {
		return strings.Contains(m.Source, says) || strings.Contains(m.Reason, says)
	})
}

// The background fixtures: a complete per-call record of the whole week, and callers of it.
var weekEvidence = &EvidenceRef{Digest: "sha256:b9f7b32457be92db6d91f36146eb0b08b21370dfeea977b314b41315dec3e49c",
	Files: []EvidenceFile{{Artifact: "acme/webhook-cancel-calls", Digest: "sha256:" + strings.Repeat("a", 64), Version: "3"}}}

func coveredWeek(intervals ...CoverageInterval) *[]CoverageInterval {
	if len(intervals) == 0 {
		intervals = []CoverageInterval{{Basis: "per_call_log", Start: weekFrom, End: weekEnd, Status: CoverageStatusComplete, EvidenceRef: weekEvidence, Gaps: []CoverageGap{}}}
	}
	return &intervals
}

// event is an observed event of n REST requests charged a unit each.
func event(at time.Time, n int64, content bool) ObservedEvent {
	return ObservedEvent{At: at, ChargeClass: ChargeChargedREST, ChargedUnits: new(n), ContentCreation: new(content), RequestCount: n}
}

func callerOf(id string, k BudgetKey, relation string, events ...ObservedEvent) BackgroundCaller {
	return BackgroundCaller{BudgetOwnerID: k.OwnerID, BudgetOwnerKind: k.OwnerKind, CallerID: id, LoadRelation: relation, ObservationCoverage: coveredWeek(),
		ObservedEvents: append([]ObservedEvent{}, events...), RateResource: new(k.Resource)}
}

func boundedOf(id string, k BudgetKey, start, end time.Time, value int64, content *int64, events ...ObservedEvent) BackgroundCaller {
	c := callerOf(id, k, RelationBounded, events...)
	c.Bound = &CallerBound{Interval: BoundInterval{Start: start, End: end}, Justification: "the caller's schedule", Value: value}
	c.ContentCreatingUnits = content
	return c
}

// readerWindow is a window of the reader installation, its caller id the prefix and its start.
func readerWindow(prefix string, k BudgetKey, start, end time.Time, value int64) BackgroundCaller {
	return boundedOf(prefix+start.UTC().Format(time.RFC3339), k, start, end, value, new(int64(0)))
}

// readerWindows is the reader App's two caller kinds every target-load fixture carries: a reading
// window and a result window of day 1, each creating no content.
func readerWindows() []BackgroundCaller {
	return []BackgroundCaller{readerWindow(ReaderReadingPrefix, readerCore, day(1, "00:00:00"), day(1, "02:00:00"), 600),
		readerWindow(ReaderResultsPrefix, readerCore, day(1, "00:30:00"), day(1, "01:30:00"), 100)}
}

func backgroundOf(callers ...BackgroundCaller) BackgroundManifest {
	return BackgroundManifest{Callers: callers, ProducerRevision: "background", SchemaVersion: 1, SourceDigest: "sha256:" + strings.Repeat("2", 64)}
}

func TestAccounting(t *testing.T) {
	t.Parallel()
	hour, minute := time.Hour, time.Minute
	contentLimits := func(k BudgetKey, primary int64) LimitBudget {
		return limitOf(k, primary, new(int64(80)), new(int64(500)))
	}

	t.Run("a burst over a clock hour: the busiest 60 minutes holds all 20", func(t *testing.T) {
		in := recordedLoad()
		in.Contributions = []TraceContribution{played("burst", rest(widgetsCore), append(every(day(1, "10:50:00"), 10, minute), every(day(1, "11:00:00"), 10, minute)...)...)}
		in.Limits = limits(contentLimits(widgetsCore, 1000))
		b := budgetIn(t, accounted(t, in), widgetsCore)
		peakIs(t, "the busiest hour", b.RollingPeak, day(1, "10:50:00"), hour, 20)
		if b.RawRequests != 20 || b.ChargedRESTUnits != 20 || b.Verdict != VerdictPass {
			t.Fatalf("the burst's budget is %+v", b)
		}
	})

	t.Run("a GraphQL request in points, and a bounded one apart", func(t *testing.T) {
		in := recordedLoad()
		costed := request(widgetsGraphQL, ChargeChargedGraphQL, nil, nil, new(false))
		costed.GraphQLCost = new(int64(7))
		in.Contributions = []TraceContribution{played("costed", costed, day(1, "10:00:00")),
			played("bounded", request(widgetsGraphQL, ChargeChargedGraphQL, nil, new(int64(5)), new(false)), day(1, "10:30:00"))}
		in.Limits = limits(contentLimits(widgetsGraphQL, 5000))
		b := budgetIn(t, accounted(t, in), widgetsGraphQL)
		// 7 proven points, and the query of no cost bounded at 5 by its basis, counted apart from the
		// proven points and from unknown charges and placed in the busiest hour at 5: 12.
		peakIs(t, "the busiest hour", b.RollingPeak, day(1, "10:00:00"), hour, 12)
		if b.RawRequests != 2 || b.GraphQLPoints != 7 || b.BoundedUnits != 5 || b.UnknownRequests != 0 || b.ChargedRESTUnits != 0 || b.Verdict != VerdictPass {
			t.Fatalf("the GraphQL budget is %+v", b)
		}
		for _, change := range []struct {
			name string
			key  string
		}{{"its upper bound", "charge_upper_bound"}, {"its basis", "charge_basis"}} {
			data := mutated(t, requestFixture(t, "traces.json"), func(doc map[string]any) { member(doc, "jobs", 0, "requests", 2)[change.key] = nil })
			if _, _, err := ReadTraceManifest(writeRequestFile(t, "traces.json", data)); err == nil {
				t.Errorf("a charged GraphQL query with no cost and without %s was read", change.name)
			}
		}
	})

	t.Run("a free request is raw and free, and charges nothing", func(t *testing.T) {
		in := recordedLoad()
		in.Contributions = []TraceContribution{played("free", request(widgetsCore, ChargeFree, new(int64(0)), nil, new(false)), day(1, "10:00:00"))}
		in.Limits = limits(contentLimits(widgetsCore, 1000))
		b := budgetIn(t, accounted(t, in), widgetsCore)
		if b.RawRequests != 1 || b.FreeRequests != 1 || b.ChargedRESTUnits != 0 || b.RollingPeak.Units != 0 || b.Verdict != VerdictPass {
			t.Fatalf("the free request's budget is %+v", b)
		}
	})

	for _, row := range []struct {
		name          string
		r             TraceRequest
		bounded, peak int64
		unknown       int64
		says          string
	}{
		{"an unknown charge with a bound is incomplete", request(widgetsCore, ChargeUnknown, nil, new(int64(2)), new(false)), 2, 2, 1, "charge class is unknown"},
		{"an unknown charge without a bound is incomplete", request(widgetsCore, ChargeUnknown, nil, nil, new(false)), 0, 0, 1, "charge class is unknown"},
		{"a REST charge neither proven nor bounded is incomplete", request(widgetsCore, ChargeChargedREST, nil, nil, new(false)), 0, 0, 1, "neither proven nor bounded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := recordedLoad()
			in.Contributions = []TraceContribution{played("unknown", row.r, day(1, "10:00:00"))}
			in.Limits = limits(contentLimits(widgetsCore, 1000))
			b := budgetIn(t, accounted(t, in), widgetsCore)
			if b.Verdict != VerdictIncomplete || b.BoundedUnits != row.bounded || b.RollingPeak.Units != row.peak || b.UnknownRequests != row.unknown || !missing(b, row.says) {
				t.Fatalf("the budget is %+v", b)
			}
		})
	}

	t.Run("one job with no trace is incomplete, naming the job", func(t *testing.T) {
		set, err := readTraceSet(t, widgetsInput(), requestFixture(t, "traces.json"), requestFixture(t, "trace-bindings.json"), selection.WorkloadHistorical)
		if err != nil {
			t.Fatal(err)
		}
		contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{
			{Instance: "recorded:72002", Repository: widgetsRepo, RunID: 7002, RunAttempt: 2, JobID: 72002, Start: utc("2026-11-24T09:30:00Z")},
			{Instance: "recorded:79999", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 79999, Start: utc("2026-11-23T10:00:00Z")},
		})
		if err != nil {
			t.Fatal(err)
		}
		in := recordedLoad()
		in.Contributions, in.Limits = contributions, limits(contentLimits(widgetsCore, 1000))
		b := budgetIn(t, accounted(t, in), widgetsCore)
		if b.Verdict != VerdictIncomplete || b.RawRequests != 1 || b.FreeRequests != 1 || !missing(b, "no trace of its source job 79999 of run 7001") {
			t.Fatalf("the budget is %+v", b)
		}
	})

	t.Run("a group with incomplete selection is incomplete and named, never zero", func(t *testing.T) {
		in := recordedLoad()
		in.Contributions = []TraceContribution{played("known", rest(widgetsCore), every(day(1, "10:00:00"), 3, minute)...)}
		in.RunGaps = []string{"group merge-group-1: acme/widgets run 7001 attempt 1: its jobs have no attempt: its selection is incomplete"}
		in.Limits = limits(contentLimits(widgetsCore, 1000))
		b := budgetIn(t, accounted(t, in), widgetsCore)
		if b.Verdict != VerdictIncomplete || b.RawRequests != 3 || b.RollingPeak.Units != 3 || !missing(b, "group merge-group-1") {
			t.Fatalf("the budget is %+v", b)
		}
	})

	// Thirty observed requests of a fixed controller, one a minute from 10:00 to 10:29, and a bound of
	// 10 placed at its worst: inside or across the busiest hour it adds all 10 to it; outside it the
	// busiest hour stays 30, and a bound of 40 there makes its own busiest hour.
	observed := make([]ObservedEvent, 0, 30)
	for _, at := range every(day(1, "10:00:00"), 30, minute) {
		observed = append(observed, event(at, 1, false))
	}
	for _, row := range []struct {
		name       string
		start, end time.Time
		value      int64
		peakStart  time.Time
		peak       int64
	}{
		{"inside the busiest hour", day(1, "10:10:00"), day(1, "10:20:00"), 10, day(1, "10:00:00"), 40},
		{"across the busiest hour", day(1, "10:50:00"), day(1, "11:20:00"), 10, day(1, "10:00:00"), 40},
		{"outside the busiest hour", day(1, "12:00:00"), day(1, "12:30:00"), 10, day(1, "10:00:00"), 30},
		{"outside the busiest hour, and larger", day(1, "12:00:00"), day(1, "12:30:00"), 40, day(1, "12:00:00"), 40},
	} {
		t.Run("a background bound "+row.name+" is placed at its worst", func(t *testing.T) {
			in := targetLoad()
			in.Background = backgroundOf(append(readerWindows(), callerOf("controller-polls", controllerCore, RelationFixed, observed...),
				boundedOf("controller-posts", controllerCore, row.start, row.end, row.value, new(int64(0))))...)
			in.Limits = limits(contentLimits(controllerCore, 1000), limitOf(readerCore, 12000, nil, nil))
			b := budgetIn(t, accounted(t, in), controllerCore)
			peakIs(t, "the busiest hour", b.RollingPeak, row.peakStart, hour, row.peak)
			if b.RawRequests != 30 || b.BoundedUnits != row.value || b.Verdict != VerdictPass {
				t.Fatalf("the budget is %+v", b)
			}
		})
	}

	t.Run("an unknown background caller is incomplete", func(t *testing.T) {
		in := recordedLoad()
		in.Background = backgroundOf(callerOf("unclassified", controllerCore, RelationUnknown, event(day(1, "10:00:00"), 2, false)))
		in.Limits = limits(contentLimits(controllerCore, 1000))
		b := budgetIn(t, accounted(t, in), controllerCore)
		if b.Verdict != VerdictIncomplete || b.RawRequests != 2 || !missing(b, "load_relation is unknown") {
			t.Fatalf("the budget is %+v", b)
		}
	})

	t.Run("an unknown reset phase: the rolling hour is the bound", func(t *testing.T) {
		instants := append(every(day(1, "10:50:00"), 10, minute), every(day(1, "11:00:00"), 10, minute)...)
		in := recordedLoad()
		in.Contributions = []TraceContribution{played("burst", rest(widgetsCore), instants...)}
		in.Limits = limits(contentLimits(widgetsCore, 1000))
		b := budgetIn(t, accounted(t, in), widgetsCore)
		if b.ResetPhaseKnown || len(b.ResetWindowPeaks) != 1 || b.ResetWindowPeaks[0] != b.RollingPeak {
			t.Fatalf("with no reset observed the reset windows are %+v", b.ResetWindowPeaks)
		}
		// Observed resets at 11:00 and 11:30 of a limit lower than the manifest's: the window
		// [10:00, 11:00) holds the burst's 10 before the hour, [10:30, 11:30) all 20, and the lower
		// limit, 24, is the one that applies: 20 is 83.3% of it.
		in.Limits = limits(limitOf(widgetsCore, 1000, new(int64(80)), new(int64(500)),
			ResetObservation{Limit: 24, ObservedAt: day(1, "10:12:00"), ResetAt: day(1, "11:00:00")},
			ResetObservation{Limit: 1000, ObservedAt: day(1, "10:40:00"), ResetAt: day(1, "11:30:00")}))
		b = budgetIn(t, accounted(t, in), widgetsCore)
		if !b.ResetPhaseKnown || len(b.ResetWindowPeaks) != 2 || b.ResetWindowPeaks[0].Units != 10 || b.ResetWindowPeaks[1].Units != 20 ||
			*b.Limits.PrimaryHourly != 24 || b.Verdict != VerdictFail {
			t.Fatalf("the reset windows are %+v under %v, verdict %s", b.ResetWindowPeaks, *b.Limits.PrimaryHourly, b.Verdict)
		}
	})

	t.Run("content-creating requests against minute and hour limits, and an unknown content limit", func(t *testing.T) {
		posts := every(day(1, "10:00:00"), 4, 10*time.Second)
		for _, row := range []struct {
			name                  string
			minute, hour          *int64
			primary, content, all string
		}{
			{"under both limits", new(int64(4)), new(int64(4)), VerdictPass, VerdictPass, VerdictPass},
			{"past the minute limit", new(int64(3)), new(int64(10)), VerdictPass, VerdictFail, VerdictFail},
			{"past the hour limit", new(int64(10)), new(int64(3)), VerdictPass, VerdictFail, VerdictFail},
			{"under an unknown minute limit", nil, new(int64(10)), VerdictPass, VerdictIncomplete, VerdictIncomplete},
		} {
			t.Run(row.name, func(t *testing.T) {
				in := recordedLoad()
				in.Contributions = []TraceContribution{played("posts", request(widgetsCore, ChargeChargedREST, new(int64(1)), nil, new(true)), posts...)}
				in.Limits = limits(limitOf(widgetsCore, 1000, row.minute, row.hour))
				b := budgetIn(t, accounted(t, in), widgetsCore)
				peakIs(t, "the busiest content minute", b.ContentMinutePeak, day(1, "10:00:00"), minute, 4)
				peakIs(t, "the busiest content hour", b.ContentHourPeak, day(1, "10:00:00"), hour, 4)
				if b.PrimaryVerdict != row.primary || b.ContentVerdict != row.content || b.Verdict != row.all {
					t.Fatalf("the verdicts are primary %s, content %s and %s, want %s, %s and %s", b.PrimaryVerdict, b.ContentVerdict, b.Verdict, row.primary, row.content, row.all)
				}
			})
		}
	})

	// A bounded caller of primary bound 12 over [10:00, 12:00) with 4 content-creating units, beside a
	// fixed caller's 20 plain reads from 10:00 to 10:19 and 2 content-creating posts at 11:30:00 and
	// 11:30:10. The primary bound is worst beside the reads, [10:00, 11:00), 20 + 12 = 32, never 36;
	// the content units are worst beside the posts, independently placed: the busiest content minute
	// is [11:30:00, 11:31:00), 2 + 4 = 6, where the primary placement would give only 4.
	plain, posts := every(day(1, "10:00:00"), 20, minute), []time.Time{day(1, "11:30:00"), day(1, "11:30:10")}
	var fixed []ObservedEvent
	for _, at := range plain {
		fixed = append(fixed, event(at, 1, false))
	}
	for _, at := range posts {
		fixed = append(fixed, event(at, 1, true))
	}
	for _, row := range []struct {
		name                   string
		content                *int64
		minute                 int64
		primary, contentV, all string
	}{
		{"a content count of 4 fails a minute limit of 5 while the primary passes", new(int64(4)), 6, VerdictPass, VerdictFail, VerdictFail},
		{"a known zero content count stays zero", new(int64(0)), 2, VerdictPass, VerdictPass, VerdictPass},
		{"a null content count leaves the content comparison incomplete", nil, 2, VerdictPass, VerdictIncomplete, VerdictIncomplete},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := targetLoad()
			in.Background = backgroundOf(append(readerWindows(), callerOf("controller-reads", controllerCore, RelationFixed, fixed...),
				boundedOf("controller-bound", controllerCore, day(1, "10:00:00"), day(1, "12:00:00"), 12, row.content))...)
			in.Limits = limits(limitOf(controllerCore, 100, new(int64(5)), new(int64(100))), limitOf(readerCore, 12000, nil, nil))
			b := budgetIn(t, accounted(t, in), controllerCore)
			peakIs(t, "the busiest hour", b.RollingPeak, day(1, "10:00:00"), hour, 32)
			if row.content != nil {
				peakIs(t, "the busiest content minute", b.ContentMinutePeak, day(1, "11:30:00"), minute, row.minute)
			}
			if b.BoundedUnits != 12 || b.PrimaryVerdict != row.primary || b.ContentVerdict != row.contentV || b.Verdict != row.all ||
				row.content == nil && !missing(b, "controller-bound") {
				t.Fatalf("the budget is %+v", b)
			}
		})
	}

	t.Run("a request after a cancelled job's effective stop is not played", func(t *testing.T) {
		set, err := readTraceSet(t, widgetsInput(), requestFixture(t, "traces.json"), requestFixture(t, "trace-bindings.json"), selection.WorkloadHistorical)
		if err != nil {
			t.Fatal(err)
		}
		// Job 71001's requests are at 09:59:59.5, 10:00:01.000000123 and 11:00:00.000000987; an
		// effective stop at 10:00:00.5 plays the first alone.
		stop := utc("2026-11-23T10:00:00Z").Add(500 * time.Millisecond)
		contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{{Instance: "recorded:71001", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1,
			JobID: 71001, Start: utc("2026-11-23T10:00:00Z"), Stop: &stop}})
		if err != nil {
			t.Fatal(err)
		}
		in := recordedLoad()
		in.Contributions = contributions
		total := int64(0)
		for _, b := range accounted(t, in).Budgets {
			total += b.RawRequests
		}
		if c := contributions[0]; c.AfterStop != 2 || len(c.Requests) != 1 || c.Requests[0].RequestSeq != 2 || total != 1 {
			t.Fatalf("the stopped job plays %+v, %d raw requests accounted", c, total)
		}
	})

	// canceller is the webhook canceller's caller, of cancellerCore: arrival_driven, its calls
	// played by the cancellation policy, with one recorded call of a unit at 10:00:05 of day 1 that
	// the week's per-call record covers.
	canceller := callerOf("dispatch-webhook-canceller", cancellerCore, RelationArrivalDriven, event(day(1, "10:00:05"), 1, false))
	canceller.ArrivalMapping = &ArrivalMapping{Unit: UnitCancellationPolicy, Basis: "the replay's cancellation policy plays this caller's calls", EvidenceRef: weekEvidence}
	// webhookPolicy is a cancellation policy whose webhook act carries #7310's per-event bound,
	// as every policy does, and names caller as the canceller's (nil for none).
	webhookPolicy := func(caller *string) CancellationPolicy {
		bound := webhookBound
		return CancellationPolicy{Acts: []CancelActPolicy{{Act: ActWebhook, APICalls: CancelCalls{Bound: &bound, Source: WebhookCallsBasis, Status: CallsBounded}}},
			CancellerCaller: caller}
	}
	// cancels is a cancel of each reason, 20 minutes apart from 10:00 of day 2, each stopping its
	// attempt's jobs 50 minutes after its request.
	cancels := func(reasons ...string) []SimulatedCancel {
		var out []SimulatedCancel
		for i, reason := range reasons {
			at := day(2, "10:00:00").Add(time.Duration(i) * 20 * time.Minute)
			out = append(out, SimulatedCancel{Repository: legionRepo, Attempt: fmt.Sprintf("run-%d/1", i+1), Act: ActWebhook, Reason: reason, At: at,
				Stop: at.Add(50 * time.Minute)})
		}
		return out
	}

	t.Run("three simulated cancels under the webhook policy each take #7310's bound at the worst point of its own call interval", func(t *testing.T) {
		in := recordedLoad()
		in.Mode = modeSimulatedHistorical
		in.Background = backgroundOf(canceller, callerOf("installation-reads", cancellerCore, RelationFixed, event(day(2, "11:40:00"), 100, false)))
		in.Cancellation = webhookPolicy(new("dispatch-webhook-canceller"))
		in.Cancels = cancels("group_replaced", "group_replaced", "group_removed")
		in.Limits = limits(contentLimits(cancellerCore, 12500))
		b := budgetIn(t, accounted(t, in), cancellerCore)
		// The per-call records carry no per-cancel grouping, so each cancel takes #7310's per-event
		// bound, 16 calls for a replacement's checks_requested and 12 for a removal's destroyed,
		// bounded, never observed, over its call interval from its request (10:00, 10:20 and 10:40 of
		// day 2) to its effective stop 50 minutes later. The installation's 100 reads at 11:40 lie in
		// no hour from a request time, and every hour starting in (10:40, 10:50) meets all three
		// intervals and holds the reads: the calls fall there, 16 + 16 + 12 + 100 = 144, where at
		// the request times the busiest hour would hold 100. The caller's recorded call of day 1 is
		// not played; the bound states no content count, so the budget is incomplete.
		peakIs(t, "the busiest hour", b.RollingPeak, day(2, "10:50:00").Add(-time.Nanosecond), hour, 144)
		if b.RawRequests != 100 || b.BoundedUnits != 44 || b.CancellationCalls != 44 || b.PrimaryVerdict != VerdictPass || b.Verdict != VerdictIncomplete ||
			len(b.Bounded) != 3 || slices.ContainsFunc(b.Callers, func(c CallerCoverage) bool { return c.CallerID == "dispatch-webhook-canceller" }) {
			t.Fatalf("the canceller's budget is %+v", b)
		}
		for i, c := range b.Bounded {
			start := day(2, "10:00:00").Add(time.Duration(i) * 20 * time.Minute)
			if !c.Start.Equal(start) || !c.End.Equal(start.Add(50*time.Minute)) || !strings.HasPrefix(c.Basis, "v9 per-call records carry no per-cancel grouping") {
				t.Errorf("cancel %d's bound is %+v, want over [%s, %s) with the grouping basis", i+1, c, stamp(start), stamp(start.Add(50*time.Minute)))
			}
		}
	})

	t.Run("in recorded-schedule mode the canceller's records play once and the cancels add nothing", func(t *testing.T) {
		in := recordedLoad()
		in.Background = backgroundOf(canceller)
		in.Cancellation = webhookPolicy(new("dispatch-webhook-canceller"))
		in.Cancels = cancels("group_replaced", "group_replaced", "group_removed")
		in.Limits = limits(contentLimits(cancellerCore, 12500))
		b := budgetIn(t, accounted(t, in), cancellerCore)
		peakIs(t, "the busiest hour", b.RollingPeak, day(1, "10:00:05"), hour, 1)
		if b.RawRequests != 1 || b.BoundedUnits != 0 || b.CancellationCalls != 1 || b.Verdict != VerdictPass {
			t.Fatalf("the canceller's budget is %+v", b)
		}
	})

	t.Run("a held canceller's two simulated cancels keep #7310's bound, and its content is incomplete", func(t *testing.T) {
		in := recordedLoad()
		in.Mode = modeSimulatedHistorical
		in.Background = backgroundOf(canceller)
		in.Cancellation = webhookPolicy(new("dispatch-webhook-canceller"))
		in.Cancels = cancels("group_replaced", "group_removed")
		in.Limits = limits(contentLimits(cancellerCore, 12500))
		b := budgetIn(t, accounted(t, in), cancellerCore)
		// checks_requested bounds 16 calls over [10:00, 10:50) of day 2, destroyed 12 over
		// [10:20, 11:10): 28 bounded, both in the busiest hour [10:00, 11:00), which passes. The
		// canceller's recorded call of day 1 is not played, and the bound states no content count,
		// so the content comparison and the budget are incomplete, never zero.
		peakIs(t, "the busiest hour", b.RollingPeak, day(2, "10:00:00"), hour, 28)
		if b.BoundedUnits != 28 || b.RawRequests != 0 || b.CancellationCalls != 28 || b.PrimaryVerdict != VerdictPass || b.ContentVerdict != VerdictIncomplete ||
			b.Verdict != VerdictIncomplete || !missing(b, "states no count of content-creating calls") {
			t.Fatalf("the canceller's budget is %+v", b)
		}
	})

	t.Run("a cancellation policy that holds no bound of the held canceller's calls leaves its budget incomplete", func(t *testing.T) {
		in := recordedLoad()
		in.Mode = modeSimulatedHistorical
		in.Background = backgroundOf(canceller)
		in.Cancellation = CancellationPolicy{Acts: []CancelActPolicy{{Act: ActWebhook, APICalls: CancelCalls{Source: "none", Status: CallsNone}}},
			CancellerCaller: new("dispatch-webhook-canceller")}
		in.Cancels = cancels("group_replaced")
		in.Limits = limits(contentLimits(cancellerCore, 12500))
		b := budgetIn(t, accounted(t, in), cancellerCore)
		// The canceller is not played in a simulated mode, so its budget holds nothing but the
		// one cancel's calls, which the policy does not bound.
		if b.Verdict != VerdictIncomplete || b.RawRequests != 0 || b.BoundedUnits != 0 || !missing(b, "holds no bound of its act's calls, so the calls of 1 cancels") {
			t.Fatalf("the canceller's budget is %+v", b)
		}
	})

	// A policy that names no canceller caller, or names one the background manifest does not
	// hold, declares no budget for the webhook canceller's calls, so the run's two cancels charge
	// none. The run's budgets are the two its inputs declare: acme/widgets' core, of 3 traced reads
	// of a unit at 10:00, 10:01 and 10:02 of day 2, busiest in [10:00, 11:00), and the
	// controller's, of its fixed caller's 5 requests at 10:30, busiest in [10:30, 11:30). Neither
	// holds a bound or a cancellation call of #7310's 16 + 12, and each is incomplete, its primary
	// comparison too, naming the canceller's calls of the 2 cancels as all it lacks; no budget of an
	// installation the inputs do not declare appears.
	for _, row := range []struct {
		name   string
		caller *string
		says   string
	}{
		{"names no canceller caller", nil, "the cancellation policy names no canceller_caller"},
		{"names a canceller caller the background manifest does not hold", new("dispatch-webhook-canceller"),
			"the cancellation policy's canceller_caller dispatch-webhook-canceller is no caller of the background manifest"},
	} {
		t.Run("webhook cancels whose policy "+row.name+" leave every budget incomplete and charge none", func(t *testing.T) {
			in := recordedLoad()
			in.Mode = modeSimulatedHistorical
			in.Contributions = []TraceContribution{played("reads", rest(widgetsCore), every(day(2, "10:00:00"), 3, minute)...)}
			in.Background = backgroundOf(callerOf("controller-polls", controllerCore, RelationFixed, event(day(2, "10:30:00"), 5, false)))
			in.Cancellation = webhookPolicy(row.caller)
			in.Cancels = cancels("group_replaced", "group_removed")
			in.Limits = limits(contentLimits(widgetsCore, 1000), contentLimits(controllerCore, 1000))
			a := accounted(t, in)
			var keys []BudgetKey
			for _, b := range a.Budgets {
				keys = append(keys, b.Budget)
			}
			if want := []BudgetKey{widgetsCore, controllerCore}; !reflect.DeepEqual(keys, want) {
				t.Fatalf("the run's budgets are %v, want only the declared %v", keys, want)
			}
			for _, want := range []struct {
				k     BudgetKey
				units int64
				start time.Time
			}{{widgetsCore, 3, day(2, "10:00:00")}, {controllerCore, 5, day(2, "10:30:00")}} {
				b := budgetIn(t, a, want.k)
				peakIs(t, want.k.String()+"'s busiest hour", b.RollingPeak, want.start, hour, want.units)
				if b.RawRequests != want.units || b.ChargedRESTUnits != want.units || b.BoundedUnits != 0 || len(b.Bounded) != 0 || b.CancellationCalls != 0 ||
					b.PrimaryVerdict != VerdictIncomplete || b.Verdict != VerdictIncomplete || len(b.MissingContributions) != 1 {
					t.Fatalf("%s's budget is %+v", want.k, b)
				}
				if m := b.MissingContributions[0]; m.Source != "the webhook canceller's calls" || m.Content || !strings.Contains(m.Reason, row.says) ||
					!strings.Contains(m.Reason, "the calls of 2 cancels") {
					t.Errorf("%s lacks %+v, want the webhook canceller's calls of 2 cancels, since %s", want.k, m, row.says)
				}
			}
		})
	}

	for _, row := range []struct {
		units   int64
		ratio   string
		verdict string
	}{{799, "79.9%", VerdictPass}, {801, "80.1%", VerdictFail}} {
		t.Run(fmt.Sprintf("a budget at %s of its primary limit: %s", row.ratio, row.verdict), func(t *testing.T) {
			in := recordedLoad()
			in.Background = backgroundOf(callerOf("controller", controllerCore, RelationFixed, event(day(1, "10:00:00"), row.units, false)))
			in.Limits = limits(contentLimits(controllerCore, 1000))
			b := budgetIn(t, accounted(t, in), controllerCore)
			if got := b.RollingPeak.Ratio(*b.Limits.PrimaryHourly); b.Verdict != row.verdict || got != row.ratio {
				t.Fatalf("the budget at %d units is %s at %s", b.RollingPeak.Units, b.Verdict, got)
			}
		})
	}

	// A large pull request's hold whose trace made four reads, 63 s apart (the hold's 60 s poll and
	// each read's own time), of two pages each, the second read's second page retried once: nine
	// requests. Under the simulated queue it reads twelve times, a minute apart from 10:00, and each
	// read replays the traced read of its turn (reads 1, 2, 3, 4, 1, …), its pages, its retry where
	// it had it and its charges: 3 reads have the retry, 12 × 2 + 3 = 27 requests, and none plays at
	// its traced offset.
	holdTrace := func(t *testing.T) TraceSet {
		t.Helper()
		var requests []holdRequest
		seq := int64(0)
		for read := range 4 {
			pages := []int{1, 2}
			if read == 1 {
				pages = []int{1, 2, 2}
			}
			for i, page := range pages {
				seq++
				requests = append(requests, holdRequest{seq: seq, offset: 10*time.Second + time.Duration(read)*63*time.Second + time.Duration(i)*time.Second,
					route: fmt.Sprintf("/repos/acme/widgets/actions/runs/{run_id}/jobs?filter=latest&per_page=30&page=%d", page), key: "hold"})
			}
		}
		return holdTraceSet(t, largePRWorkflow, ".github/workflows/large-pr-lanes.yaml", []recordedStep{{"Read the run", 0, 10}, {"Hold", 10, 400}}, requests)
	}
	hold := func(listed int) TracedInstance {
		start := day(1, "09:59:50")
		inst := TracedInstance{Instance: "copy-1/ci-ok", Repository: widgetsRepo, RunID: 9001, RunAttempt: 1, JobID: 91001, Start: start}
		w := ModeledWait{Reason: ".github/workflows/large-pr-lanes.yaml#ci-ok#Hold", Start: day(1, "10:00:00"), End: new(day(1, "10:11:00"))}
		for _, at := range every(day(1, "10:00:00"), 12, minute) {
			w.Reads = append(w.Reads, WaitRead{At: at, Listed: listed})
		}
		inst.Waits = []ModeledWait{w}
		return inst
	}
	t.Run("a large pull request's hold replays the traced read of its turn at each of its twelve reads", func(t *testing.T) {
		set := holdTrace(t)
		contributions, err := set.Place(modeSimulatedHistorical, []TracedInstance{hold(40)})
		if err != nil {
			t.Fatal(err)
		}
		c := contributions[0]
		retries := 0
		for _, p := range c.Requests {
			if p.RequestSeq == 5 {
				retries++
			}
			if p.Part != PartStateDriven || p.At.Sub(day(1, "10:00:00"))%time.Minute > 2*time.Second {
				t.Fatalf("request %d plays at %s in the %s part, not inside a modeled read", p.RequestSeq, stamp(p.At), p.Part)
			}
		}
		if c.Status != ContributionComplete || len(c.Requests) != 27 || retries != 3 || len(c.Bounds) != 0 {
			t.Fatalf("the hold contributes %d requests, %d retries, %d bounds: %+v", len(c.Requests), retries, len(c.Bounds), c)
		}
		in := recordedLoad()
		in.Mode, in.Contributions, in.Limits = modeSimulatedHistorical, contributions, limits(contentLimits(widgetsCore, 1000))
		if b := budgetIn(t, accounted(t, in), widgetsCore); b.RawRequests != 27 || b.ChargedRESTUnits != 27 || b.BoundedUnits != 0 {
			t.Fatalf("the hold's budget is %+v", b)
		}
	})
	t.Run("the same hold over a run listing 95 jobs bounds two pages beyond the traced two at each read", func(t *testing.T) {
		set := holdTrace(t)
		contributions, err := set.Place(modeSimulatedHistorical, []TracedInstance{hold(95)})
		if err != nil {
			t.Fatal(err)
		}
		// 95 jobs at 30 a page take 4 pages; the traced reads took at most 2: 2 pages beyond them,
		// times 2 attempts (the retried page's) and a charge of 1, bound 4 units at each of the 12
		// reads, 48, apart from the 27 observed.
		c := contributions[0]
		if len(c.Requests) != 27 || len(c.Bounds) != 12 || c.Bounds[0].Units != 4 || !strings.Contains(c.Bounds[0].Basis, "95 jobs") {
			t.Fatalf("the hold contributes %d requests and the bounds %+v", len(c.Requests), c.Bounds)
		}
		in := recordedLoad()
		in.Mode, in.Contributions, in.Limits = modeSimulatedHistorical, contributions, limits(contentLimits(widgetsCore, 1000))
		if b := budgetIn(t, accounted(t, in), widgetsCore); b.RawRequests != 27 || b.BoundedUnits != 48 || b.RollingPeak.Units != 75 {
			t.Fatalf("the hold's budget is %+v", b)
		}
	})

	t.Run("a ci-ok-hold.sh hold of 20 minutes makes one REST read at its start and none for its polls", func(t *testing.T) {
		set := holdTraceSet(t, ciOkHoldWorkflow, ".github/workflows/ci.yaml", []recordedStep{{"Reach the verdict", 0, 10}, {"Hold", 10, 1210}},
			[]holdRequest{{seq: 1, offset: 10*time.Second + 300*time.Millisecond, key: "hold", route: "/repos/acme/widgets/actions/runs/{run_id}"}})
		inst := TracedInstance{Instance: "copy-1/ci-ok", Repository: widgetsRepo, RunID: 9001, RunAttempt: 1, JobID: 91001, Start: day(1, "09:59:50"),
			Waits: []ModeledWait{{Reason: ".github/workflows/ci.yaml#ci-ok#Hold", Start: day(1, "10:00:00"), End: new(day(1, "10:20:00"))}}}
		contributions, err := set.Place(modeSimulatedHistorical, []TracedInstance{inst})
		if err != nil {
			t.Fatal(err)
		}
		c := contributions[0]
		if len(c.Requests) != 1 || !c.Requests[0].At.Equal(day(1, "10:00:00.3")) || c.Requests[0].Part != PartStateDriven {
			t.Fatalf("the hold contributes %+v, want its one read at 10:00:00.3", c.Requests)
		}
	})
}

// holdRequest is one traced request of a hold job: its sequence, its offset from the job's start,
// its route and its step_key.
type holdRequest struct {
	seq    int64
	offset time.Duration
	route  string
	key    string
}

const largePRWorkflow = `on: pull_request_review
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: Read the run
        run: echo read
      - name: Hold
        id: hold
        run: .github/scripts/large-pr-lanes.sh hold
`

const ciOkHoldWorkflow = `on: merge_group
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: Reach the verdict
        run: echo verdict
      - name: Hold
        id: hold
        run: .github/scripts/ci-ok-hold.sh
`

// holdTraceSet is a trace of acme/widgets' ci-ok job 91001 of run 9001 at proven revision c…,
// whose workflow at path is workflow and whose collected steps are steps, holding requests, each a
// REST read charged a unit: bound through BindTraces, as the strict decoders would answer them.
func holdTraceSet(t *testing.T, workflow, path string, steps []recordedStep, requests []holdRequest) TraceSet {
	t.Helper()
	started := day(1, "09:00:00")
	revision := strings.Repeat("c", 40)
	success, runner := "success", "runner-1"
	job := raw.Job{ID: 91001, Name: "ci-ok", RunID: 9001, Attempt: 1, Started: &started, Status: "completed", Conclusion: &success, RunnerName: &runner}
	for i, s := range steps {
		job.Steps = append(job.Steps, raw.Step{Number: i + 1, Name: s.name, Status: "completed", Conclusion: &success,
			Started: new(started.Add(time.Duration(s.from) * time.Second)), Completed: new(started.Add(time.Duration(s.to) * time.Second))})
	}
	event := "merge_group"
	if path != ".github/workflows/ci.yaml" {
		event = "pull_request_review"
	}
	r := &raw.CapacityRepository{
		TracedRuns: []raw.Run{{ID: 9001, Name: "ci", Event: event, Path: path, HeadSHA: strings.Repeat("a", 40), Attempt: 1, Status: "completed", Conclusion: "success",
			Created: started.Add(-time.Minute), Updated: started.Add(time.Hour)}},
		TracedJobs: map[int64][]raw.Job{9001: {job}},
		Sources:    []raw.SourceFile{{Repository: widgetsRepo, Revision: revision, Path: path, BlobSHA: raw.BlobSHA([]byte(workflow)), Content: new(workflow), Source: "git", ReadAt: started}},
	}
	facts := &selection.Facts{Provenance: []selection.Provenance{{Repository: widgetsRepo, Run: 9001, Attempt: 1, Event: event, Workflow: path, Status: selection.Exact,
		WorkflowRevision: &selection.Revision{Commit: revision, Source: "controlled"}}}}
	in := Inputs{Repositories: map[string]*raw.CapacityRepository{widgetsRepo: r}, Selection: map[string]*selection.Facts{widgetsRepo: facts}}
	trace := TraceJob{EventName: event, JobKey: "ci-ok", Matrix: map[string]any{}, Repository: widgetsRepo, SelectionRule: new(SelectionSourceJob),
		SourceJobInstanceID: "6e5d4c3b-2a19-4f08-9e7d-6c5b4a392817", SourceRunAttempt: 1, SourceRunID: "9001", TraceID: "hold", WorkflowPath: path}
	binding := TraceBinding{Coverage: CoverageComplete, InventoryJobID: new("91001"), InventoryJobStartedAt: &started, Join: JoinUnambiguous, TraceID: "hold",
		Timing: BindingTiming{Bases: []string{"utc_fallback"}, Join: JoinUnambiguous, Reasons: []string{}, Status: TimingComplete}}
	for _, hr := range requests {
		req := rest(widgetsCore)
		req.RequestSeq, req.OffsetNS, req.Route = hr.seq, new(int64(hr.offset)), hr.route
		trace.Requests = append(trace.Requests, req)
		binding.RequestSteps = append(binding.RequestSteps, RequestStep{RequestSeq: hr.seq, StepKey: new(hr.key)})
	}
	set, err := BindTraces(in, TraceManifest{Jobs: []TraceJob{trace}}, "", TraceBindings{Jobs: []TraceBinding{binding}}, "", selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	if bt := set.Traces[0]; bt.Status != TraceBound {
		t.Fatalf("the hold trace is %s: %s", bt.Status, bt.Reason)
	}
	return set
}

// recordedStep is one collected step of a job, from and to its seconds from the job's start.
type recordedStep struct {
	name     string
	from, to int
}

func TestAnUnboundedTraceMakesItsBudgetIncomplete(t *testing.T) {
	t.Parallel()
	// Job 71002's trace (trace-7001-test) is bound ambiguous with its offset null; job 71001's trace
	// places its three requests: one core read, one unknown charge of no resource and one bounded
	// GraphQL query.
	for _, row := range []struct {
		name     string
		manifest []byte
	}{
		{"its selection_rule missing", requestFixture(t, "traces.json")},
		{"its selection_rule unbounded", mutated(t, requestFixture(t, "traces.json"), func(doc map[string]any) {
			member(doc, "jobs", 2)["selection_rule"] = SelectionUnbounded
		})},
	} {
		t.Run(row.name, func(t *testing.T) {
			set, err := readTraceSet(t, widgetsInput(), row.manifest, rebound(t, row.manifest, func(map[string]any) {}), selection.WorkloadHistorical)
			if err != nil {
				t.Fatal(err)
			}
			contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{
				{Instance: "recorded:71001", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 71001, Start: utc("2026-11-23T10:00:00Z")},
				{Instance: "recorded:71002", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 71002, Start: utc("2026-11-23T10:00:05Z")},
			})
			if err != nil {
				t.Fatal(err)
			}
			in := recordedLoad()
			in.Contributions, in.Limits = contributions, limits(limitOf(widgetsCore, 1000, new(int64(80)), new(int64(500))))
			b := budgetIn(t, accounted(t, in), widgetsCore)
			if b.Verdict != VerdictIncomplete || b.RawRequests != 1 || b.ChargedRESTUnits != 1 || !missing(b, "job 71002") {
				t.Fatalf("the budget of job 71002 is %+v, want incomplete naming the job with job 71001's read still counted", b)
			}
		})
	}
}

func TestBackgroundCallersArePlacedByTheirRelation(t *testing.T) {
	t.Parallel()
	partialBudget := BudgetKey{OwnerKind: "app_installation", OwnerID: "300000003", Resource: "core"}
	gap := CoverageGap{Start: day(3, "00:00:00"), End: day(3, "06:00:00"), Reason: "the per-call log rotated"}
	partial := callerOf("rotated-log", partialBudget, RelationFixed, event(day(1, "11:00:00"), 1, false))
	partial.ObservationCoverage = coveredWeek(CoverageInterval{Basis: "per_call_log", Start: weekFrom, End: weekEnd, Status: CoverageStatusPartial, EvidenceRef: weekEvidence,
		Gaps: []CoverageGap{gap}})
	callers := func(content *int64) []BackgroundCaller {
		return []BackgroundCaller{
			callerOf("fixed", controllerCore, RelationFixed, event(day(1, "10:00:00"), 1, false), event(day(1, "10:30:00"), 1, false), event(day(1, "13:00:00"), 1, true)),
			callerOf("arrival", controllerCore, RelationArrivalDriven, event(day(1, "10:10:00"), 1, false)),
			boundedOf("bounded", controllerCore, day(1, "10:15:00"), day(1, "14:00:00"), 10, content, event(day(1, "10:20:00"), 1, false)),
			callerOf("unknown", controllerCore, RelationUnknown, event(day(1, "10:40:00"), 1, false)),
			partial,
		}
	}
	lim := limits(limitOf(controllerCore, 1000, new(int64(80)), new(int64(500))), limitOf(partialBudget, 1000, new(int64(80)), new(int64(500))),
		limitOf(readerCore, 12000, nil, nil))

	// At recorded load every caller plays its events at their instants and no bound is placed: 6
	// requests, 5 of them from 10:00 to 10:40; the unknown caller leaves the budget incomplete, and
	// the partial caller's budget is incomplete naming its gap. The content count changes nothing.
	for _, mode := range []string{modeRecordedSchedule, modeSimulatedHistorical, modeCandidate} {
		t.Run("at recorded load in "+mode, func(t *testing.T) {
			var first BudgetAccounting
			for i, content := range []*int64{new(int64(2)), new(int64(0)), nil} {
				in := recordedLoad()
				in.Mode, in.Target = mode, TargetLoad(mode, false)
				in.Background, in.Limits = backgroundOf(callers(content)...), lim
				a := accounted(t, in)
				b := budgetIn(t, a, controllerCore)
				peakIs(t, "the busiest hour", b.RollingPeak, day(1, "10:00:00"), time.Hour, 5)
				if b.RawRequests != 6 || b.BoundedUnits != 0 || b.Verdict != VerdictIncomplete || !missing(b, "background caller unknown") || missing(b, "arrival_mapping") {
					t.Fatalf("the budget is %+v", b)
				}
				if i == 0 {
					first = b
				} else if b.RawRequests != first.RawRequests || b.RollingPeak != first.RollingPeak || b.ContentMinutePeak != first.ContentMinutePeak || b.ContentHourPeak != first.ContentHourPeak {
					t.Fatalf("a change of the target content count changed the recorded load: %+v, then %+v", first, b)
				}
				p := budgetIn(t, a, partialBudget)
				if p.Verdict != VerdictIncomplete || p.RawRequests != 1 || !missing(p, "missing ["+stamp(gap.Start)+", "+stamp(gap.End)+"): the per-call log rotated") {
					t.Fatalf("the partial caller's budget is %+v", p)
				}
				if len(a.Reader) != 0 {
					t.Fatalf("a recorded-load run read the reader windows %+v", a.Reader)
				}
			}
		})
	}

	// At target load the fixed caller plays its events, the arrival-driven caller with no
	// arrival_mapping is not placed and is named, the unknown caller is not placed and leaves the
	// budget incomplete, and the bound is placed where it raises the peak most: beside the fixed
	// reads of 10:00 and 10:30, 2 + 10 = 12, never 12 + 2. Its 2 content units are placed apart,
	// beside the fixed post at 13:00: the busiest content minute is [13:00, 13:01), 1 + 2 = 3, where
	// the primary placement would give 2. No caller of the budget is modeled.
	for _, row := range []struct {
		name          string
		content       *int64
		contentMinute int64
		contentV      string
	}{
		{"a content count of 2", new(int64(2)), 3, VerdictIncomplete},
		{"an explicit zero", new(int64(0)), 1, VerdictIncomplete},
		{"a null count", nil, 1, VerdictIncomplete},
	} {
		t.Run("at target load with "+row.name, func(t *testing.T) {
			in := targetLoad()
			in.Background, in.Limits = backgroundOf(append(readerWindows(), callers(row.content)...)...), lim
			b := budgetIn(t, accounted(t, in), controllerCore)
			peakIs(t, "the busiest hour", b.RollingPeak, day(1, "10:00:00"), time.Hour, 12)
			peakIs(t, "the busiest content minute", b.ContentMinutePeak, day(1, "13:00:00"), time.Minute, row.contentMinute)
			if b.RawRequests != 3 || b.BoundedUnits != 10 || b.Verdict != VerdictIncomplete || !slices.ContainsFunc(b.MissingContributions, func(m MissingContribution) bool {
				return m.Source == "background caller arrival" && strings.Contains(m.Reason, "no arrival_mapping")
			}) || !missing(b, "load_relation is unknown") || (row.content == nil) != missing(b, "content_creating_units is not known") {
				t.Fatalf("the budget is %+v", b)
			}
			if b.ModeledCallers == nil || len(b.ModeledCallers) != 0 || b.RollingPeakWithoutModeled != nil || b.ResetWindowPeaksWithoutModeled != nil {
				t.Fatalf("a budget with no modeled caller lists %v, without them %v and %v", b.ModeledCallers, b.RollingPeakWithoutModeled, b.ResetWindowPeaksWithoutModeled)
			}
		})
	}

	t.Run("at target load with the arrival-driven and unknown callers away, the bound passes or fails by its content", func(t *testing.T) {
		for _, row := range []struct {
			content *int64
			verdict string
		}{{new(int64(2)), VerdictPass}, {new(int64(0)), VerdictPass}, {nil, VerdictIncomplete}} {
			in := targetLoad()
			cs := callers(row.content)
			in.Background, in.Limits = backgroundOf(append(readerWindows(), cs[0], cs[2])...), lim
			if b := budgetIn(t, accounted(t, in), controllerCore); b.Verdict != row.verdict || b.PrimaryVerdict != VerdictPass || b.RollingPeak.Units != 12 {
				t.Fatalf("with the content count %v the budget is %+v", row.content, b)
			}
		}
	})

	// An open_copy_per_hour caller of its own budget, at per_unit (in millionths) over a window of
	// 600 s, beside a fixed caller's 5 reads at 10:05 of day 1.
	modeledBudget := BudgetKey{OwnerKind: "app_installation", OwnerID: "400000004", Resource: "core"}
	openCopies := func(id string, perUnit int64) BackgroundCaller {
		c := callerOf(id, modeledBudget, RelationArrivalDriven)
		c.ArrivalMapping = &ArrivalMapping{Unit: UnitOpenCopyPerHour, WindowSeconds: 600, PerUnit: perUnit, ContentCreatingPerUnit: new(int64(0)),
			Basis: "the busiest run of observation windows", EvidenceRef: weekEvidence}
		return c
	}
	modeled := func(population Population, callers ...BackgroundCaller) (Accounting, BudgetAccounting) {
		in := targetLoad()
		in.Background = backgroundOf(append(readerWindows(), callers...)...)
		in.Limits, in.Population = limits(limitOf(modeledBudget, 1000, new(int64(80)), new(int64(500))), limitOf(readerCore, 12000, nil, nil)), population
		a := accounted(t, in)
		return a, budgetIn(t, a, modeledBudget)
	}
	// Two recorded sources under m 11: #1's one copy open 10:00 to 10:30 of day 1, #2's longest
	// copy open 10:00 to 11:00 and a shorter one 10:00 to 10:20, which the longest copy of its
	// source covers.
	week := Population{Multiplicity: 11, Copies: []PopulationCopy{
		{Source: "acme/widgets#1", ReadyAt: day(1, "10:00:00"), End: day(1, "10:30:00")},
		{Source: "acme/widgets#2", ReadyAt: day(1, "10:00:00"), End: day(1, "11:00:00")},
		{Source: "acme/widgets#2", ReadyAt: day(1, "10:00:00"), End: day(1, "10:20:00")},
	}}
	reads := callerOf("reads", modeledBudget, RelationFixed, event(day(1, "10:05:00"), 5, false))
	envelope := "each open copy makes calls at no more than per_unit per hour of its open time at every moment it is open, whatever its age, identity or lifetime"

	t.Run("at target load an open_copy_per_hour caller adds per_unit × m × the longest open hours of each source", func(t *testing.T) {
		a, b := modeled(week, openCopies("copies", 2_000_000), reads)
		// Every hour starting from 09:50 to 10:10 widens by 10 minutes to hold #1's half hour and
		// #2's hour whole: 2 × 11 × (0.5 + 1) = 33, and the hour from 09:50 also holds the 5 reads
		// of 10:05: 38, of which 5 are observed. Without the modeled caller the busiest hour is the
		// 5 reads alone, lower.
		if b.RollingPeak.Total().Cmp(big.NewRat(38, 1)) != 0 || b.RollingPeak.Units != 5 || !b.RollingPeak.Start.Equal(day(1, "09:50:00")) {
			t.Fatalf("the busiest hour is %s from %s (%d observed), want 38 from 09:50", b.RollingPeak.UnitsText(), stamp(b.RollingPeak.Start), b.RollingPeak.Units)
		}
		without := b.RollingPeakWithoutModeled
		if without == nil || without.Total().Cmp(big.NewRat(5, 1)) != 0 || !without.Start.Equal(day(1, "10:05:00")) || len(b.ResetWindowPeaksWithoutModeled) != 1 ||
			b.ResetWindowPeaksWithoutModeled[0].Total().Cmp(big.NewRat(5, 1)) != 0 {
			t.Fatalf("without the modeled caller the busiest hour is %+v and the reset windows %+v, want 5 from 10:05", without, b.ResetWindowPeaksWithoutModeled)
		}
		if !slices.Equal(b.ModeledCallers, []string{"copies"}) || b.Verdict != VerdictPass {
			t.Fatalf("the budget lists the modeled callers %v and is %s (%+v)", b.ModeledCallers, b.Verdict, b.MissingContributions)
		}
		if want := []ModeEntry{{CallerID: "copies", Budget: modeledBudget, Statement: envelope, Measured: false}}; !reflect.DeepEqual(a.Modeled, want) {
			t.Fatalf("the mode report's entries are %+v, want the envelope as a model, not measured: %+v", a.Modeled, want)
		}
	})

	t.Run("at target load a carry-in copy counts from simulation_from", func(t *testing.T) {
		// A copy of the opening snapshot, ready at 23:00 of the day before the span and open to 00:20
		// of day 1, is open from the span's start: 20 minutes, 2 × 11 × 1/3 = 22/3, not the 88/3 of
		// its 80 minutes from its ready second.
		carried := Population{Multiplicity: 11, Copies: []PopulationCopy{{Source: "acme/widgets#3", ReadyAt: day(0, "23:00:00"), End: day(1, "00:20:00")}}}
		if _, b := modeled(carried, openCopies("copies", 2_000_000)); b.RollingPeak.Total().Cmp(big.NewRat(22, 3)) != 0 {
			t.Fatalf("the carry-in copy counts %s, want 22/3", b.RollingPeak.UnitsText())
		}
	})

	t.Run("at target load a per_unit of 0.000000 gives equal peaks with and without the modeled caller", func(t *testing.T) {
		_, b := modeled(week, openCopies("copies", 0), reads)
		if b.RollingPeakWithoutModeled == nil || !reflect.DeepEqual(b.RollingPeak, *b.RollingPeakWithoutModeled) || b.RollingPeak.Units != 5 ||
			!slices.Equal(b.ModeledCallers, []string{"copies"}) {
			t.Fatalf("the busiest hour is %+v, without the modeled caller %+v, the modeled callers %v", b.RollingPeak, b.RollingPeakWithoutModeled, b.ModeledCallers)
		}
	})

	t.Run("at target load the burst copy that closes after one second counts 1/36 of a call", func(t *testing.T) {
		// per_unit 100 under m 1 and w 600: a copy open one second of day 2 counts 100 × 1 × 1/3600 h
		// in every widened hour that holds it, 1/36 of a call, though such a copy may have made its
		// 100 calls in that second: the count rests on the model, which the entry states.
		burst := Population{Multiplicity: 1, Copies: []PopulationCopy{{Source: "acme/widgets#4", ReadyAt: day(2, "12:00:00"), End: day(2, "12:00:01")}}}
		a, b := modeled(burst, openCopies("burst", 100_000_000))
		if b.RollingPeak.Total().Cmp(big.NewRat(1, 36)) != 0 || !slices.Equal(b.ModeledCallers, []string{"burst"}) {
			t.Fatalf("the burst counts %s, modeled callers %v", b.RollingPeak.UnitsText(), b.ModeledCallers)
		}
		if want := []ModeEntry{{CallerID: "burst", Budget: modeledBudget, Statement: envelope, Measured: false}}; !reflect.DeepEqual(a.Modeled, want) {
			t.Fatalf("the mode report's entries are %+v, want %+v", a.Modeled, want)
		}
	})

	t.Run("at target load a cancellation_policy caller adds nothing, and one the policy does not name is missing", func(t *testing.T) {
		policyCalls := callerOf("policy-calls", modeledBudget, RelationArrivalDriven, event(day(1, "10:05:00"), 7, false))
		policyCalls.ArrivalMapping = &ArrivalMapping{Unit: UnitCancellationPolicy, Basis: "the cancellation policy plays its calls", EvidenceRef: weekEvidence}
		in := targetLoad()
		in.Background = backgroundOf(append(readerWindows(), policyCalls, reads)...)
		in.Limits = limits(limitOf(modeledBudget, 1000, new(int64(80)), new(int64(500))), limitOf(readerCore, 12000, nil, nil))
		in.Cancellation = CancellationPolicy{CancellerCaller: new("policy-calls")}
		named := budgetIn(t, accounted(t, in), modeledBudget)
		in.Cancellation = CancellationPolicy{}
		unnamed := budgetIn(t, accounted(t, in), modeledBudget)
		if named.RawRequests != 5 || named.Verdict != VerdictPass || len(named.ModeledCallers) != 0 {
			t.Fatalf("with the policy naming it the budget is %+v", named)
		}
		if unnamed.RawRequests != 5 || unnamed.Verdict != VerdictIncomplete || !slices.ContainsFunc(unnamed.MissingContributions, func(m MissingContribution) bool {
			return m.Source == "background caller policy-calls" && strings.Contains(m.Reason, "does not name it")
		}) {
			t.Fatalf("with no policy naming it the budget is %+v", unnamed)
		}
	})
}

func TestTheReaderAppBudgetCombinesItsReads(t *testing.T) {
	t.Parallel()
	week := func(changes ...func([]BackgroundCaller) []BackgroundCaller) BackgroundManifest {
		callers := []BackgroundCaller{
			readerWindow(ReaderReadingPrefix, readerCore, day(1, "00:00:00"), day(1, "02:00:00"), 6000),
			readerWindow(ReaderReadingPrefix, readerCore, day(1, "08:00:00"), day(1, "10:00:00"), 6000),
			readerWindow(ReaderReadingPrefix, readerCore, day(7, "16:00:00"), day(7, "18:00:00"), 6000),
			readerWindow(ReaderResultsPrefix, readerCore, day(1, "00:30:00"), day(1, "01:30:00"), 1000),
		}
		for _, change := range changes {
			callers = change(callers)
		}
		return backgroundOf(callers...)
	}
	lim := limits(limitOf(readerCore, 12000, nil, nil), limitOf(readerGraphQL, 5000, nil, nil), limitOf(widgetsCore, 1000, new(int64(80)), new(int64(500))))
	target := func(m BackgroundManifest) AccountingInputs {
		in := targetLoad()
		in.Background, in.Limits, in.ReaderInstallation = m, lim, readerCore.OwnerID
		return in
	}

	t.Run("the week's windows: a busiest hour of 7,000, totals and the last completion, in the report", func(t *testing.T) {
		a := accounted(t, target(week()))
		b := budgetIn(t, a, readerCore)
		// The first reading window and the result window meet in [00:00, 01:00) of day 1: 6,000 and
		// 1,000, each placed whole where it raises the hour most, 7,000 of 12,000.
		peakIs(t, "the reader's busiest hour", b.RollingPeak, day(1, "00:00:00"), time.Hour, 7000)
		if b.Verdict != VerdictPass || b.RollingPeak.Ratio(12000) != "58.3%" {
			t.Fatalf("the reader budget is %+v", b)
		}
		r := BuildReaderReport(a)
		want := []ReaderReads{{PlacedReads: 18000, Prefix: ReaderReadingPrefix, RateResource: "core", Windows: 3},
			{PlacedReads: 1000, Prefix: ReaderResultsPrefix, RateResource: "core", Windows: 1}}
		if r == nil || !slices.Equal(r.Reads, want) || r.LastCompletion == nil || !r.LastCompletion.Equal(day(7, "18:00:00")) || len(r.Resources) != 1 ||
			r.Resources[0].RollingPeak.UnitsOrBound != 7000 || *r.Resources[0].Ratio != "58.3%" || r.Resources[0].Verdict != VerdictPass {
			t.Fatalf("the reader report is %+v", r)
		}
		path := filepath.Join(t.TempDir(), "reader-report.json")
		digest, err := WriteReaderReport(path, *r)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var back ReaderReport
		if err := json.Unmarshal(data, &back); err != nil || digest != sha256Hex(data) || !bytes.Contains(data, []byte(`"last_completion": "2026-11-29T18:00:00Z"`)) ||
			!bytes.Contains(data, []byte(`"ratio": "58.3%"`)) || back.SchemaVersion != 1 {
			t.Fatalf("the reader report's bytes are %s (%v)", data, err)
		}
	})

	t.Run("the first reading window raised to 9,000 gives 10,000 and fails", func(t *testing.T) {
		raised := func(callers []BackgroundCaller) []BackgroundCaller { callers[0].Bound.Value = 9000; return callers }
		b := budgetIn(t, accounted(t, target(week(raised))), readerCore)
		if b.RollingPeak.Units != 10000 || b.RollingPeak.Ratio(12000) != "83.3%" || b.Verdict != VerdictFail {
			t.Fatalf("the reader budget is %+v", b)
		}
	})

	t.Run("a later reading window of 0 does not move the completion", func(t *testing.T) {
		later := func(callers []BackgroundCaller) []BackgroundCaller {
			return append(callers, readerWindow(ReaderReadingPrefix, readerCore, day(7, "20:00:00"), day(7, "22:00:00"), 0))
		}
		if r := BuildReaderReport(accounted(t, target(week(later)))); !r.LastCompletion.Equal(day(7, "18:00:00")) {
			t.Fatalf("the last completion is %s", r.LastCompletion)
		}
	})

	for _, row := range []struct {
		name   string
		change func([]BackgroundCaller) []BackgroundCaller
		says   string
	}{
		{"a window over [day 7 23:00, day 8 01:00)", func(c []BackgroundCaller) []BackgroundCaller {
			return append(c, readerWindow(ReaderReadingPrefix, readerCore, day(7, "23:00:00"), day(8, "01:00:00"), 100))
		}, "outside the cohort week"},
		{"a window over [day 0 23:00, day 1 01:00)", func(c []BackgroundCaller) []BackgroundCaller {
			return append(c, readerWindow(ReaderReadingPrefix, readerCore, day(0, "23:00:00"), day(1, "01:00:00"), 100))
		}, "outside the cohort week"},
		{"no reader-app/results/ caller", func(c []BackgroundCaller) []BackgroundCaller { return c[:3] }, "no reader-app/results/ caller"},
		{"no reader-app/reading/ caller", func(c []BackgroundCaller) []BackgroundCaller { return c[3:] }, "no reader-app/reading/ caller"},
		{"a reading window under another budget_owner_id", func(c []BackgroundCaller) []BackgroundCaller {
			c[1].BudgetOwnerID = "100000009"
			return c
		}, "the reader App is one installation"},
		{"a caller id whose suffix is not its interval's start", func(c []BackgroundCaller) []BackgroundCaller {
			c[1].CallerID = ReaderReadingPrefix + "2026-11-23T08:30:00Z"
			return c
		}, "not a UTC RFC 3339 time equal to its interval's start"},
	} {
		t.Run("at target load, refused: "+row.name, func(t *testing.T) {
			if _, err := Account(target(week(row.change))); err == nil || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("accepted it, or refused it without saying %q (%v)", row.says, err)
			}
		})
	}

	t.Run("a window under another installation than the bindings' reader identity is refused", func(t *testing.T) {
		in := target(week())
		in.ReaderInstallation = "100000009"
		if _, err := Account(in); err == nil || !strings.Contains(err.Error(), "reader identity") {
			t.Fatalf("accepted it (%v)", err)
		}
	})

	t.Run("a reading window of the graphql resource is accounted in that resource's own budget", func(t *testing.T) {
		graphql := func(c []BackgroundCaller) []BackgroundCaller {
			return append(c, readerWindow(ReaderReadingPrefix, readerGraphQL, day(2, "00:00:00"), day(2, "01:00:00"), 3000))
		}
		a := accounted(t, target(week(graphql)))
		if g, c := budgetIn(t, a, readerGraphQL), budgetIn(t, a, readerCore); g.RollingPeak.Units != 3000 || g.Verdict != VerdictPass || c.RollingPeak.Units != 7000 {
			t.Fatalf("the reader's GraphQL budget is %+v and its core budget %+v", g, c)
		}
	})

	t.Run("removing the explicit zero content count leaves the reader budget incomplete, not a false pass", func(t *testing.T) {
		unknown := func(c []BackgroundCaller) []BackgroundCaller { c[0].ContentCreatingUnits = nil; return c }
		if b := budgetIn(t, accounted(t, target(week(unknown))), readerCore); b.Verdict != VerdictIncomplete || b.PrimaryVerdict != VerdictPass || b.RollingPeak.Units != 7000 {
			t.Fatalf("the reader budget is %+v", b)
		}
	})

	// At target load a request of the result reading's workflow charged to the reader installation
	// counts only through a result window: one inside [00:30, 01:30) adds nothing beside the
	// window's bound, and one at 05:00, which no result window covers, leaves the budget incomplete.
	t.Run("a traced request charged to the reader installation is counted only through a result window", func(t *testing.T) {
		in := target(week())
		in.Contributions = []TraceContribution{played("results-reader", rest(readerCore), day(1, "00:45:00"))}
		if b := budgetIn(t, accounted(t, in), readerCore); b.RawRequests != 0 || b.RollingPeak.Units != 7000 || b.Verdict != VerdictPass {
			t.Fatalf("the covered read gives the reader budget %+v", b)
		}
		in.Contributions = []TraceContribution{played("results-reader", rest(readerCore), day(1, "05:00:00"))}
		if b := budgetIn(t, accounted(t, in), readerCore); b.Verdict != VerdictIncomplete || !missing(b, "none covers it") {
			t.Fatalf("the uncovered read gives the reader budget %+v", b)
		}
	})

	// At recorded load the windows take no part and no reader budget comes from them, and a traced
	// request charged to the reader installation is counted once from its trace; a recorded-schedule
	// run whose background holds no reader caller is accepted and gives no reader report.
	for _, mode := range []string{modeRecordedSchedule, modeSimulatedHistorical, modeCandidate} {
		t.Run("at recorded load in "+mode+" the windows take no part", func(t *testing.T) {
			in := recordedLoad()
			in.Mode, in.Background, in.Limits = mode, week(), lim
			in.Contributions = []TraceContribution{played("results-reader", rest(readerCore), day(1, "00:45:00"))}
			a := accounted(t, in)
			if b := budgetIn(t, a, readerCore); b.RawRequests != 1 || b.RollingPeak.Units != 1 || len(a.Reader) != 0 || BuildReaderReport(a) != nil {
				t.Fatalf("the reader budget is %+v, its windows %+v", b, a.Reader)
			}
		})
	}
	t.Run("a recorded-schedule run with no reader caller gives no reader report", func(t *testing.T) {
		in := recordedLoad()
		in.Background, in.Limits = backgroundOf(callerOf("controller", controllerCore, RelationFixed)), lim
		if a := accounted(t, in); BuildReaderReport(a) != nil {
			t.Fatalf("a recorded-schedule run reported reader windows %+v", a.Reader)
		}
	})
}
