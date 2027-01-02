package activityexperiment

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

var (
	day   = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	clock = func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	span  = activity.Window{From: clock(0, 0), To: clock(2, 0)}
)

func oneSession(calls ...activity.ExperimentCall) []activity.ExperimentHour {
	return []activity.ExperimentHour{
		{Host: "h", SessionID: "s", WorkerRole: "implementer", Hour: clock(0, 0),
			Runs:    []activity.ExperimentRun{{State: "model", Start: clock(0, 10), End: clock(0, 40)}},
			Actions: []activity.ExperimentAction{{Class: "git", Start: clock(0, 20), End: clock(0, 30), Begins: true}},
			Calls:   calls},
		{Host: "h", SessionID: "s", WorkerRole: "implementer", Hour: clock(1, 0),
			Runs: []activity.ExperimentRun{{State: "parked", Start: clock(1, 0), End: clock(1, 30)}}},
	}
}

func known(rows []activity.ExperimentHour) source {
	return source{id: "alpha-01", issues: 1, cut: clock(3, 0),
		hours: activity.ExperimentHours{DataFrom: new(clock(0, 0)), DataTo: new(clock(2, 30)), Rows: rows}}
}

func TestAWindowBeforeTheSpanRowsAreCompleteGivesNoStoreFigure(t *testing.T) {
	s := known(oneSession())
	s.hours.DataFrom = new(clock(0, 30))
	n := s.numbers(span)
	if n.Sessions != nil || n.OpenMs != nil || n.Cost.USD != nil || n.Parts.Work != nil || len(n.Roles) != 0 {
		t.Fatalf("numbers %+v, want every store figure null", n)
	}
	want := activity.Unknown{Reason: reasonBeforeSpanData, Detail: "The store holds complete span rows only from 2027-01-01T00:30:00Z."}
	for name, u := range map[string]*activity.Unknown{"sessions": n.SessionsUnknown, "open_ms": n.OpenMsUnknown,
		"usd": n.Cost.USDUnknown, "calls": n.Cost.CallsUnknown, "tools": n.ToolsUnknown, "data_to": n.DataToUnknown} {
		if u == nil || *u != want {
			t.Errorf("%s_unknown %+v, want %+v", name, u, want)
		}
	}
	f := s.figures(span)
	if f.WorkMs != nil || f.WorkMsReason == nil || *f.WorkMsReason != want.Detail {
		t.Errorf("a selection's work %v beside %v, want null beside %q", f.WorkMs, f.WorkMsReason, want.Detail)
	}
	if later := s.numbers(activity.Window{From: clock(0, 30), To: clock(2, 0)}); later.Sessions == nil || later.Sessions.Total != 1 {
		t.Errorf("a window from the time the rows are complete counts %+v sessions, want 1", later.Sessions)
	}
	s.hours.DataFrom = nil
	if u := s.numbers(span).SessionsUnknown; u == nil || u.Reason != reasonNoReadMark {
		t.Errorf("with no time the rows are complete from, sessions_unknown %+v, want %s", u, reasonNoReadMark)
	}
}

func TestNoReadThroughTimeLeavesTheNumbersAndMarksTheComparison(t *testing.T) {
	s := known(oneSession())
	s.hours.DataTo = nil
	n := s.numbers(span)
	if n.DataTo != nil || n.DataToUnknown == nil || n.DataToUnknown.Reason != reasonNoReadMark {
		t.Errorf("data_to %v beside %+v, want null beside %s", n.DataTo, n.DataToUnknown, reasonNoReadMark)
	}
	if n.OpenMs == nil || *n.OpenMs != 3_600_000 || *n.Parts.Work != 1_800_000 || *n.Parts.Waiting != 1_800_000 {
		t.Errorf("open %v work %v waiting %v, want 3600000, 1800000 and 1800000", n.OpenMs, n.Parts.Work, n.Parts.Waiting)
	}
	f := s.figures(span)
	if f.WorkMsReason == nil || *f.WorkMsReason != "The session records come with no time of reading." ||
		f.USDReason == nil || *f.USDReason != "The model calls come with no time of reading." {
		t.Errorf("reasons %v and %v", f.WorkMsReason, f.USDReason)
	}
	if n.ReadShort == nil || n.ReadShort.Reason != reasonReadShort || !strings.Contains(n.ReadShort.Detail, "come with no time of reading") {
		t.Errorf("read_short %+v, want read_short saying the rows come with no time of reading", n.ReadShort)
	}
	s.hours.DataTo = new(span.To)
	if short := s.numbers(span).ReadShort; short != nil {
		t.Errorf("rows read through the window's end give read_short %+v, want none", short)
	}
	s.hours.DataTo = new(clock(1, 0))
	if short := s.numbers(span).ReadShort; short == nil || short.Detail != "The session records and the model calls are read only through 2027-01-01T01:00:00Z." {
		t.Errorf("rows read through 01:00 give read_short %+v", short)
	}
	s.hours.DataTo = new(clock(5, 0))
	if at := s.numbers(span).DataTo; at == nil || !at.Equal(s.cut) {
		t.Errorf("a read-through time after the cut answers %v, want the cut %v", at, s.cut)
	}
}

func TestTheCostSumsWholePicoDollarsAndRoundsOnce(t *testing.T) {
	for _, row := range []struct {
		name   string
		calls  []activity.ExperimentCall
		usd    *float64
		why    string
		reason string
	}{
		{name: "tenths", calls: []activity.ExperimentCall{{USD: 0.1}, {USD: 0.2}}, usd: new(0.3)},
		{name: "half a micro-dollar rounds up", calls: []activity.ExperimentCall{{USD: 0.0000004}, {USD: 0.0000001}}, usd: new(0.000001)},
		{name: "below half rounds down", calls: []activity.ExperimentCall{{USD: 0.0000004}}, usd: new(0.0)},
		{name: "unpriced makes it unknown", calls: []activity.ExperimentCall{{USD: 1.5}, {Unpriced: true}}, why: "no price",
			reason: reasonUnpriced},
		{name: "negative", calls: []activity.ExperimentCall{{USD: 1}, {USD: -0.5}}, why: "negative", reason: reasonCostInvalid},
		{name: "past int64", calls: []activity.ExperimentCall{{USD: 5e6}, {USD: 5e6}}, why: "sum past", reason: reasonCostInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := costOf(row.calls)
			switch {
			case row.usd != nil && (got.usd == nil || *got.usd != *row.usd || got.unknown != nil):
				t.Errorf("usd %v beside %+v, want %v", got.usd, got.unknown, *row.usd)
			case row.usd == nil && (got.usd != nil || got.unknown == nil || got.unknown.Reason != row.reason ||
				!strings.Contains(got.unknown.Detail, row.why)):
				t.Errorf("usd %v beside %+v, want null beside %s naming %q", got.usd, got.unknown, row.reason, row.why)
			}
			if got.calls != len(row.calls) {
				t.Errorf("calls %d, want %d", got.calls, len(row.calls))
			}
		})
	}
	s := known(oneSession(activity.ExperimentCall{At: clock(0, 10), USD: -1}))
	n := s.numbers(span)
	if n.Cost.USD != nil || n.Cost.ModelCalls == nil || *n.Cost.ModelCalls != 1 || n.Roles[0].USD != nil || n.Hours[0].USD != nil {
		t.Errorf("a negative call answers cost %+v, role usd %v, hour usd %v", n.Cost, n.Roles[0].USD, n.Hours[0].USD)
	}
	if f := s.figures(span); f.USD != nil || f.USDReason == nil || !strings.Contains(*f.USDReason, "negative") {
		t.Errorf("a selection's usd %v beside %v, want null beside the cost's reason", f.USD, f.USDReason)
	}
}

func TestTheRowsTheStoreGivesAreCheckedBeforeTheyCount(t *testing.T) {
	rows := oneSession()
	if err := checkRows(rows); err != nil {
		t.Fatalf("the example's rows: %v", err)
	}
	open := append([]activity.ExperimentHour(nil), rows...)
	open[0].Actions = []activity.ExperimentAction{{Class: "bash", Start: clock(0, 50), End: time.UnixMilli(0), Begins: true}}
	if err := checkRows(open); err != nil {
		t.Errorf("a tool call with no end yet is refused: %v", err)
	}
	for name, change := range map[string]func([]activity.ExperimentHour) []activity.ExperimentHour{
		"an hour twice": func(r []activity.ExperimentHour) []activity.ExperimentHour { return append(r, r[0]) },
		"two roles": func(r []activity.ExperimentHour) []activity.ExperimentHour {
			r[1].WorkerRole = "reviewer"
			return r
		},
		"a run past its hour": func(r []activity.ExperimentHour) []activity.ExperimentHour {
			r[0].Runs[0].End = clock(1, 5)
			return r
		},
		"a call in the next hour": func(r []activity.ExperimentHour) []activity.ExperimentHour {
			r[0].Calls = []activity.ExperimentCall{{At: clock(1, 0), USD: 1}}
			return r
		},
	} {
		if err := checkRows(change(oneSession())); err == nil {
			t.Errorf("%s: the rows pass the check", name)
		}
	}
}

func TestARoleShareOfUnknownWorkGivesTheWorkReason(t *testing.T) {
	s := known(oneSession())
	s.unknown = activity.NewUnknown(activity.ReasonStoreRefused, "the store refused the read of the hour rows")
	v := roleShare("implementer")(s.figures(span))
	if v.v != nil || v.reason == nil || *v.reason != "the store refused the read of the hour rows" {
		t.Errorf("role share %v beside %v, want null beside the store's reason", v.v, v.reason)
	}
}
