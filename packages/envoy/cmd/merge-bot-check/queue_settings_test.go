package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestQueueSettingsFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"both-settings-one-write", 1, "changes both queue settings"},
		{"cutover-changes-build", 1, "the cutover's write"},
		{"cutover-changes-merge", 1, "the cutover's write"},
		{"raise-before-first-merge", 1, "before the first watched group merged"},
		{"no-reading-before", 1, "no reading whose window ends before"},
		{"no-reading-after", 1, "no reading whose window starts after"},
		{"raise-with-other-change", 1, "changes other parts of the ruleset"},
		{"worse-kept", 1, "stands at 50"},
		{"worse-reverted", 0, ""},
		{"merges-9pct-fewer", 0, ""},
		{"merges-11pct-fewer", 1, "stands at 50"},
		{"reading-99-merges", 3, "99 merges"},
		{"history-refused", 3, "HTTP 403"},
		{"no-write", 3, "no write since"},
		{"before-reading-older-than-cutover", 1, "no reading whose window ends before"},
		{"before-reading-precedes-cutover", 1, "no reading whose window ends before"},
		{"before-reading-straddles-cutover", 1, "no reading whose window ends before"},
		{"merge-before-reading-straddles-build-raise", 0, "against ci-reading-after-build-2026-12-20.md (doc-after-build"},
		{"merge-before-reading-straddles-build-raise-worse", 1, "max_entries_to_merge stands at 50"},
		{"first-group-merged-before-cutover-write", 1, "before the first watched group merged"},
		{"first-merge-not-the-bots", 1, "before the first watched group merged"},
		{"first-group-merged-after-raise", 1, "before the first watched group merged"},
		{"raise-to-20-before-first-merge", 1, "sets max_entries_to_build from 5 to 20"},
		{"raise-to-20-without-readings", 1, "sets max_entries_to_build from 5 to 20"},
		{"raise-through-20", 1, "sets max_entries_to_build from 5 to 20"},
		{"raise-to-100", 1, "sets max_entries_to_build from 50 to 100"},
		{"rollback-and-second-raise", 1, "no reading showed its raise worse"},
		{"cutover-changes-queue-mode", 1, "changed the merge queue's check_response_timeout_minutes, grouping_strategy, merge_method"},
		{"grouping-change-in-after-window", 1, "version 103 at 2026-12-20T00:00:00Z changes the merge queue's grouping_strategy"},
		{"second-after-reading-worse", 1, "max_entries_to_build stands at 50"},
		{"oldest-retained-requires-merge-bot", 3, "older than GitHub's history"},
		{"unread-state-before-cutover", 3, "version 101's state is unread"},
		{"after-reading-past-next-write", 1, "runs past the next"},
		{"raise-with-queue-parameter-change", 1, "changes other parts of the ruleset"},
		{"raise-with-bypass-change", 1, "changes other parts of the ruleset"},
		{"merge-raised-first", 1, "max_entries_to_merge rose to 50 before max_entries_to_build did"},
		{"first-group-member-merged-at-another-head", 1, "group group-2 merged at 2026-12-19T13:00:00Z"},
		{"first-group-member-merged-after-raise", 1, "group group-1 merged at 2026-12-19T13:00:00Z"},
		{"groups-unrecorded", 3, "holds no read of the merge bot's groups"},
		{"group-member-unrecorded", 3, "holds no read of pull request #11"},
		{"other-write-in-after-window", 1, "no reading whose window starts after it and ends before the next write of the ruleset at 2026-12-20T00:00:00Z"},
		{"first-land-group-empty", 1, "group group-1 merged at 2026-12-19T13:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "queue-settings", tc)
		})
	}
}

func TestQueueSettingsRefusesAFromThatIsNotATime(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"", "2026-12-18", "yesterday"} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"queue-settings", "--repo", "acme/widgets", "--from", from}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "--from must be") {
			t.Fatalf("--from %q: exit=%d: %s", from, code, &stderr)
		}
	}
}

// readingText writes a reading as ci-reading.py prints the lines the check reads.
func readingText(start, end string, merged int, slot, enqueue float64) string {
	return fmt.Sprintf("# CI and merge-path reading of cybermonklabs/legion, %s to %s\n\n"+
		"**%d pull requests merged into `main`** in the window.\n\n"+
		"| wait for a build slot: last enqueue -> first merge-group run of that entry | %.1f / 90.0 | 30.0%% |\n\n"+
		"| last enqueue -> merge | %.1f / 120.0 | %d |\n", start, end, merged, slot, enqueue, merged)
}

func TestQueueSettingsReadingWorse(t *testing.T) {
	t.Parallel()
	const day1, day2, day3, day4 = "2026-12-18T00:00:00Z", "2026-12-19T00:00:00Z", "2026-12-20T00:00:00Z", "2026-12-21T00:00:00Z"
	before := readingText(day1, day2, 200, 10, 30)
	for _, tc := range []struct {
		name, after string
		worse       bool
		unknown     string
	}{
		{"9% fewer merges an hour is not worse", readingText(day3, day4, 182, 10, 30), false, ""},
		{"11% fewer merges an hour is worse", readingText(day3, day4, 178, 10, 30), true, ""},
		{"a median wait 9% longer is not worse", readingText(day3, day4, 200, 10, 32.7), false, ""},
		{"a median wait 11% longer is worse", readingText(day3, day4, 200, 10, 33.3), true, ""},
		{"a longer build-slot wait does not decide", readingText(day3, day4, 200, 40, 30), false, ""},
		{"a reading of 99 merges is unknown", readingText(day3, day4, 99, 10, 30), false, "99 merges"},
		{"a reading with no median wait is unknown", strings.ReplaceAll(readingText(day3, day4, 200, 10, 30), "| last enqueue -> merge", "| first enqueue -> merge"), false, "last enqueue -> merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := parseReading(readingDocument{ID: "before", Markdown: before}, "cybermonklabs/legion")
			if err != nil {
				t.Fatal(err)
			}
			a, err := parseReading(readingDocument{ID: "after", Markdown: tc.after}, "cybermonklabs/legion")
			if err != nil {
				t.Fatal(err)
			}
			worse, verdict, unknown := readingWorse(b, a)
			if worse != tc.worse || !strings.Contains(unknown, tc.unknown) || (tc.unknown == "") != (unknown == "") {
				t.Fatalf("worse=%v unknown=%q (%s), want worse=%v unknown naming %q", worse, unknown, verdict, tc.worse, tc.unknown)
			}
			if unknown == "" && !strings.Contains(verdict, "margin 10%") {
				t.Fatalf("verdict does not name the margin: %s", verdict)
			}
		})
	}
}

// queueSettingsServer answers the live reads of queue-settings from a fixture: GitHub's ruleset
// history and versions, the merge bot's groups of each day in Dispatch and their pull requests on
// GitHub, and the documents of the readings' issue in Dispatch, one of which is not a reading, a
// page at a time. unreadable names the read it answers with no usable answer: "groups" or "pull".
func queueSettingsServer(t *testing.T, fixture queueSettingsRecord, historyStatus int, unreadable string) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := r.URL.Path; {
		case path == "/repos/acme/widgets/rulesets/12331919/history":
			if historyStatus != http.StatusOK {
				w.WriteHeader(historyStatus)
				_, _ = fmt.Fprint(w, `{"message":"Must have admin rights to Repository."}`)
				return
			}
			list := []rulesetVersion{}
			for _, v := range fixture.History.Versions {
				v.State = nil
				list = append(list, v)
			}
			_ = json.NewEncoder(w).Encode(list)
		case strings.HasPrefix(path, "/repos/acme/widgets/rulesets/12331919/history/"):
			id := strings.TrimPrefix(path, "/repos/acme/widgets/rulesets/12331919/history/")
			for _, v := range fixture.History.Versions {
				if strconv.FormatInt(v.VersionID, 10) == id {
					_ = json.NewEncoder(w).Encode(v)
					return
				}
			}
			http.NotFound(w, r)
		case path == "/api/v2/merge-bot/groups":
			if r.URL.Query().Get("repo") != "acme/widgets" {
				t.Errorf("groups read for another repository: %s", r.URL.RawQuery)
			}
			if unreadable == "groups" {
				_, _ = fmt.Fprint(w, `{}`)
				return
			}
			groups := []botGroup{}
			for _, g := range fixture.Groups {
				if g.PassAt.UTC().Format(time.DateOnly) == r.URL.Query().Get("day") {
					groups = append(groups, g)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"groups": groups})
		case strings.HasPrefix(path, "/repos/acme/widgets/pulls/"):
			number := strings.TrimPrefix(path, "/repos/acme/widgets/pulls/")
			for _, pr := range fixture.PullRequests {
				if strconv.Itoa(pr.Number) == number && unreadable != "pull" {
					_ = json.NewEncoder(w).Encode(map[string]any{"number": pr.Number, "head": map[string]string{"sha": pr.Head}, "merged_at": pr.MergedAt, "merge_commit_sha": pr.MergeCommitSHA})
					return
				}
			}
			http.NotFound(w, r)
		case path == "/api/v2/issues/INFRA-6469/artifacts":
			if r.URL.Query().Get("include") != "text" {
				t.Errorf("documents read without their text: %s", r.URL.RawQuery)
			}
			items := []map[string]any{{"id": "spec", "name": "spec.md", "kind": "doc", "markdown": "# A spec\n"}, {"id": "script", "name": "ci-reading.py", "kind": "file"}}
			for _, d := range fixture.Readings {
				items = append(items, map[string]any{"id": d.ID, "name": d.Name, "kind": "doc", "markdown": strings.ReplaceAll(d.Markdown, "cybermonklabs/legion", "acme/widgets")})
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			const limit = 2
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items[min(offset, len(items)):min(offset+limit, len(items))], "total": len(items), "limit": limit, "offset": offset})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestQueueSettingsLiveRead(t *testing.T) {
	fixture := readFixture[queueSettingsRecord](t, "queue-settings", "pass")
	for _, tc := range []struct {
		name       string
		status     int
		unreadable string
		code       int
		want       string
	}{
		{"the history and the readings pass", http.StatusOK, "", 0, "PASS: queue-settings"},
		{"a history GitHub refuses", http.StatusForbidden, "", 3, "GitHub refused the history of ruleset 12331919: HTTP 403"},
		{"groups Dispatch answers without a list", http.StatusOK, "groups", 3, "Dispatch's groups of acme/widgets for 2026-12-18 are unreadable"},
		{"a member GitHub does not answer", http.StatusOK, "pull", 3, "GitHub GET /repos/acme/widgets/pulls/11: HTTP 404"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := queueSettingsServer(t, fixture, tc.status, tc.unreadable)
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"queue-settings", "--repo", "acme/widgets", "--from", "2026-12-18T05:00:00Z", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
			if code != tc.code || !strings.Contains(stdout.String()+stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want %d naming %q: %s%s", code, tc.code, tc.want, &stdout, &stderr)
			}
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			var recorded queueSettingsRecord
			if err := json.Unmarshal(b, &recorded); err != nil {
				t.Fatal(err)
			}
			if tc.code == 0 && (len(recorded.Readings) != len(fixture.Readings) || len(recorded.History.Versions) != len(fixture.History.Versions) || len(recorded.Groups) != len(fixture.Groups) || len(recorded.PullRequests) != len(fixture.PullRequests)) {
				t.Fatalf("record kept %d readings, %d versions, %d groups and %d pull requests", len(recorded.Readings), len(recorded.History.Versions), len(recorded.Groups), len(recorded.PullRequests))
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"queue-settings", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit=%d, want %d: %s", replay, tc.code, &stderr)
			}
		})
	}
}
