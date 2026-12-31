package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Each test target needs a result for each member at its tested head. A report that holds no
// result because the target's output is missing is no result, whatever its missing_output says.
func TestBuildShadowFailsATargetWithNoResultForAMember(t *testing.T) {
	t.Parallel()
	r := shadowRecord(t, 24)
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
	r := shadowRecord(t, 24)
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
			r := shadowRecord(t, 24)
			stackSet(r, tc.link, "session", "merged_stack")
			if tc.host != "" {
				r["github_host"] = tc.host
			}
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

// A staging is a stage-mode group only when the bot admitted its group in stage mode, as
// Dispatch's groups give the group's mode; the bot records a group in stage or land mode. A
// staging of a group admitted in land mode is left out, even at the head of a stage-mode group. A
// later staging of a stage-mode group counts, as the work a stage group owes goes on after the bot
// starts to drain. A build-service staging whose group's mode the record does not give, gives as
// drain (whose work a stage-mode group may owe) or gives as no mode of the bot's makes the result
// UNKNOWN, since the session's record may name it; a GitHub-tested staging needs no mode.
func TestBuildShadowCountsOnlyGroupsAdmittedInStageMode(t *testing.T) {
	t.Parallel()
	const (
		window    = "from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z"
		landing   = "01a2a77e-4a00-7000-8000-000000000005"
		landGroup = "5d3c1e7a-0b2f-5a4e-9c61-7f8e2d4b6a05"
		owed      = "01a2a77e-4b00-7000-8000-000000000006"
	)
	// landAtThePassedHead adds a build-service staging at the head of the group that passed, whose
	// group the bot admitted in land mode.
	landAtThePassedHead := func(r map[string]any) {
		s := recordCopy(r, "stagings", 1)
		s["id"], s["group_id"], s["started_at"], s["ended_at"] = landing, landGroup, "2026-12-24T10:40:00Z", "2026-12-24T10:55:00Z"
		stackSet(s, "checks/staged-build/"+landing+"/1", "pushes", 0, "ref")
		recordAppend(r, s, "stagings")
		recordAppend(r, map[string]any{"id": landGroup, "pass_at": "2026-12-24T10:39:00Z", "mode": "land"}, "group_modes")
	}
	leftOut := "1 build-service stagings " + window + " left out, as their groups are not in stage mode: 1 in land mode"
	for _, tc := range []struct {
		name   string
		edit   func(map[string]any)
		code   int
		lines  []string
		absent string
	}{
		{"recorded-groups", nil, 0,
			[]string{"27 stage-mode groups on the build service " + window + ": 25 passed, 2 failed, 0 with no accepted result", "PASS: build-shadow"}, "left out"},
		{"land-mode-group-at-the-passed-head", landAtThePassedHead, 0,
			[]string{leftOut, "27 stage-mode groups on the build service " + window + ": 25 passed, 2 failed, 0 with no accepted result", "PASS: build-shadow"}, ""},
		{"land-mode-group-named-in-the-passed-group", func(r map[string]any) {
			landAtThePassedHead(r)
			recordAppend(r, map[string]any{"id": landing, "commit": sha("5a5a"), "result": "passed"}, "session", "groups", 0, "stagings")
			shadowReaderNames(r)
		}, 1, []string{leftOut, "FAIL: the session's record names staging " + landing + ", but the journal holds no stage-mode group " + landing + " on the build service " + window}, ""},
		{"failed-group-admitted-in-land-mode", func(r map[string]any) { stackSet(r, "land", "group_modes", 2, "mode") }, 1,
			[]string{leftOut, "26 stage-mode groups on the build service " + window + ": 25 passed, 1 failed, 0 with no accepted result",
				"FAIL: the session's record names staging " + shadowFailed + ", but the journal holds no stage-mode group " + shadowFailed + " on the build service " + window}, ""},
		// The owed staging ends with no result, so its group does not count, as no_result.
		{"later-staging-of-a-stage-mode-group", func(r map[string]any) {
			s := recordCopy(r, "stagings", 2)
			s["id"], s["started_at"], s["ended_at"], s["verdict"] = owed, "2026-12-24T11:45:00Z", "2026-12-24T11:50:00Z", ""
			s["members"], s["pushes"], s["left"] = []any{stackValue(s, "members", 0)}, []any{}, []any{}
			recordAppend(r, s, "stagings")
			recordAppend(r, map[string]any{"id": owed, "commit": sha("6b6b")}, "session", "groups", 1, "stagings")
			shadowReaderNames(r)
			shadowUncount(r, shadowFailed, "no_result")
		}, 0, []string{"28 stage-mode groups on the build service " + window + ": 25 passed, 2 failed, 1 with no accepted result", "PASS: build-shadow"}, "left out"},
		{"github-tested-group-with-no-mode", func(r map[string]any) { stackSet(r, "", "group_modes", 1, "mode") }, 0,
			[]string{"27 stage-mode groups on the build service " + window + ": 25 passed, 2 failed, 0 with no accepted result", "PASS: build-shadow"}, ""},
		{"group-with-no-mode", func(r map[string]any) { stackSet(r, "", "group_modes", 2, "mode") }, 3,
			[]string{"UNKNOWN: group e05a272a-0909-5a1f-8bbb-08920930c938 of staging " + shadowFailed + " records no mode, so whether it is a stage-mode group is unread"}, ""},
		{"group-with-a-mode-the-bot-has-not", func(r map[string]any) { stackSet(r, "stage:1", "group_modes", 2, "mode") }, 3,
			[]string{`UNKNOWN: group e05a272a-0909-5a1f-8bbb-08920930c938 of staging ` + shadowFailed + ` records mode "stage:1", which is not stage or land, so whether it is a stage-mode group is unread`}, ""},
		{"group-in-drain-mode", func(r map[string]any) { stackSet(r, "drain", "group_modes", 2, "mode") }, 3,
			[]string{"UNKNOWN: group e05a272a-0909-5a1f-8bbb-08920930c938 of staging " + shadowFailed + " records mode drain, and the record does not give the group whose work it holds, so whether it is a stage-mode group is unread"}, ""},
		{"group-not-read", func(r map[string]any) { stackDrop(r, 0, "group_modes") }, 3,
			[]string{"UNKNOWN: staging " + shadowPassed + "'s group efb01f24-12f8-5876-8e52-3a40fae0143c is not among the groups Dispatch gave from 2026-12-23 through 2026-12-24, so whether it is a stage-mode group is unread"}, ""},
		{"staging-names-no-group", func(r map[string]any) { stackSet(r, "", "stagings", 2, "group_id") }, 3,
			[]string{"UNKNOWN: staging " + shadowFailed + " names no group, so whether it is a stage-mode group is unread"}, ""},
		{"groups-unread", func(r map[string]any) { stackSet(r, nil, "group_modes") }, 3,
			[]string{"UNKNOWN: the record holds no read of the bot's groups"}, ""},
		{"group-given-twice", func(r map[string]any) {
			recordAppend(r, map[string]any{"id": "efb01f24-12f8-5876-8e52-3a40fae0143c", "pass_at": "2026-12-24T09:59:00Z", "mode": "land"}, "group_modes")
		}, 3, []string{"UNKNOWN: Dispatch's groups: group_modes[28] duplicates the key efb01f24-12f8-5876-8e52-3a40fae0143c, so efb01f24-12f8-5876-8e52-3a40fae0143c is unread"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := shadowRecord(t, 24)
			if tc.edit != nil {
				tc.edit(r)
			}
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, ""}, code, text)
			checkVerdictLines(t, fixtureCase{tc.name, tc.code, ""}, text, nil)
			for _, line := range tc.lines {
				if !strings.Contains(text, line+"\n") {
					t.Errorf("output lacks the line %q: %s", line, text)
				}
			}
			if tc.absent != "" && strings.Contains(text, tc.absent) {
				t.Errorf("output names %q: %s", tc.absent, text)
			}
		})
	}
}

// A stage-mode group's outcome is the result Dispatch accepted before the cutover: the check reads
// the bot's stage-mode groups before it, and its record must name a group that passed by then. A
// result recorded at or after --until does not count, and one with no time makes the result
// UNKNOWN, as whether it came before the cutover is unread.
func TestBuildShadowCountsOnlyResultsAcceptedBeforeTheCutover(t *testing.T) {
	t.Parallel()
	const window = "from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z"
	// passedAt records the passed group's sole result at recorded, the staging ending at ended.
	passedAt := func(recorded, ended string) func(map[string]any) {
		return func(r map[string]any) {
			stackSet(r, recorded, "stagings", 1, "pushes", 0, "build", "result", "recorded_at")
			stackSet(r, ended, "stagings", 1, "ended_at")
		}
	}
	late := func(recorded string) []string {
		return []string{
			"push 1 of stage-mode group " + shadowPassed + " has a passed result recorded at " + recorded + ", not before 2026-12-24T12:00:00Z, so it is not counted",
			"27 stage-mode groups on the build service " + window + ": 24 passed, 2 failed, 1 with no accepted result",
			"FAIL: the session's record gives staging " + shadowPassed + " the result passed, but the journal records its run with no accepted result in the window",
			"FAIL: group " + shadowPassed + " is counted, but its last staging " + shadowPassed + " did not end with a pass or a failure",
		}
	}
	// A late result is a wrong result in the record and leaves the counted group with no result.
	several := severalLines{
		"passed-result-recorded-after-the-cutover": {2, "the record's result and the counted group's last staging"},
		"passed-result-recorded-at-the-cutover":    {2, "the record's result and the counted group's last staging"},
	}
	for _, tc := range []struct {
		name   string
		edit   func(map[string]any)
		code   int
		lines  []string
		absent string
	}{
		{"passed-result-recorded-after-the-cutover", passedAt("2026-12-24T12:03:00Z", "2026-12-24T12:04:00Z"), 1, late("2026-12-24T12:03:00Z"), "PASS"},
		{"passed-result-recorded-at-the-cutover", passedAt("2026-12-24T12:00:00Z", "2026-12-24T12:01:00Z"), 1, late("2026-12-24T12:00:00Z"), "PASS"},
		{"passed-result-with-no-time", func(r map[string]any) { recordDelete(r, "recorded_at", "stagings", 1, "pushes", 0, "build", "result") }, 3,
			[]string{"UNKNOWN: push 1 of stage-mode group " + shadowPassed + " has a passed result with no time, so whether Dispatch accepted it before 2026-12-24T12:00:00Z is unread"}, "PASS"},
		// The control: a result recorded a second before the cutover counts.
		{"passed-result-recorded-a-second-before-the-cutover", passedAt("2026-12-24T11:59:59Z", "2026-12-24T12:00:30Z"), 0,
			[]string{"27 stage-mode groups on the build service " + window + ": 25 passed, 2 failed, 0 with no accepted result", "PASS: build-shadow"}, "not counted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := shadowRecord(t, 24)
			if stackValue(r, "stagings", 1, "id") != shadowPassed || stackValue(r, "stagings", 1, "pushes", 0, "build", "result", "outcome") != "passed" {
				t.Fatal("the fixture's second staging is not the passed group with a passed result, so this case judges nothing")
			}
			tc.edit(r)
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, ""}, code, text)
			checkVerdictLines(t, fixtureCase{tc.name, tc.code, ""}, text, several)
			for _, line := range tc.lines {
				if !strings.Contains(text, line+"\n") {
					t.Errorf("output lacks the line %q: %s", line, text)
				}
			}
			if strings.Contains(text, tc.absent) {
				t.Errorf("output names %q: %s", tc.absent, text)
			}
		})
	}
}
