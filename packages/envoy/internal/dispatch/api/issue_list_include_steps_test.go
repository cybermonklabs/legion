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
	busy := createProjectIssue(t, handler, "LEG", "An issue past two pages of runs, over two tasks", "")
	const ran = 451
	written := make([]string, ran)
	for index := ran - 1; index >= 0; index-- {
		written[index] = startRun(t, handler, "LEG", busy, []string{"a", "b"}[index%2], "implementer", 1, 1, stepStart.Add(time.Duration(index)*time.Minute))
	}
	var want []string
	for _, task := range []int{0, 1} {
		for index := task; index < ran; index += 2 {
			want = append(want, written[index])
		}
	}

	for _, path := range []string{"/api/v2/projects/LEG/issues?include=steps", "/api/v2/issues?project=LEG&include=steps"} {
		row, listed := listedRows(t, handler, path)[busy]
		if !listed || row.Steps == nil || row.StepCount == nil {
			t.Errorf("%s gives %s no steps or step_count member (listed: %v)", path, busy, listed)
			continue
		}
		read := runIDs(t, path, *row.Steps)
		if len(read) != 200 || *row.StepCount != ran {
			t.Errorf("%s gives %s %d runs of a step_count %d, want 200 of %d", path, busy, len(read), *row.StepCount, ran)
		}
		for offset := 200; offset < *row.StepCount; offset += 200 {
			pagePath := "/api/v2/issues/" + busy + "/steps?offset=" + strconv.Itoa(offset) + "&limit=200"
			var page struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(wantStatus(t, pagePath, dispatchRequest(t, handler, http.MethodGet, pagePath, nil, "alice"), http.StatusOK).Body.Bytes(), &page); err != nil {
				t.Fatalf("decode %s: %v", pagePath, err)
			}
			if len(page.Items) == 0 {
				break
			}
			read = append(read, runIDs(t, pagePath, page.Items)...)
		}
		if !slices.Equal(read, want) {
			t.Errorf("%s and the steps pages after it read %d runs, want each of the %d written once: task a's in the order they started, then task b's", path, len(read), ran)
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
