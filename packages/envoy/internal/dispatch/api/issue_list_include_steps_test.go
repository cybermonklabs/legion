package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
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

const stepsPollRefusal = "changed_after tracks issue events; step writes do not move it, so include=steps cannot be polled with changed_after; read GET /api/v2/issues/{key}/steps"

func wantStepsPollRefused(t *testing.T, handler http.Handler, path string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if refusal := decodeBody[apiErrorBody](t, response); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" || refusal.Error != stepsPollRefusal {
		t.Errorf("%s answered %d %s, want 400 INVALID_QUERY %q", path, response.Code, response.Body.String(), stepsPollRefusal)
	}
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

func TestIssueListIncludeStepsHoldsARowToTheLargestStepsPage(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LEG")
	busy := createProjectIssue(t, handler, "LEG", "An issue one run past the largest steps page, over two tasks", "")
	const largestPage, ran = 200, 201
	for index := ran - 1; index >= 0; index-- {
		startRun(t, handler, "LEG", busy, []string{"a", "b"}[index%2], "implementer", 1, 1, stepStart.Add(time.Duration(index)*time.Minute))
	}

	pagePath := "/api/v2/issues/" + busy + "/steps?limit=200"
	largest := wantStatus(t, pagePath, dispatchRequest(t, handler, http.MethodGet, pagePath, nil, "alice"), http.StatusOK)
	var page struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(largest.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v", pagePath, err)
	}
	if len(page.Items) != largestPage || page.Total != ran {
		t.Fatalf("%s answered %d runs of a total %d, want %d of %d", pagePath, len(page.Items), page.Total, largestPage, ran)
	}

	for _, path := range []string{"/api/v2/projects/LEG/issues?include=steps", "/api/v2/issues?project=LEG&include=steps"} {
		row, listed := listedRows(t, handler, path)[busy]
		if !listed || row.Steps == nil {
			t.Errorf("%s gives %s no steps member (listed: %v)", path, busy, listed)
			continue
		}
		if !slices.Equal(rawTexts(*row.Steps), rawTexts(page.Items)) {
			t.Errorf("%s gives %s %d runs, want the %d that %s answers, in its order", path, busy, len(*row.Steps), len(page.Items), pagePath)
		}
		switch {
		case row.StepCount == nil:
			t.Errorf("%s gives %s no step_count member", path, busy)
		case *row.StepCount != ran:
			t.Errorf("%s gives %s the step_count %d, want %d, the total %s answers", path, busy, *row.StepCount, ran, pagePath)
		}
	}
}

func TestIssueListIncludeStepsRefusesAChangedAfterPoll(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LEG")
	issue := createProjectIssue(t, handler, "LEG", "An issue a step runs on after the first poll", "")
	firstPath := "/api/v2/projects/LEG/issues?changed_after=0"
	var first struct {
		Items          []includedStepsRow `json:"items"`
		ChangedThrough int64              `json:"changed_through"`
	}
	if err := json.Unmarshal(wantStatus(t, firstPath, dispatchRequest(t, handler, http.MethodGet, firstPath, nil, "alice"), http.StatusOK).Body.Bytes(), &first); err != nil {
		t.Fatalf("decode %s: %v", firstPath, err)
	}
	if len(first.Items) != 1 || first.Items[0].Key != issue {
		t.Fatalf("%s answered %v, want %s alone", firstPath, first.Items, issue)
	}

	putStepOK(t, handler, issue, uuid.NewString(), implementerStart(daemonSessionOf("LEG")))
	cursor := strconv.FormatInt(first.ChangedThrough, 10)
	for _, path := range []string{
		"/api/v2/projects/LEG/issues?changed_after=" + cursor + "&include=steps",
		"/api/v2/issues?project=LEG&changed_after=" + cursor + "&include=steps",
	} {
		wantStepsPollRefused(t, handler, path)
	}
}
