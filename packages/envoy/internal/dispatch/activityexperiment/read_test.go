package activityexperiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/mlflowgrades"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type fixture struct {
	Project  string    `json:"project"`
	Now      time.Time `json:"now"`
	DataTo   time.Time `json:"data_to"`
	DataFrom time.Time `json:"data_from"`
	Issues   []struct {
		Key    string   `json:"key"`
		Labels []string `json:"labels"`
	} `json:"issues"`
	Pulls []struct {
		Repo     string `json:"repo"`
		Number   int    `json:"number"`
		Issue    string `json:"issue"`
		State    string `json:"state"`
		MergedAt *int64 `json:"merged_at"`
	} `json:"pulls"`
	Sessions []fixtureSession `json:"sessions"`
	Grades   map[string][]struct {
		At             time.Time `json:"at"`
		Points         *int      `json:"points"`
		PointsTotal    *int      `json:"points_total"`
		Functions      *int      `json:"functions"`
		FunctionsTotal *int      `json:"functions_total"`
	} `json:"grades"`
}

type fixtureGrades struct {
	fix   fixture
	reads []string
	err   error
}

func (f *fixtureGrades) ExperimentGrades(_ context.Context, experiment string) ([]activity.ExperimentGrade, error) {
	f.reads = append(f.reads, experiment)
	if f.err != nil {
		return nil, f.err
	}
	out := []activity.ExperimentGrade{}
	for _, g := range f.fix.Grades[experiment] {
		out = append(out, activity.ExperimentGrade{At: g.At, Points: g.Points, PointsTotal: g.PointsTotal,
			Functions: g.Functions, FunctionsTotal: g.FunctionsTotal})
	}
	return out, nil
}

type fixtureSession struct {
	ID         string               `json:"id"`
	Experiment string               `json:"experiment"`
	Role       string               `json:"role"`
	Agent      string               `json:"agent"`
	Runs       [][3]json.RawMessage `json:"runs"`
	Actions    [][3]json.RawMessage `json:"actions"`
	Calls      [][2]json.RawMessage `json:"calls"`
}

func loadJSON(t *testing.T, name string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "contract", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

func ms(t *testing.T, raw json.RawMessage) time.Time {
	t.Helper()
	var at int64
	if err := json.Unmarshal(raw, &at); err != nil {
		t.Fatal(err)
	}
	return time.UnixMilli(at).UTC()
}

func word(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// sliced cuts each span of a fixture session into its pieces in each UTC hour, as the store's hour
// rows hold them: a tool call's piece in the hour that holds its start begins it, and a model call
// lies in the hour that holds its start.
func sliced(t *testing.T, s fixtureSession) []activity.ExperimentHour {
	t.Helper()
	hours := map[time.Time]*activity.ExperimentHour{}
	at := func(h time.Time) *activity.ExperimentHour {
		if hours[h] == nil {
			hours[h] = &activity.ExperimentHour{Host: "experiment-pods", SessionID: s.ID, WorkerRole: s.Role,
				AgentName: s.Agent, Hour: h}
		}
		return hours[h]
	}
	for _, r := range s.Runs {
		start, end := ms(t, r[1]), ms(t, r[2])
		for h := start.Truncate(hour); h.Before(end); h = h.Add(hour) {
			at(h).Runs = append(at(h).Runs, activity.ExperimentRun{State: word(t, r[0]), Start: maxTime(start, h), End: minTime(end, h.Add(hour))})
		}
	}
	for _, a := range s.Actions {
		start, end := ms(t, a[1]), ms(t, a[2])
		for h := start.Truncate(hour); h.Before(end); h = h.Add(hour) {
			at(h).Actions = append(at(h).Actions, activity.ExperimentAction{Class: word(t, a[0]), Start: maxTime(start, h),
				End: minTime(end, h.Add(hour)), Begins: !start.Before(h)})
		}
	}
	for _, c := range s.Calls {
		start := ms(t, c[0])
		call := activity.ExperimentCall{At: start, Unpriced: string(c[1]) == "null"}
		if !call.Unpriced {
			if err := json.Unmarshal(c[1], &call.USD); err != nil {
				t.Fatal(err)
			}
		}
		at(start.Truncate(hour)).Calls = append(at(start.Truncate(hour)).Calls, call)
	}
	var out []activity.ExperimentHour
	for _, h := range hours {
		out = append(out, *h)
	}
	return out
}

type storeRead struct {
	experiment string
	issues     []string
	window     activity.Window
}

type fixtureStore struct {
	t     *testing.T
	fix   fixture
	reads []storeRead
	drop  func(activity.ExperimentHour) bool
	err   error
	hides bool
	shut  bool
}

func (f *fixtureStore) ExperimentHours(_ context.Context, _ activity.Scope, experiment string, issues []string,
	window activity.Window) (activity.ExperimentHours, error) {
	f.reads = append(f.reads, storeRead{experiment: experiment, issues: issues, window: window})
	if f.err != nil {
		return activity.ExperimentHours{}, f.err
	}
	out := activity.ExperimentHours{DataFrom: new(f.fix.DataFrom), DataTo: new(f.fix.DataTo), HidesSessions: f.hides,
		ExperimentVisible: !f.shut}
	for _, s := range f.fix.Sessions {
		if s.Experiment != experiment {
			continue
		}
		for _, h := range sliced(f.t, s) {
			if h.Hour.Before(window.From.Truncate(hour)) || !h.Hour.Before(window.To) || (f.drop != nil && f.drop(h)) {
				continue
			}
			out.Rows = append(out.Rows, h)
		}
	}
	return out, nil
}

var nextIssueNumber atomic.Int64

func seed(t *testing.T, fix fixture, visibility string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	exec("the project", `insert into projects (key, name, default_assignee, visibility) values ($1, $1, 'nobody@example.test', $2)`,
		fix.Project, visibility)
	for _, issue := range fix.Issues {
		exec("the issue "+issue.Key, `insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at, labels)
			values ($1, $2, $3, 'Title of ' || $1, 'in_progress', '{"kind":"user","id":"seed"}'::jsonb, $1, now(), now(), $4)`,
			issue.Key, fix.Project, nextIssueNumber.Add(1), issue.Labels)
	}
	for _, p := range fix.Pulls {
		var merged *time.Time
		if p.MergedAt != nil {
			merged = new(time.UnixMilli(*p.MergedAt).UTC())
		}
		exec("the pull request "+p.Repo, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, url,
				event_at, checked_at, attribution_complete, merged_at)
			values ($1, $2, repeat('a', 40), $3, $4, 'a pull request', 'https://example.test/pull', $5, $5, true, $6)`,
			p.Repo, p.Number, p.State, p.Issue, fix.Now.Add(-time.Hour), merged)
	}
	return database
}

func readOf(t *testing.T, fix fixture, database *store.Store, request string) activity.Read {
	t.Helper()
	u, err := url.Parse(strings.TrimPrefix(request, "GET "))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	parse := func(key string) time.Time {
		at, err := time.Parse(time.RFC3339Nano, q.Get(key))
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return at
	}
	r := activity.Request{Project: q.Get("project"), By: activity.ByExperiment, Labels: q["label"], Include: q["include"],
		Window: activity.Window{From: parse("from"), To: parse("to")}, Limit: 50}
	if q.Has("change_at") {
		r.ChangeAt = new(parse("change_at"))
	}
	var keys []string
	for _, issue := range fix.Issues {
		keys = append(keys, issue.Key)
	}
	viewer := model.Viewer{Person: "reader@example.test", Open: true, Sees: []string{fix.Project}}
	scope := activity.Scope{Project: fix.Project, Issues: keys, Visible: []string{fix.Project}, Viewer: viewer}
	return activity.Read{Request: r, Scope: scope, Recheck: func(context.Context) (activity.Scope, error) { return scope, nil },
		DB: database.Pool, Now: fix.Now}
}

func asJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func firstDifference(path string, got, want any) string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return path
		}
		for key := range w {
			if d := firstDifference(path+"."+key, g[key], w[key]); d != "" {
				return d
			}
		}
		for key := range g {
			if _, ok := w[key]; !ok {
				return path + "." + key + " (not in the contract)"
			}
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return path + " (length)"
		}
		for i := range w {
			if d := firstDifference(fmt.Sprintf("%s[%d]", path, i), g[i], w[i]); d != "" {
				return d
			}
		}
		return ""
	}
	if !reflect.DeepEqual(got, want) {
		return path
	}
	return ""
}

// TestTheReaderAnswersEachContractDocument runs the reader over the contract's fixture: the issues,
// labels and pull requests in PostgreSQL, and the store's hour rows cut from the fixture's sessions.
// Each answer must equal the contract document that a separate hand-counted program wrote from the
// same fixture, member by member.
func TestTheReaderAnswersEachContractDocument(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	for _, name := range []string{"list", "one-experiment", "two-experiments", "before-after", "no-store", "hidden-sessions", "grades"} {
		t.Run(name, func(t *testing.T) {
			var doc struct {
				Request string          `json:"request"`
				Answer  json.RawMessage `json:"answer"`
			}
			loadJSON(t, name+".json", &doc)
			var want any
			if err := json.Unmarshal(doc.Answer, &want); err != nil {
				t.Fatal(err)
			}
			var source activity.ExperimentStore = &fixtureStore{t: t, fix: fix, hides: name == "hidden-sessions"}
			if name == "no-store" {
				source = nil
			}
			var grades activity.GradeStore
			if name == "grades" {
				grades = &fixtureGrades{fix: fix}
			}
			page, err := Reader(source, grades)(context.Background(), readOf(t, fix, database, doc.Request))
			if err != nil {
				t.Fatal(err)
			}
			if got := asJSON(t, page); !reflect.DeepEqual(got, want) {
				data, _ := json.MarshalIndent(page, "", " ")
				t.Errorf("%s: the answer differs from the contract first at %s:\n%s", doc.Request, firstDifference("answer", got, want), data)
			}
		})
	}
}

func contract(t *testing.T, name string) (string, any) {
	t.Helper()
	var doc struct {
		Request string          `json:"request"`
		Answer  json.RawMessage `json:"answer"`
	}
	loadJSON(t, name+".json", &doc)
	var want any
	if err := json.Unmarshal(doc.Answer, &want); err != nil {
		t.Fatal(err)
	}
	return doc.Request, want
}

// TestOneRemovedRowOrOneHiddenExperimentChangesTheAnswer is the control of the contract test: the
// same reader over the same fixture less one source row, or with one experiment's issues out of the
// viewer's scope, no longer answers the contract document.
func TestOneRemovedRowOrOneHiddenExperimentChangesTheAnswer(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, want := contract(t, "one-experiment")
	store := &fixtureStore{t: t, fix: fix, drop: func(h activity.ExperimentHour) bool { return h.SessionID == "s2" }}
	page, err := Reader(store, nil)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(asJSON(t, page), want) {
		t.Fatal("with the hour row of session s2 removed, the answer still equals the contract")
	}
	if n := page.Items[0].Experiment.Numbers; n.Sessions.Total != 2 || *n.Parts.Work != 9_900_000-1_800_000 {
		t.Errorf("with s2 removed: %d sessions and %d ms of work, want 2 and 8100000", n.Sessions.Total, *n.Parts.Work)
	}
	if want := []storeRead{{experiment: "alpha-01", issues: []string{"EXP-1", "EXP-2"}, window: page.Window}}; !reflect.DeepEqual(store.reads, want) {
		t.Errorf("the store was read %+v, want %+v", store.reads, want)
	}

	hidden := readOf(t, fix, database, "GET /api/v2/activity?project=EXP&from=2027-01-01T00:00:00Z&to=2027-01-01T04:00:00Z&by=experiment")
	hidden.Scope.Issues = []string{"EXP-1", "EXP-2", "EXP-4"}
	list, err := Reader(&fixtureStore{t: t, fix: fix}, nil)(context.Background(), hidden)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Key != "experiment:alpha-01" || *list.Total != 1 {
		t.Errorf("with EXP-3 out of the scope the list answers %+v, want alpha-01 alone", list.Items)
	}
	hidden.Request.Labels, hidden.Request.Include = []string{"experiment:beta-01"}, []string{activity.IncludeNumbers}
	var missing *activity.LabelNotFound
	if _, err := Reader(&fixtureStore{t: t, fix: fix}, nil)(context.Background(), hidden); !errors.As(err, &missing) || missing.Label != "experiment:beta-01" {
		t.Errorf("asking for beta-01 with its issue out of the scope answers %v, want LabelNotFound", err)
	}
}

func TestAPrivateProjectOrARefusedReadGivesNoStoreFigure(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	request, _ := contract(t, "one-experiment")
	for _, row := range []struct {
		name       string
		visibility string
		err        error
		state      string
		reason     string
	}{
		{name: "private", visibility: "private", state: activity.TelemetryNotConfigured, reason: reasonPrivateProject},
		{name: "refused", visibility: "public", err: errors.New("MEMORY_LIMIT_EXCEEDED"), state: activity.TelemetryFailed,
			reason: activity.ReasonStoreRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			store := &fixtureStore{t: t, fix: fix, err: row.err}
			page, err := Reader(store, nil)(context.Background(), readOf(t, fix, seed(t, fix, row.visibility), request))
			if err != nil {
				t.Fatal(err)
			}
			n := page.Items[0].Experiment.Numbers
			if page.Telemetry.State != row.state || n.Sessions != nil || n.SessionsUnknown == nil || n.SessionsUnknown.Reason != row.reason {
				t.Errorf("telemetry %+v, sessions %+v beside %+v, want %s and null beside %s", page.Telemetry, n.Sessions,
					n.SessionsUnknown, row.state, row.reason)
			}
			if n.Delivered.MergedPulls == nil || *n.Delivered.MergedPulls != 2 || n.Delivered.OpenPulls != 1 {
				t.Errorf("delivered %+v, want the 2 merges and 1 open pull request of Dispatch's records", n.Delivered)
			}
			if reads := len(store.reads); (row.visibility == "private") != (reads == 0) {
				t.Errorf("the store was read %d times", reads)
			}
		})
	}
}

// TestTheGradesShowOnlyForAVisibleExperimentAndNameTheirGap reads the grades document's request
// with the grade source refusing in each way, and with the store saying the experiment is not
// visible: each gives the grader's counts null beside its reason and no grade, and the hidden
// experiment's grades are not read at all; the merges still show.
func TestTheGradesShowOnlyForAVisibleExperimentAndNameTheirGap(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, _ := contract(t, "grades")
	for _, row := range []struct {
		name   string
		shut   bool
		err    error
		reason string
		reads  int
	}{
		{"an experiment the viewer may not see", true, nil, reasonHidden, 0},
		{"no run", false, mlflowgrades.RunMissing, reasonNoGradeRun, 1},
		{"two runs", false, mlflowgrades.RunAmbiguous, reasonGradeRuns, 1},
		{"a source that times out", false, context.DeadlineExceeded, reasonGradesFailed, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			grades := &fixtureGrades{fix: fix, err: row.err}
			page, err := Reader(&fixtureStore{t: t, fix: fix, shut: row.shut}, grades)(context.Background(), readOf(t, fix, database, request))
			if err != nil {
				t.Fatal(err)
			}
			n := page.Items[0].Experiment.Numbers
			d := n.Delivered
			if d.Points != nil || d.PointsUnknown == nil || d.PointsUnknown.Reason != row.reason || d.FunctionsUnknown.Reason != row.reason ||
				len(n.Grades) != 0 || n.GradesUnknown == nil || n.GradesUnknown.Reason != row.reason || *d.MergedPulls != 2 {
				t.Errorf("answers points %v (%+v), grades %+v (%+v), merges %v; want null beside %s, and 2 merges",
					d.Points, d.PointsUnknown, n.Grades, n.GradesUnknown, *d.MergedPulls, row.reason)
			}
			if len(grades.reads) != row.reads {
				t.Errorf("the grade source was read %d times, want %d", len(grades.reads), row.reads)
			}
		})
	}
	grades := &fixtureGrades{fix: fix}
	page, err := Reader(nil, grades)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	if d := page.Items[0].Experiment.Numbers.Delivered; d.Points != nil || d.PointsUnknown.Reason != activity.ReasonNotConfigured || len(grades.reads) != 0 {
		t.Errorf("with no store, points %v beside %+v after %d grade reads; want null beside not_configured, and no read", d.Points, d.PointsUnknown, len(grades.reads))
	}
}
