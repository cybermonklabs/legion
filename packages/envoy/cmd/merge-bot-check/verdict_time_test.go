package main

import (
	"bytes"
	"context"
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

func TestVerdictTimeFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"free-to-unread", 0, ""},
		{"p95-31s", 1, "95th percentile decision time 31s"},
		{"no-event", 3, "no event on 2026-12-07"},
		{"undecided", 1, "no decision for github approved of #12"},
		{"missing-row", 1, "no journal row for github push of #12"},
		{"missing-retarget", 1, "no journal row for github base_ref_changed of #12"},
		{"missing-overnight-group", 1, "no journal row for dispatch group_ended of #12"},
		{"rank-on-github-clock", 1, "dispatch rank row of #12"},
		{"unreadable-source", 3, "issue events of #12"},
		{"label-missing", 1, "#12 changed to free"},
		{"label-other-app", 1, "#12 changed to free"},
		{"fork-push-missing", 1, "no journal row for github push of #14"},
		{"missing-changes-requested", 1, "no journal row for github changes_requested of #14"},
		{"missing-plan-write", 1, "no journal row for dispatch result of #12 at h12b (2026-12-07T16:45:00.5Z)"},
		{"missing-step-write", 1, "no journal row for dispatch result of #12 at h12b (2026-12-07T15:30:00.25Z)"},
		{"plan-write-decided", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"},
		{"workflow-route-unreadable", 3, "workflow changes unread"},
		{"workflow-clock-gap", 0, "PASS: verdict-time"},
		{"workflow-result-on-github-clock", 1, "dispatch result row of #12"},
		{"queue-move-no-row", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "verdict-time", tc)
		})
	}
}

func TestVerdictTimeRefusesADayThatIsNoDate(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"verdict-time"}, {"verdict-time", "--day", "2026-13-07"}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--day must be YYYY-MM-DD") {
			t.Errorf("%v: exit=%d stdout=%s stderr=%s", args, code, &stdout, &stderr)
		}
	}
}

func TestVerdictTimeHelpNamesItsEvidenceBeforeItsFlags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "verdict-time") {
		t.Fatalf("top-level help exit=%d: %s", code, &stderr)
	}
	stderr.Reset()
	if code := run(t.Context(), []string{"verdict-time", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit=%d: %s", code, &stderr)
	}
	text := stderr.String()
	evidence, flags := strings.Index(text, "Evidence:"), strings.Index(text, "Flags:")
	if evidence < 0 || flags < evidence || !strings.Contains(text, "-day") {
		t.Fatalf("help does not give evidence before its --day flag: %s", text)
	}
}

// verdictTimeStandIn serves a fixture's facts as GitHub and Dispatch answer them. The repository
// activity comes in two cursor pages, the second refused when failSecondPage is set; a fork's
// activity comes in one page. An issue's pull request is a member of GET /api/v1/issues/{key}
// alone, as Dispatch answers it: GET /api/v2/issues/{key} (IssueReadV2) carries none.
func verdictTimeStandIn(t *testing.T, fixture map[string]any, failSecondPage bool, byEnded *atomic.Int64) *httptest.Server {
	t.Helper()
	activity := fixture["activity"].([]any)
	pulls := fixture["pull_requests"].([]any)
	pullOf := func(number string) map[string]any {
		for _, p := range pulls {
			if pull := p.(map[string]any); fmt.Sprint(pull["number"]) == number {
				return pull
			}
		}
		t.Errorf("no pull request #%s in the fixture", number)
		return map[string]any{}
	}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		path, query := r.URL.Path, r.URL.Query()
		switch {
		case path == "/api/v2/merge-window/decisions":
			write(map[string]any{"events": fixture["decisions"]})
		case path == "/api/v2/merge-window/labels":
			write(map[string]any{"writes": fixture["label_writes"]})
		case path == "/api/v2/design-gate-changes":
			write(map[string]any{"changes": fixture["design_gate_changes"]})
		case path == "/api/v2/workflow-changes":
			write(map[string]any{"changes": fixture["workflow_changes"]})
		case path == "/api/v2/merge-bot/staging":
			if query.Get("by") == "ended" {
				byEnded.Add(1)
				write(map[string]any{"stagings": fixture["stagings_ended"]})
			} else {
				write(map[string]any{"stagings": fixture["stagings_started"]})
			}
		case path == "/api/v2/events":
			if query.Get("sort") != "-id" {
				t.Errorf("the event log is read with sort=%q, want -id", query.Get("sort"))
			}
			write(map[string]any{"items": fixture["events"], "total": nil, "limit": 1000, "offset": 0})
		case strings.HasPrefix(path, "/api/v2/issues/"):
			write(map[string]any{"key": strings.TrimPrefix(path, "/api/v2/issues/")})
		case strings.HasPrefix(path, "/api/v1/issues/"):
			key := strings.TrimPrefix(path, "/api/v1/issues/")
			answer := map[string]any{"key": key}
			if pull := fixture["issue_pulls"].(map[string]any)[key]; pull != nil {
				answer["pull_request"] = pull
			}
			write(answer)
		case path == "/repos/acme/widgets/rules/branches/main":
			write(fixture["branch_rules"])
		case path == "/search/issues":
			open := strings.Contains(query.Get("q"), "is:open")
			items := []any{}
			for _, p := range pulls {
				if pull := p.(map[string]any); (pull["closed_at"] == nil) == open {
					items = append(items, map[string]any{"number": pull["number"]})
				}
			}
			write(map[string]any{"total_count": len(items), "incomplete_results": false, "items": items})
		case path == "/repos/acme/widgets/activity":
			if query.Get("after") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widgets/activity?after=cursor-2&per_page=100>; rel="next"`, server.URL))
				write(activity[:2])
			} else if failSecondPage {
				http.Error(w, "unavailable", http.StatusBadGateway)
			} else {
				write(activity[2:])
			}
		case strings.HasSuffix(path, "/activity"):
			repo := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), "/activity")
			write(fixture["head_activity"].(map[string]any)[repo])
		case strings.HasPrefix(path, "/repos/acme/widgets/pulls/"):
			number, tail, _ := strings.Cut(strings.TrimPrefix(path, "/repos/acme/widgets/pulls/"), "/")
			pull := pullOf(number)
			if tail == "reviews" {
				write(pull["reviews"])
				return
			}
			headRepo := "acme/widgets"
			if fork, ok := pull["head_repo"].(string); ok {
				headRepo = fork
			}
			write(map[string]any{"number": pull["number"], "created_at": pull["created_at"], "closed_at": pull["closed_at"],
				"head": map[string]any{"ref": pull["head_ref"], "sha": pull["head"], "repo": map[string]any{"full_name": headRepo}}})
		case strings.HasPrefix(path, "/repos/acme/widgets/issues/") && strings.HasSuffix(path, "/events"):
			number := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/issues/"), "/events")
			write(pullOf(number)["issue_events"])
		case strings.HasPrefix(path, "/repos/acme/widgets/commits/") && strings.HasSuffix(path, "/check-runs"):
			if query.Get("filter") != "all" {
				t.Errorf("check runs are read with filter=%q, want all", query.Get("filter"))
			}
			sha := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/check-runs")
			runs := []any{}
			for _, p := range pulls {
				for _, run := range p.(map[string]any)["check_runs"].([]any) {
					if run.(map[string]any)["head_sha"] == sha {
						runs = append(runs, run)
					}
				}
			}
			write(map[string]any{"total_count": len(runs), "check_runs": runs})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestVerdictTimeLiveRecordingReplaysTheSameEvidence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		fixture        string
		failSecondPage bool
		code           int
		message        string
	}{
		{"complete", "pass", false, 0, "PASS"},
		{"second activity page unreadable", "pass", true, 3, "activity"},
		{"a plan write with no journal row", "missing-plan-write", false, 1, "no journal row for dispatch result of #12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[map[string]any](t, "verdict-time", tc.fixture)
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, tc.failSecondPage, &byEnded)
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "verdict-time.json")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, []string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(output, tc.message) {
				t.Fatalf("live exit=%d, want %d naming %q: %s", code, tc.code, tc.message, output)
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(ctx, []string{"verdict-time", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit=%d, want the live exit %d: %s%s", replay, tc.code, &stdout, &stderr)
			}
			if tc.code != 0 {
				return
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded map[string]any
			if err := json.Unmarshal(data, &recorded); err != nil {
				t.Fatal(err)
			}
			if got, want := len(recorded["activity"].([]any)), len(fixture["activity"].([]any)); got != want {
				t.Errorf("recorded %d activity entries, want both pages' %d", got, want)
			}
			if byEnded.Load() == 0 || len(recorded["stagings_ended"].([]any)) != 1 {
				t.Errorf("the stagings by end day were not read: %d reads, %v", byEnded.Load(), recorded["stagings_ended"])
			}
			if changes, _ := recorded["workflow_changes"].([]any); len(changes) != 2 {
				t.Errorf("the workflow changes were not recorded: %v", recorded["workflow_changes"])
			}
			pull := recorded["issue_pulls"].(map[string]any)
			if _, ok := pull["ACME-99"]; !ok || pull["ACME-12"] == nil {
				t.Errorf("issue pull requests not recorded: %v", pull)
			}
			forks, _ := recorded["head_activity"].(map[string]any)
			if fork, _ := forks["fork/widgets"].([]any); len(fork) != 2 {
				t.Errorf("the fork's activity was not recorded: %v", recorded["head_activity"])
			}
		})
	}
}
