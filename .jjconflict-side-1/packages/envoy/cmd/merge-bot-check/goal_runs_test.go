package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func serveCappedGoalRuns(t *testing.T, w http.ResponseWriter, r *http.Request, runs []workflowRun) {
	t.Helper()
	lower, upper, ok := strings.Cut(r.URL.Query().Get("created"), "..")
	if !ok {
		t.Error("run query has no created window")
		http.Error(w, "missing window", 400)
		return
	}
	bound := func(raw string) time.Time {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			value, err = time.Parse(time.DateOnly, raw)
		}
		if err != nil {
			t.Errorf("invalid run query time %q", raw)
		}
		return value
	}
	start, end := bound(lower), bound(upper)
	var matching []workflowRun
	for _, run := range runs {
		if run.CreatedAt.Before(start) || run.CreatedAt.After(end) {
			continue
		}
		if event := r.URL.Query().Get("event"); event != "" && run.Event != event {
			continue
		}
		matching = append(matching, run)
	}
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		t.Error("invalid run-list page")
		http.Error(w, "invalid page", 400)
		return
	}
	available := min(len(matching), 1000)
	from := min((page-1)*100, available)
	through := min(from+100, available)
	if through < available {
		w.Header().Set("Link", fmt.Sprintf(`<https://api.example/runs?page=%d>; rel="next"`, page+1))
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(matching), "workflow_runs": matching[from:through]}); err != nil {
		t.Error(err)
	}
}

func TestGoalRunSliceRequiresACompletePopulation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{"missing total", `{"workflow_runs":[]}`, "total_count"},
		{"saturated", `{"total_count":1000,"workflow_runs":[]}`, "1000-result limit"},
		{"duplicate", `{"total_count":2,"workflow_runs":[{"id":1},{"id":1}]}`, "duplicate"},
		{"empty incomplete", `{"total_count":2,"workflow_runs":[]}`, "enumerated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, tc.body) }))
			defer server.Close()
			client := apiClient{http: server.Client(), github: server.URL}
			start := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
			_, err := client.goalRunSlice(t.Context(), "acme/widgets", "merge_group", start, start.Add(24*time.Hour))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, err)
			}
		})
	}
}

// The goal check counts the bot's runs: ci.yaml's push runs on the bot's staging branches and the
// queue's merge group runs. A push of another branch, and a dispatch, are not the bot's.
func TestGoalRunsListTheBotsPushRuns(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	staging := "automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"
	runs := []workflowRun{
		{ID: 1, Event: "push", HeadBranch: staging, CreatedAt: at},
		{ID: 2, Event: "push", HeadBranch: "feature", CreatedAt: at},
		{ID: 3, Event: "workflow_dispatch", HeadBranch: staging, CreatedAt: at},
		{ID: 4, Event: "merge_group", HeadBranch: "gh-readonly-queue/main/pr-1-abc", CreatedAt: at},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveCappedGoalRuns(t, w, r, runs) }))
	defer server.Close()
	client := apiClient{http: server.Client(), github: server.URL}
	got, err := client.goalRuns(t.Context(), "acme/widgets", at.Add(-time.Hour), at.Add(time.Hour))
	ids := []int64{}
	for _, run := range got {
		ids = append(ids, run.ID)
	}
	if err != nil || fmt.Sprint(ids) != "[1 4]" {
		t.Fatalf("goal runs = %v, %v; want the staging push run 1 and the merge group run 4", ids, err)
	}
}
