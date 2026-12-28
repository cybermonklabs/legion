package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type includedStepsRow struct {
	Key       string             `json:"key"`
	Steps     *[]json.RawMessage `json:"steps"`
	StepCount *int               `json:"step_count"`
}

func listedRows(t *testing.T, handler http.Handler, path string) map[string]includedStepsRow {
	t.Helper()
	response := wantStatus(t, path, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	var listed struct {
		Items []includedStepsRow `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, response.Body.String())
	}
	rows := map[string]includedStepsRow{}
	for _, row := range listed.Items {
		rows[row.Key] = row
	}
	return rows
}

func rawTexts(raws []json.RawMessage) []string {
	texts := make([]string, len(raws))
	for index, raw := range raws {
		texts[index] = string(raw)
	}
	return texts
}

func runIDs(t *testing.T, what string, raws []json.RawMessage) []string {
	t.Helper()
	ids := make([]string, len(raws))
	for index, raw := range raws {
		var run struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("decode a run of %s: %v (%s)", what, err, raw)
		}
		ids[index] = run.ID
	}
	return ids
}

func wantStepsPollRefused(t *testing.T, handler http.Handler, path string) apiErrorBody {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	refusal := decodeBody[apiErrorBody](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" {
		t.Errorf("%s answered %d %s, want 400 INVALID_QUERY", path, response.Code, response.Body.String())
	}
	return refusal
}

var namedReadRoute = regexp.MustCompile(`GET (/api/v2/[A-Za-z0-9_{}/-]+)`)

var (
	namedLimitedRead = regexp.MustCompile(`GET (/api/v2/[A-Za-z0-9_{}/-]+\?[A-Za-z0-9_{}=&/-]*\blimit=\d+[A-Za-z0-9_{}=&/-]*)`)
	namedLimit       = regexp.MustCompile(`\blimit=(\d+)`)
	namedStepsPage   = regexp.MustCompile(`offset=(\d+)&limit=(\d+)\b`)
	statedFirst      = regexp.MustCompile(`the first (\d+)`)
	statedPage       = regexp.MustCompile(`a page of (\d+)`)
	statedHolds      = regexp.MustCompile(`holds (\d+)`)
)

func servedDescription(t *testing.T, handler http.Handler, route string) string {
	t.Helper()
	var document struct {
		Paths map[string]struct {
			Get struct {
				Description string `json:"description"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(readServedOpenAPI(t, handler, "", "").Body.Bytes(), &document); err != nil {
		t.Fatalf("decode the served OpenAPI document: %v", err)
	}
	return document.Paths[route].Get.Description
}

func namedNumbers(t *testing.T, pattern *regexp.Regexp, text string) [][]int {
	t.Helper()
	matches := pattern.FindAllStringSubmatch(text, -1)
	numbers := make([][]int, len(matches))
	for index, match := range matches {
		for _, digits := range match[1:] {
			number, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("%s names %q: %v", pattern, match[0], err)
			}
			numbers[index] = append(numbers[index], number)
		}
	}
	return numbers
}

func includeStepsPassage(description string) string {
	start, end := len(description), 0
	for _, pattern := range []*regexp.Regexp{namedLimitedRead, namedStepsPage} {
		for _, span := range pattern.FindAllStringIndex(description, -1) {
			start, end = min(start, span[0]), max(end, span[1])
		}
	}
	rest, _, _ := strings.Cut(description[end:], ".")
	return description[start:end] + rest
}

func TestIssueListIncludeStepsCarriesEachIssuesRuns(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	daemon := daemonSessionOf("LEG")
	createTestProject(t, handler, "LEG")
	root := createProjectIssue(t, handler, "LEG", "An issue above the two", "")
	ran := createProjectIssue(t, handler, "LEG", "An issue three runs over two tasks ran on, under a plan that reorders the tasks", "")
	idle := createProjectIssue(t, handler, "LEG", "An issue no step ran on", "")
	for _, key := range []string{ran, idle} {
		path := "/api/v1/issues/" + key
		wantStatus(t, "put "+key+" under "+root+" on a route", dispatchRequest(t, handler, http.MethodPatch, path,
			map[string]any{"parent": root, "route": "role:reviewer"}, "alice"), http.StatusOK)
	}
	putPlanRecordOK(t, handler, ran, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": 2,
		"tasks": []map[string]any{
			{"id": "b", "steps": []string{"reviewer"}, "needs": []string{}},
			{"id": "a", "steps": []string{"implementer"}, "needs": []string{}},
		},
	})
	first := startRun(t, handler, "LEG", ran, "a", "implementer", 1, 1, stepStart)
	reviewed := startRun(t, handler, "LEG", ran, "b", "reviewer", 1, 1, stepStart.Add(2*time.Minute))
	second := startRun(t, handler, "LEG", ran, "a", "implementer", 1, 1, stepStart.Add(time.Minute))

	ownPath := "/api/v2/issues/" + ran + "/steps?limit=200"
	own := wantStatus(t, ownPath, dispatchRequest(t, handler, http.MethodGet, ownPath, nil, "alice"), http.StatusOK)
	var runs struct {
		Items []json.RawMessage `json:"items"`
	}
	var ids struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := errors.Join(json.Unmarshal(own.Body.Bytes(), &runs), json.Unmarshal(own.Body.Bytes(), &ids)); err != nil {
		t.Fatalf("decode %s: %v", ownPath, err)
	}
	got := make([]string, len(ids.Items))
	for index, item := range ids.Items {
		got[index] = item.ID
	}
	if want := []string{reviewed, first, second}; !slices.Equal(got, want) {
		t.Fatalf("%s answered the runs %v, want %v: task b's run, which the plan puts first, then task a's two in the order they started", ownPath, got, want)
	}

	keys := "key=" + ran + "&key=" + idle
	reads := []string{
		"/api/v2/projects/LEG/issues",
		"/api/v2/issues?project=LEG",
		"/api/v2/issues?" + keys,
		"/api/v2/issues?ancestor=" + root,
		"/api/v2/projects/LEG/issues?route_status=unknown",
		"/api/v2/issues?" + keys + "&route_status=unknown",
	}
	polls := []string{
		"/api/v2/projects/LEG/issues?changed_after=0",
		"/api/v2/projects/LEG/issues?changed_after=0&route_status=unknown",
	}
	for _, path := range reads {
		included := withQuery(path, "include=steps")
		rows := listedRows(t, handler, included)
		for key, want := range map[string][]json.RawMessage{ran: runs.Items, idle: {}} {
			switch row, listed := rows[key]; {
			case !listed:
				t.Errorf("%s does not list %s", included, key)
			case row.Steps == nil:
				t.Errorf("%s lists %s with no steps member", included, key)
			case !slices.Equal(rawTexts(*row.Steps), rawTexts(want)):
				t.Errorf("%s gives %s the steps %s, want %s", included, key, rawTexts(*row.Steps), rawTexts(want))
			case row.StepCount == nil:
				t.Errorf("%s lists %s with no step_count member", included, key)
			case *row.StepCount != len(want):
				t.Errorf("%s gives %s the step_count %d, want %d", included, key, *row.StepCount, len(want))
			}
		}
	}

	for _, path := range polls {
		wantStepsPollRefused(t, handler, withQuery(path, "include=steps"))
	}

	for _, path := range slices.Concat(reads, polls) {
		bare := listedRows(t, handler, path)
		if _, listed := bare[ran]; !listed {
			t.Errorf("%s does not list %s", path, ran)
		}
		for key, row := range bare {
			if row.Steps != nil || row.StepCount != nil {
				t.Errorf("%s, without include=steps, gives %s a steps or step_count member", path, key)
			}
		}
	}
}

func TestIssueListIncludeStepsRowAndTheStepsPagesAfterItReadEveryRunOnce(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LEG")
	busy := createProjectIssue(t, handler, "LEG", "An issue past two pages of runs, over three tasks whose first runs start b, c, a", "")
	const ran = 453
	tasks := []string{"b", "c", "a"}
	written := make([]string, ran)
	for index := ran - 1; index >= 0; index-- {
		written[index] = startRun(t, handler, "LEG", busy, tasks[index%len(tasks)], "implementer", 1, 1, stepStart.Add(time.Duration(index)*time.Minute))
	}
	var want []string
	for first := range tasks {
		for index := first; index < ran; index += len(tasks) {
			want = append(want, written[index])
		}
	}

	for _, list := range []struct{ route, path string }{
		{"/api/v2/projects/{key}/issues", "/api/v2/projects/LEG/issues?include=steps"},
		{"/api/v2/issues", "/api/v2/issues?project=LEG&include=steps"},
	} {
		description := servedDescription(t, handler, list.route)
		reads := namedLimitedRead.FindAllStringSubmatch(description, -1)
		if len(reads) != 1 {
			t.Errorf("GET %s names %d reads with a limit, want the one read a row's steps hold the answer of", list.route, len(reads))
			continue
		}
		named := reads[0][1]
		limits, pages := namedNumbers(t, namedLimit, named), namedNumbers(t, namedStepsPage, description)
		if !slices.EqualFunc(limits, [][]int{{200}}, slices.Equal[[]int]) || !slices.EqualFunc(pages, [][]int{{200, 200}, {400, 200}}, slices.Equal[[]int]) {
			t.Errorf("GET %s names the steps reads %s and offset=&limit= %v, want one limit=200 and [[200 200] [400 200]]", list.route, named, pages)
			continue
		}
		passage, stated := includeStepsPassage(description), true
		for _, phrase := range []struct {
			pattern *regexp.Regexp
			want    int
		}{{statedFirst, 200}, {statedPage, 200}, {statedHolds, 50}} {
			numbers := namedNumbers(t, phrase.pattern, passage)
			if len(numbers) == 0 {
				t.Logf("GET %s states no %q, so the test reads no number there", list.route, phrase.pattern.String())
			}
			for _, number := range numbers {
				if number[0] != phrase.want {
					t.Errorf("GET %s states %q as %d, want %d", list.route, phrase.pattern.String(), number[0], phrase.want)
					stated = false
				}
			}
		}
		if !stated {
			continue
		}
		row, listed := listedRows(t, handler, list.path)[busy]
		if !listed || row.Steps == nil || row.StepCount == nil {
			t.Errorf("%s gives %s no steps or step_count member (listed: %v)", list.path, busy, listed)
			continue
		}
		if *row.StepCount != ran {
			t.Errorf("%s gives %s the step_count %d, want %d", list.path, busy, *row.StepCount, ran)
			continue
		}
		type readRuns struct {
			path string
			runs []string
		}
		readPage := func(path string) readRuns {
			var page struct {
				Total int               `json:"total"`
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(wantStatus(t, path, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK).Body.Bytes(), &page); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			if page.Total != ran {
				t.Errorf("%s answers the total %d, want %d", path, page.Total, ran)
			}
			return readRuns{path, runIDs(t, path, page.Items)}
		}
		route, _, _ := strings.Cut(strings.ReplaceAll(named, "{key}", busy), "?")
		runs := []readRuns{{list.path, runIDs(t, list.path, *row.Steps)}, readPage(strings.ReplaceAll(named, "{key}", busy))}
		for _, page := range namedStepsPage.FindAllString(description, -1) {
			runs = append(runs, readPage(route+"?"+page))
		}
		runs = append(runs, readPage(route+"?offset="+strconv.Itoa(pages[0][0])))
		spans := [][2]int{{0, 200}, {0, 200}, {200, 400}, {400, ran}, {200, 250}}
		for index, span := range spans {
			if read := runs[index]; !slices.Equal(read.runs, want[span[0]:span[1]]) {
				t.Errorf("%s read %d runs, want the %d from %d of the route's order: each task's runs in the order they started, the tasks in the order of their first runs, b, c, a", read.path, len(read.runs), span[1]-span[0], span[0])
			}
		}
	}
}

func TestIssueListIncludeStepsReadsAPagesRunsInAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	handler, _, _ := newTestServer(t, testServerOptions{tracer: counter})
	createListedIssues(t, handler, "LEG", 20)
	var listed struct {
		Items []includedStepsRow `json:"items"`
	}
	order := "/api/v2/projects/LEG/issues?limit=20"
	if err := json.Unmarshal(wantStatus(t, order, dispatchRequest(t, handler, http.MethodGet, order, nil, "alice"), http.StatusOK).Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode %s: %v", order, err)
	}
	if len(listed.Items) != 20 {
		t.Fatalf("%s answered %d rows, want 20", order, len(listed.Items))
	}
	ran := map[string]int{}
	for index, row := range listed.Items {
		ran[row.Key] = 1
		if index == 0 || index == len(listed.Items)-1 {
			ran[row.Key] = 201
		}
		for run := range ran[row.Key] {
			startRun(t, handler, "LEG", row.Key, "a", "implementer", 1, 1, stepStart.Add(time.Duration(run)*time.Minute))
		}
	}
	sent := func(path string, rows, past int, included bool) int {
		t.Helper()
		response := countedGet(t, handler, path)
		trips, batched := counter.takeBatched()
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", path, response.Code, response.Body.String())
		}
		var page struct {
			Items []includedStepsRow `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if len(page.Items) != rows {
			t.Fatalf("%s answered %d rows, want %d", path, len(page.Items), rows)
		}
		held := 0
		for _, row := range page.Items {
			if !included {
				continue
			}
			if written := ran[row.Key]; row.Steps == nil || row.StepCount == nil || len(*row.Steps) != min(written, 200) || *row.StepCount != written {
				t.Fatalf("%s gives %s other steps or another step_count than the first %d of its %d runs", path, row.Key, min(written, 200), written)
			}
			if ran[row.Key] > 200 {
				held++
			}
		}
		if included && held != past {
			t.Fatalf("%s holds %d rows of more than 200 runs, want %d", path, held, past)
		}
		statements := len(batched)
		for _, trip := range trips {
			if !strings.HasPrefix(trip, "batch of ") {
				statements++
			}
		}
		return statements
	}
	for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG"} {
		added := map[int]int{}
		for _, page := range []struct{ rows, past int }{{2, 1}, {20, 2}} {
			path := withQuery(list, "limit="+strconv.Itoa(page.rows))
			added[page.rows] = sent(withQuery(path, "include=steps"), page.rows, page.past, true) - sent(path, page.rows, 0, false)
		}
		t.Logf("%s with include=steps sends %d statements more than without on a page of 2 rows, one of more than 200 runs, and %d more on a page of 20 rows, two of more than 200 runs", list, added[2], added[20])
		if added[2] < 1 || added[2] != added[20] {
			t.Errorf("%s with include=steps sends %d statements more than without on a page of 2 rows, one of more than 200 runs, and %d more on a page of 20 rows, two of more than 200 runs; want the same number, at least one", list, added[2], added[20])
		}
	}
}

func TestIssueListIncludeStepsRefusesAChangedAfterPollForTheStepsRoute(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LEG")
	issue := createProjectIssue(t, handler, "LEG", "An issue a step ran on", "")
	run := startRun(t, handler, "LEG", issue, "default", "implementer", 1, 1, stepStart)

	for _, path := range []string{
		"/api/v2/projects/LEG/issues?changed_after=0&include=steps",
		"/api/v2/issues?changed_after=0&include=steps",
	} {
		refusal := wantStepsPollRefused(t, handler, path)
		named := namedReadRoute.FindStringSubmatch(refusal.Error)
		if named == nil {
			t.Errorf("%s answered %q, which names no GET route to read the steps from", path, refusal.Error)
			continue
		}
		remedy := strings.ReplaceAll(named[1], "{key}", issue)
		var steps struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(wantStatus(t, remedy, dispatchRequest(t, handler, http.MethodGet, remedy, nil, "alice"), http.StatusOK).Body.Bytes(), &steps); err != nil {
			t.Fatalf("decode %s: %v", remedy, err)
		}
		if ids := runIDs(t, remedy, steps.Items); !slices.Contains(ids, run) {
			t.Errorf("%s, the route %s names, answered the runs %v, want the run %s among them", remedy, path, ids, run)
		}
	}
}
