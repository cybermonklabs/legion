package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The helpers the items route's tests (evals_items_test.go) and the live evals view's
// (delivery_live_evals_test.go) read the eval registry through: the histories they read, the day
// rows the refresher writes of them, the registry's own writes and reads where no route of this
// build reaches them, and an eval route's refusal.

// testServerBuild is the build every test server runs as (newTestServer's Deps.Build): what the
// day rows its eval readings writes, and the items tests' own writes, keep record as their writer
// (eval_days.built_by).
const testServerBuild = "api-test-build"

// evalAuthor is the person the items tests write the registry as.
var evalAuthor = model.Actor{Kind: "user", ID: "alice"}

// evalRequest sends body to target as alice, under key where key is not empty.
func evalRequest(t *testing.T, handler http.Handler, method, target string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, handler, method, target, body, "alice", key)
}

// evalGet reads target as alice and decodes its 200 answer as T.
func evalGet[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := evalRequest(t, handler, http.MethodGet, target, nil, "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", target, response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// evalRefusal is a refusal of an eval route: its code, its message and, for a readings write, the
// refused rows.
type evalRefusal struct {
	Code        string           `json:"code"`
	Error       string           `json:"error"`
	Field       string           `json:"field"`
	Rows        []evals.RowError `json:"rows"`
	RowsOmitted int              `json:"rows_omitted"`
}

// seriesValues is the series name of values, failing where they state none.
func seriesValues(t *testing.T, values []evals.SeriesValues, name string) evals.SeriesValues {
	t.Helper()
	for _, series := range values {
		if series.Series.Series == name {
			return series
		}
	}
	t.Fatalf("the values state no series %s", name)
	return evals.SeriesValues{}
}

// reading is one row of a readings write.
func reading(series string, value float64, at time.Time) map[string]any {
	return map[string]any{"series": series, "row_kind": "sample", "row_key": "run-" + fmt.Sprint(value), "value": value, "measured_at": at.Format(time.RFC3339Nano)}
}

// readingRows is rows, each a reading, as the rows of a readings write (evals.Batch).
func readingRows(t *testing.T, rows []any) []json.RawMessage {
	t.Helper()
	encoded := make([]json.RawMessage, len(rows))
	for index, row := range rows {
		encoded[index] = json.RawMessage(mustJSON(t, row))
	}
	return encoded
}

// currentEvals is the page of project's current evals (evals.Store.Current, one snapshot), every
// eval of the project in one page.
func currentEvals(t *testing.T, database *store.Store, deps Deps, project string) evals.Page[evals.Entry] {
	t.Helper()
	page, err := evals.New(database, deps.Docs, deps.Events, deps.Attributor).Current(t.Context(), []string{project}, "", evalPageMax, 0)
	if err != nil {
		t.Fatalf("read the evals of %s: %v", project, err)
	}
	return page
}

// evalValuesOf is each listed series of slug's eval of project with its values over the window,
// the compare range and the repositories query names, as an eval's read states them from its day
// rows: its definition, the deploy repository recorded with the rows, each series' first day, how
// far its family's rows are whole through, and the day rows of the window and the compare range,
// read in one snapshot and folded once it is committed.
func evalValuesOf(t *testing.T, database *store.Store, deps Deps, project, slug string, query url.Values) []evals.SeriesValues {
	t.Helper()
	ctx := t.Context()
	ranges, err := parseEvalRanges(query)
	if err != nil {
		t.Fatalf("read the ranges of %s: %v", query.Encode(), err)
	}
	tx, err := evals.New(database, deps.Docs, deps.Events, deps.Attributor).BeginSnapshot(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s/%s: %v", project, slug, err)
	}
	defer tx.Rollback(ctx)
	entry, found, err := evals.EvalIn(ctx, tx, evals.EvalID(project, slug))
	if err != nil || !found {
		t.Fatalf("read the eval %s/%s: found %t, %v", project, slug, found, err)
	}
	entries := []evals.Entry{entry}
	deployRepo, err := evals.DeployRepoIn(ctx, tx)
	if err != nil {
		t.Fatalf("read the deploy repository the rows stand built under: %v", err)
	}
	repos, err := evals.StoredRepos(ctx, tx, []string{project}, query["repo"])
	if err != nil {
		t.Fatalf("read the repositories of %v: %v", query["repo"], err)
	}
	firsts, err := evals.FirstDaysIn(ctx, tx, entries, deployRepo)
	if err != nil {
		t.Fatalf("read the first days of %s: %v", entry.Definition.EvalID, err)
	}
	built, err := evals.BuiltIn(ctx, tx, entries, time.Now().UTC())
	if err != nil {
		t.Fatalf("read how far the rows of %s are built: %v", entry.Definition.EvalID, err)
	}
	rows, err := evals.DayWindowIn(ctx, tx, []string{project}, entries, deployRepo, repos, ranges.window, ranges.compare)
	if err != nil {
		t.Fatalf("read the day rows of %s: %v", entry.Definition.EvalID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("end the read of %s: %v", entry.Definition.EvalID, err)
	}
	values := evals.SeriesValuesOf(entry, rows, firsts[entry.Definition.EvalID], ranges.window, ranges.compare)
	return built.Withhold(entry.Definition, values, ranges.window, ranges.compare)
}

// goldenLegionWindow is what this package reads of one of legion/metrics' golden files: the
// history it was recorded over, its window and, by scope, the figures the base head's Legion
// section answered for it.
type goldenLegionWindow struct {
	Spec struct {
		Project string    `json:"project"`
		Trees   int       `json:"trees"`
		Now     time.Time `json:"now"`
	} `json:"spec"`
	Window struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"window"`
	Reports map[string]struct {
		Finished int `json:"finished"`
		WorkTime struct {
			MedianHours float64           `json:"median_hours"`
			P90Hours    float64           `json:"p90_hours"`
			Issues      []json.RawMessage `json:"issues"`
		} `json:"work_time"`
		PhaseTime struct {
			Bars []struct {
				Role                string  `json:"role"`
				Hours               float64 `json:"hours"`
				Issues              int     `json:"issues"`
				MedianHoursPerIssue float64 `json:"median_hours_per_issue"`
			} `json:"bars"`
			IdleShare float64 `json:"idle_share"`
		} `json:"phase_time"`
		Rework struct {
			MedianReviewRounds    float64 `json:"median_review_rounds"`
			SentBackShare         float64 `json:"sent_back_share"`
			HoursAfterFirstReview float64 `json:"hours_after_first_review"`
		} `json:"rework"`
	} `json:"reports"`
}

// readGoldenLegionWindows reads every golden file of legion/metrics (the base head 8f6e8562's
// answers over one legiontest history; legion_golden_test.go in internal/dispatch/evals says how
// they were recorded and why the oracle moved from 02a7b3c6).
func readGoldenLegionWindows(t *testing.T) []goldenLegionWindow {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "legion", "metrics", "testdata", "golden_compute", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("list the golden files: %d, %v", len(files), err)
	}
	windows := make([]goldenLegionWindow, len(files))
	for index, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if err := json.Unmarshal(raw, &windows[index]); err != nil {
			t.Fatalf("decode %s: %v", file, err)
		}
	}
	return windows
}

// seedEvalHistories writes into database, behind handler, the two histories the eval reads are
// checked over, and then refreshes their day rows as the server's refresher writes them, as of
// the later end of the two (refreshEvalDays), which seeds every project's evals too:
// deliverytest's (DELIV, whose issues every pull request names, and DELIVX, which holds none) over
// days of history, and the legiontest history legion/metrics' golden files were recorded over
// (GOLDEN). It answers the delivery fixture and the golden windows.
func seedEvalHistories(t *testing.T, database *store.Store, deps Deps, days int) (deliveryseed.Fixture, []goldenLegionWindow) {
	t.Helper()
	return seedEvalHistoriesAs(t, database, deps, days, false)
}

// seedEvalHistoriesByIssue is seedEvalHistories with the delivery history's attribution inputs left
// unread before the refresh (leaveAttributionInputsUnread), so every pull request counts for DELIV,
// the project of the issue its row names: the history of a test whose oracle is that issue.
func seedEvalHistoriesByIssue(t *testing.T, database *store.Store, deps Deps, days int) (deliveryseed.Fixture, []goldenLegionWindow) {
	t.Helper()
	return seedEvalHistoriesAs(t, database, deps, days, true)
}

// seedEvalHistoriesAs is seedEvalHistories, and with byIssue seedEvalHistoriesByIssue.
func seedEvalHistoriesAs(t *testing.T, database *store.Store, deps Deps, days int, byIssue bool) (deliveryseed.Fixture, []goldenLegionWindow) {
	t.Helper()
	fixture := deliverytest.Seed(t, database.Pool, deliveryseed.Spec{Seed: 2916, OneProject: true, Days: days})
	if byIssue {
		leaveAttributionInputsUnread(t, database.Pool)
	}
	windows := readGoldenLegionWindows(t)
	spec := windows[0].Spec
	history := legiontest.Seed(t, database.Pool, legionseed.Spec{Project: spec.Project, Trees: spec.Trees, Now: spec.Now})
	storeLegionFacts(t, database, history.Project, spec.Now)
	end := spec.Now
	if fixture.To.After(end) {
		end = fixture.To
	}
	refreshEvalDays(t, evals.New(database, deps.Docs, deps.Events, deps.Attributor), database, end.Add(-time.Minute))
	return fixture, windows
}

// storeLegionFacts stores what the facts consumer derives from project's Legion history, as of
// now: the facts of every issue and the filings metric 4 classes (legionfacts.ComputeProject, as
// the facts consumer computes them), from which the refresher writes the project's Legion day rows.
func storeLegionFacts(t *testing.T, database *store.Store, project string, now time.Time) {
	t.Helper()
	ctx := t.Context()
	rows, filings, err := legionfacts.ComputeProject(ctx, database.Pool, project, now)
	if err != nil {
		t.Fatalf("compute the facts of %s: %v", project, err)
	}
	if _, err := legionfacts.WriteProject(ctx, database.Pool, legionfacts.ProjectWrite{Project: project, Rows: rows, Whole: true}); err != nil {
		t.Fatalf("write the facts of %s: %v", project, err)
	}
	if err := legionfacts.WriteFilings(ctx, database.Pool, legionfacts.FilingsWrite{Project: project, Filings: filings, Whole: true}); err != nil {
		t.Fatalf("write the filings of %s: %v", project, err)
	}
}

// refreshEvalDays writes the day rows of database as the server's refresher writes them, as of now
// (evals.Store.RefreshThrough, under testServerBuild): every project seeded, and every family's
// rows from its first input day through now's UTC day, each day with its zero rows.
func refreshEvalDays(t *testing.T, registry *evals.Store, database *store.Store, now time.Time) {
	t.Helper()
	deps := evals.RefresherDeps{Horizon: events.NewHorizon(database.Pool), Build: testServerBuild}
	if err := registry.RefreshThrough(t.Context(), deps, now); err != nil {
		t.Fatalf("refresh the day rows as of %s: %v", now.Format(time.RFC3339), err)
	}
}

// leaveAttributionInputsUnread clears every stored pull request's attribution inputs, as a row
// stored before its GitHub facts were read for them holds none, so the issue its row names
// (issue_key) stands as its attribution: no inputs were read, and a row with none counts by the
// one list its issue_key gives (evals/delivery_days.go's attribution). A test whose oracle is
// deliverytest's issue_key, the project of the issue it names each pull request after, reads its
// rows this way: the history's issues own no repository and only its project's default is the
// deploy repository, so with the inputs read most of its pull requests would count by the
// published defaults (under owner keys whose lists name the issue's project), and those of its
// other repositories, and every one naming an issue of its second project, for no project the
// issue names.
func leaveAttributionInputsUnread(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		update delivery_pull_requests
		set attribution_title_keys = null, attribution_cited_issues = null, attribution_branch_keys = null, attribution_commit_keys = null
	`); err != nil {
		t.Fatalf("leave the pull requests' attribution inputs unread: %v", err)
	}
}

// storedDayRows reads every eval_days row of project, listed or not, every repository's, in key
// order: the rows the partition is checked over, the unowned-p0 rows of each repository among them,
// and the unlisted job series DayWindowIn leaves out.
func storedDayRows(t *testing.T, pool *store.Pool, project string) []evals.DayRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select eval_id, series, repo, day, listed, n, sum, num, den, max, samples, counts, via_repository
		from eval_days where project_key = $1 order by eval_id, series, repo, day
	`, project)
	if err != nil {
		t.Fatalf("read the day rows of %s: %v", project, err)
	}
	defer rows.Close()
	var stored []evals.DayRow
	for rows.Next() {
		row := evals.DayRow{ProjectKey: project}
		var counts []byte
		if err := rows.Scan(&row.EvalID, &row.Series, &row.Repo, &row.Day, &row.Listed, &row.N, &row.Sum, &row.Num, &row.Den,
			&row.Max, &row.Samples, &counts, &row.ViaRepository); err != nil {
			t.Fatalf("read the day rows of %s: %v", project, err)
		}
		if err := json.Unmarshal(counts, &row.Counts); err != nil {
			t.Fatalf("decode the counts of %s %s: %v", row.EvalID, row.Series, err)
		}
		row.Day = row.Day.UTC()
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the day rows of %s: %v", project, err)
	}
	return stored
}

// checkDayRowPartition is the repository partition over rows, one project's: for every eval,
// series and day, the rows of its repositories add up to its all-repositories row (n, sum, num,
// den, every count and via_repository; sums within 1e-9 of each other, relative to the larger),
// and their samples, put together, are its samples. A repository's row with no all-repositories
// row beside it, or an all-repositories row that counts a row with no repository's row, fails too:
// every counted row is in one repository's rows (a zero row, which counts none, has none); and so
// does a row whose via_repository is more than its n, the rows it counts. It answers how many
// series days it checked and how many repository rows they held.
func checkDayRowPartition(t *testing.T, rows []evals.DayRow) (seriesDays, repositoryRows int) {
	t.Helper()
	type key struct {
		evalID, series string
		day            time.Time
	}
	all := map[key]evals.DayRow{}
	byRepo := map[key][]evals.DayRow{}
	for _, row := range rows {
		if row.ViaRepository > row.N {
			t.Errorf("%s %s of %q on %s counts %d rows through a repository among its %d", row.EvalID, row.Series, row.Repo,
				row.Day.Format(time.DateOnly), row.ViaRepository, row.N)
		}
		k := key{row.EvalID, row.Series, row.Day}
		if row.Repo == "" {
			all[k] = row
			continue
		}
		byRepo[k] = append(byRepo[k], row)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(math.Abs(a), math.Abs(b)) }
	value := func(v *float64) float64 {
		if v == nil {
			return 0
		}
		return *v
	}
	for k := range byRepo {
		if _, held := all[k]; !held {
			t.Errorf("%s %s on %s has repository rows and no all-repositories row", k.evalID, k.series, k.day.Format(time.DateOnly))
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(all), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.evalID, b.evalID), cmp.Compare(a.series, b.series), a.day.Compare(b.day))
	}) {
		whole, parts := all[k], byRepo[k]
		name := fmt.Sprintf("%s %s on %s", k.evalID, k.series, k.day.Format(time.DateOnly))
		if len(parts) == 0 {
			if whole.N != 0 {
				t.Errorf("%s has an all-repositories row of %d rows and no repository's row", name, whole.N)
			}
			continue
		}
		seriesDays, repositoryRows = seriesDays+1, repositoryRows+len(parts)
		n, via := 0, 0
		var sum, num, den float64
		counts := map[string]float64{}
		var samples []float64
		for _, part := range parts {
			n, via = n+part.N, via+part.ViaRepository
			sum, num, den = sum+value(part.Sum), num+value(part.Num), den+value(part.Den)
			for name, count := range part.Counts {
				counts[name] += count
			}
			samples = append(samples, part.Samples...)
		}
		wholeCounts := map[string]float64{}
		for name, count := range whole.Counts {
			wholeCounts[name] = count
		}
		wholeSamples := slices.Clone(whole.Samples)
		slices.Sort(samples)
		slices.Sort(wholeSamples)
		if n != whole.N || via != whole.ViaRepository || !near(sum, value(whole.Sum)) || !near(num, value(whole.Num)) ||
			!near(den, value(whole.Den)) || !maps.Equal(counts, wholeCounts) || !slices.Equal(samples, wholeSamples) {
			t.Errorf("%s: the %d repositories' rows add up to n %d, via %d, sum %g, num %g, den %g, counts %v, %d samples; the all-repositories row holds n %d, via %d, sum %g, num %g, den %g, counts %v, %d samples",
				name, len(parts), n, via, sum, num, den, counts, len(samples), whole.N, whole.ViaRepository, value(whole.Sum), value(whole.Num),
				value(whole.Den), wholeCounts, len(wholeSamples))
		}
	}
	return seriesDays, repositoryRows
}

// evalDaysEnding is the n whole UTC days ending at end, exclusive.
func evalDaysEnding(n int, end time.Time) evals.Range {
	return evals.Range{From: end.AddDate(0, 0, -n), To: end}
}

// firstByteDifference is the first index at which a and b differ.
func firstByteDifference(a, b []byte) int {
	for index := range min(len(a), len(b)) {
		if a[index] != b[index] {
			return index
		}
	}
	return min(len(a), len(b))
}

// mustJSON is value encoded as JSON, failing the test where it does not encode: the eval tests
// compare two answers, or log one, by their encoded text.
func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(encoded)
}
