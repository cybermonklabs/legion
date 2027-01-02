package activitytimeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	testHostRef = "h"
	minute      = time.Minute
	hourSpan    = time.Hour
)

var (
	day0   = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	window = day0.Add(24 * hourSpan)
)

func at(h, m time.Duration) time.Time { return window.Add(h*hourSpan + m*minute) }

type fixtureInterval struct {
	state    string
	from, to time.Time
}

type fixtureTie struct {
	issue    string
	role     string
	foundBy  string
	periods  []activity.Period
	unproved string
}

type fixtureSession struct {
	id        string
	certified bool
	ties      []fixtureTie
	activity  []time.Time
	intervals []fixtureInterval
}

func belongingFixture() []fixtureSession {
	period := func(from, to time.Time) []activity.Period { return []activity.Period{{From: from, To: to}} }
	ms := time.Millisecond
	return []fixtureSession{
		{id: "stale", certified: true,
			ties:      []fixtureTie{{issue: "DEMO-1", role: "lead", foundBy: "title", periods: period(day0, at(10, 0).Add(ms))}},
			activity:  []time.Time{at(1, 0), at(5, 0)},
			intervals: []fixtureInterval{{"model", day0, at(10, 0)}}},
		{id: "claimer", certified: true,
			ties:      []fixtureTie{{issue: "DEMO-1", role: "worker", foundBy: "claim", periods: period(at(2, 17), at(6, 0))}},
			activity:  []time.Time{at(1, 0), at(3, 0), at(7, 0)},
			intervals: []fixtureInterval{{"tool_work", day0, at(20, 0)}}},
		{id: "mixed", certified: true,
			ties:      []fixtureTie{{issue: "DEMO-2", role: "worker", foundBy: "title", periods: period(at(4, 0), at(14, 0).Add(ms))}},
			activity:  []time.Time{at(4, 1), at(12, 0)},
			intervals: []fixtureInterval{{"model", at(4, 0), at(14, 0)}}},
		{id: "shared", certified: true,
			ties: []fixtureTie{
				{issue: "DEMO-1", role: "lead", foundBy: "title", periods: period(at(1, 0), at(8, 30).Add(ms))},
				{issue: "DEMO-2", role: "reviewer", foundBy: "parent", periods: period(at(1, 0), at(8, 30).Add(ms))},
			},
			activity:  []time.Time{at(1, 5), at(8, 0)},
			intervals: []fixtureInterval{{"model", at(1, 0), at(8, 0)}, {"stalled", at(8, 0), at(8, 30)}}},
		{id: "two-claims", certified: true,
			ties: []fixtureTie{
				{issue: "DEMO-2", role: "worker", foundBy: "claim", periods: period(at(14, 0), at(14, 2))},
				{issue: "DEMO-3", role: "worker", foundBy: "claim", periods: period(at(14, 4), at(14, 6))},
			},
			activity:  []time.Time{at(14, 1), at(14, 5)},
			intervals: []fixtureInterval{{"tool_work", at(13, 0), at(16, 0)}}},
		{id: "waiting",
			ties:     []fixtureTie{{issue: "DEMO-3", role: "worker", foundBy: "title", periods: period(day0, at(2, 0).Add(ms))}},
			activity: []time.Time{at(2, 0)}},
		{id: "silent",
			ties: []fixtureTie{{issue: "DEMO-3", role: "worker", foundBy: "title", periods: period(at(1, 0), at(4, 0).Add(ms))}}},
		{id: "open-claim", certified: true,
			ties:      []fixtureTie{{issue: "DEMO-3", role: "worker", foundBy: "claim", periods: period(at(5, 0), at(12, 0).Add(ms))}},
			activity:  []time.Time{at(3, 0), at(6, 0)},
			intervals: []fixtureInterval{{"tool_work", day0, at(12, 0)}}},
		{id: "folder-claim", certified: true,
			ties:      []fixtureTie{{issue: "DEMO-1", role: "reviewer", foundBy: "claim", periods: period(window, at(9, 0).Add(ms))}},
			activity:  []time.Time{at(0, 30), at(8, 0)},
			intervals: []fixtureInterval{{"model", window, at(9, 0)}}},
		{id: "store-claims", certified: true,
			ties: []fixtureTie{{issue: "DEMO-2", role: "worker", foundBy: "claim", periods: []activity.Period{
				{From: at(2, 0), To: at(4, 0)}, {From: at(6, 0), To: at(9, 0).Add(ms)}}}},
			activity:  []time.Time{at(1, 1), at(2, 1), at(5, 0), at(7, 0)},
			intervals: []fixtureInterval{{"model", at(1, 0), at(9, 0)}}},
	}
}

func storeOf(t *testing.T, fixture []fixtureSession, w activity.Window, cut time.Time) (*fakeStore, *fakeViews) {
	t.Helper()
	st := &fakeStore{}
	views := &fakeViews{}
	var certified []SessionKey
	for _, session := range fixture {
		key := SessionKey{HostRef: testHostRef, SessionID: session.id}
		if session.certified {
			certified = append(certified, key)
		} else {
			views.batches = append(views.batches, SessionBatchRow{HostRef: key.HostRef, SessionID: key.SessionID, Batch: 1})
		}
		for _, tie := range session.ties {
			ended := tie.periods[len(tie.periods)-1].To
			st.ties = append(st.ties, activity.SessionTie{IssueKey: tie.issue, Host: testHostRef, SessionID: session.id,
				WorkerRole: tie.role, FoundBy: tie.foundBy, StartedAt: tie.periods[0].From, EndedAt: &ended,
				Version: 1, Periods: tie.periods, PeriodsUnknown: tie.unproved})
			states := map[string]int64{}
			for _, interval := range session.intervals {
				for _, period := range tie.periods {
					states[interval.state] += overlapMs(interval.from, interval.to, period, w)
				}
			}
			if len(states) == 0 {
				continue
			}
			row := SessionHour{IssueKey: tie.issue, HostRef: testHostRef, SessionID: session.id, HourUTC: w.From,
				TieVersion: 1, PublishedAt: cut.Add(-minute)}
			for _, state := range slices.Sorted(mapsKeys(states)) {
				row.States = append(row.States, StateTime{State: state, Ms: states[state]})
			}
			views.hours = append(views.hours, row)
		}
		for _, point := range session.activity {
			views.minutes = append(views.minutes, SessionMinute{HostRef: testHostRef, SessionID: session.id,
				Minute: point.Truncate(minute), FirstEventAt: point, LastEventAt: point})
		}
	}
	views.certify(certified, w.To)
	return st, views
}

func overlapMs(from, to time.Time, period activity.Period, w activity.Window) int64 {
	start := slices.MaxFunc([]time.Time{from, period.From, w.From}, time.Time.Compare)
	end := slices.MinFunc([]time.Time{to, period.To, w.To}, time.Time.Compare)
	if !end.After(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

func seedIssues(t *testing.T, keys ...string) (*store.Store, model.Viewer) {
	t.Helper()
	database := storetest.Open(t)
	statements := []string{`insert into people (email, member_kind) values ('olga@example.com', 'full');`,
		`insert into projects (key, name, default_assignee, visibility) values ('DEMO', 'Demo', 'olga@example.com', 'private');`}
	for i, key := range keys {
		statements = append(statements, fmt.Sprintf(
			`insert into issues (key, project_key, number, title, created_by, rank) values ('%s', 'DEMO', %d, 'Issue %d', '{"kind":"user","id":"olga@example.com"}', 'U%d');`,
			key, i+1, i+1, i))
	}
	if _, err := database.Pool.Exec(t.Context(), strings.Join(statements, "\n")); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	return database, model.Viewer{Person: "olga@example.com", Sees: []string{"DEMO"}}
}

type wantRow struct {
	key      string
	sessions int
	partial  int
	states   map[string]int64
	buckets  map[int]int
}

// TestTheRowsOfTheBelongingFixtureAnswerTheNumbersOfThePrototype holds the rows reader to
// belonging.test.ts at L529 in both of its windows: each row counts the sessions the store ties
// to its issue, states their time by the classifier's states, counts the sessions the store
// measured only in part, and counts each session once in each bucket of the window in which it
// recorded something inside its periods.
func TestTheRowsOfTheBelongingFixtureAnswerTheNumbersOfThePrototype(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2", "DEMO-3")
	for _, c := range []struct {
		name    string
		window  activity.Window
		buckets int
		rows    []wantRow
	}{
		{name: "day", window: activity.Window{From: window, To: window.Add(24 * hourSpan)}, buckets: 160, rows: []wantRow{
			{key: "DEMO-1", sessions: 4, states: map[string]int64{"model": 93_600_000, "tool_work": 13_380_000, "stalled": 1_800_000},
				buckets: map[int]int{3: 1, 6: 1, 7: 1, 20: 1, 33: 1, 53: 2}},
			{key: "DEMO-2", sessions: 4, states: map[string]int64{"model": 79_200_000, "tool_work": 120_000, "stalled": 1_800_000},
				buckets: map[int]int{7: 1, 13: 1, 26: 1, 46: 1, 53: 1, 80: 1, 93: 1}},
			{key: "DEMO-3", sessions: 4, partial: 2, states: map[string]int64{"tool_work": 25_320_000},
				buckets: map[int]int{13: 1, 40: 1, 93: 1}},
		}},
		{name: "shifted", buckets: 150, window: activity.Window{
			From: time.Date(2026, 12, 21, 0, 37, 13, 0, time.UTC), To: time.Date(2026, 12, 21, 23, 5, 0, 0, time.UTC)}, rows: []wantRow{
			{key: "DEMO-1", sessions: 4, states: map[string]int64{"model": 89_134_000, "tool_work": 13_380_000, "stalled": 1_800_000},
				buckets: map[int]int{2: 1, 3: 1, 15: 1, 29: 1, 49: 2}},
			{key: "DEMO-2", sessions: 4, states: map[string]int64{"model": 79_200_000, "tool_work": 120_000, "stalled": 1_800_000},
				buckets: map[int]int{3: 1, 9: 1, 22: 1, 42: 1, 49: 1, 75: 1, 89: 1}},
			{key: "DEMO-3", sessions: 4, partial: 2, states: map[string]int64{"tool_work": 25_320_000},
				buckets: map[int]int{9: 1, 35: 1, 89: 1}},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cut := c.window.To.Add(minute)
			st, views := storeOf(t, belongingFixture(), c.window, cut)
			read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: c.window,
				By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, cut)
			page, err := Rows(views)(t.Context(), read)
			if err != nil {
				t.Fatalf("read the rows: %v", err)
			}
			if page.Timeline.BucketMs != 540_000 || page.Timeline.Buckets != c.buckets {
				t.Errorf("the bucket: got %d ms and %d buckets, want 540000 ms and %d buckets",
					page.Timeline.BucketMs, page.Timeline.Buckets, c.buckets)
			}
			byKey := map[string]activity.IssueRow{}
			for _, row := range page.Items {
				byKey[row.Key] = row
			}
			for _, want := range c.rows {
				row, held := byKey[want.key]
				if !held {
					t.Fatalf("%s: the page holds no row of it", want.key)
				}
				checkRow(t, want, row)
			}
		})
	}
}

func checkRow(t *testing.T, want wantRow, row activity.IssueRow) {
	t.Helper()
	timeline := row.Timeline
	if timeline.Sessions == nil || *timeline.Sessions != want.sessions {
		t.Errorf("%s sessions: got %v, want %d", want.key, value(timeline.Sessions), want.sessions)
	}
	if timeline.PartialWorkSessions == nil || *timeline.PartialWorkSessions != want.partial {
		t.Errorf("%s partial work sessions: got %v, want %d", want.key, value(timeline.PartialWorkSessions), want.partial)
	}
	if got := timeline.TimeByState; !equalStates(got, want.states) {
		t.Errorf("%s time by state: got %v, want %v", want.key, got, want.states)
	}
	got := map[int]int{}
	for _, bucket := range timeline.Activity {
		got[bucket.Bucket] = bucket.Sessions
	}
	if len(got) != len(want.buckets) {
		t.Errorf("%s activity: got %v, want %v", want.key, got, want.buckets)
	}
	for bucket, sessions := range want.buckets {
		if got[bucket] != sessions {
			t.Errorf("%s activity in bucket %d: got %d, want %d", want.key, bucket, got[bucket], sessions)
		}
	}
}

func equalStates(got, want map[string]int64) bool {
	if len(got) != len(want) {
		return false
	}
	for state, ms := range want {
		if got[state] != ms {
			return false
		}
	}
	return true
}

func value[T any](p *T) any {
	if p == nil {
		return "null"
	}
	return *p
}

// TestTheTotalsCountASharedSessionOnceAndOrderTheRowsByWork holds the page to the totals rule and
// the order: a session tied to two issues of the scope counts once in the totals and in the
// density, each row counts it whole, and the rows come by the work their sessions did, highest
// first, then by key.
func TestTheTotalsCountASharedSessionOnceAndOrderTheRowsByWork(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2", "DEMO-3")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	cut := w.To.Add(minute)
	st, views := storeOf(t, belongingFixture(), w, cut)
	read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, cut)
	page, err := Rows(views)(t.Context(), read)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	keys := make([]string, 0, len(page.Items))
	for _, row := range page.Items {
		keys = append(keys, row.Key)
	}
	if want := []string{"DEMO-1", "DEMO-2", "DEMO-3"}; !slices.Equal(keys, want) {
		t.Errorf("the order of the rows: got %v, want %v", keys, want)
	}
	totals := page.Timeline.Totals
	if totals.Issues != 3 {
		t.Errorf("the issues of the totals: got %d, want 3", totals.Issues)
	}
	if totals.Sessions == nil || *totals.Sessions != 10 {
		t.Errorf("the sessions of the totals: got %v, want 10 (shared and two-claims counted once)", value(totals.Sessions))
	}
	if totals.PartialWorkSessions == nil || *totals.PartialWorkSessions != 2 {
		t.Errorf("the partial sessions of the totals: got %v, want 2", value(totals.PartialWorkSessions))
	}
	density := map[int]int{}
	for _, bucket := range page.Timeline.Density {
		density[bucket.Bucket] = bucket.Sessions
	}
	want := map[int]int{3: 1, 6: 1, 7: 1, 13: 2, 20: 1, 26: 1, 33: 1, 40: 1, 46: 1, 53: 2, 80: 1, 93: 1}
	if len(density) != len(want) {
		t.Errorf("the density: got %v, want %v", density, want)
	}
	for bucket, sessions := range want {
		if density[bucket] != sessions {
			t.Errorf("the density in bucket %d: got %d, want %d", bucket, density[bucket], sessions)
		}
	}
	if page.Timeline.ObservedAt != cut {
		t.Errorf("the cut of the answer: got %v, want %v", page.Timeline.ObservedAt, cut)
	}
	if page.Total == nil || *page.Total != 3 {
		t.Errorf("the total: got %v, want 3", value(page.Total))
	}
}

// TestAPageOfRowsHoldsItsOffsetAndLimit holds the paging rule: the rows of the whole scope are
// ordered first and the page is cut from them, and Total counts every issue of the scope.
func TestAPageOfRowsHoldsItsOffsetAndLimit(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2", "DEMO-3")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 2, Offset: 1}, &fakeStore{}, w.To)
	page, err := Rows(&fakeViews{})(t.Context(), read)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	keys := make([]string, 0, len(page.Items))
	for _, row := range page.Items {
		keys = append(keys, row.Key)
	}
	if want := []string{"DEMO-2", "DEMO-3"}; !slices.Equal(keys, want) {
		t.Errorf("the page: got %v, want %v", keys, want)
	}
	if page.Total == nil || *page.Total != 3 {
		t.Errorf("the total: got %v, want 3", value(page.Total))
	}
	if page.Limit != 2 || page.Offset != 1 {
		t.Errorf("the page's bounds: got limit %d and offset %d, want 2 and 1", page.Limit, page.Offset)
	}
}

// TestEveryStoreFigureIsNullWithItsReasonWhereTheStoreGivesNone holds the claim rule: with no
// telemetry reader, and with a store that fails, each figure that only the store gives is null
// beside the reason, never 0, and the row still names the issue and its state.
func TestEveryStoreFigureIsNullWithItsReasonWhereTheStoreGivesNone(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	request := activity.Request{Project: "DEMO", Window: w, By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}
	for _, c := range []struct {
		name      string
		views     RowViews
		store     activity.Store
		telemetry string
		reason    string
	}{
		{name: "no telemetry reader", telemetry: activity.TelemetryNotConfigured, reason: activity.ReasonNotConfigured},
		{name: "a store that fails", views: &fakeViews{}, store: &fakeStore{fail: errors.New("the store is down")},
			telemetry: activity.TelemetryFailed, reason: activity.ReasonStoreRefused},
	} {
		t.Run(c.name, func(t *testing.T) {
			read := readFor(t, database, viewer, request, c.store, w.To)
			page, err := Rows(c.views)(t.Context(), read)
			if err != nil {
				t.Fatalf("read the rows: %v", err)
			}
			if page.Telemetry.State != c.telemetry {
				t.Errorf("the telemetry: got %q, want %q", page.Telemetry.State, c.telemetry)
			}
			if len(page.Items) != 1 {
				t.Fatalf("the rows: got %d, want 1", len(page.Items))
			}
			row := page.Items[0].Timeline
			if page.Items[0].Key != "DEMO-1" || page.Items[0].State == "" {
				t.Errorf("the row names the issue and its state: got %+v", page.Items[0])
			}
			for name, figure := range map[string]any{"sessions": row.Sessions, "agents": row.Agents,
				"subagents": row.Subagents, "compactions": row.Compactions, "active_ms": row.ActiveMs,
				"time_by_part": row.TimeByPart, "partial_work_sessions": row.PartialWorkSessions} {
				if !isNil(figure) {
					t.Errorf("%s: got %v, want null", name, figure)
				}
			}
			for name, unknown := range map[string]*activity.Unknown{"sessions": row.SessionsUnknown,
				"active_ms": row.ActiveMsUnknown, "time_by_part": row.TimeByPartUnknown,
				"activity": row.ActivityUnknown} {
				if unknown == nil || unknown.Reason != c.reason {
					t.Errorf("%s: got %v, want the reason %q", name, unknown, c.reason)
				}
			}
			if page.Telemetry.State == activity.TelemetryFailed &&
				(page.Telemetry.Note == nil || strings.Contains(*page.Telemetry.Note, "the store is down")) {
				t.Errorf("the note: got %v, want words of its own and none of the store's error", page.Telemetry.Note)
			}
		})
	}
}

func isNil(value any) bool {
	switch typed := value.(type) {
	case *int:
		return typed == nil
	case *int64:
		return typed == nil
	case *activity.TimelineParts:
		return typed == nil
	}
	return false
}

// TestASessionWhosePeriodsTheStoreCannotGiveCountsAndMeasuresNothing holds the rule of a tie with
// no periods: the session counts, and the time, the activity and the compactions of its row are
// null beside the store's own reason, never 0.
func TestASessionWhosePeriodsTheStoreCannotGiveCountsAndMeasuresNothing(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	ended := w.To
	st := &fakeStore{ties: []activity.SessionTie{{IssueKey: "DEMO-1", Host: testHostRef, SessionID: "open",
		WorkerRole: "worker", FoundBy: "title", StartedAt: w.From, EndedAt: &ended, Version: 1,
		PeriodsUnknown: activity.ReasonNoCoveringBuild}}}
	views := (&fakeViews{}).certify([]SessionKey{{HostRef: testHostRef, SessionID: "open"}}, w.To)
	read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, w.To)
	page, err := Rows(views)(t.Context(), read)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	row := page.Items[0].Timeline
	if row.Sessions == nil || *row.Sessions != 1 {
		t.Errorf("the sessions: got %v, want 1", value(row.Sessions))
	}
	for name, unknown := range map[string]*activity.Unknown{"active_ms": row.ActiveMsUnknown,
		"time_by_part": row.TimeByPartUnknown, "activity": row.ActivityUnknown, "compactions": row.CompactionsUnknown} {
		if unknown == nil || unknown.Reason != activity.ReasonMembershipNotProved {
			t.Errorf("%s: got %v, want %q", name, unknown, activity.ReasonMembershipNotProved)
		}
		if unknown != nil && !strings.Contains(unknown.Detail, activity.ReasonNoCoveringBuild) {
			t.Errorf("%s: the detail %q does not name the store's reason", name, unknown.Detail)
		}
	}
	if row.ActiveMs != nil || row.Compactions != nil {
		t.Errorf("a figure the store cannot give is null: got active_ms %v and compactions %v",
			value(row.ActiveMs), value(row.Compactions))
	}
}

// TestAPageTheStoreRefusesForItsSizeIsSplitAndRead holds the read-limit rule: a page of sessions
// the store refuses is split at the store's own midpoint and each half is read, so the rows still
// count every session.
func TestAPageTheStoreRefusesForItsSizeIsSplitAndRead(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	ended := w.To
	st := &fakeStore{limit: 2}
	for _, id := range []string{"a", "b", "c", "d"} {
		st.ties = append(st.ties, activity.SessionTie{IssueKey: "DEMO-1", Host: testHostRef, SessionID: id,
			WorkerRole: "worker", FoundBy: "title", StartedAt: w.From, EndedAt: &ended, Version: 1,
			Periods: []activity.Period{{From: w.From, To: w.To}}})
	}
	var keys []SessionKey
	for _, id := range []string{"a", "b", "c", "d"} {
		keys = append(keys, SessionKey{HostRef: testHostRef, SessionID: id})
	}
	read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, w.To)
	page, err := Rows((&fakeViews{}).certify(keys, w.To))(t.Context(), read)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if row := page.Items[0].Timeline; row.Sessions == nil || *row.Sessions != 4 {
		t.Errorf("the sessions of the split page: got %v, want 4", value(row.Sessions))
	}
	if st.reads < 3 {
		t.Errorf("the reader read the page %d times, want the refused read and both halves", st.reads)
	}
}

// TestTheRowsAnswerOutOfReachWhenTheViewerLosesTheProject holds the recheck rule: a viewer who
// stops reading the project during the read, or whose scope loses an issue the answer was read
// from, gets ErrOutOfReach and no part of the answer.
func TestTheRowsAnswerOutOfReachWhenTheViewerLosesTheProject(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	for name, revoke := range map[string]func(activity.Scope) (activity.Scope, error){
		"the viewer loses the project": func(activity.Scope) (activity.Scope, error) {
			return activity.Scope{}, activity.ErrOutOfReach
		},
		"the scope loses the issue": func(scope activity.Scope) (activity.Scope, error) {
			scope.Issues = nil
			return scope, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
				By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, &fakeStore{}, w.To)
			reads := 0
			read.Recheck = func(ctx context.Context) (activity.Scope, error) {
				reads++
				scope, err := activity.Resolve(ctx, database.Pool, viewer, "DEMO", activity.Selector{})
				if err != nil || reads == 1 {
					return scope, err
				}
				return revoke(scope)
			}
			page, err := Rows(&fakeViews{})(t.Context(), read)
			if !errors.Is(err, activity.ErrOutOfReach) {
				t.Fatalf("got %v, want ErrOutOfReach", err)
			}
			if len(page.Items) != 0 || page.Total != nil || page.Timeline != nil {
				t.Errorf("the refused answer still holds a part of the page: %+v", page)
			}
		})
	}
}

// TestTheRowsAreOrderedByTheirWorkBeforeTheirKeys holds the order to the work, not the keys: an
// issue with more work comes first although its key sorts after.
func TestTheRowsAreOrderedByTheirWorkBeforeTheirKeys(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	ended := w.To
	st := &fakeStore{}
	views := &fakeViews{}
	var keys []SessionKey
	for _, c := range []struct {
		issue, id string
		ms        int64
	}{{"DEMO-1", "small", 60_000}, {"DEMO-2", "large", 120_000}} {
		st.ties = append(st.ties, activity.SessionTie{IssueKey: c.issue, Host: testHostRef, SessionID: c.id,
			WorkerRole: "worker", FoundBy: "title", StartedAt: w.From, EndedAt: &ended, Version: 1,
			Periods: []activity.Period{{From: w.From, To: w.To}}})
		views.hours = append(views.hours, SessionHour{IssueKey: c.issue, HostRef: testHostRef, SessionID: c.id,
			HourUTC: w.From, TieVersion: 1, States: []StateTime{{State: "model", Ms: c.ms}}, PublishedAt: w.From})
		keys = append(keys, SessionKey{HostRef: testHostRef, SessionID: c.id})
	}
	cut := w.To.Add(minute)
	read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, cut)
	page, err := Rows(views.certify(keys, w.To))(t.Context(), read)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	var order []string
	for _, row := range page.Items {
		order = append(order, row.Key)
	}
	if want := []string{"DEMO-2", "DEMO-1"}; !slices.Equal(order, want) {
		t.Errorf("the order of the rows: got %v, want %v", order, want)
	}
}

// TestAnHourTheStorePublishedAfterTheCutCountsNoWork holds the cut rule of the hours: an hour
// the store published at or after the cut adds nothing and makes the session's work partial, and
// time the classifier names no work part of is not a known zero.
func TestAnHourTheStorePublishedAfterTheCutCountsNoWork(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	ended := w.To
	cut := w.To.Add(minute)
	for name, c := range map[string]struct {
		hours   []SessionHour
		work    *int64
		partial int
	}{
		"an hour published after the cut": {hours: []SessionHour{
			{HourUTC: w.From, States: []StateTime{{State: "model", Ms: 60_000}}, PublishedAt: w.From},
			{HourUTC: w.From.Add(hourSpan), States: []StateTime{{State: "model", Ms: 90_000}}, PublishedAt: cut},
		}, work: new(int64(60_000)), partial: 1},
		"time of no work part": {hours: []SessionHour{
			{HourUTC: w.From, States: []StateTime{{State: "unheard_state", Ms: 60_000}}, PublishedAt: w.From},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			st := &fakeStore{ties: []activity.SessionTie{{IssueKey: "DEMO-1", Host: testHostRef, SessionID: "one",
				WorkerRole: "worker", FoundBy: "title", StartedAt: w.From, EndedAt: &ended, Version: 1,
				Periods: []activity.Period{{From: w.From, To: w.To}}}}}
			views := &fakeViews{}
			for _, hour := range c.hours {
				hour.IssueKey, hour.HostRef, hour.SessionID, hour.TieVersion = "DEMO-1", testHostRef, "one", 1
				views.hours = append(views.hours, hour)
			}
			read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
				By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, cut)
			page, err := Rows(views.certify([]SessionKey{{HostRef: testHostRef, SessionID: "one"}}, w.To))(t.Context(), read)
			if err != nil {
				t.Fatalf("read the rows: %v", err)
			}
			row := page.Items[0].Timeline
			if c.work == nil {
				if row.ActiveMs != nil || row.ActiveMsUnknown == nil {
					t.Errorf("the work: got %v beside %v, want null beside a reason", value(row.ActiveMs), row.ActiveMsUnknown)
				}
				return
			}
			if row.ActiveMs == nil || *row.ActiveMs != *c.work {
				t.Errorf("the work: got %v, want %d", value(row.ActiveMs), *c.work)
			}
			if row.PartialWorkSessions == nil || *row.PartialWorkSessions != c.partial {
				t.Errorf("the partial sessions: got %v, want %d", value(row.PartialWorkSessions), c.partial)
			}
		})
	}
}

// TestACompactionOutsideTheTiePeriodsStillCounts holds the compaction count to the window, as the
// prototype's marker query reads it: a compaction of a tied session inside the window counts in
// the row although it falls outside the tie's periods, and adds to no bucket of the session.
func TestACompactionOutsideTheTiePeriodsStillCounts(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1")
	w := activity.Window{From: window, To: window.Add(24 * hourSpan)}
	ended := w.From.Add(2 * hourSpan)
	st := &fakeStore{ties: []activity.SessionTie{{IssueKey: "DEMO-1", Host: testHostRef, SessionID: "one",
		WorkerRole: "worker", FoundBy: "title", StartedAt: w.From, EndedAt: &ended, Version: 1,
		Periods: []activity.Period{{From: w.From, To: ended}}}}}
	views := &fakeViews{compactions: []SessionCompaction{
		{HostRef: testHostRef, SessionID: "one", ID: "inside", At: w.From.Add(hourSpan), Batch: 1},
		{HostRef: testHostRef, SessionID: "one", ID: "outside", At: w.From.Add(5 * hourSpan), Batch: 1},
	}}
	cut := w.To.Add(minute)
	read := readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: w,
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, st, cut)
	page, err := Rows(views.certify([]SessionKey{{HostRef: testHostRef, SessionID: "one"}}, w.To))(t.Context(), read)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	row := page.Items[0].Timeline
	if row.Compactions == nil || *row.Compactions != 2 {
		t.Errorf("the compactions: got %v, want 2", value(row.Compactions))
	}
	var inBuckets int
	for _, bucket := range row.Activity {
		inBuckets += bucket.Compactions
	}
	if inBuckets != 1 {
		t.Errorf("the compactions in buckets: got %d, want 1", inBuckets)
	}
}

// TestAWindowNeverHasMoreBucketsThanTheCap holds the bucket to the prototype's cap of 168: a
// window of exactly 168 minutes has 168 one-minute buckets, and one longer by a nanosecond has
// two-minute buckets, 85 of them, never 169.
func TestAWindowNeverHasMoreBucketsThanTheCap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		span    time.Duration
		ms      int64
		buckets int
	}{
		{"exactly 168 minutes", 168 * time.Minute, 60_000, 168},
		{"168 minutes and a nanosecond", 168*time.Minute + time.Nanosecond, 120_000, 85},
	} {
		w := activity.Window{From: window, To: window.Add(c.span)}
		if got := activity.TimelineBucketMs(w); got != c.ms {
			t.Errorf("%s: the bucket is %d ms, want %d", c.name, got, c.ms)
		}
		if got := bucketCount(w); got != c.buckets {
			t.Errorf("%s: %d buckets, want %d", c.name, got, c.buckets)
		}
		last, held := activity.TimelineBucketOf(w, w.To.Add(-time.Nanosecond))
		if !held || last >= c.buckets {
			t.Errorf("%s: the last instant falls in bucket %d of %d", c.name, last, c.buckets)
		}
	}
}
