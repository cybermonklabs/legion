package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func readFixture[T any](t *testing.T, sub, name string) T {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", sub, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(b, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func zipJSON(t *testing.T, w http.ResponseWriter, name string, value any) {
	t.Helper()
	z := zip.NewWriter(w)
	f, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(f).Encode(value); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStagingLiveRecordingReplaysTheSameEvidence(t *testing.T) {
	fixture := readFixture[stagingRecord](t, "staging", "drill-pass")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/runs/101/attempts/1":
			_ = json.NewEncoder(w).Encode(fixture.Run)
		case "/repos/acme/widgets/actions/runs/101/attempts/1/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": fixture.Jobs})
		case "/repos/acme/widgets/actions/runs/101/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{"artifacts": []artifact{
				{ID: 501, Name: "shard-plan"},
				{ID: 601, Name: "bazel-results-changes-1"},
				{ID: 603, Name: "bazel-results-browser-report-1"},
				{ID: 606, Name: "bazel-results-shard-x86-64-3-1"},
				{ID: 607, Name: "bazel-results-browser-arm64-1-1"},
				{ID: 608, Name: "bazel-results-lint-lint-1"},
			}})
		case "/repos/acme/widgets/actions/artifacts/501/zip":
			zipJSON(t, w, "shard-plan.json", fixture.Plan)
		case "/repos/acme/widgets/contents/.github/ci/configurations.json":
			if r.URL.Query().Get("ref") != fixture.Run.HeadSHA {
				t.Errorf("configuration read at wrong head: %s", r.URL)
			}
			b, _ := json.Marshal(fixture.Configurations)
			_ = json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(b)})
		default:
			for _, id := range []string{"1", "3", "6", "7", "8"} {
				if r.URL.Path == "/repos/acme/widgets/actions/artifacts/60"+id+"/zip" {
					zipCacheInvocation(t, w, fixture.JobInvocations[id][0])
					return
				}
			}
			if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/jobs/") && strings.HasSuffix(r.URL.Path, "/logs") {
				_, _ = fmt.Fprint(w, cacheReadLine)
				return
			}
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "live.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"staging", "--repo", "acme/widgets", "--run", "101", "--sha", fixture.ExpectedSHA, "--github-api", server.URL, "--record", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("live exit %d: %s", code, &stderr)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay exit %d: %s", code, &stderr)
	}
}

func TestLiveReadFailureIsUnknownAndItsRecordingReplaysUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "not readable", http.StatusForbidden) }))
	defer server.Close()
	record := filepath.Join(t.TempDir(), "failed.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"required-set", "--github-api", server.URL, "--record", record}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "HTTP 403") {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("failed live read did not keep its recording: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"required-set", "--from-file", record}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "HTTP 403") {
		t.Fatalf("replay exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}

func TestWriterLiveUsesQueueReadsRatherThanBeforeCommit(t *testing.T) {
	fixture := readFixture[writerRecord](t, "writer", "group-sha-not-head")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/widgets/rulesets/12331919":
			_ = json.NewEncoder(w).Encode(fixture.Ruleset)
		case "/api/v2/merge-bot/journal":
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": fixture.Journal})
		case "/api/v2/merge-bot/shadow":
			_ = json.NewEncoder(w).Encode(map[string]any{"queue_reads": fixture.QueueReads})
		case "/search/issues":
			_, _ = fmt.Fprint(w, `{"total_count":1,"incomplete_results":false,"items":[{"number":8338}]}`)
		case "/graphql":
			_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-12-09T01:00:00Z"},{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-12-09T01:01:00Z","reason":"manual","beforeCommit":{"oid":"9a37e1f1d8f7749a98577071132b136c59617362"}}]}}}}}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"writer", "--repo", "acme/widgets", "--day", fixture.Day, "--github-api", server.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
}

func TestGoalLiveSelectsHistoricalExactTreeEvidence(t *testing.T) {
	fixture := readFixture[goalRecord](t, "goal", "known-failure")
	fixture.Runs = nil
	for i := range 1400 {
		fixture.Runs = append(fixture.Runs, workflowRun{ID: int64(5000 + i), Event: "merge_group", HeadSHA: "landed-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(time.Duration(i/700)*24*time.Hour + time.Hour)})
	}
	var saturated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/issues":
			_, _ = fmt.Fprint(w, `{"total_count":1,"incomplete_results":false,"items":[{"number":1}]}`)
		case "/repos/acme/widgets/pulls/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "head": map[string]string{"sha": fixture.PullRequests[0].Head}, "created_at": fixture.PullRequests[0].CreatedAt, "merged_at": fixture.PullRequests[0].MergedAt, "merge_commit_sha": "landed-c"})
		case "/api/v2/merge-bot/groups":
			groups := []groupRecord{}
			for _, g := range fixture.Groups {
				if g.PassAt.Format("2006-01-02") == r.URL.Query().Get("day") {
					groups = append(groups, g)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"groups": groups})
		case "/api/v2/merge-bot/staging":
			_ = json.NewEncoder(w).Encode(map[string]any{"stagings": fixture.Stagings})
		case "/api/v2/merge-bot/tree-checks":
			checks := []treeCheck{}
			if r.URL.Query().Get("day") == "2026-12-09" {
				checks = append(checks, fixture.Landed[0].Check)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tree_checks": checks})
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			if saturated.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1000, "workflow_runs": []workflowRun{}})
				return
			}
			serveCappedGoalRuns(t, w, r, fixture.Runs)
		case "/repos/acme/widgets/actions/artifacts":
			_, _ = fmt.Fprint(w, `{"artifacts":[{"id":701,"name":"main-record","created_at":"2026-12-09T00:00:00Z","workflow_run":{"id":700}}]}`)
		case "/repos/acme/widgets/actions/runs/700":
			_, _ = fmt.Fprint(w, `{"id":700,"path":".github/workflows/ci-main-record.yaml","head_branch":"main","head_repository":{"full_name":"acme/widgets"},"conclusion":"success"}`)
		case "/repos/acme/widgets/actions/runs/201/attempts/1":
			_ = json.NewEncoder(w).Encode(fixture.Landed[0].Evidence.Run)
		case "/repos/acme/widgets/actions/runs/201/attempts/1/jobs":
			jobs := fixture.Landed[0].Evidence.Jobs
			jobs[0].CheckRunURL = "https://api.github.com/repos/acme/widgets/check-runs/99"
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
		case "/repos/acme/widgets/actions/runs/201/artifacts":
			_, _ = fmt.Fprint(w, `{"artifacts":[{"id":702,"name":"bazel-failed-99"}]}`)
		case "/repos/acme/widgets/actions/artifacts/701/zip":
			zipJSON(t, w, "main-record.json", fixture.Landed[0].Publications[0].Data)
		case "/repos/acme/widgets/actions/artifacts/702/zip":
			zipJSON(t, w, "failed-targets.json", fixture.Landed[0].Evidence.FailedTargets["31"])
		case "/repos/acme/widgets/git/commits/landed-c", "/repos/acme/widgets/git/commits/staged-c":
			_, _ = fmt.Fprint(w, `{"tree":{"sha":"tree-c"}}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("DISPATCH_URL", server.URL)
	record := filepath.Join(t.TempDir(), "goal.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", "2026-12-09", "--days", "2", "--github-api", server.URL, "--record", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var collected goalRecord
	if err := json.Unmarshal(b, &collected); err != nil {
		t.Fatal(err)
	}
	if len(collected.Runs) != 1400 {
		t.Fatalf("collected %d runs, want every one of 1400", len(collected.Runs))
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"goal", "--from-file", record}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay exit %d: %s", code, &stderr)
	}
	saturated.Store(true)
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"goal", "--repo", "acme/widgets", "--from", "2026-12-09", "--days", "2", "--github-api", server.URL}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "1000-result limit") || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("saturated slice exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}

func TestGithubGroupsRefusesProductionBeforeAnyWrite(t *testing.T) {
	for _, args := range [][]string{{"github-groups"}, {"github-groups", "--repo", "cybermonklabs/legion"}, {"github-groups", "--repo", "CybermonkLabs/Legion"}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 {
			t.Fatalf("args=%v exit=%d: %s", args, code, &stderr)
		}
	}
}

func TestWriterLiveTimelineReadsEveryPage(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		code          int
	}{
		{"unmatched_removal", "remove MANUAL has no matching dequeue", 1},
		{"nonadvancing_cursor", "no advancing cursor", 3},
		{"second_page_failure", "503", 3},
		{"matched_control", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[writerRecord](t, "writer", "group-sha-not-head")
			if tc.name != "matched_control" {
				fixture.Journal = fixture.Journal[:1]
			}
			var pages atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/acme/widgets/rulesets/12331919":
					_ = json.NewEncoder(w).Encode(fixture.Ruleset)
				case "/api/v2/merge-bot/journal":
					_ = json.NewEncoder(w).Encode(map[string]any{"entries": fixture.Journal})
				case "/api/v2/merge-bot/shadow":
					_ = json.NewEncoder(w).Encode(map[string]any{"queue_reads": fixture.QueueReads})
				case "/search/issues":
					_, _ = fmt.Fprint(w, `{"total_count":1,"incomplete_results":false,"items":[{"number":8338}]}`)
				case "/graphql":
					var request struct {
						Variables struct{ After *string }
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					page := pages.Add(1)
					next, cursor := true, "after-add"
					node := map[string]any{"__typename": "AddedToMergeQueueEvent", "createdAt": fixture.Events[0].At}
					if page == 1 {
						if request.Variables.After != nil {
							t.Errorf("first page carried cursor %q", *request.Variables.After)
						}
					} else {
						if request.Variables.After == nil || *request.Variables.After != "after-add" {
							t.Errorf("second page did not carry the first page's cursor: %+v", request.Variables)
						}
						if tc.name == "second_page_failure" {
							http.Error(w, "second page unavailable", http.StatusServiceUnavailable)
							return
						}
						next = tc.name == "nonadvancing_cursor"
						node = map[string]any{"__typename": "RemovedFromMergeQueueEvent", "createdAt": fixture.Events[1].At, "reason": "manual", "beforeCommit": map[string]any{"oid": fixture.Events[1].BeforeCommit}}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": map[string]any{
						"pageInfo": map[string]any{"hasNextPage": next, "endCursor": cursor}, "nodes": []any{node},
					}}}}})
				default:
					t.Errorf("unexpected paginated writer read %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "timeline.json")
			var stdout, stderr bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			code := run(ctx, []string{"writer", "--repo", "acme/widgets", "--day", fixture.Day, "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(output, tc.message) {
				t.Fatalf("two-page writer exit=%d, want %d with %q: %s", code, tc.code, tc.message, output)
			}
			if pages.Load() < 2 {
				t.Fatal("the audit never read the second timeline page")
			}
			if tc.code != 3 {
				data, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				var collected writerRecord
				if err := json.Unmarshal(data, &collected); err != nil {
					t.Fatal(err)
				}
				if len(collected.Events) != 2 || collected.Events[1].Action != "remove" {
					t.Fatalf("recorded audit omitted the second-page removal: %+v", collected.Events)
				}
			}
		})
	}
}
