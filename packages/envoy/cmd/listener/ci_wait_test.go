//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestCIWaitOrdersSettlementsForOneSHA(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	for i, tc := range []struct {
		name         string
		observations []string
		want         int
		wantRuns     string
	}{
		{
			name: "generation orders equal check runs",
			observations: []string{
				`"generation":2,"check_runs":[{"name":"test","id":12,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"test","id":12,"conclusion":"failure"}]`,
			},
			want: 0,
		},
		{
			name: "check run IDs order recreated records",
			observations: []string{
				`"generation":1,"check_runs":[{"name":"test","id":13,"conclusion":"success"}]`,
				`"generation":2,"check_runs":[{"name":"test","id":12,"conclusion":"failure"}]`,
			},
			want: 0,
		},
		{
			name: "same generation and attempts keep the accepted snapshot",
			observations: []string{
				`"generation":2,"snapshot":"first","check_runs":[{"name":"test","id":12,"conclusion":"success"}]`,
				`"generation":2,"snapshot":"conflict","check_runs":[{"name":"test","id":12,"conclusion":"failure"}]`,
			},
			want: 0,
		},
		{
			name: "a sparse settlement cannot forget a held check run",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":20,"conclusion":"success"},{"name":"test","id":10,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"test","id":11,"conclusion":"success"}]`,
				`"generation":9,"check_runs":[{"name":"build","id":19,"conclusion":"failure"},{"name":"test","id":11,"conclusion":"success"}]`,
			},
			wantRuns: `[{"name":"build","id":20,"conclusion":"success"},{"name":"test","id":11,"conclusion":"success"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 42 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			var want string
			for j, observation := range tc.observations {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
				if j == tc.want {
					want = payload
				}
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			if reply.Code != http.StatusOK {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			if tc.wantRuns != "" {
				var result struct {
					CheckRuns json.RawMessage `json:"check_runs"`
				}
				if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil || string(result.CheckRuns) != tc.wantRuns {
					t.Errorf("settlement %s, want check runs %s", reply.Body, tc.wantRuns)
				}
			} else if strings.TrimSpace(reply.Body.String()) != want {
				t.Errorf("got %s, want %s", reply.Body, want)
			}
		})
	}
}

func TestCIWaitMergesRetainedCheckRuns(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const first = `"generation":8,"snapshot":"first","check_runs":[{"name":"build","id":20,"conclusion":"failure"},{"name":"test","id":10,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]},"passed":{"count":1,"checks":["test"]},"failing_checks":[{"name":"build","url":"https://example.com/build/20"}]`
	detail := func(name string, id int, conclusion, group string) string {
		return fmt.Sprintf(`{"name":%q,"id":%d,"status":"completed","conclusion":%q,"group":%q,"disposition":"current"}`, name, id, conclusion, group)
	}
	runReport := func(passed, failed int, superseded string, details ...string) string {
		report := fmt.Sprintf(`,"check_run_details":[%s],"run_counts":{"passed":%d,"failed":%d,"cancelled":0,"skipped":0,"running":0,"queued":0,"unresolved":0}`,
			strings.Join(details, ","), passed, failed)
		return report + `,"superseded_run_ids":` + superseded
	}
	firstRuns := runReport(1, 1, "[9]", detail("build", 20, "failure", "failed"), detail("test", 10, "success", "passed"))
	firstStatuses := map[string]string{"status": `,"statuses":[{"context":"review","state":"success","created_at":"2026-01-01T12:00:00Z"}]`}
	nextRuns := map[string]string{
		"omitted": runReport(1, 0, "[10]", detail("test", 11, "success", "passed")),
		"older":   runReport(2, 0, "[10]", detail("build", 19, "success", "passed"), detail("test", 11, "success", "passed")),
		"newer":   runReport(2, 0, "[10,20]", detail("build", 21, "success", "passed"), detail("test", 11, "success", "passed")),
		"status":  runReport(1, 1, "[10]", detail("build", 20, "failure", "failed"), detail("test", 11, "success", "passed")),
	}
	for i, tc := range []struct {
		name    string
		next    string
		buildID int
		failed  int
	}{
		{"omitted", `"generation":1,"snapshot":"sparse","check_runs":[{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":0,"checks":[]},"passed":{"count":1,"checks":["test"]}`, 20, 1},
		{"older", `"generation":9,"check_runs":[{"name":"build","id":19,"conclusion":"success"},{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":0,"checks":[]},"passed":{"count":2,"checks":["build","test"]}`, 20, 1},
		{"newer", `"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"success"},{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":0,"checks":[]},"passed":{"count":2,"checks":["build","test"]}`, 21, 0},
		{"status", `"generation":9,"check_runs":[{"name":"build","id":20,"conclusion":"failure"},{"name":"test","id":11,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]},"passed":{"count":1,"checks":["test"]},"failing_checks":[{"name":"build","url":"https://example.com/build/20"}]`, 20, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 62 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			for _, observation := range []string{first + firstRuns + firstStatuses[tc.name], tc.next + nextRuns[tc.name]} {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result struct {
				CheckRuns []struct {
					Name string
					ID   int
				} `json:"check_runs"`
				Failed struct {
					Count  int
					Checks []string
				}
				Passed         struct{ Count int }
				FailingChecks  []struct{ Name, URL string } `json:"failing_checks"`
				Merged         bool
				Generation     *uint64
				Snapshot       *string
				BaseSettlement *struct {
					Generation uint64
					Snapshot   string
				} `json:"base_settlement"`
			}
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			if len(result.CheckRuns) != 2 || result.CheckRuns[0].Name != "build" || result.CheckRuns[0].ID != tc.buildID ||
				result.CheckRuns[1].Name != "test" || result.CheckRuns[1].ID != 11 || result.Failed.Count != tc.failed ||
				len(result.Failed.Checks) != tc.failed || len(result.FailingChecks) != tc.failed || result.Passed.Count != 2-tc.failed {
				t.Fatalf("settlement %s, want build %d, test 11 and %d failures", reply.Body, tc.buildID, tc.failed)
			}
			if tc.failed != 0 && (result.Failed.Checks[0] != "build" || result.FailingChecks[0].Name != "build" || result.FailingChecks[0].URL != "https://example.com/build/20") {
				t.Fatalf("settlement %s, want the failing build and its URL", reply.Body)
			}
			switch tc.name {
			case "omitted":
				if !result.Merged || result.Generation != nil || result.Snapshot != nil ||
					result.BaseSettlement == nil || result.BaseSettlement.Generation != 1 || result.BaseSettlement.Snapshot != "sparse" {
					t.Errorf("merged settlement %s, want the sparse record version only as provenance", reply.Body)
				}
			case "newer":
				if result.Merged || result.BaseSettlement != nil || result.Generation == nil || *result.Generation != 1 {
					t.Errorf("unmerged settlement %s, want the original record version", reply.Body)
				}
			case "status":
				if !result.Merged {
					t.Errorf("settlement %s, want the held commit status merged into it", reply.Body)
				}
			}
			var runs struct {
				Details    json.RawMessage `json:"check_run_details"`
				Counts     json.RawMessage `json:"run_counts"`
				Superseded json.RawMessage `json:"superseded_run_ids"`
			}
			if err := json.Unmarshal(reply.Body.Bytes(), &runs); err != nil {
				t.Fatalf("settlement %s: %v", reply.Body, err)
			}
			if tc.name == "newer" {
				if got := fmt.Sprintf(`,"check_run_details":%s,"run_counts":%s,"superseded_run_ids":%s`, runs.Details, runs.Counts, runs.Superseded); got != nextRuns[tc.name] {
					t.Errorf("unmerged settlement %s, want its own runs %s", reply.Body, nextRuns[tc.name])
				}
			} else if runs.Details != nil || runs.Counts != nil || runs.Superseded != nil {
				t.Errorf("merged settlement %s, want no check_run_details, run_counts or superseded_run_ids", reply.Body)
			}
		})
	}
}

func TestCIWaitPreservesIndependentSettlementEvidence(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const oldTime = "2026-01-01T12:00:00Z"
	const newTime = "2026-01-01T12:00:01Z"
	for i, tc := range []struct {
		name          string
		observations  []string
		wantRunID     uint64
		wantLintID    uint64
		wantApps      []cistore.CheckRunRef
		wantConcluded []cistore.ConcludedRunRef
		wantStatuses  []cistore.StatusRef
	}{
		{
			name: "app-pinned run",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"failure"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":31,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":31,"app_id":1,"conclusion":"success"},{"name":"build","id":10,"app_id":2,"conclusion":"success"}]`,
			},
			wantRunID: 31,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 31, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "failure"},
			},
		},
		{
			name: "same App run retains metadata omitted by a legacy observation",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20}],"passed":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 20,
			wantApps:  []cistore.CheckRunRef{{Name: "build", ID: 20, AppID: 7, Conclusion: "success"}},
		},
		{
			name: "same App run keeps the preferred explicit conclusion",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20,"conclusion":"failure"}],"failed":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 20,
			wantApps:  []cistore.CheckRunRef{{Name: "build", ID: 20, AppID: 7, Conclusion: "failure"}},
		},
		{
			name: "same App run does not borrow a contradictory conclusion",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20}],"failed":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 20,
			wantApps:  []cistore.CheckRunRef{{Name: "build", ID: 20, AppID: 7}},
		},
		{
			name: "same App run takes a newer conclusion from a stale check set",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}]`,
				`"generation":3,"check_runs":[{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
				`"generation":4,"check_runs":[{"name":"build","id":20,"app_id":2,"conclusion":"failure"}]`,
				`"generation":2,"check_runs":[{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
			},
			wantRunID: 30,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 30, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "failure"},
			},
		},
		{
			name: "skipped rerun",
			observations: []string{
				`"generation":9,"check_runs":[{"name":"build","id":20,"conclusion":"failure"}],"failed":{"count":1,"checks":["build"]}`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "skipped rerun retaining a legacy failure group",
			observations: []string{
				`"generation":9,"check_runs":[{"name":"build","id":20}],"failed":{"count":1,"checks":["build"]}`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Group: "failed"}},
		},
		{
			name: "legacy observation of the skipped run keeps the prior verdict",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`,
				`"generation":4,"check_runs":[{"name":"build","id":21}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantApps:      []cistore.CheckRunRef{{Name: "build", ID: 21, Conclusion: "skipped"}},
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "explicit neutral result replaces the same skipped run",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`,
				`"generation":4,"check_runs":[{"name":"build","id":21,"conclusion":"neutral"}],"skipped":{"count":1,"checks":["build"]}`,
			},
			wantRunID: 21,
		},
		{
			name: "a newer observation corrects the retained prior verdict",
			observations: []string{
				`"generation":3,"check_runs":[{"name":"build","id":20,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"skipped":{"count":1,"checks":["build"]}`,
				`"generation":4,"check_runs":[{"name":"build","id":20,"conclusion":"failure"}],"failed":{"count":1,"checks":["build"]}`,
				`"generation":2,"check_runs":[{"name":"build","id":20,"conclusion":"success"}],"passed":{"count":1,"checks":["build"]}`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "reset keeps selected independent App verdict",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"lint","id":40,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"success"},{"name":"lint","id":40,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"lint","id":41,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"failure"},{"name":"lint","id":41,"conclusion":"success"}]`,
			},
			wantRunID:  30,
			wantLintID: 41,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 30, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "failure"},
				{Name: "lint", ID: 41, Conclusion: "success"},
			},
		},
		{
			name: "reset keeps selected prior verdict",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":20,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":21,"conclusion":"skipped"}],"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`,
			},
			wantRunID:     21,
			wantConcluded: []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}},
		},
		{
			name: "later correction in the selected record survives a pre-reset replay",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":31,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":31,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"failure"}]`,
				`"generation":2,"check_runs":[{"name":"build","id":31,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":31,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"timed_out"}]`,
				`"generation":9,"check_runs":[{"name":"build","id":30,"app_id":1,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":30,"app_id":1,"conclusion":"success"},{"name":"build","id":20,"app_id":2,"conclusion":"success"}]`,
			},
			wantRunID: 31,
			wantApps: []cistore.CheckRunRef{
				{Name: "build", ID: 31, AppID: 1, Conclusion: "success"},
				{Name: "build", ID: 20, AppID: 2, Conclusion: "timed_out"},
			},
		},
		{
			name: "newer status on a stale check attempt",
			observations: []string{
				`"generation":8,"check_runs":[{"name":"build","id":20,"conclusion":"success"}],"statuses":[{"context":"policy","state":"success","created_at":"` + oldTime + `"}]`,
				`"generation":1,"check_runs":[{"name":"build","id":19,"conclusion":"success"}],"statuses":[{"context":"policy","state":"failure","created_at":"` + newTime + `"}]`,
			},
			wantRunID:    20,
			wantStatuses: []cistore.StatusRef{{Context: "policy", State: "failure", CreatedAt: newTime}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 72 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			for _, observation := range tc.observations {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			wantIDs := []uint64{tc.wantRunID}
			if tc.wantLintID != 0 {
				wantIDs = append(wantIDs, tc.wantLintID)
			}
			var gotIDs []uint64
			for _, run := range result.CheckRuns {
				gotIDs = append(gotIDs, run.ID)
			}
			if !slices.Equal(gotIDs, wantIDs) {
				t.Fatalf("check run IDs %v, want %v", gotIDs, wantIDs)
			}
			if !slices.Equal(result.CheckRunsByApp, tc.wantApps) {
				t.Errorf("check runs by App %+v, want %+v", result.CheckRunsByApp, tc.wantApps)
			}
			if !slices.Equal(result.ConcludedRuns, tc.wantConcluded) {
				t.Errorf("concluded runs %+v, want %+v", result.ConcludedRuns, tc.wantConcluded)
			}
			if !slices.Equal(result.Statuses, tc.wantStatuses) {
				t.Errorf("statuses %+v, want %+v", result.Statuses, tc.wantStatuses)
			}
		})
	}
}

func TestCIWaitKeepsAppVerdictAcrossGenerationReset(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const first = `"generation":8,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":19,"app_id":6,"conclusion":"success"},{"name":"build","id":20,"app_id":7,"conclusion":"success"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"passed":{"count":2,"checks":["build","lint"]}`
	for i, tc := range []struct {
		name       string
		conclusion string
	}{
		{name: "explicit failure", conclusion: "failure"},
		{name: "failure group"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 90 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			var conclusionField string
			if tc.conclusion != "" {
				conclusionField = fmt.Sprintf(`,"conclusion":%q`, tc.conclusion)
			}
			next := fmt.Sprintf(`"generation":1,"check_runs":[{"name":"build","id":20,"app_id":7%s},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]},"passed":{"count":1,"checks":["lint"]}`, conclusionField)
			for _, observation := range []string{first, next, first} {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			build := cistore.CheckRunRef{Name: "build", ID: 20, AppID: 7, Conclusion: tc.conclusion}
			lint := cistore.CheckRunRef{Name: "lint", ID: 31, AppID: 8, Conclusion: "success"}
			if !slices.Equal(result.CheckRuns, []cistore.CheckRunRef{build, lint}) || !slices.Equal(result.Failed.Checks, []string{"build"}) {
				t.Fatalf("check runs %+v, failed %+v, want build failure and lint run 31", result.CheckRuns, result.Failed)
			}
			wantApps := []cistore.CheckRunRef{{Name: "build", ID: 19, AppID: 6, Conclusion: "success"}, build, lint}
			if !slices.Equal(result.CheckRunsByApp, wantApps) {
				t.Errorf("check runs by App %+v, want %+v", result.CheckRunsByApp, wantApps)
			}
		})
	}
}

func TestCIWaitUpdatesBorrowedConclusionAfterGenerationReset(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const skipped = `"generation":3,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"skipped"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":19,"conclusion":"failure","group":"failed"}]`
	const neutral = `"generation":4,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"neutral"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]}`
	for i, tc := range []struct {
		name               string
		selectedConclusion string
		wantConclusion     string
		wantPrior          []cistore.ConcludedRunRef
	}{
		{name: "borrowed skip", wantConclusion: "neutral"},
		{
			name: "reported skip", selectedConclusion: `,"conclusion":"skipped"`, wantConclusion: "skipped",
			wantPrior: []cistore.ConcludedRunRef{{Name: "build", ID: 19, Conclusion: "failure", Group: "failed"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 92 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			selected := fmt.Sprintf(`"generation":1,"check_runs":[{"name":"build","id":20,"app_id":7%s},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]}`, tc.selectedConclusion)
			for _, observation := range []string{skipped, selected, neutral} {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			apps := result.CheckRunsByApp
			if len(apps) == 0 {
				apps = result.CheckRuns
			}
			wantApps := []cistore.CheckRunRef{
				{Name: "build", ID: 20, AppID: 7, Conclusion: tc.wantConclusion},
				{Name: "lint", ID: 31, AppID: 8, Conclusion: "success"},
			}
			if !slices.Equal(apps, wantApps) || !slices.Equal(result.ConcludedRuns, tc.wantPrior) {
				t.Errorf("App runs %+v and prior verdicts %+v, want %+v and %+v", apps, result.ConcludedRuns, wantApps, tc.wantPrior)
			}
		})
	}
}

func TestCIWaitIgnoresAnExactReplayAcrossGenerationReset(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := ciWaitReplayHandler(client)
	const head = "1234567890abcdef1234567890abcdef12345678"
	const beforeReset = `"generation":8,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"success"},{"name":"lint","id":30,"app_id":8,"conclusion":"success"}]`
	const reset = `"generation":1,"check_runs":[{"name":"build","id":20,"app_id":7,"conclusion":"failure"},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"failed":{"count":1,"checks":["build"]}`
	const rerun = `"generation":2,"check_runs":[{"name":"build","id":21,"app_id":9,"conclusion":"skipped"},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"check_runs_by_app":[{"name":"build","id":20,"app_id":7,"conclusion":"failure"},{"name":"build","id":21,"app_id":9,"conclusion":"skipped"},{"name":"lint","id":31,"app_id":8,"conclusion":"success"}],"skipped":{"count":1,"checks":["build"]},"concluded_runs":[{"name":"build","id":20,"conclusion":"failure","group":"failed"}]`
	for i, tc := range []struct {
		name         string
		observations []string
	}{
		{name: "accepted history", observations: []string{beforeReset, reset, rerun}},
		{name: "replayed success", observations: []string{beforeReset, reset, rerun, beforeReset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := 94 + i
			subject := fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
			for _, observation := range tc.observations {
				payload := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"%d","sha":%q,%s}`, pr, head, observation)
				publish(t, client, newEnvelope("github", subject, payload))
			}
			request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/v1/github/checks/wait?repo=example%%2Frepo&pr=%d&sha=%s&timeout=5s", pr, head), nil)
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, request)
			var result cistore.Summary
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil {
				t.Fatalf("HTTP %d %s, want a check settlement", reply.Code, reply.Body)
			}
			wantApps := []cistore.CheckRunRef{
				{Name: "build", ID: 20, AppID: 7, Conclusion: "failure"},
				{Name: "build", ID: 21, AppID: 9, Conclusion: "skipped"},
				{Name: "lint", ID: 31, AppID: 8, Conclusion: "success"},
			}
			wantPrior := []cistore.ConcludedRunRef{{Name: "build", ID: 20, Conclusion: "failure", Group: "failed"}}
			if !slices.Equal(result.CheckRunsByApp, wantApps) || !slices.Equal(result.ConcludedRuns, wantPrior) {
				t.Errorf("App runs %+v and prior verdicts %+v, want %+v and %+v", result.CheckRunsByApp, result.ConcludedRuns, wantApps, wantPrior)
			}
		})
	}
}

func ciWaitReplayHandler(client *bus.Client) http.Handler {
	return checkWaitHandler(&listenerDeps{client: client}, logging.New("ci-wait-replay"),
		func(context.Context, listenerwire.CheckWait, string, *checkWaitResult) (bool, error) {
			return true, nil
		})
}
