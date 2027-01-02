package activityexperiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/mlflowgrades"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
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
	Sessions []fixtureSession            `json:"sessions"`
	Grades   map[string][]fixtureReading `json:"grades"`
}

type fixtureReading struct {
	At             time.Time `json:"at"`
	Score          *float64  `json:"score"`
	Points         *int      `json:"points"`
	PointsTotal    *int      `json:"points_total"`
	NotGraded      bool      `json:"not_graded"`
	Why            string    `json:"why"`
	Judged         bool      `json:"judged"`
	Proved         *int      `json:"proved"`
	Linked         *int      `json:"linked"`
	Unmeasured     *int      `json:"unmeasured"`
	FunctionsTotal *int      `json:"functions_total"`
}

func (r fixtureReading) grade() activity.ExperimentGrade {
	g := activity.ExperimentGrade{At: r.At, Scored: r.Score != nil, Points: r.Points, PointsTotal: r.PointsTotal,
		NotGraded: r.NotGraded, NotGradedWhy: r.Why, Judged: r.Judged, Proved: r.Proved, Linked: r.Linked,
		Unmeasured: r.Unmeasured, FunctionsTotal: r.FunctionsTotal}
	if r.Score != nil {
		g.Score = *r.Score
	}
	return g
}

type fixtureGrades struct {
	fix   fixture
	reads []string
	err   error
}

func (f *fixtureGrades) ExperimentGrades(_ context.Context, experiment string) (activity.ExperimentRecord, error) {
	f.reads = append(f.reads, experiment)
	if f.err != nil {
		return activity.ExperimentRecord{}, f.err
	}
	out := activity.ExperimentRecord{ReadAt: f.fix.Now.Add(-5 * time.Minute), Readings: []activity.ExperimentGrade{}}
	for _, r := range f.fix.Grades[experiment] {
		out.Readings = append(out.Readings, r.grade())
	}
	return out, nil
}

type fixtureSession struct {
	ID         string               `json:"id"`
	Experiment string               `json:"experiment"`
	Role       string               `json:"role"`
	Agent      string               `json:"agent"`
	Parent     string               `json:"parent"`
	Root       string               `json:"root"`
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

func sliced(t *testing.T, s fixtureSession) []activity.ExperimentHour {
	t.Helper()
	hours := map[time.Time]*activity.ExperimentHour{}
	at := func(h time.Time) *activity.ExperimentHour {
		if hours[h] == nil {
			hours[h] = &activity.ExperimentHour{Host: "experiment-pods", SessionID: s.ID, WorkerRole: s.Role,
				AgentName: s.Agent, ParentSession: s.Parent, RootSession: s.Root, Hour: h}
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
	visible    []string
}

var errReadLimit = errors.New("TOO_MANY_ROWS_OR_BYTES")

type fixtureStore struct {
	t     *testing.T
	fix   fixture
	reads []storeRead
	drop  func(activity.ExperimentHour) bool
	edit  func(*activity.ExperimentHour)
	err   error
	shut  bool
	limit time.Duration
}

func (f *fixtureStore) IsReadLimit(err error) bool { return errors.Is(err, errReadLimit) }

func (f *fixtureStore) ExperimentHours(_ context.Context, scope activity.Scope, experiment string, issues []string,
	window activity.Window) (activity.ExperimentHours, error) {
	f.reads = append(f.reads, storeRead{experiment: experiment, issues: issues, window: window, visible: scope.Visible})
	if f.err != nil {
		return activity.ExperimentHours{}, f.err
	}
	if f.limit > 0 && window.To.Sub(window.From) > f.limit {
		return activity.ExperimentHours{}, errReadLimit
	}
	out := activity.ExperimentHours{DataFrom: new(f.fix.DataFrom), DataTo: new(f.fix.DataTo), ExperimentVisible: !f.shut}
	for _, s := range f.fix.Sessions {
		if s.Experiment != experiment {
			continue
		}
		for _, h := range sliced(f.t, s) {
			if h.Hour.Before(window.From.Truncate(hour)) || !h.Hour.Before(window.To) || (f.drop != nil && f.drop(h)) {
				continue
			}
			if f.edit != nil {
				f.edit(&h)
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
	for _, name := range []string{"list", "one-experiment", "two-experiments", "before-after", "no-store", "no-store-compared",
		"not-covered", "read-short", "grades"} {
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
			var source activity.ExperimentStore = &fixtureStore{t: t, fix: fix}
			if strings.HasPrefix(name, "no-store") {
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
	if want := []storeRead{{experiment: "alpha-01", issues: []string{"EXP-1", "EXP-2"}, window: page.Window, visible: []string{"EXP"}}}; !reflect.DeepEqual(store.reads, want) {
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
			if n.Delivered.MergedPulls != nil || n.Delivered.MergedPullsUnknown == nil || n.Delivered.MergedPullsUnknown.Reason != reasonNotRead {
				t.Errorf("delivered %+v, want null merges beside not_read", n.Delivered)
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
		detail string
		reads  int
	}{
		{"an experiment the viewer may not see", true, nil, reasonHidden, hiddenGrades.Detail, 0},
		{"no run", false, mlflowgrades.RunMissing, reasonNoGradeRun, noGradeRun.Detail, 1},
		{"two runs", false, mlflowgrades.RunAmbiguous, reasonGradeRuns, gradeRuns.Detail, 1},
		{"a source that times out", false, fmt.Errorf("read: %w", context.DeadlineExceeded), reasonGradesFailed,
			"the grade source did not answer in time", 1},
		{"no identity token", false, fmt.Errorf("read: %w: %w", mlflowgrades.NoToken, context.DeadlineExceeded), reasonGradesFailed,
			"the reader got no identity token for the grade source", 1},
		{"a refusing proxy", false, fmt.Errorf("read: %w", &mlflowgrades.Status{Code: 403}), reasonGradesFailed,
			"the grade source answered HTTP 403", 1},
		{"an answer the reader refuses", false, errors.New("a value is no count"), reasonGradesFailed,
			"the grade source gave an answer the reader refuses, or could not be reached", 1},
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
				len(n.Grades) != 0 || n.GradesUnknown == nil || n.GradesUnknown.Reason != row.reason || n.GradesUnknown.Detail != row.detail ||
				n.Sessions == nil {
				t.Errorf("answers points %v (%+v), grades %+v (%+v), sessions %v; want null beside %s (%q), and the sessions",
					d.Points, d.PointsUnknown, n.Grades, n.GradesUnknown, n.Sessions, row.reason, row.detail)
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

// TestARefusedReadIsMadeAgainInHalvesOnWholeHours reads the one-experiment document from a store
// that refuses any window longer than an hour: the reader splits the window on whole hours until
// each read is accepted, and the answer equals the contract. A store that refuses every read is
// read at most maxStoreReads times and gives store_refused.
func TestARefusedReadIsMadeAgainInHalvesOnWholeHours(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, want := contract(t, "one-experiment")
	store := &fixtureStore{t: t, fix: fix, limit: hour}
	page, err := Reader(store, nil)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, page); !reflect.DeepEqual(got, want) {
		t.Errorf("split reads differ from the contract first at %s", firstDifference("answer", got, want))
	}
	var windows []string
	for _, r := range store.reads {
		windows = append(windows, stamp(r.window.From)[11:16]+"-"+stamp(r.window.To)[11:16])
	}
	if want := []string{"00:00-04:00", "00:00-02:00", "00:00-01:00", "01:00-02:00", "02:00-04:00", "02:00-03:00", "03:00-04:00"}; !slices.Equal(windows, want) {
		t.Errorf("the store was read over %v, want %v", windows, want)
	}

	week := readOf(t, fix, database, request)
	week.Request.Window = activity.Window{From: fix.DataFrom, To: fix.DataFrom.Add(8 * 24 * hour)}
	hourly := &fixtureStore{t: t, fix: fix, limit: hour}
	page, err = Reader(hourly, nil)(context.Background(), week)
	if err != nil {
		t.Fatal(err)
	}
	if n := page.Items[0].Experiment.Numbers; n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonStoreRefused ||
		len(hourly.reads) > maxStoreReads {
		t.Errorf("8 days from a store that takes one hour: %d reads, sessions beside %+v; want at most %d reads and store_refused",
			len(hourly.reads), n.SessionsUnknown, maxStoreReads)
	}

	three := readOf(t, fix, database, request)
	three.Request.Window = activity.Window{From: fix.Now.Add(-6 * hour), To: fix.Now.Add(-3 * hour)}
	split := &fixtureStore{t: t, fix: fix, limit: hour}
	if _, err := Reader(split, nil)(context.Background(), three); err != nil {
		t.Fatal(err)
	}
	windows = nil
	for _, r := range split.reads {
		windows = append(windows, stamp(r.window.From)[11:16]+"-"+stamp(r.window.To)[11:16])
	}
	if want := []string{"00:00-03:00", "00:00-01:00", "01:00-03:00", "01:00-02:00", "02:00-03:00"}; !slices.Equal(windows, want) {
		t.Errorf("a 3-hour window was read over %v, want %v, each split on a whole hour", windows, want)
	}

	offHour := readOf(t, fix, database, request)
	offHour.Request.Window = activity.Window{From: fix.Now.Add(-6*hour + 10*time.Minute), To: fix.Now.Add(-5*hour + 20*time.Minute)}
	split = &fixtureStore{t: t, fix: fix, limit: hour}
	if _, err := Reader(split, nil)(context.Background(), offHour); err != nil {
		t.Fatal(err)
	}
	windows = nil
	for _, r := range split.reads {
		windows = append(windows, stamp(r.window.From)[11:16]+"-"+stamp(r.window.To)[11:16])
	}
	if want := []string{"00:10-01:20", "00:10-01:00", "01:00-01:20"}; !slices.Equal(windows, want) {
		t.Errorf("a window from 00:10 to 01:20 was read over %v, want %v, split on the next whole hour", windows, want)
	}

	other := &fixtureStore{t: t, fix: fix, err: errors.New("UNKNOWN_TABLE")}
	page, err = Reader(other, nil)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	if n := page.Items[0].Experiment.Numbers; n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonStoreRefused || len(other.reads) != 1 {
		t.Errorf("a refusal that is no read limit: %d reads, sessions beside %+v; want 1 read and store_refused", len(other.reads), n.SessionsUnknown)
	}
}

// TestTheTelemetryStoreSplitsOnlyOnItsReadLimits holds the store's read limits to ClickHouse's
// row, time, memory, byte and row-or-byte limit codes, each wrapped in another error.
func TestTheTelemetryStoreSplitsOnlyOnItsReadLimits(t *testing.T) {
	for _, code := range []int{158, 159, 241, 307, 396} {
		if err := fmt.Errorf("reading the hour rows: %w", &eventstoreaccess.Error{Status: 500, Code: code}); !(telemetryStore{}).IsReadLimit(err) {
			t.Errorf("code %d is no read limit, want one", code)
		}
	}
	for _, err := range []error{&eventstoreaccess.Error{Status: 404, Code: 60}, errors.New("MEMORY_LIMIT_EXCEEDED"), nil} {
		if (telemetryStore{}).IsReadLimit(err) {
			t.Errorf("%v is a read limit, want none", err)
		}
	}
}

// TestRowsThatSplitReadsGiveAreCheckedTogether gives session s1 another role from 02:00 on, from a
// store that takes one hour at a time: each read alone holds one role, and the joined rows give
// store_refused.
func TestRowsThatSplitReadsGiveAreCheckedTogether(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, _ := contract(t, "one-experiment")
	store := &fixtureStore{t: t, fix: fix, limit: hour, edit: func(h *activity.ExperimentHour) {
		if h.SessionID == "s1" && !h.Hour.Before(fix.Now.Add(-4*hour)) {
			h.WorkerRole = "reviewer"
		}
	}}
	page, err := Reader(store, nil)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	if n := page.Items[0].Experiment.Numbers; n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonStoreRefused {
		t.Errorf("s1 with two roles across split reads: sessions %+v beside %+v, want store_refused", n.Sessions, n.SessionsUnknown)
	}
}

// TestEachStoreReadTakesTheRecheckedScopeAndARecheckErrorIsReturned reads with a Recheck that
// answers a narrower scope than the request's: the store read takes the rechecked one. A Recheck
// that fails gives its error, not a store refusal.
func TestEachStoreReadTakesTheRecheckedScopeAndARecheckErrorIsReturned(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, _ := contract(t, "one-experiment")
	read := readOf(t, fix, database, request)
	narrow := read.Scope
	narrow.Visible = []string{"EXP", "NARROW"}
	read.Recheck = func(context.Context) (activity.Scope, error) { return narrow, nil }
	store := &fixtureStore{t: t, fix: fix}
	if _, err := Reader(store, nil)(context.Background(), read); err != nil {
		t.Fatal(err)
	}
	if len(store.reads) != 1 || !slices.Equal(store.reads[0].visible, narrow.Visible) {
		t.Errorf("the store read took %+v, want the rechecked projects %v", store.reads, narrow.Visible)
	}
	lost := errors.New("conn reset by peer")
	calls := 0
	read.Recheck = func(context.Context) (activity.Scope, error) {
		if calls++; calls == 1 {
			return activity.Scope{}, lost
		}
		return narrow, nil
	}
	if _, err := Reader(&fixtureStore{t: t, fix: fix}, nil)(context.Background(), read); !errors.Is(err, lost) {
		t.Errorf("a failing Recheck answers %v, want its error", err)
	}
}

func TestJoinedReadsKeepTheNarrowestMarks(t *testing.T) {
	early, late := clock(0, 0), clock(1, 0)
	a := activity.ExperimentHours{DataFrom: new(early), DataTo: new(late), Rows: []activity.ExperimentHour{{SessionID: "a"}}}
	b := activity.ExperimentHours{DataFrom: new(late), DataTo: new(early), Rows: []activity.ExperimentHour{{SessionID: "b"}}}
	got := joinHours(a, b)
	if !got.DataFrom.Equal(late) || !got.DataTo.Equal(early) || len(got.Rows) != 2 {
		t.Errorf("joined %+v, want data from the later, data to the earlier, 2 rows", got)
	}
	if got := joinHours(a, activity.ExperimentHours{}); got.DataFrom != nil || got.DataTo != nil {
		t.Errorf("a piece with no marks gives marks %v and %v, want none", got.DataFrom, got.DataTo)
	}
	visible, hidden := activity.ExperimentHours{ExperimentVisible: true}, activity.ExperimentHours{}
	if !joinHours(visible, visible).ExperimentVisible || joinHours(visible, hidden).ExperimentVisible || joinHours(hidden, visible).ExperimentVisible {
		t.Error("the joined pieces say the experiment is visible unless both pieces say so, want visible only when both do")
	}
}

func TestSubagentsAreCountedOnlyWhenTheStoreGivesParents(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, _ := contract(t, "one-experiment")
	read := func(edit func(*activity.ExperimentHour)) activity.ExperimentNumbers {
		t.Helper()
		page, err := Reader(&fixtureStore{t: t, fix: fix, edit: edit}, nil)(context.Background(), readOf(t, fix, database, request))
		if err != nil {
			t.Fatal(err)
		}
		return *page.Items[0].Experiment.Numbers
	}
	placed := func(h *activity.ExperimentHour) {
		switch h.SessionID {
		case "s2":
			h.ParentSession, h.RootSession = "s1", "s1"
		default:
			h.RootSession = h.SessionID
		}
	}
	n := read(placed)
	if s := n.Sessions; s == nil || s.Total != 3 || s.Named == nil || *s.Named != 2 || s.Subagents == nil || *s.Subagents != 1 ||
		s.SubagentsUnknown != nil {
		t.Errorf("s2 started by s1: sessions %+v, want 3 with 2 root sessions and 1 subagent", s)
	}
	want := map[string][2]int{"implementer": {1, 1}, "architect": {1, 0}}
	for _, role := range n.Roles {
		w := want[role.Role]
		if role.Named == nil || role.Subagents == nil || *role.Named != w[0] || *role.Subagents != w[1] || role.SubagentsUnknown != nil {
			t.Errorf("role %s: %v root sessions and %v subagents beside %+v, want %d and %d", role.Role, role.Named,
				role.Subagents, role.SubagentsUnknown, w[0], w[1])
		}
	}

	n = read(func(h *activity.ExperimentHour) {
		if placed(h); h.SessionID == "s3" {
			h.RootSession = ""
		}
	})
	if s := n.Sessions; s == nil || s.Total != 3 || s.Named != nil || s.Subagents != nil || s.SubagentsUnknown == nil ||
		s.SubagentsUnknown.Reason != reasonNoParent {
		t.Errorf("s3's parent not known: sessions %+v, want 3 with both counts null beside no_session_parent", s)
	}

	n = read(func(h *activity.ExperimentHour) {
		if placed(h); h.SessionID == "s3" {
			h.RootSession = "s1"
		}
	})
	if s := n.Sessions; s == nil || s.Named == nil || *s.Named != 1 || s.Subagents == nil || *s.Subagents != 2 {
		t.Errorf("s3 of the tree of s1, its parent not known: sessions %+v, want 1 root session and 2 subagents", s)
	}

	n = read(nil)
	if s := n.Sessions; s == nil || s.Total != 3 || s.Named != nil || s.Subagents != nil || s.SubagentsUnknown == nil ||
		s.SubagentsUnknown.Reason != reasonNoParent {
		t.Errorf("control: no parent in the store: sessions %+v, want 3 with both counts null beside no_session_parent", s)
	}
	for _, role := range n.Roles {
		if role.Named != nil || role.Subagents != nil || role.SubagentsUnknown == nil {
			t.Errorf("control: role %s counts %v and %v with no parent in the store, want null", role.Role, role.Named, role.Subagents)
		}
	}

	n = read(func(h *activity.ExperimentHour) {
		if placed(h); h.SessionID == "s1" && h.Hour.Equal(fix.Now.Add(-5*hour)) {
			h.ParentSession = "s3"
		}
	})
	if n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonStoreRefused {
		t.Errorf("s1 with a parent in one hour only: sessions %+v beside %+v, want store_refused", n.Sessions, n.SessionsUnknown)
	}

	n = read(func(h *activity.ExperimentHour) {
		if placed(h); h.SessionID == "s1" && h.Hour.Equal(fix.Now.Add(-5*hour)) {
			h.RootSession = ""
		}
	})
	if n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonStoreRefused {
		t.Errorf("s1 its own root in one hour only: sessions %+v beside %+v, want store_refused", n.Sessions, n.SessionsUnknown)
	}
}

func TestAWindowWithNoListedSessionHasNoAgentFigureAndKeepsItsReadMark(t *testing.T) {
	var fix fixture
	loadJSON(t, "fixture.json", &fix)
	database := seed(t, fix, "public")
	request, _ := contract(t, "not-covered")
	page, err := Reader(&fixtureStore{t: t, fix: fix}, nil)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	n := page.Items[0].Experiment.Numbers
	for name, u := range map[string]*activity.Unknown{"sessions": n.SessionsUnknown, "open time": n.OpenMsUnknown,
		"cost": n.Cost.USDUnknown, "calls": n.Cost.CallsUnknown, "tools": n.ToolsUnknown} {
		if u == nil || u.Reason != reasonNotCovered {
			t.Errorf("%s beside %+v, want not_covered", name, u)
		}
	}
	if n.Sessions != nil || n.OpenMs != nil || n.Cost.USD != nil || n.Parts.Work != nil {
		t.Errorf("figures %+v, %v, %v, %v with no listed session, want null", n.Sessions, n.OpenMs, n.Cost.USD, n.Parts.Work)
	}
	if n.DataTo == nil || !n.DataTo.Equal(fix.DataTo) || n.DataToUnknown != nil || n.ReadShort == nil {
		t.Errorf("read mark %v beside %+v, read short %+v, want %v kept and read short", n.DataTo, n.DataToUnknown, n.ReadShort, fix.DataTo)
	}
	if n.Coverage != "listed_sessions" {
		t.Errorf("coverage %q, want %q", n.Coverage, "listed_sessions")
	}

	request, _ = contract(t, "one-experiment")
	page, err = Reader(&fixtureStore{t: t, fix: fix}, nil)(context.Background(), readOf(t, fix, database, request))
	if err != nil {
		t.Fatal(err)
	}
	if n := page.Items[0].Experiment.Numbers; n.SessionsUnknown != nil || n.Sessions == nil || n.Sessions.Total != 3 {
		t.Errorf("control: the window with sessions gives %+v beside %+v, want 3 sessions", n.Sessions, n.SessionsUnknown)
	}
}

func TestTheTelemetryStoreKeepsEachColumnOfTheView(t *testing.T) {
	var statement string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		statement = string(body) + r.URL.Query().Get("query")
		fmt.Fprintln(w, `{"host":"","session_id":"","worker_role":"","agent_name":"","parent_session":"","root_session":"","hour_ms":0,"runs":[],`+
			`"actions":[],"costs":[],"data_from_ms":1798761600000,"data_to_ms":1798855000000,"experiment_visible":true}`)
		fmt.Fprintln(w, `{"host":"legion-exp","session_id":"t1","worker_role":"implementer","agent_name":"task","parent_session":"r1",`+
			`"root_session":"r1","hour_ms":1798851600000,"runs":[["tool_work",1798851600000,1798852200000]],"actions":[["git",1798851600000,1798851700000,1]],`+
			`"costs":[[1798851600000,1.5,0],[1798851650000,0,1]],"data_from_ms":1798761600000,"data_to_ms":1798855000000,"experiment_visible":true}`)
	}))
	t.Cleanup(server.Close)
	at := func(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
	got, err := TelemetryStore(telemetry.NewReader(telemetry.Config{URL: server.URL, Read: eventstoreaccess.Login{User: "legion_dispatch", Password: "x"}})).ExperimentHours(t.Context(),
		activity.Scope{Project: "EXP", Visible: []string{"EXP"}}, "alpha-01", []string{"EXP-1"},
		activity.Window{From: at(1798848000000), To: at(1798855200000)})
	if err != nil {
		t.Fatalf("read: %v (statement %q)", err, statement)
	}
	want := activity.ExperimentHours{DataFrom: new(at(1798761600000)), DataTo: new(at(1798855000000)), ExperimentVisible: true,
		Rows: []activity.ExperimentHour{{Host: "legion-exp", SessionID: "t1", WorkerRole: "implementer", AgentName: "task",
			ParentSession: "r1", RootSession: "r1", Hour: at(1798851600000),
			Runs:    []activity.ExperimentRun{{State: "tool_work", Start: at(1798851600000), End: at(1798852200000)}},
			Actions: []activity.ExperimentAction{{Class: "git", Start: at(1798851600000), End: at(1798851700000), Begins: true}},
			Calls:   []activity.ExperimentCall{{At: at(1798851600000), USD: 1.5}, {At: at(1798851650000), Unpriced: true}}}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the store gives\n%+v\nwant\n%+v", got, want)
	}
	if !strings.Contains(statement, "parent_session") || !strings.Contains(statement, "root_session") {
		t.Errorf("the statement %q does not ask for parent_session and root_session", statement)
	}
}
