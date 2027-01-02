package activityhours

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type seeded struct {
	t        *testing.T
	database *store.Store
}

func (s seeded) exec(what, sql string, args ...any) {
	s.t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatalf("seed %s: %v", what, err)
	}
}

var nextIssueNumber atomic.Int64

func (s seeded) issue(project, key, status, createdStatus string) {
	s.t.Helper()
	s.exec("the issue "+key, `insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
		values ($1, $2, $3, 'Title of ' || $1, $4, '{"kind":"user","id":"seed"}'::jsonb, $1, now(), now())`,
		key, project, nextIssueNumber.Add(1), status)
	s.event(key, "issue.created", `{"title": "Title of `+key+`", "status": "`+createdStatus+`"}`, chartAt(0, 0))
}

func (s seeded) event(issue, kind, payload string, at time.Time) {
	s.t.Helper()
	s.exec(kind+" on "+issue, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce(max(seq), 0) + 1, $2, '{"kind":"user","id":"seed"}'::jsonb, $3::jsonb, false, $4
		from events where issue_key = $1`, issue, kind, payload, at)
}

func (s seeded) merged(repo string, number int, issue string, at time.Time) {
	s.t.Helper()
	s.exec("the merged pull request "+repo, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, url,
			event_at, checked_at, attribution_complete, merged_at)
		values ($1, $2, repeat('a', 40), 'merged', $3, 'a pull request', 'https://example.test/pull', $4, $4, true, $4)`,
		repo, number, issue, at)
}

type storeRead struct {
	project string
	window  activity.Window
	claims  []activity.HoursClaim
}

type fakeStore struct {
	rows     []activity.IssueHour
	claimed  []activity.IssueHour
	err      error
	reads    []storeRead
	tooLarge func(window activity.Window) bool
}

func (f *fakeStore) ProjectHours(_ context.Context, scope activity.Scope, window activity.Window,
	claims []activity.HoursClaim) ([]activity.IssueHour, error) {
	f.reads = append(f.reads, storeRead{project: scope.Project, window: window, claims: claims})
	if f.err != nil {
		return nil, f.err
	}
	if f.tooLarge != nil && f.tooLarge(window) {
		return nil, fmt.Errorf("%w: clickhouse answered 500 (exception 396): too many rows", activity.ErrHoursTooLarge)
	}
	var rows []activity.IssueHour
	for _, row := range f.rows {
		if strings.HasPrefix(row.IssueKey, scope.Project+"-") && !row.Hour.Before(window.From.Truncate(time.Hour)) && row.Hour.Before(window.To) {
			rows = append(rows, row)
		}
	}
	for _, claim := range claims {
		for _, row := range f.claimed {
			if row.SessionID != claim.SessionID || row.Hour.Before(window.From.Truncate(time.Hour)) || !row.Hour.Before(window.To) ||
				!claim.From.Before(row.Hour.Add(time.Hour)) || !claim.To.After(row.Hour) {
				continue
			}
			row.IssueKey, row.CoverFrom, row.CoverTo = claim.IssueKey, later(row.Hour, claim.From), earlier(row.Hour.Add(time.Hour), claim.To)
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

var (
	chartNow = time.Date(2027, 1, 2, 10, 30, 0, 0, time.UTC)
	chartAt  = func(h, m int) time.Time { return time.Date(2027, 1, 2, h, m, 0, 0, time.UTC) }
	wrote    = chartAt(10, 20)
)

func known(values ...float64) []*float64 {
	out := make([]*float64, len(values))
	for i := range values {
		out[i] = &values[i]
	}
	return out
}

func hourRow(issue, session, role, agent string, h int, states map[string]int64) activity.IssueHour {
	return activity.IssueHour{IssueKey: issue, SessionID: session, WorkerRole: role, AgentName: agent, Hour: chartAt(h, 0),
		States: states, PublishedAt: wrote, CoverFrom: chartAt(h, 0), CoverTo: chartAt(h+1, 0)}
}

func exampleRows() []activity.IssueHour {
	return []activity.IssueHour{
		hourRow("HRS-1", "s1", "implementer", "", 1, map[string]int64{"model": 3_600_000}),
		hourRow("HRS-1", "s1", "implementer", "", 3, map[string]int64{"model": 1_800_000, "message_wait": 600_000}),
		hourRow("HRS-1", "s1", "implementer", "", 8, map[string]int64{"model": 2_400_000, "tool_work": 1_200_000}),
		hourRow("HRS-1", "s1", "implementer", "", 8, map[string]int64{"model": 2_400_000, "tool_work": 1_200_000}),
		hourRow("HRS-1", "s2", "implementer", "task", 8, map[string]int64{"tool_work": 1_500_000, "unknown_async": 300_000}),
		hourRow("HRS-1", "s3", "reviewer", "", 10, map[string]int64{"model": 450_000, "unknown_tool_kind": 450_000, "stalled": 600_000}),
		hourRow("HRS-3", "s1", "implementer", "", 8, map[string]int64{"model": 2_400_000, "tool_work": 1_200_000}),
		hourRow("HRS-3", "s4", "reviewer", "", 4, map[string]int64{"stalled": 3_600_000, "poll_loop": 1}),
	}
}

func seedExample(t *testing.T) (seeded, activity.Read) {
	t.Helper()
	s := seeded{t: t, database: storetest.Open(t)}
	s.exec("the project", `insert into projects (key, name, default_assignee) values ('HRS', 'HRS', 'nobody@example.test')`)
	s.issue("HRS", "HRS-1", "in_progress", "in_progress")
	s.issue("HRS", "HRS-2", "todo", "todo")
	s.issue("HRS", "HRS-3", "done", "in_progress")
	s.issue("HRS", "HRS-4", "done", "in_progress")
	s.event("HRS-1", "ask.opened", `{}`, chartAt(5, 0))
	s.event("HRS-1", "ask.opened", `{}`, chartAt(1, 0))
	s.event("HRS-3", "issue.updated", `{"changed": ["status"], "status": "done", "title": "Title of HRS-3"}`, chartAt(9, 10))
	s.event("HRS-3", "issue.updated", `{"changed": ["title"], "status": "done", "title": "Title of HRS-3"}`, chartAt(9, 20))
	s.event("HRS-4", "issue.updated", `{"changed": ["status"], "status": "done", "title": "Title of HRS-4"}`, chartAt(1, 0))
	s.merged("Org/Repo", 7, "HRS-1", chartAt(6, 45))
	s.merged("org/other", 8, "HRS-1", chartAt(10, 40))
	viewer := model.Viewer{Person: "reader@example.test", Open: true, Sees: []string{"HRS"}}
	scope := activity.Scope{Project: "HRS", Issues: []string{"HRS-1", "HRS-2", "HRS-3", "HRS-4"}, Visible: []string{"HRS"}, Viewer: viewer}
	return s, activity.Read{
		Request: activity.Request{Project: "HRS", By: activity.ByIssue, View: activity.ViewHours, Limit: 50,
			Window: activity.Window{From: chartAt(2, 15), To: chartAt(12, 0)}},
		Scope:   scope,
		Recheck: func(context.Context) (activity.Scope, error) { return scope, nil },
		DB:      s.database.Pool,
		Now:     chartNow,
	}
}

func TestTheChartAnswersTheExampleScopeWithTheNumbersAHandCountGives(t *testing.T) {
	_, read := seedExample(t)
	fake := &fakeStore{rows: exampleRows()}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if want := []storeRead{{project: "HRS", window: activity.Window{From: chartAt(2, 15), To: chartNow}}}; !reflect.DeepEqual(fake.reads, want) {
		t.Errorf("the store was read %+v, want one read of the project from the window's start to the cut", fake.reads)
	}
	var keys []string
	for _, item := range page.Items {
		keys = append(keys, item.Key)
	}
	if want := []string{"HRS-1", "HRS-3", "HRS-2"}; !reflect.DeepEqual(keys, want) || page.Total == nil || *page.Total != 3 {
		t.Fatalf("rows %v of total %v, want %v: most agent hours first, the issue with no agent data last, and HRS-4 done "+
			"with no hour out", keys, page.Total, want)
	}
	if page.Telemetry.State != activity.TelemetryConfigured || page.Hours == nil {
		t.Fatalf("telemetry %+v and hours %+v", page.Telemetry, page.Hours)
	}
	wantPage := activity.HoursPage{HourMs: 3_600_000, FirstHour: chartAt(2, 0), Count: 9, NowFrom: chartAt(7, 30), Through: new(wrote),
		MissingHours: []time.Time{}, Coverage: activity.CoverageListedSessions,
		Scope: activity.HoursTotals{
			Agents: known(0, 0.5, 0, 0, 0, 0, 1.42, 0, 0.25), WaitingAgents: known(0, 0.17, 0, 0, 0, 0, 0, 0, 0),
			UnknownAgents: known(0, 0, 0, 0, 0, 0, 0.08, 0, 0.25), Peak: new(1.42), AgentHours: new(2.042),
			WaitingHours: new(0.167), UnknownHours: new(0.208), LastWorkAt: new(chartNow),
			Now: &activity.HoursNow{Agents: 3, Roles: []activity.RoleNow{
				{Role: "implementer", Agents: 1, Subagents: 1}, {Role: "reviewer", Agents: 1}}},
			AgentHoursByRole: []activity.RoleHours{{Role: "implementer", AgentHours: 1.917}, {Role: "reviewer", AgentHours: 0.125}},
		}}
	if got := *page.Hours; !reflect.DeepEqual(got, wantPage) {
		t.Errorf("the page's hours\n%s\nwant\n%s", show(got), show(wantPage))
	}
	wantRows := map[string]activity.HoursRow{
		"HRS-1": {Agents: known(0, 0.5, 0, 0, 0, 0, 1.42, 0, 0.25), WaitingAgents: known(0, 0.17, 0, 0, 0, 0, 0, 0, 0),
			UnknownAgents: known(0, 0, 0, 0, 0, 0, 0.08, 0, 0.25), Peak: new(1.42), AgentHours: new(2.042),
			WaitingHours: new(0.167), UnknownHours: new(0.208), LastWorkAt: new(chartNow),
			Now: &activity.HoursNow{Agents: 3, Roles: []activity.RoleNow{
				{Role: "implementer", Agents: 1, Subagents: 1}, {Role: "reviewer", Agents: 1}}},
			Marks: []activity.HoursMark{{Kind: activity.MarkAsk, At: chartAt(5, 0)}, {Kind: activity.MarkMerged, At: chartAt(6, 45)}}},
		"HRS-3": {Agents: known(0, 0, 0, 0, 0, 0, 1, 0, 0), WaitingAgents: known(0, 0, 0, 0, 0, 0, 0, 0, 0),
			UnknownAgents: known(0, 0, 0, 0, 0, 0, 0, 0, 0), Peak: new(1.0), AgentHours: new(1.0), WaitingHours: new(0.0),
			UnknownHours: new(0.0), LastWorkAt: new(chartAt(9, 0)),
			Now:   &activity.HoursNow{Agents: 1, Roles: []activity.RoleNow{{Role: "implementer", Agents: 1}}},
			Marks: []activity.HoursMark{{Kind: activity.MarkClosed, At: chartAt(9, 10)}}},
		"HRS-2": {Unknown: activity.NewUnknown(activity.ReasonNoAgentData, "no agent data"), Marks: []activity.HoursMark{}},
	}
	for _, item := range page.Items {
		if item.Hours == nil || !reflect.DeepEqual(*item.Hours, wantRows[item.Key]) {
			t.Errorf("%s's hours\n%s\nwant\n%s", item.Key, show(item.Hours), show(wantRows[item.Key]))
		}
		if item.Title != "Title of "+item.Key {
			t.Errorf("%s's title is %q", item.Key, item.Title)
		}
	}
	encoded, err := json.Marshal(page.Items[2])
	if err != nil {
		t.Fatal(err)
	}
	var unknownRow struct {
		Hours map[string]any `json:"hours"`
	}
	if err := json.Unmarshal(encoded, &unknownRow); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"agents", "peak", "agent_hours", "last_work_at", "now"} {
		if value, ok := unknownRow.Hours[member]; !ok || value != nil {
			t.Errorf("HRS-2 has no agent data, and its %s is %v (present %v), want null", member, value, ok)
		}
	}
}

func TestTheChartPagesItsRowsAndKeepsTheScopeFigures(t *testing.T) {
	_, read := seedExample(t)
	read.Request.Limit, read.Request.Offset = 1, 1
	page, err := Reader(&fakeStore{rows: exampleRows()})(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Key != "HRS-3" || *page.Total != 3 || *page.Hours.Scope.AgentHours != 2.042 {
		t.Errorf("limit 1 offset 1 answers %d rows, first %+v, total %d, scope agent hours %v; want HRS-3 alone of 3 and the "+
			"whole scope's 2.042", len(page.Items), page.Items, *page.Total, *page.Hours.Scope.AgentHours)
	}
}

func TestTheChartCountsNoSessionWhoseRecentTimeIsAllUnknownOrWaitingAsAtWorkNow(t *testing.T) {
	t.Parallel()
	_, read := seedExample(t)
	rows := append(exampleRows(),
		hourRow("HRS-3", "s5", "reviewer", "", 9, map[string]int64{"unknown_tool_kind": 900_000}),
		hourRow("HRS-3", "s6", "reviewer", "", 9, map[string]int64{"message_wait": 900_000}),
		hourRow("HRS-3", "s7", "tester", "", 9, map[string]int64{"tool_work": 60_000, "unknown_async": 840_000}))
	page, err := Reader(&fakeStore{rows: rows})(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	var hours *activity.HoursRow
	for _, item := range page.Items {
		if item.Key == "HRS-3" {
			hours = item.Hours
		}
	}
	if hours == nil {
		t.Fatalf("no row for HRS-3 in %s", show(page.Items))
	}
	wantNow := activity.HoursNow{Agents: 2, Roles: []activity.RoleNow{{Role: "implementer", Agents: 1}, {Role: "tester", Agents: 1}}}
	if hours.Now == nil || !reflect.DeepEqual(*hours.Now, wantNow) {
		t.Errorf("HRS-3 has %s at work now, want %s: s5's only time in the hour at 09:00 is unknown and s6's is waiting, so "+
			"neither is known to work, and s7 has a minute of work beside its unknown time", show(hours.Now), show(wantNow))
	}
	if page.Hours.Scope.Now == nil || page.Hours.Scope.Now.Agents != 4 {
		t.Errorf("the scope has %s at work now, want 4: s1, s2 and s3 of the example and s7", show(page.Hours.Scope.Now))
	}
	if hours.LastWorkAt == nil || !hours.LastWorkAt.Equal(chartAt(10, 0)) {
		t.Errorf("HRS-3's last work ends at %s, want %s: s7's minute of work in the hour at 09:00", show(hours.LastWorkAt),
			show(chartAt(10, 0)))
	}
	if hours.UnknownAgents[7] == nil || *hours.UnknownAgents[7] != 0.48 || hours.WaitingAgents[7] == nil || *hours.WaitingAgents[7] != 0.25 {
		t.Errorf("HRS-3's hours %s, want 0.48 of unknown time and 0.25 of waiting at 09:00, counted in their own parts", show(hours))
	}
}

func TestTheChartStatesWhyNoAgentFigureIsKnown(t *testing.T) {
	_, read := seedExample(t)
	for _, c := range []struct {
		name      string
		store     activity.HoursStore
		telemetry string
		reason    string
		missing   int
	}{
		{"no store", nil, activity.TelemetryNotConfigured, activity.ReasonNotConfigured, 0},
		{"a refusal", &fakeStore{rows: exampleRows(), err: errors.New("code 241")}, activity.TelemetryFailed, activity.ReasonStoreRefused, 9},
	} {
		page, err := Reader(c.store)(context.Background(), read)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if page.Telemetry.State != c.telemetry || page.Telemetry.Note == nil {
			t.Errorf("%s: telemetry %+v, want %s with a note", c.name, page.Telemetry, c.telemetry)
		}
		if page.Hours.Coverage != activity.CoverageListedSessions {
			t.Errorf("%s: coverage %q, want %q in every answer", c.name, page.Hours.Coverage, activity.CoverageListedSessions)
		}
		scope := page.Hours.Scope
		if scope.Agents != nil || scope.Peak != nil || scope.AgentHours != nil || scope.Now != nil || scope.AgentHoursByRole != nil ||
			scope.Unknown == nil || scope.Unknown.Reason != c.reason {
			t.Errorf("%s: the scope's figures %s, want each null beside %s", c.name, show(scope), c.reason)
		}
		for _, item := range page.Items {
			if h := item.Hours; h.Agents != nil || h.Peak != nil || h.AgentHours != nil || h.Unknown == nil || h.Unknown.Reason != c.reason {
				t.Errorf("%s: %s's figures %s, want each null beside %s", c.name, item.Key, show(h), c.reason)
			}
		}
		if len(page.Items) != 2 || page.Items[0].Key != "HRS-1" || len(page.Items[0].Hours.Marks) != 2 {
			t.Errorf("%s: rows %s, want the open HRS-1 and HRS-2 with HRS-1's two marks", c.name, show(page.Items))
		}
		if page.Total != nil || page.TotalUnknown == nil || page.TotalUnknown.Reason != c.reason {
			t.Errorf("%s: total %v beside %s, want null beside %s: the done HRS-3 had agents in the window and is not listed",
				c.name, show(page.Total), show(page.TotalUnknown), c.reason)
		}
		if len(page.Hours.MissingHours) != c.missing || (c.missing > 0 && !page.Hours.MissingHours[0].Equal(chartAt(2, 0))) {
			t.Errorf("%s: missing hours %v, want %d from %s", c.name, page.Hours.MissingHours, c.missing, chartAt(2, 0))
		}
	}
}

func TestTheChartAnswersOutOfReachWhenTheViewerLosesTheProject(t *testing.T) {
	_, read := seedExample(t)
	read.Recheck = func(context.Context) (activity.Scope, error) { return activity.Scope{}, activity.ErrOutOfReach }
	if _, err := Reader(&fakeStore{rows: exampleRows()})(context.Background(), read); !errors.Is(err, activity.ErrOutOfReach) {
		t.Errorf("a viewer that lost the project during the read gets %v, want ErrOutOfReach", err)
	}
}

func TestTheChartCoversTheWholeHoursTheWindowTouchesUpToTheCut(t *testing.T) {
	for _, c := range []struct {
		name        string
		from, to    time.Time
		now         time.Time
		first       time.Time
		count       int
		lastSpanMs  int64
		nowFromHour int
	}{
		{"a window on the hours before the clock", chartAt(2, 0), chartAt(5, 0), chartNow, chartAt(2, 0), 3, 3_600_000, 0},
		{"a window past the clock", chartAt(2, 59), chartAt(12, 0), chartNow, chartAt(2, 0), 9, 1_800_000, 5},
		{"a window in the future", chartAt(11, 0), chartAt(12, 0), chartNow, chartAt(11, 0), 0, 0, 0},
	} {
		read := activity.Read{Request: activity.Request{Window: activity.Window{From: c.from, To: c.to}}, Now: c.now}
		got := chartOf(read)
		if !got.first.Equal(c.first) || got.count != c.count {
			t.Errorf("%s: first %v count %d, want %v and %d", c.name, got.first, got.count, c.first, c.count)
			continue
		}
		if c.count > 0 && got.spanMs(c.count-1) != c.lastSpanMs {
			t.Errorf("%s: the last hour is divided by %d ms, want %d", c.name, got.spanMs(c.count-1), c.lastSpanMs)
		}
		for index := range c.count {
			if want := index >= c.nowFromHour; got.isNow(index) != want {
				t.Errorf("%s: hour %d counts as now %v, want %v", c.name, index, got.isNow(index), want)
			}
		}
	}
}

func show(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

func TestTheChartReadsTheProjectInPartsOfHoursAndKeepsTheScopesIssues(t *testing.T) {
	_, read := seedExample(t)
	read.Request.Window.From = chartAt(2, 15).Add(-24 * time.Hour)
	read.Scope.Issues = []string{"HRS-1", "HRS-2", "HRS-4"}
	rechecks := 0
	scope := read.Scope
	read.Recheck = func(context.Context) (activity.Scope, error) { rechecks++; return scope, nil }
	fake := &fakeStore{rows: append(exampleRows(), hourRow("HRS-5", "s8", "implementer", "", 9, map[string]int64{"model": 3_600_000}),
		hourRow("OTHER-1", "s9", "implementer", "", 9, map[string]int64{"model": 3_600_000}))}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	want := []storeRead{
		{project: "HRS", window: activity.Window{From: chartAt(2, 0), To: chartNow}},
		{project: "HRS", window: activity.Window{From: read.Request.Window.From, To: chartAt(2, 0)}},
	}
	if !reflect.DeepEqual(fake.reads, want) || rechecks != len(want) {
		t.Errorf("the window %v was read as %+v with %d rechecks, want %+v, a recheck between reads and one before the answer",
			read.Request.Window, fake.reads, rechecks, want)
	}
	for _, item := range page.Items {
		if item.Key == "HRS-3" || item.Key == "HRS-5" || item.Key == "OTHER-1" {
			t.Errorf("the chart lists %s, which is not an issue of the scope", item.Key)
		}
	}
	if got := page.Hours.Scope.AgentHours; got == nil || *got != 3.042 {
		t.Errorf("the scope's agent hours are %s, want 3.042: the 2.042 of the example and the hour at 01:00 the earlier part "+
			"holds, and nothing of HRS-5, an issue the scope does not name", show(got))
	}

	read.Recheck = func(context.Context) (activity.Scope, error) { return activity.Scope{}, activity.ErrOutOfReach }
	fake = &fakeStore{rows: exampleRows()}
	if _, err := Reader(fake)(context.Background(), read); !errors.Is(err, activity.ErrOutOfReach) || len(fake.reads) != 1 {
		t.Errorf("a viewer that lost the project after the first store read gets %v after %d reads, want ErrOutOfReach after 1", err, len(fake.reads))
	}
}

func TestTheChartOfAPrivateProjectSaysSoAndAsksTheStoreNothing(t *testing.T) {
	s, read := seedExample(t)
	s.exec("the project's visibility", `update projects set visibility = 'private' where key = 'HRS'`)
	fake := &fakeStore{rows: exampleRows()}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.reads) != 0 || page.Telemetry.State != activity.TelemetryNotConfigured || page.Hours.Scope.Unknown == nil ||
		page.Hours.Scope.Unknown.Reason != activity.ReasonPrivateProject {
		t.Errorf("a private project's chart read the store %d times and answers telemetry %+v and scope %s, want no read and "+
			"every figure null beside private_project", len(fake.reads), page.Telemetry, show(page.Hours.Scope))
	}
	if page.Hours.Coverage != activity.CoverageListedSessions {
		t.Errorf("a private project's chart has coverage %q, want %q in every answer", page.Hours.Coverage, activity.CoverageListedSessions)
	}
	for _, item := range page.Items {
		if item.Hours.Unknown == nil || item.Hours.Unknown.Reason != activity.ReasonPrivateProject {
			t.Errorf("%s's figures %s, want null beside private_project", item.Key, show(item.Hours))
		}
	}
}

func TestTheChartReadsAPartTheStoreRefusesForItsSizeInHalvesAndNamesAnHourItRefusesAlone(t *testing.T) {
	t.Parallel()
	_, read := seedExample(t)
	rechecks := 0
	scope := read.Scope
	read.Recheck = func(context.Context) (activity.Scope, error) { rechecks++; return scope, nil }
	fake := &fakeStore{rows: exampleRows(), tooLarge: func(window activity.Window) bool {
		from := window.From.Truncate(time.Hour)
		return window.To.Sub(from) > 2*time.Hour || from.Equal(chartAt(8, 0))
	}}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	part := func(from, to time.Time) storeRead {
		return storeRead{project: "HRS", window: activity.Window{From: from, To: to}}
	}
	wantReads := []storeRead{
		part(chartAt(2, 15), chartNow),
		part(chartAt(6, 0), chartNow), part(chartAt(8, 0), chartNow), part(chartAt(9, 0), chartNow), part(chartAt(8, 0), chartAt(9, 0)),
		part(chartAt(6, 0), chartAt(8, 0)),
		part(chartAt(2, 15), chartAt(6, 0)), part(chartAt(4, 0), chartAt(6, 0)), part(chartAt(2, 15), chartAt(4, 0)),
	}
	if !reflect.DeepEqual(fake.reads, wantReads) || rechecks != len(wantReads) {
		t.Errorf("the store was read %+v with %d rechecks, want %+v: each refused part again in halves, the later half first, down to one hour, "+
			"with a recheck before each read after the first and before the answer", fake.reads, rechecks, wantReads)
	}
	if page.Telemetry.State != activity.TelemetryConfigured || page.Telemetry.Note == nil || !strings.Contains(*page.Telemetry.Note, "8 of the chart's 9 hours") {
		t.Errorf("telemetry %s, want configured with a note that names the hour the store refused", show(page.Telemetry))
	}
	missing := known(0, 0.5, 0, 0, 0, 0, 0, 0, 0.25)
	missing[6] = nil
	waiting := known(0, 0.17, 0, 0, 0, 0, 0, 0, 0)
	waiting[6] = nil
	unknown := known(0, 0, 0, 0, 0, 0, 0, 0, 0.25)
	unknown[6] = nil
	wantPage := activity.HoursPage{HourMs: 3_600_000, FirstHour: chartAt(2, 0), Count: 9, NowFrom: chartAt(7, 30), Through: new(wrote),
		MissingHours: []time.Time{chartAt(8, 0)}, Coverage: activity.CoverageListedSessions,
		Scope: activity.HoursTotals{
			Agents: missing, WaitingAgents: waiting, UnknownAgents: unknown, Peak: new(0.5), AgentHours: new(0.625),
			WaitingHours: new(0.167), UnknownHours: new(0.125), LastWorkAt: new(chartNow),
			AgentHoursByRole: []activity.RoleHours{{Role: "implementer", AgentHours: 0.5}, {Role: "reviewer", AgentHours: 0.125}},
		}}
	if got := *page.Hours; !reflect.DeepEqual(got, wantPage) {
		t.Errorf("the page's hours\n%s\nwant\n%s", show(got), show(wantPage))
	}
	quiet := known(0, 0, 0, 0, 0, 0, 0, 0, 0)
	quiet[6] = nil
	wantRows := map[string]*activity.HoursRow{
		"HRS-1": {Agents: missing, WaitingAgents: waiting, UnknownAgents: unknown, Peak: new(0.5), AgentHours: new(0.625),
			WaitingHours: new(0.167), UnknownHours: new(0.125), LastWorkAt: new(chartNow),
			Marks: []activity.HoursMark{{Kind: activity.MarkAsk, At: chartAt(5, 0)}, {Kind: activity.MarkMerged, At: chartAt(6, 45)}}},
		"HRS-3": {Agents: quiet, WaitingAgents: quiet, UnknownAgents: quiet, Peak: new(0.0), AgentHours: new(0.0),
			WaitingHours: new(0.0), UnknownHours: new(0.0),
			Marks: []activity.HoursMark{{Kind: activity.MarkClosed, At: chartAt(9, 10)}}},
		"HRS-2": {Unknown: activity.NewUnknown(activity.ReasonHoursMissing, "no agent data in the hours the store gave, and 1 hour is missing"),
			Marks: []activity.HoursMark{}},
	}
	for _, item := range page.Items {
		if !reflect.DeepEqual(item.Hours, wantRows[item.Key]) {
			t.Errorf("%s's hours\n%s\nwant\n%s", item.Key, show(item.Hours), show(wantRows[item.Key]))
		}
	}
	encoded, err := json.Marshal(page.Hours)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"missing_hours":["2027-01-02T08:00:00Z"]`) ||
		!strings.Contains(string(encoded), `"agents":[0,0.5,0,0,0,0,null,0,0.25]`) {
		t.Errorf("the page's hours encode as %s, want the refused hour in missing_hours and null in the agents list", encoded)
	}
}

func TestTheChartThatTheStoreRefusesInEachHourSaysSoAndNamesEachHourMissing(t *testing.T) {
	t.Parallel()
	_, read := seedExample(t)
	fake := &fakeStore{rows: exampleRows(), tooLarge: func(activity.Window) bool { return true }}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.reads) != 2*9-1 {
		t.Errorf("the store was read %d times, want %d: 9 hours halved down to each hour alone", len(fake.reads), 2*9-1)
	}
	every := make([]time.Time, 9)
	for i := range every {
		every[i] = chartAt(2+i, 0)
	}
	if page.Telemetry.State != activity.TelemetryFailed || page.Hours.Scope.Unknown == nil ||
		page.Hours.Scope.Unknown.Reason != activity.ReasonStoreRefused || page.Hours.Scope.Agents != nil ||
		!reflect.DeepEqual(page.Hours.MissingHours, every) {
		t.Errorf("telemetry %s and hours %s, want failed, store_refused, no agents list and each of the 9 hours missing",
			show(page.Telemetry), show(page.Hours))
	}
	if page.Total != nil || page.TotalUnknown == nil || page.TotalUnknown.Reason != activity.ReasonStoreRefused {
		t.Errorf("total %s beside %s, want null beside store_refused", show(page.Total), show(page.TotalUnknown))
	}
	if page.Hours.Coverage != activity.CoverageListedSessions {
		t.Errorf("coverage %q, want %q in every answer", page.Hours.Coverage, activity.CoverageListedSessions)
	}
	for _, item := range page.Items {
		if item.Hours.Unknown == nil || item.Hours.Unknown.Reason != activity.ReasonStoreRefused || item.Hours.Agents != nil {
			t.Errorf("%s's hours %s, want store_refused and no agents list", item.Key, show(item.Hours))
		}
	}
}

func TestTheChartSaysItsTotalIsNotKnownWhileAMissingHourMayHoldADoneIssue(t *testing.T) {
	t.Parallel()
	_, read := seedExample(t)
	rows := append(exampleRows(), hourRow("HRS-4", "s6", "implementer", "", 8, map[string]int64{"model": 1_800_000}))
	refuseEight := func(window activity.Window) bool {
		from := window.From.Truncate(time.Hour)
		return window.To.Sub(from) > 2*time.Hour || from.Equal(chartAt(8, 0))
	}
	keys := func(page activity.Page[activity.IssueRow]) []string {
		var out []string
		for _, item := range page.Items {
			out = append(out, item.Key)
		}
		return out
	}
	whole, err := Reader(&fakeStore{rows: rows})(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(whole); !slices.Contains(got, "HRS-4") || whole.Total == nil || *whole.Total != 4 || whole.TotalUnknown != nil {
		t.Fatalf("control: with every hour given the rows are %v of total %s beside %s, want the done HRS-4 listed and "+
			"an exact total 4", got, show(whole.Total), show(whole.TotalUnknown))
	}
	page, err := Reader(&fakeStore{rows: rows, tooLarge: refuseEight})(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(page); slices.Contains(got, "HRS-4") || len(page.Hours.MissingHours) != 1 {
		t.Fatalf("with the hour at 08:00 missing the rows are %v and the missing hours %v, want HRS-4 not listed and one "+
			"hour missing", got, page.Hours.MissingHours)
	}
	want := activity.NewUnknown(activity.ReasonHoursMissing,
		"1 hour is missing, so a done issue whose agent data lies only in it may be missing from the rows")
	if page.Total != nil || !reflect.DeepEqual(page.TotalUnknown, want) {
		t.Errorf("total %s beside %s, want null beside %s: HRS-4's agents worked only in the missing hour",
			show(page.Total), show(page.TotalUnknown), show(want))
	}
}

func TestTheChartKeepsAnExactTotalWhileNoDoneIssueCanBeMissing(t *testing.T) {
	t.Parallel()
	_, read := seedExample(t)
	openOnly := activity.Scope{Project: "HRS", Issues: []string{"HRS-1", "HRS-2"}, Visible: read.Scope.Visible, Viewer: read.Scope.Viewer}
	read.Scope = openOnly
	read.Recheck = func(context.Context) (activity.Scope, error) { return openOnly, nil }
	for _, c := range []struct {
		name  string
		store activity.HoursStore
	}{
		{"no store", nil},
		{"a refusal", &fakeStore{rows: exampleRows(), err: errors.New("code 241")}},
		{"the hour at 08:00 missing", &fakeStore{rows: exampleRows(), tooLarge: func(window activity.Window) bool {
			from := window.From.Truncate(time.Hour)
			return window.To.Sub(from) > 2*time.Hour || from.Equal(chartAt(8, 0))
		}}},
	} {
		page, err := Reader(c.store)(context.Background(), read)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if page.Total == nil || *page.Total != 2 || page.TotalUnknown != nil || len(page.Items) != 2 {
			t.Errorf("%s: %d rows of total %s beside %s, want an exact total 2: every issue of the scope is open and listed",
				c.name, len(page.Items), show(page.Total), show(page.TotalUnknown))
		}
	}
}

func TestTheChartStopsAtItsLimitOfStoreReadsAndLeavesOutTheOldestHours(t *testing.T) {
	t.Parallel()
	_, read := seedExample(t)
	read.Request.Window.From = chartAt(2, 0).Add(-7 * 24 * time.Hour)
	early := hourRow("HRS-1", "s5", "implementer", "", 2, map[string]int64{"model": 1_800_000})
	early.Hour = read.Request.Window.From
	fake := &fakeStore{rows: append(exampleRows(), early), tooLarge: func(window activity.Window) bool {
		return window.To.Sub(window.From.Truncate(time.Hour)) > time.Hour
	}}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	hours := page.Hours
	contiguous := len(hours.MissingHours) >= 7*24-24
	for i, at := range hours.MissingHours {
		contiguous = contiguous && at.Equal(hours.FirstHour.Add(time.Duration(i)*time.Hour))
	}
	if len(fake.reads) != maxReads || hours.Count != 7*24+9 || !contiguous || len(hours.MissingHours) > hours.Count-24 {
		t.Fatalf("%d store reads, %d hours, %d missing from %v, want %d reads, the newest hours read one at a time and only "+
			"the oldest hours missing", len(fake.reads), hours.Count, len(hours.MissingHours), hours.MissingHours[:1], maxReads)
	}
	if page.Telemetry.State != activity.TelemetryConfigured || page.Telemetry.Note == nil ||
		!strings.Contains(*page.Telemetry.Note, "at most 48 store reads, so its oldest hours are missing") {
		t.Errorf("telemetry %s, want configured with a note that names the limit on reads", show(page.Telemetry))
	}
	if hours.Coverage != activity.CoverageListedSessions {
		t.Errorf("coverage %q, want %q in every answer", hours.Coverage, activity.CoverageListedSessions)
	}
	last := hours.Count - 1
	if hours.Scope.Unknown != nil || hours.Scope.Agents[0] != nil || hours.Scope.Agents[last] == nil || *hours.Scope.Agents[last] != 0.25 ||
		hours.Scope.UnknownAgents[last] == nil || *hours.Scope.UnknownAgents[last] != 0.25 ||
		hours.Scope.Now == nil || hours.Scope.Now.Agents != 3 || hours.Scope.LastWorkAt == nil || !hours.Scope.LastWorkAt.Equal(chartNow) {
		t.Errorf("scope %s, want the oldest hour null and the newest hours, now and the last work as the hand count gives them",
			show(hours.Scope))
	}
}

func (s seeded) claim(issue, session string, from, to time.Time) {
	s.t.Helper()
	s.event(issue, "issue.claimed", `{"claim": {"actor": {"kind": "session", "id": "`+session+`"}, "at": "`+from.Format(time.RFC3339)+`"}}`, from)
	s.event(issue, "issue.released", `{"claim": null}`, to)
}

func claimedRow(session string, h int, states map[string]int64) activity.IssueHour {
	return activity.IssueHour{SessionID: session, Hour: chartAt(h, 0), States: states, PublishedAt: wrote}
}

type claimsDropped struct{ store activity.HoursStore }

func (d claimsDropped) ProjectHours(ctx context.Context, scope activity.Scope, window activity.Window,
	_ []activity.HoursClaim) ([]activity.IssueHour, error) {
	return d.store.ProjectHours(ctx, scope, window, nil)
}

func TestTheChartCountsAClaimingSessionsTimeOnItsIssueInsideTheClaimAndEachHourOnce(t *testing.T) {
	s, read := seedExample(t)
	s.event("HRS-2", "issue.claimed", `{"claim": {"actor": {"kind": "session", "id": "pod"}}}`, chartAt(4, 20))
	s.event("HRS-2", "comment.added", `{"body": "inside the claim"}`, chartAt(5, 0))
	s.event("HRS-2", "issue.released", `{"claim": null}`, chartAt(5, 40))
	s.claim("HRS-1", "s1", chartAt(8, 0), chartAt(8, 30))
	s.claim("HRS-2", "s1", chartAt(8, 0), chartAt(8, 30))
	s.event("HRS-4", "issue.claimed", `{"claim": {"actor": {"kind": "user", "id": "reader@example.test"}}}`, chartAt(3, 0))
	claimed := []activity.IssueHour{
		claimedRow("pod", 3, map[string]int64{"model": 3_600_000}),
		claimedRow("pod", 4, map[string]int64{"model": 3_600_000}),
		claimedRow("pod", 5, map[string]int64{"model": 2_700_000, "message_wait": 900_000}),
		claimedRow("pod", 6, map[string]int64{"model": 3_600_000}),
		claimedRow("s1", 8, map[string]int64{"model": 2_400_000, "tool_work": 1_200_000}),
	}
	baseline, err := Reader(&fakeStore{rows: exampleRows()})(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeStore{rows: exampleRows(), claimed: claimed}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	wantClaims := []activity.HoursClaim{
		{IssueKey: "HRS-1", SessionID: "s1", From: chartAt(8, 0), To: chartAt(8, 30)},
		{IssueKey: "HRS-2", SessionID: "pod", From: chartAt(4, 20), To: chartAt(5, 40)},
		{IssueKey: "HRS-2", SessionID: "s1", From: chartAt(8, 0), To: chartAt(8, 30)},
	}
	if len(fake.reads) != 1 || !reflect.DeepEqual(fake.reads[0].claims, wantClaims) {
		t.Errorf("the store was read %+v, want one read that passes the sessions' claims of the scope's issues %+v", fake.reads, wantClaims)
	}
	rows := map[string]*activity.HoursRow{}
	for _, item := range page.Items {
		rows[item.Key] = item.Hours
	}
	for _, item := range baseline.Items {
		if item.Key == "HRS-1" && show(rows["HRS-1"]) != show(item.Hours) {
			t.Errorf("HRS-1 with its span session's claim shows %s, want the same as without it, %s: one hour counts once",
				show(rows["HRS-1"]), show(item.Hours))
		}
	}
	two := rows["HRS-2"]
	if two == nil || two.Unknown != nil || show(two.Agents) != show(known(0, 0, 0.67, 0.5, 0, 0, 0.5, 0, 0)) ||
		show(two.WaitingAgents) != show(known(0, 0, 0, 0.17, 0, 0, 0, 0, 0)) || two.AgentHours == nil || *two.AgentHours != 1.667 {
		t.Errorf("HRS-2 shows %s, want pod's time inside its claim alone (40 minutes of each of two hours, a quarter of the "+
			"second one waiting) and half of s1's hour at 08:00", show(two))
	}
	if four := rows["HRS-4"]; four != nil {
		t.Errorf("HRS-4, done and claimed by a person, shows %s, want no row", show(four))
	}
	scope, base := page.Hours.Scope, baseline.Hours.Scope
	wantAgents := show(known(0, 0.5, 0.67, 0.5, 0, 0, 1.42, 0, 0.25))
	if show(scope.Agents) != wantAgents || *base.AgentHours != 2.042 || *scope.AgentHours != 3.208 {
		t.Errorf("the scope shows agents %s and %v agent hours (%v without claims), want %s and 3.208 (2.042): pod's 70 "+
			"minutes added once, and s1's hour at 08:00 counted once across its tie and its two claims", show(scope.Agents),
			*scope.AgentHours, *base.AgentHours, wantAgents)
	}

	dropped, err := Reader(claimsDropped{store: &fakeStore{rows: exampleRows(), claimed: claimed}})(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range dropped.Items {
		if item.Key == "HRS-2" && (item.Hours.Unknown == nil || item.Hours.Unknown.Reason != activity.ReasonNoAgentData) {
			t.Errorf("control: with no claim passed, HRS-2 shows %s, want no agent data", show(item.Hours))
		}
	}
}

func TestTheChartReadsAPartWithMoreClaimsThanOneReadCarriesInHalvesAndNamesAnHourWithTooManyAlone(t *testing.T) {
	s, read := seedExample(t)
	s.exec("many claims in the hour at 09:00", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'HRS-2', 1000 + g * 2 + k, case k when 0 then 'issue.claimed' else 'issue.released' end,
			'{"kind":"user","id":"seed"}'::jsonb,
			case k when 0 then jsonb_build_object('claim', jsonb_build_object('actor', jsonb_build_object('kind', 'session', 'id', 'c' || g)))
				else '{"claim": null}'::jsonb end,
			false, $1::timestamptz + make_interval(secs => g * 2 + k)
		from generate_series(0, $2::int - 1) g, generate_series(0, 1) k`, chartAt(9, 0), activity.MaxClaimsPerRead+1)
	s.claim("HRS-2", "pod", chartAt(4, 20), chartAt(5, 40))
	fake := &fakeStore{rows: exampleRows(), claimed: []activity.IssueHour{claimedRow("pod", 4, map[string]int64{"model": 3_600_000})}}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{chartAt(9, 0)}; !reflect.DeepEqual(page.Hours.MissingHours, want) {
		t.Errorf("missing hours %v, want %v: the one hour with more claims than a read carries", page.Hours.MissingHours, want)
	}
	for _, r := range fake.reads {
		if len(r.claims) > activity.MaxClaimsPerRead || (!r.window.To.Before(chartAt(9, 0)) && r.window.From.Before(chartAt(10, 0)) &&
			!r.window.From.Before(chartAt(9, 0))) {
			t.Errorf("the store was read %v with %d claims, want no read of the hour at 09:00 and none with more than %d claims",
				r.window, len(r.claims), activity.MaxClaimsPerRead)
		}
	}
	for _, item := range page.Items {
		if item.Key == "HRS-2" && (item.Hours.Agents[2] == nil || *item.Hours.Agents[2] != 0.67) {
			t.Errorf("HRS-2 shows %s, want pod's claimed time in the hour at 04:00 from a read the split made", show(item.Hours))
		}
	}
	if page.Telemetry.Note == nil || !strings.Contains(*page.Telemetry.Note, "claims touch the hour") {
		t.Errorf("the note %v does not say why the hour is missing", page.Telemetry.Note)
	}

	s.exec("two claims fewer", `delete from events where issue_key = 'HRS-2' and seq between 1000 and 1003`)
	fake = &fakeStore{rows: exampleRows()}
	if page, err := Reader(fake)(context.Background(), read); err != nil || len(page.Hours.MissingHours) != 0 || len(fake.reads) != 1 ||
		len(fake.reads[0].claims) != activity.MaxClaimsPerRead {
		t.Errorf("control: with %d claims in the chart, it misses %v after reads %d (%v), want every hour from one read of them all",
			activity.MaxClaimsPerRead, page.Hours.MissingHours, len(fake.reads), err)
	}
}

func TestTheChartPassesOnlyTheClaimsOfItsScopesIssuesThatTouchItsHours(t *testing.T) {
	s, read := seedExample(t)
	read.Scope.Issues = []string{"HRS-1", "HRS-2"}
	scope := read.Scope
	read.Recheck = func(context.Context) (activity.Scope, error) { return scope, nil }
	s.claim("HRS-3", "outside", chartAt(4, 0), chartAt(5, 0))
	s.claim("HRS-2", "early", chartAt(2, 0), chartAt(2, 10))
	s.claim("HRS-1", "before", chartAt(1, 0), chartAt(1, 50))
	fake := &fakeStore{rows: exampleRows(), claimed: []activity.IssueHour{claimedRow("early", 2, map[string]int64{"model": 3_600_000})}}
	page, err := Reader(fake)(context.Background(), read)
	if err != nil {
		t.Fatal(err)
	}
	want := []activity.HoursClaim{{IssueKey: "HRS-2", SessionID: "early", From: chartAt(2, 0), To: chartAt(2, 10)}}
	if len(fake.reads) != 1 || !reflect.DeepEqual(fake.reads[0].claims, want) {
		t.Errorf("the store was read %+v, want one read that passes %+v alone: no claim of an issue outside the scope, and the "+
			"claim that ends in the chart's first hour before the window's start", fake.reads, want)
	}
	for _, item := range page.Items {
		if item.Key == "HRS-2" && (len(item.Hours.Agents) == 0 || item.Hours.Agents[0] == nil || *item.Hours.Agents[0] != 0.17) {
			t.Errorf("HRS-2 shows %s, want early's 10 claimed minutes in the hour at 02:00", show(item.Hours))
		}
	}
}
