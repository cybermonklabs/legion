package api

import (
	"encoding/json"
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

func TestIssueListIncludeStepsCarriesEachIssuesRuns(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	daemon := daemonSessionOf("LEG")
	createTestProject(t, handler, "LEG")
	ran := createProjectIssue(t, handler, "LEG", "An issue two runs of a step ran on", "")
	idle := createProjectIssue(t, handler, "LEG", "An issue no step ran on", "")
	first, second := uuid.NewString(), uuid.NewString()
	putStepOK(t, handler, ran, first, implementerStart(daemon))
	putStepOK(t, handler, ran, first, implementerEnd(daemon, "failed", stepEnd))
	putStepOK(t, handler, ran, second, withFields(implementerStart(daemon), map[string]any{"started_at": stepEnd.Add(time.Minute)}))

	ownPath := "/api/v2/issues/" + ran + "/steps"
	own := wantStatus(t, ownPath, dispatchRequest(t, handler, http.MethodGet, ownPath, nil, "alice"), http.StatusOK)
	var runs struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(own.Body.Bytes(), &runs); err != nil {
		t.Fatalf("decode %s: %v", ownPath, err)
	}
	if len(runs.Items) != 2 {
		t.Fatalf("%s answered %d runs, want the 2 written", ownPath, len(runs.Items))
	}

	for _, path := range []string{
		"/api/v2/projects/LEG/issues?include=steps",
		"/api/v2/issues?project=LEG&include=steps",
		"/api/v2/issues?key=" + ran + "&key=" + idle + "&include=steps",
		"/api/v2/projects/LEG/issues?changed_after=0&include=steps",
	} {
		rows := listedRows(t, handler, path)
		switch row, listed := rows[ran]; {
		case !listed:
			t.Errorf("%s does not list %s", path, ran)
		case row.Steps == nil:
			t.Errorf("%s lists %s with no steps member", path, ran)
		case !slices.Equal(rawTexts(*row.Steps), rawTexts(runs.Items)):
			t.Errorf("%s gives %s the steps %s, want the records %s answers: %s", path, ran, rawTexts(*row.Steps), ownPath, rawTexts(runs.Items))
		case row.StepCount == nil || *row.StepCount != len(runs.Items):
			t.Errorf("%s gives %s the step_count %v, want %d", path, ran, row.StepCount, len(runs.Items))
		}
		switch row, listed := rows[idle]; {
		case !listed:
			t.Errorf("%s does not list %s", path, idle)
		case row.Steps == nil || len(*row.Steps) != 0:
			t.Errorf("%s gives %s, which no step ran on, the steps member %v, want []", path, idle, row.Steps)
		case row.StepCount == nil || *row.StepCount != 0:
			t.Errorf("%s gives %s, which no step ran on, the step_count %v, want 0", path, idle, row.StepCount)
		}
	}

	for key, row := range listedRows(t, handler, "/api/v2/projects/LEG/issues") {
		if row.Steps != nil || row.StepCount != nil {
			t.Errorf("the list without include=steps gives %s a steps or step_count member", key)
		}
	}
}

func TestIssueListIncludeStepsHoldsARowToTheLargestStepsPage(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	daemon := daemonSessionOf("LEG")
	createTestProject(t, handler, "LEG")
	busy := createProjectIssue(t, handler, "LEG", "An issue one run past the largest steps page", "")
	const ran = maxListLimit + 1
	for index := range ran {
		putStepOK(t, handler, busy, uuid.NewString(), withFields(implementerStart(daemon), map[string]any{"started_at": stepStart.Add(time.Duration(index) * time.Minute)}))
	}

	pagePath := "/api/v2/issues/" + busy + "/steps?limit=" + strconv.Itoa(maxListLimit)
	largest := wantStatus(t, pagePath, dispatchRequest(t, handler, http.MethodGet, pagePath, nil, "alice"), http.StatusOK)
	var page struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(largest.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v", pagePath, err)
	}
	if len(page.Items) != maxListLimit || page.Total != ran {
		t.Fatalf("%s answered %d runs of a total %d, want %d of %d", pagePath, len(page.Items), page.Total, maxListLimit, ran)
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
		if row.StepCount == nil || *row.StepCount != ran {
			t.Errorf("%s gives %s the step_count %v, want %d, the total %s answers", path, busy, row.StepCount, ran, pagePath)
		}
	}
}
