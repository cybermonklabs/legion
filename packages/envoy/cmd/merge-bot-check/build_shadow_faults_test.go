package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// Each test target needs a result for each member at its tested head. A report that holds no
// result because the target's output is missing is no result, whatever its missing_output says.
func TestBuildShadowFailsATargetWithNoResultForAMember(t *testing.T) {
	t.Parallel()
	r := readFixture[map[string]any](t, "build-shadow", "pass")
	recordDelete(r, "//a:a_test", "groups", 0, "evidence", "parts", 0, "test_xml")
	placeholders := 0
	for _, raw := range stackValue(r, "groups", 0, "batches", 0, "reports").([]any) {
		if report := raw.(map[string]any); report["target"] == "//a:a_test" {
			report["result"], report["cases"], report["cached"], report["missing_output"] = "", []any{}, false, true
			placeholders++
		}
	}
	if placeholders != 1 {
		t.Fatalf("the fixture holds %d reports of //a:a_test, want 1", placeholders)
	}
	code, text := replayRecord(t, "build-shadow", r)
	checkResult(t, fixtureCase{"target-placeholder-with-no-result", 1,
		"FAIL: run " + shadowPassed + "/1: //a:a_test has no result for #101 at " + sha("a1a1") + ": its report holds no result, and its output is missing"}, code, text)
}

// A failed group is held to a result of each test target for each member too: only a target that
// a failure kept from running may lack one, and its report names that failure.
func TestBuildShadowFailsATargetWithNoResultInAFailedGroup(t *testing.T) {
	t.Parallel()
	const failed = "01a2a77e-4600-7000-8000-000000000002"
	r := readFixture[map[string]any](t, "build-shadow", "pass")
	if code, text := replayRecord(t, "build-shadow", r); code != 0 {
		t.Fatalf("the fixture itself: exit %d, want 0: %s", code, text)
	}
	recordDelete(r, "//d:d_test", "groups", 1, "evidence", "parts", 1, "test_xml")
	edited := 0
	for _, raw := range stackValue(r, "groups", 1, "batches", 0, "reports").([]any) {
		if report := raw.(map[string]any); report["target"] == "//d:d_test" {
			report["result"], report["cases"], report["missing_output"] = "", []any{}, true
			edited++
		}
	}
	if edited != 1 {
		t.Fatalf("the failed group holds %d reports of //d:d_test, want 1", edited)
	}
	code, text := replayRecord(t, "build-shadow", r)
	checkResult(t, fixtureCase{"failed-group-target-with-no-result", 1,
		"FAIL: run " + failed + "/1: //d:d_test has no result for #103 at " + sha("a3a3") + ": its report holds no result, and its output is missing"}, code, text)
}

// GitHub's created range is inclusive and to the second. The window ends before --until, so the
// range ends in the second that holds the last instant before it: the cutover's own second when
// the cutover is not a whole second, the second before it when it is.
func TestBuildShadowListsActionsRunsUpToTheSecondOfTheCutover(t *testing.T) {
	t.Parallel()
	at := func(sec, nsec int) time.Time { return time.Date(2026, 12, 24, 12, 0, sec, nsec, time.UTC) }
	for _, tc := range []struct {
		name         string
		since, until time.Time
		created      []string
	}{
		{"fractional cutover", at(0, 0).Add(-2 * time.Hour), at(0, 500_000_000), []string{"2026-12-24T10:00:00Z..2026-12-24T12:00:00Z"}},
		{"whole-second cutover", at(0, 0).Add(-2 * time.Hour), at(0, 0), []string{"2026-12-24T10:00:00Z..2026-12-24T11:59:59Z"}},
		{"fractional start", at(0, 250_000_000).Add(-2 * time.Hour), at(0, 0), []string{"2026-12-24T10:00:00Z..2026-12-24T11:59:59Z"}},
		{"window within one second", at(0, 100_000_000), at(0, 900_000_000), []string{"2026-12-24T12:00:00Z..2026-12-24T12:00:00Z"}},
		{"empty window", at(0, 0), at(0, 0), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var got []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/widgets/actions/runs" {
					http.NotFound(w, r)
					return
				}
				mu.Lock()
				got = append(got, r.URL.Query().Get("created"))
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
			}))
			t.Cleanup(server.Close)
			c := &apiClient{http: server.Client(), github: server.URL}
			runs, err := c.windowActionsRuns(t.Context(), "acme/widgets", tc.since, tc.until)
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(runs) != 0 || !slices.Equal(got, tc.created) {
				t.Fatalf("listed %d runs with created ranges %q, want 0 runs and %q", len(runs), got, tc.created)
			}
		})
	}
}

// No GitHub Actions run may start on a test branch of the build service, whether or not the
// journal holds that branch: the live read lists every run created in the window and judges each
// one on a branch under the test-branch prefix.
func TestBuildShadowReadsActionsRunsOnTestBranchesTheJournalDoesNotHold(t *testing.T) {
	t.Parallel()
	const unjournaled = "checks/staged-build/" + shadowAbsent + "/1"
	l := newShadowLive(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/repos/acme/widgets/actions/runs" || r.URL.Query().Get("created") == "" {
			return false
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "workflow_runs": []map[string]any{
			{"id": 777, "path": ".github/workflows/ci.yaml", "head_branch": unjournaled},
			{"id": 778, "path": ".github/workflows/ci.yaml", "head_branch": "main"},
		}})
		return true
	})
	got, err := l.collect(t)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(recordJSON(t, got)), &raw); err != nil {
		t.Fatal(err)
	}
	code, text := replayRecord(t, "build-shadow", raw)
	checkResult(t, fixtureCase{"actions-run-on-an-unjournaled-test-branch", 1,
		"FAIL: GitHub Actions run 777 (.github/workflows/ci.yaml) ran on " + unjournaled + ", a ref of the build-service tester"}, code, text)
}

// Only a link to a pull request on the GitHub host build-shadow reads names the test repository's
// stack; a link to another host is no link to that stack.
func TestBuildShadowTakesTheStackLinkOnlyOnItsGitHubHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, host, link string
		code             int
		line             string
	}{
		{"another-host", "", "https://example.invalid/acme/stack-test/pull/12", 1,
			"FAIL: the session's record links https://example.invalid/acme/stack-test/pull/12, a pull request on example.invalid, not on github.com, the GitHub host that build-shadow reads"},
		{"github-com", "", "https://github.com/acme/stack-test/pull/12", 0, "PASS: build-shadow"},
		{"recorded-enterprise-host", "ghe.example", "https://ghe.example/acme/stack-test/pull/12", 0, "PASS: build-shadow"},
		{"github-com-under-an-enterprise-host", "ghe.example", "https://github.com/acme/stack-test/pull/12", 1,
			"FAIL: the session's record links https://github.com/acme/stack-test/pull/12, a pull request on github.com, not on ghe.example, the GitHub host that build-shadow reads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "build-shadow", "pass")
			stackSet(r, tc.link, "session", "merged_stack")
			if tc.host != "" {
				r["github_host"] = tc.host
			}
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}
