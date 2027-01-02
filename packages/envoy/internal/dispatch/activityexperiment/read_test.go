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
	limit time.Duration
}

func (f *fixtureStore) ExperimentHours(_ context.Context, _ activity.Scope, experiment string, issues []string,
	window activity.Window) (activity.ExperimentHours, error) {
	f.reads = append(f.reads, storeRead{experiment: experiment, issues: issues, window: window})
	if f.err != nil {
		return activity.ExperimentHours{}, f.err
	}
	if f.limit > 0 && window.To.Sub(window.From) > f.limit {
		return activity.ExperimentHours{}, errors.New("TOO_MANY_ROWS_OR_BYTES")
	}
	out := activity.ExperimentHours{DataFrom: new(f.fix.DataFrom), DataTo: new(f.fix.DataTo), HidesSessions: f.hides}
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
	for _, name := range []string{"list", "one-experiment", "two-experiments", "before-after", "no-store", "no-store-compared",
		"hidden-sessions", "read-short"} {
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
			if strings.HasPrefix(name, "no-store") {
				source = nil
			}
			page, err := Reader(source)(context.Background(), readOf(t, fix, database, doc.Request))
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
	page, err := Reader(store)(context.Background(), readOf(t, fix, database, request))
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
	list, err := Reader(&fixtureStore{t: t, fix: fix})(context.Background(), hidden)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Key != "experiment:alpha-01" || *list.Total != 1 {
		t.Errorf("with EXP-3 out of the scope the list answers %+v, want alpha-01 alone", list.Items)
	}
	hidden.Request.Labels, hidden.Request.Include = []string{"experiment:beta-01"}, []string{activity.IncludeNumbers}
	var missing *activity.LabelNotFound
	if _, err := Reader(&fixtureStore{t: t, fix: fix})(context.Background(), hidden); !errors.As(err, &missing) || missing.Label != "experiment:beta-01" {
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
			page, err := Reader(store)(context.Background(), readOf(t, fix, seed(t, fix, row.visibility), request))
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
	page, err := Reader(store)(context.Background(), readOf(t, fix, database, request))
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

	always := &fixtureStore{t: t, fix: fix, err: errors.New("TOO_MANY_ROWS_OR_BYTES")}
	week := readOf(t, fix, database, request)
	week.Request.Window = activity.Window{From: fix.DataFrom, To: fix.DataFrom.Add(8 * 24 * hour)}
	page, err = Reader(always)(context.Background(), week)
	if err != nil {
		t.Fatal(err)
	}
	if n := page.Items[0].Experiment.Numbers; n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonStoreRefused ||
		len(always.reads) > maxStoreReads {
		t.Errorf("a store that refuses every read: %d reads, sessions beside %+v; want at most %d reads and store_refused",
			len(always.reads), n.SessionsUnknown, maxStoreReads)
	}
}

func TestJoinedReadsKeepTheNarrowestMarks(t *testing.T) {
	early, late := clock(0, 0), clock(1, 0)
	a := activity.ExperimentHours{DataFrom: new(early), DataTo: new(late), Rows: []activity.ExperimentHour{{SessionID: "a"}}}
	b := activity.ExperimentHours{DataFrom: new(late), DataTo: new(early), HidesSessions: true, Rows: []activity.ExperimentHour{{SessionID: "b"}}}
	got := joinHours(a, b)
	if !got.DataFrom.Equal(late) || !got.DataTo.Equal(early) || !got.HidesSessions || len(got.Rows) != 2 {
		t.Errorf("joined %+v, want data from the later, data to the earlier, hides sessions, 2 rows", got)
	}
	if got := joinHours(a, activity.ExperimentHours{}); got.DataFrom != nil || got.DataTo != nil {
		t.Errorf("a piece with no marks gives marks %v and %v, want none", got.DataFrom, got.DataTo)
	}
}
