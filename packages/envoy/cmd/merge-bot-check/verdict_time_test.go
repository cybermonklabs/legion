package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// verdictTimeFixtureCases is every recorded day in testdata/verdict-time, with the exit and a line
// its replay must give. Each expected line is written here, not read from the check. The time
// from each event to its decision on pass, counted by hand from the record: the rank change
// 0.876544s, the draft 1s, the design gate and the plan write 1.5s each, the acceptance write
// 1.75s, six events 2s, four events 3s, the push of #12 and the retarget 4s each, and the check
// run 5s. Of 18 times the nearest rank of the 95th percentile is the 18th, 5s, and of the 50th
// the 9th, 2s. p95-31s decides the check run at 31s, so its 95th percentile is 31s; it set no
// limit and passes. plan-write-decided decides the plan write at 24.5s; workflow-clock-gap
// decides the acceptance write at 2.75s and the plan write at 3.5s.
var verdictTimeFixtureCases = []fixtureCase{
	{"pass", 0, "decision time of 18 decided events: 50th percentile 2s, 95th percentile 5s, largest 5s"},
	{"p95-31s", 0, "decision time of 18 decided events: 50th percentile 2s, 95th percentile 31s, largest 31s"},
	{"plan-write-decided", 0, "decision time of 18 decided events: 50th percentile 2s, 95th percentile 24.5s, largest 24.5s"},
	{"workflow-clock-gap", 0, "decision time of 18 decided events: 50th percentile 2s, 95th percentile 5s, largest 5s"},
	{"queue-move-no-row", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"},
	// A journal row that times a Dispatch event by a GitHub time leaves both times readable:
	// the event's time is Dispatch's own, and the decision's is the row's.
	{"rank-on-github-clock", 0, "decision time of 18 decided events: 50th percentile 2s, 95th percentile 5s, largest 5s"},
	// A workflow node's rows are on Dispatch's clock at each write: a row hours before the write is
	// an earlier write's, so the write has no row.
	{"workflow-result-on-github-clock", 1, "FAIL: no journal row for dispatch result of #12 at h12b (2026-12-07T15:30:00.25Z), so its decision time cannot be read"},
	{"no-event", 3, "UNKNOWN: no event on 2026-12-07"},
	{"undecided", 1, "FAIL: no decision for github approved of #12"},
	{"missing-row", 1, "FAIL: no journal row for github push of #12"},
	{"missing-retarget", 1, "FAIL: no journal row for github base_ref_changed of #12"},
	{"missing-overnight-group", 1, "FAIL: no journal row for dispatch group_ended of #12"},
	{"fork-push-missing", 1, "FAIL: no journal row for github push of #14 at h14b (2026-12-07T13:00:00Z)"},
	{"missing-changes-requested", 1, "FAIL: no journal row for github changes_requested of #14"},
	{"missing-plan-write", 1, "FAIL: no journal row for dispatch result of #12 at h12b (2026-12-07T16:45:00.5Z)"},
	{"missing-step-write", 1, "FAIL: no journal row for dispatch result of #12 at h12b (2026-12-07T15:30:00.25Z)"},
	{"unreadable-source", 1, "FAIL: issue events of #12 unread"},
	{"workflow-route-unreadable", 1, "FAIL: workflow changes unread"},
	{"unreadable-event-time", 1, "FAIL: the time of github convert_to_draft of #13 (issue event 6101) cannot be read"},
	{"unreadable-decision-time", 1, "FAIL: the decision time of github approved of #12 at h12b (2026-12-07T10:30:00Z) cannot be read"},
	// A time whose text is no RFC 3339 time cannot be read either, so the day fails.
	{"unreadable-decision-time-text", 1, "FAIL: a time in the record cannot be read: "},
	{"unreadable-event-time-text", 1, "FAIL: a time in the record cannot be read: "},
}

// TestVerdictTimeNamesATimeTextItCannotRead checks that the failure names the text it could not
// read as a time.
func TestVerdictTimeNamesATimeTextItCannotRead(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{"unreadable-decision-time-text": "yesterday", "unreadable-event-time-text": "07/12/2026 09:10"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, verdictFixtureData(t, name), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"verdict-time", "--from-file", path}, &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != 1 || !strings.Contains(output, "FAIL: a time in the record cannot be read: ") || !strings.Contains(output, text) {
				t.Fatalf("exit %d, want 1 with a failure that names %q: %s", code, text, output)
			}
		})
	}
}

func TestVerdictTimeFromFile(t *testing.T) {
	t.Parallel()
	names := verdictFixtureNames(t)
	if len(names) == 0 {
		t.Fatal("UNKNOWN: read no verdict-time recording")
	}
	for _, name := range names {
		if !slices.ContainsFunc(verdictTimeFixtureCases, func(tc fixtureCase) bool { return tc.name == name }) {
			t.Errorf("testdata/verdict-time/%s has no case in verdictTimeFixtureCases", name)
		}
	}
	for _, tc := range verdictTimeFixtureCases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, verdictFixtureData(t, tc.name), 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			got := run(t.Context(), []string{"verdict-time", "--from-file", path}, &stdout, &stderr)
			checkResult(t, tc, got, stdout.String()+stderr.String())
		})
	}
}

// verdictRecordWithManifest is a recorded day with the independent source manifest of its day.
func verdictRecordWithManifest(t *testing.T, name string) verdictTimeRecord {
	t.Helper()
	record := readFixture[verdictTimeRecord](t, "verdict-time", name)
	record.SourceManifest = readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest").Events
	return record
}

func verdictRecordFile(t *testing.T, record verdictTimeRecord) string {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVerdictTimeReplayDay(t *testing.T) {
	t.Parallel()
	record := verdictRecordFile(t, verdictRecordWithManifest(t, "pass"))
	code, output := runVerdict(t, "--from-file", record, "--day", "2026-12-08")
	t.Logf("exit %d: %s", code, output)
	wantVerdict(t, "conflicting day", code, output, 3, "UNKNOWN: --day", "2026-12-08", "2026-12-07")
	code, output = runVerdict(t, "--from-file", record, "--day", "2026-12-07")
	wantVerdict(t, "recorded day", code, output, 0, "PASS: verdict-time")
}

func TestVerdictTimeReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	path := verdictRecordFile(t, verdictRecordWithManifest(t, "pass"))
	for _, arg := range []string{"--day=", "--branch=", "--merge-bot-app-id=0"} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			code, text := runVerdict(t, "--from-file", path, arg)
			checkReplayUsage(t, name, code, text)
		})
	}
}

// TestVerdictTimeTakesNoLabelSetting: the held label is no time from an event to a decision, so
// verdict-time takes no setting for the label-write journal, live or in a replay.
func TestVerdictTimeTakesNoLabelSetting(t *testing.T) {
	t.Parallel()
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a refused run read %s", r.URL)
		http.NotFound(w, r)
	}))
	defer refuse.Close()
	record := verdictRecordFile(t, verdictRecordWithManifest(t, "pass"))
	if code, output := runVerdict(t, "--from-file", record); code != 0 {
		t.Fatalf("UNKNOWN: the control replays exit %d without the setting: %s", code, output)
	}
	for _, args := range [][]string{
		{"--from-file", record, "--labels-from", "2026-12-08T00:00:00Z"},
		append([]string{"--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", refuse.URL, "--labels-from", "2026-12-08T00:00:00Z"}, verdictWidgets.target()...),
	} {
		code, output := runVerdict(t, args...)
		if code != 2 || !strings.Contains(output, "flag provided but not defined: -labels-from") {
			t.Errorf("%v: exit %d, want 2 refusing --labels-from: %s", args, code, output)
		}
	}
}

func TestVerdictTimeTakesABranchsCreationAndDeletionInEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for format, digits := range map[string]int{"sha1": 40, "sha256": 64} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			record := verdictRecordWithManifest(t, "pass")
			zero := strings.Repeat("0", digits)
			creation := slices.IndexFunc(record.Activity, func(entry repoActivity) bool { return entry.ActivityType == "branch_creation" })
			row := slices.IndexFunc(record.Decisions, func(row journalRow) bool { return row.Number == 13 && row.Kind == "push" })
			if creation < 0 || row < 0 {
				t.Fatal("control: the recording holds no branch creation, or no push row of #13, whose branch it is")
			}
			created := verdictDayAt("09:05")
			branch := &record.Activity[creation]
			branch.Before, branch.Timestamp = zero, created
			record.SourceManifest = append(record.SourceManifest, verdictManifestEvent{Source: "github", Kind: "push", SourceID: branch.After, Number: 13, Head: branch.After, At: created})
			pushed, decided := record.Decisions[row], created.Add(2*time.Second)
			pushed.EventAt, pushed.DecidedAt = created, &decided
			record.Decisions = append(record.Decisions, pushed)
			record.Activity = append(record.Activity,
				repoActivity{ID: 4007, Before: branch.After, After: zero, Ref: branch.Ref, Timestamp: verdictDayAt("20:00"), ActivityType: "branch_deletion"},
				repoActivity{ID: 4008, Before: branch.After, After: zero, Ref: branch.Ref, Timestamp: verdictDayAt("20:01"), ActivityType: "push"})

			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			got := run(t.Context(), []string{"verdict-time", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{format, 0, "events on 2026-12-07: 12 from GitHub, 7 from Dispatch"}, got, stdout.String()+stderr.String())
		})
	}
}

// TestVerdictTimeRejectsAMissingManifestEvent supplies an independent capture
// whose extra event has no corresponding timing input.
func TestVerdictTimeRejectsAMissingManifestEvent(t *testing.T) {
	t.Parallel()
	r := verdictRecordWithManifest(t, "pass")
	r.SourceManifest = append(r.SourceManifest, verdictManifestEvent{
		Source: "github", Kind: "approved", Number: 9101, Head: "missing-head", At: verdictDayAt("13:00"),
	})
	got := checkVerdictTime(&r, options{})
	const want = "source manifest github approved of #9101 at 2026-12-07T13:00:00Z is missing from the timing inputs"
	if len(got.unknown) != 0 || !slices.Equal(got.failures, []string{want}) {
		t.Fatalf("missing event: got failures %v and unknown %v, want %q", got.failures, got.unknown, want)
	}
}

// TestVerdictTimeCollectorKeepsHistoricalPullRequests puts a real event on
// each fixture's pull request and follows it from the API to the timing inputs.
func TestVerdictTimeCollectorKeepsHistoricalPullRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source, kind string
	}{
		{"now closed", "github", "ready_for_review"},
		{"credit on continuation page", "dispatch", "result"},
		{"credit moved after the day", "dispatch", "result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const repo, issue, number = "acme/widgets", "ACME-9101", 9101
			day := verdictDayAt("00:00")
			at := verdictDayAt("13:00")
			fixture, manifest := verdictRecordedDay(t, "pass")
			pull := map[string]any{"number": number, "head": "history-head", "head_ref": "history-branch",
				"created_at": "2026-12-06T00:00:00Z", "issue_events": []any{}, "reviews": []any{}, "check_runs": []any{}}
			fixture["pull_requests"] = append(fixture["pull_requests"].([]any), pull)
			historical := verdictManifestEvent{Source: tc.source, Kind: tc.kind, Number: number, Head: "history-head", At: at}
			if tc.source == "github" {
				pull["closed_at"] = "2026-12-08T00:00:00Z"
				pull["issue_events"] = []any{map[string]any{"id": 9102, "event": tc.kind, "created_at": at}}
			} else {
				historical.SourceID = "plan-9101"
				fixture["workflow_changes"] = append(fixture["workflow_changes"].([]any),
					workflowChange{Node: "plan-9101", Kind: "plan", Issue: issue, ChangedAt: at})
				if tc.name == "credit on continuation page" {
					credits := make([]issuePull, 201)
					for i := range credits[:200] {
						credits[i] = issuePull{Repo: "acme/other", Number: i + 1}
					}
					credits[200] = issuePull{Repo: repo, Number: number}
					fixture["issue_pulls"].(map[string]any)[issue] = credits
				} else {
					fixture["events"] = append(fixture["events"].([]any), map[string]any{
						"id": float64(9102), "issue_key": issue, "type": attributionEvent, "created_at": "2026-12-08T12:00:00Z",
						"payload": map[string]any{"repo": repo, "number": number, "from": issue, "to": nil},
					})
				}
			}
			manifest.Events = append(manifest.Events, historical)
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
			client := apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
			r := verdictTimeRecord{Repo: repo, Day: day.Format(time.DateOnly), verdictTimeTarget: verdictFixtureTarget(fixture), SourceManifest: manifest.Events}
			client.collectVerdictDispatch(t.Context(), &r, day)
			client.collectVerdictGitHub(t.Context(), &r, day)
			got := checkVerdictTime(&r, options{})
			want := fmt.Sprintf("no journal row for %s %s of #9101 at history-head (2026-12-07T13:00:00Z)", tc.source, tc.kind)
			if len(got.unknown) != 0 || !slices.ContainsFunc(got.failures, func(failure string) bool { return strings.HasPrefix(failure, want) }) {
				t.Fatalf("collector lost the event: want %q, failures %v and unknown %v", want, got.failures, got.unknown)
			}
		})
	}
}

func TestVerdictTimeManifestAcceptsMainPush(t *testing.T) {
	r := verdictRecordWithManifest(t, "pass")
	out := checkVerdictTime(&r, options{})
	if len(out.unknown) != 0 || len(out.failures) != 0 {
		t.Fatalf("a manifest with the recorded main push should pass, got %+v", out)
	}
}

func TestVerdictTimeRecordingDistinguishesEmptyEvidenceFromUnread(t *testing.T) {
	data, err := json.Marshal(verdictTimeRecord{
		IssueAssociations: map[string][]issuePull{},
		SourceManifest:    []verdictManifestEvent{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var replay verdictTimeRecord
	if err := json.Unmarshal(data, &replay); err != nil {
		t.Fatal(err)
	}
	if replay.IssueAssociations == nil || replay.SourceManifest == nil {
		t.Fatalf("empty evidence became unread in the recording: %s", data)
	}
}

func TestVerdictTimeRefusesADayThatIsNoDate(t *testing.T) {
	t.Parallel()
	target := verdictWidgets.target()
	for _, args := range [][]string{{"verdict-time"}, {"verdict-time", "--day", "2026-13-07"}} {
		args = append(append(args, "--repo", verdictWidgets.repo), target...)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--day must be YYYY-MM-DD") {
			t.Errorf("%v: exit=%d stdout=%s stderr=%s", args, code, &stdout, &stderr)
		}
	}
}

// verdictFixtureTarget is the branch and App a recorded fixture was read under.
func verdictFixtureTarget(fixture map[string]any) verdictTimeTarget {
	branch, _ := fixture["branch"].(string)
	app, _ := fixture["merge_bot_app_id"].(float64)
	return verdictTimeTarget{Branch: branch, MergeBotAppID: int64(app)}
}

// verdictFixtureFlags gives a live run of a recorded fixture the settings it was read under.
func verdictFixtureFlags(fixture map[string]any) []string {
	target := verdictFixtureTarget(fixture)
	return []string{"--branch", target.Branch, "--merge-bot-app-id", strconv.FormatInt(target.MergeBotAppID, 10)}
}

type standInShape struct {
	failSecondPage    bool
	eventsWithoutList bool
	pagedEvents       bool
	refuse            map[string]int
	noUpdatedAt       bool
}

func verdictTimeStandIn(t *testing.T, fixture map[string]any, shape standInShape, byEnded *atomic.Int64) *httptest.Server {
	t.Helper()
	activity := fixture["activity"].([]any)
	rulesets := fixture["rulesets"].([]any)
	id := func(v any) string { return strconv.FormatFloat(v.(float64), 'f', -1, 64) }
	versionsOf := func(ruleset string) []any {
		for _, rs := range rulesets {
			if rs := rs.(map[string]any); id(rs["id"]) == ruleset {
				return rs["versions"].([]any)
			}
		}
		return nil
	}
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
		if status, refused := shape.refuse[path]; refused {
			http.Error(w, http.StatusText(status), status)
			return
		}
		switch {
		case path == "/repos/acme/widgets":
			// The repository, whose default branch is the branch the fixture was read under.
			repo := map[string]any{"full_name": "acme/widgets"}
			if branch, _ := fixture["branch"].(string); branch != "" {
				repo["default_branch"] = branch
			}
			write(repo)
		case path == "/api/v2/merge-window/decisions":
			rows := []any{}
			for _, row := range fixture["decisions"].([]any) {
				if strings.HasPrefix(row.(map[string]any)["event_at"].(string), query.Get("day")) {
					rows = append(rows, row)
				}
			}
			write(map[string]any{"events": rows})
		case path == "/api/v2/design-gate-changes":
			write(map[string]any{"changes": fixture["design_gate_changes"]})
		case path == "/api/v2/workflow-changes":
			// Dispatch answers the writes of the day asked for: the fixture's day's, or those of
			// the days beside it.
			if fixture["workflow_changes"] == nil {
				write(map[string]any{"changes": nil})
				return
			}
			changes := []any{}
			for _, key := range []string{"workflow_changes", "adjacent_workflow_changes"} {
				list, _ := fixture[key].([]any)
				for _, change := range list {
					if workflowChangeDay(change, fixture["day"].(string)) == query.Get("day") {
						changes = append(changes, change)
					}
				}
			}
			write(map[string]any{"changes": changes})
		case path == "/api/v2/merge-bot/staging":
			switch query.Get("by") {
			case "ended":
				byEnded.Add(1)
				write(map[string]any{"stagings": fixture["stagings_ended"]})
			case "built":
				write(map[string]any{"stagings": fixture["stagings_built"]})
			default:
				write(map[string]any{"stagings": fixture["stagings_started"]})
			}
		case path == "/api/v2/events":
			if query.Get("sort") != "-id" {
				t.Errorf("the event log is read with sort=%q, want -id", query.Get("sort"))
			}
			if shape.eventsWithoutList {
				write(map[string]any{"total": nil})
				return
			}
			write(map[string]any{"items": eventLogPage(t, fixture["events"].([]any), shape.pagedEvents, query), "total": nil, "limit": 1000, "offset": 0})
		case strings.HasPrefix(path, "/api/v2/issues/") && strings.HasSuffix(path, "/pull-requests"):
			key := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v2/issues/"), "/pull-requests")
			rows := []any{}
			switch p := fixture["issue_pulls"].(map[string]any)[key].(type) {
			case nil:
			case []issuePull:
				for _, pull := range p {
					rows = append(rows, pull)
				}
			default:
				rows = append(rows, p)
			}
			offset, err := strconv.Atoi(query.Get("offset"))
			if err != nil || offset < 0 || offset > len(rows) {
				t.Errorf("unexpected association offset in %s", r.URL)
				http.NotFound(w, r)
				return
			}
			write(map[string]any{"items": rows[offset:min(offset+200, len(rows))], "total": len(rows), "limit": 200, "offset": offset, "revision": key})
		case path == "/repos/acme/widgets/rulesets":
			if query.Get("includes_parents") != "true" || query.Get("targets") != "branch" {
				t.Errorf("the rulesets are read with %q, want includes_parents=true and targets=branch", r.URL.RawQuery)
			}
			list := []any{}
			for _, rs := range rulesets {
				rs := rs.(map[string]any)
				versions := rs["versions"].([]any)
				listed := map[string]any{"id": rs["id"], "name": "main", "target": "branch", "enforcement": "active",
					"source_type": rs["source_type"], "source": rs["source"], "created_at": rs["created_at"],
					"updated_at": versions[len(versions)-1].(map[string]any)["updated_at"]}
				if shape.noUpdatedAt {
					listed["updated_at"] = nil
				}
				list = append(list, listed)
			}
			write(list)
		case strings.HasPrefix(path, "/repos/acme/widgets/rulesets/"):
			ruleset, version, history := strings.Cut(strings.TrimPrefix(path, "/repos/acme/widgets/rulesets/"), "/history")
			versions := versionsOf(ruleset)
			if !history {
				write(versions[len(versions)-1].(map[string]any)["state"])
				return
			}
			if version == "" {
				list := []any{}
				for i := len(versions) - 1; i >= 0; i-- {
					v := versions[i].(map[string]any)
					list = append(list, map[string]any{"version_id": v["version_id"], "updated_at": v["updated_at"], "actor": map[string]any{"id": 1, "type": "User"}})
				}
				write(list)
				return
			}
			for _, v := range versions {
				if id(v.(map[string]any)["version_id"]) == strings.TrimPrefix(version, "/") {
					write(v)
					return
				}
			}
			http.NotFound(w, r)
		case path == "/repos/acme/widgets/pulls":
			items := []map[string]any{}
			for _, p := range pulls {
				pull := p.(map[string]any)
				state := "open"
				if pull["closed_at"] != nil {
					state = "closed"
				}
				items = append(items, map[string]any{"number": pull["number"], "state": state,
					"created_at": pull["created_at"], "closed_at": pull["closed_at"]})
			}
			slices.SortStableFunc(items, func(a, b map[string]any) int {
				return cmp.Compare(a["created_at"].(string), b["created_at"].(string))
			})
			write(items)
		case path == "/repos/acme/widgets/activity":
			if query.Get("after") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widgets/activity?after=cursor-2&per_page=100>; rel="next"`, server.URL))
				write(activity[:2])
			} else if shape.failSecondPage {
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

// workflowChangeDay is the UTC day of a fixture's workflow write, recorded or added as a
// workflowChange; a write whose time is no time is answered on the fixture's own day.
func workflowChangeDay(change any, day string) string {
	var c struct {
		ChangedAt time.Time `json:"changed_at"`
	}
	data, err := json.Marshal(change)
	if err != nil || json.Unmarshal(data, &c) != nil || c.ChangedAt.IsZero() {
		return day
	}
	return c.ChangedAt.UTC().Format(time.DateOnly)
}

func eventLogPage(t *testing.T, events []any, padded bool, query url.Values) []any {
	t.Helper()
	log := slices.Clone(events)
	if padded {
		for i := range 1000 {
			log = append(log, map[string]any{"id": float64(1_000_000 + i), "issue_key": nil, "type": "comment.created",
				"created_at": "2026-12-07T23:00:00Z", "payload": map[string]any{}})
		}
	}
	id := func(event any) int64 { return int64(event.(map[string]any)["id"].(float64)) }
	slices.SortFunc(log, func(a, b any) int { return cmp.Compare(id(b), id(a)) })
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil {
		t.Fatalf("the event log is read with limit %q", query.Get("limit"))
	}
	before := int64(math.MaxInt64)
	if query.Has("before") {
		if before, err = strconv.ParseInt(query.Get("before"), 10, 64); err != nil {
			t.Fatalf("the event log is read with before %q", query.Get("before"))
		}
	}
	page := []any{}
	for _, event := range log {
		if id(event) < before && len(page) < limit {
			page = append(page, event)
		}
	}
	return page
}

func withMidnightRows(fixture map[string]any) {
	for _, p := range fixture["pull_requests"].([]any) {
		pull := p.(map[string]any)
		switch pull["number"].(float64) {
		case 12:
			pull["issue_events"] = slices.Insert(pull["issue_events"].([]any), 0, any(map[string]any{"id": float64(6000), "event": "labeled",
				"created_at": "2026-12-07T00:00:01Z", "label": map[string]any{"name": "triage"}}))
		case 13:
			pull["issue_events"] = append(pull["issue_events"].([]any), map[string]any{"id": float64(6102), "event": "ready_for_review",
				"created_at": "2026-12-07T23:59:59Z"})
		}
	}
	row := func(number float64, head, kind, eventAt, decidedAt string) map[string]any {
		return map[string]any{"number": number, "head": head, "kind": kind, "source": "github", "source_id": "", "event_at": eventAt,
			"decided_at": decidedAt, "verdict": "free", "changed": false, "mergeable": "MERGEABLE", "holders": []any{}}
	}
	fixture["decisions"] = append(fixture["decisions"].([]any),
		row(12, "h12a", "labeled", "2026-12-06T23:59:59.5Z", "2026-12-07T00:00:02Z"),
		row(13, "h13a", "ready_for_review", "2026-12-08T00:00:01Z", "2026-12-08T00:00:02Z"))
}

func withLintRequiredFrom(at string) func(map[string]any) {
	return func(fixture map[string]any) {
		ruleset := fixture["rulesets"].([]any)[0].(map[string]any)
		versions := ruleset["versions"].([]any)
		var state map[string]any
		b, _ := json.Marshal(versions[len(versions)-1].(map[string]any)["state"])
		_ = json.Unmarshal(b, &state)
		for _, rule := range state["rules"].([]any) {
			if rule := rule.(map[string]any); rule["type"] == "required_status_checks" {
				parameters := rule["parameters"].(map[string]any)
				parameters["required_status_checks"] = append(parameters["required_status_checks"].([]any), map[string]any{"context": "lint"})
			}
		}
		ruleset["versions"] = append(versions, map[string]any{"version_id": float64(2), "updated_at": at, "state": state})
	}
}

func TestVerdictTimeLiveWithoutIndependentCaptureFails(t *testing.T) {
	fixture := readFixture[map[string]any](t, "verdict-time", "pass")
	var byEnded atomic.Int64
	server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "FAIL: an independent source manifest is required") {
		t.Fatalf("live verdict without independent source manifest: exit=%d, want FAIL (1): %s%s", code, &stdout, &stderr)
	}
}

func TestVerdictIssuePullsRejectsMixedPagesWithUnchangedCount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/v2/issues/ACME-1/pull-requests" || req.URL.Query().Get("limit") != "200" {
			t.Errorf("unexpected association request %s", req.URL)
			http.NotFound(w, req)
			return
		}
		var items []map[string]any
		var offset int
		var revision string
		switch req.URL.Query().Get("offset") {
		case "0":
			revision = "before"
			for number := 1; number <= 200; number++ {
				items = append(items, map[string]any{"repo": "acme/widgets", "number": number, "state": "open"})
			}
		case "200":
			offset, revision = 200, "after"
			items = []map[string]any{{"repo": "acme/widgets", "number": 202, "state": "open"}}
		default:
			t.Errorf("unexpected association offset in %s", req.URL)
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": items, "total": 201, "limit": 200, "offset": offset, "revision": revision,
		})
	}))
	defer server.Close()
	c := apiClient{http: server.Client(), dispatch: server.URL}
	pulls, err := c.verdictIssuePulls(t.Context(), "ACME-1")
	if err == nil || !strings.Contains(err.Error(), "revision") || pulls != nil {
		t.Fatalf("mixed association lists: got %d pulls and %v, want no pulls and a revision error", len(pulls), err)
	}
}

func writeTestVerdictManifest(t *testing.T, manifest verdictSourceManifest) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sources.json")
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVerdictTimeLiveComparesIndependentCapture(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		message string
	}{
		{"complete", 0, "PASS: verdict-time"},
		{"event missing from API", 1, "source manifest github approved of #12 at 2026-12-07T10:30:00Z is missing from the timing inputs"},
		{"event missing from manifest", 1, "FAIL: independent source manifest is missing github approved of #12"},
		{"manifest for another repository", 1, "FAIL: independent source manifest is for"},
		{"empty manifest", 1, "FAIL: independent source manifest holds no events"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, manifest := verdictRecordedDay(t, "pass")
			switch tc.name {
			case "event missing from API":
				for _, item := range fixture["pull_requests"].([]any) {
					pull := item.(map[string]any)
					if pull["number"] == float64(12) {
						pull["reviews"] = slices.DeleteFunc(pull["reviews"].([]any), func(review any) bool {
							return review.(map[string]any)["id"] == float64(501)
						})
					}
				}
			case "event missing from manifest":
				manifest.Events = slices.DeleteFunc(manifest.Events, func(e verdictManifestEvent) bool { return e.SourceID == "501" })
			case "manifest for another repository":
				manifest.Repo = "acme/other"
			case "empty manifest":
				manifest.Events = []verdictManifestEvent{}
			}
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
			t.Setenv("DISPATCH_URL", server.URL)
			var stdout, stderr bytes.Buffer
			record := filepath.Join(t.TempDir(), "record.json")
			code := run(t.Context(), append([]string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07",
				"--github-api", server.URL, "--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
			if output := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(output, tc.message) {
				t.Fatalf("live exit=%d, want %d naming %q: %s", code, tc.code, tc.message, output)
			}
			stdout.Reset()
			stderr.Reset()
			if replay := run(t.Context(), []string{"verdict-time", "--from-file", record}, &stdout, &stderr); replay != tc.code {
				t.Fatalf("replay exit=%d, want %d: %s%s", replay, tc.code, &stdout, &stderr)
			}
		})
	}
}

func TestVerdictTimeLiveRecordingReplaysTheSameEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture string
		shape   standInShape
		edit    func(map[string]any)
		code    int
		message string
	}{
		{"complete", "pass", standInShape{}, nil, 0, "PASS"},
		{"second activity page unreadable", "pass", standInShape{failSecondPage: true}, nil, 1, "FAIL: |activity"},
		{"a plan write with no journal row", "missing-plan-write", standInShape{}, nil, 1, "no journal row for dispatch result of #12"},
		{"an event log answer with no list", "pass", standInShape{eventsWithoutList: true}, nil, 1, "FAIL: Dispatch events: the answer holds no items list"},
		// A rank change the event log gives no time is neither in the day nor out of it: its
		// time to a decision cannot be read.
		{"a rank change with no time on the event log", "pass", standInShape{}, func(fixture map[string]any) {
			fixture["events"] = append(fixture["events"].([]any), map[string]any{"id": float64(7004), "issue_key": "ACME-12",
				"type": "issue.updated", "created_at": nil, "payload": map[string]any{"changed": []any{"rank"}}})
		}, 1, "FAIL: the time of Dispatch event 7004 (issue.updated) cannot be read"},
		// The rank change is on the event log's second page: unread, it would be missing from
		// the timing inputs. Its row's GitHub time decides nothing.
		{"a rank row on GitHub's clock on the event log's second page", "rank-on-github-clock", standInShape{pagedEvents: true}, nil, 0, "PASS"},
		{"rows journalled on the days either side of the day's midnights", "pass", standInShape{}, withMidnightRows, 0, "PASS"},
		// A push just before the day can share its commit with a push of the day, so the activity
		// is read on past a page that ends a second before the day.
		{"the first activity page ends a second before the day", "pass", standInShape{}, func(fixture map[string]any) {
			fixture["activity"].([]any)[1].(map[string]any)["timestamp"] = "2026-12-06T23:59:59Z"
		}, 0, "PASS"},
		{"the workflow writes of the days beside the day", "pass", standInShape{}, func(fixture map[string]any) {
			fixture["adjacent_workflow_changes"] = []any{
				map[string]any{"node": "0193b2c4-0000-7000-8000-00000000b012", "kind": "plan", "issue": "ACME-12", "changed_at": "2026-12-06T12:00:00Z"},
				map[string]any{"node": "0193b2c4-0000-7000-8000-00000000b012", "kind": "plan", "issue": "ACME-12", "changed_at": "2026-12-08T12:00:00Z"},
			}
		}, 0, "PASS"},
		{"main's rules changed after the day", "pass", standInShape{}, withLintRequiredFrom("2026-12-10T00:00:00Z"), 0, "PASS"},
		{"main's rules required lint from before the day's lint run", "pass", standInShape{}, withLintRequiredFrom("2026-12-07T10:30:00Z"), 1, "no journal row for github check_run of #12"},
		{"main's rules required lint only after the day's lint run", "pass", standInShape{}, withLintRequiredFrom("2026-12-07T10:45:00Z"), 0, "PASS"},
		{"a ruleset written before the day is read without its history", "pass", standInShape{refuse: map[string]int{"/repos/acme/widgets/rulesets/12331919/history": http.StatusForbidden}}, nil, 0, "PASS"},
		{"an organization's ruleset unchanged since the day is read through the repository", "pass", standInShape{}, func(fixture map[string]any) {
			ruleset := fixture["rulesets"].([]any)[0].(map[string]any)
			ruleset["source_type"], ruleset["source"] = "Organization", "acme"
		}, 0, "PASS"},
		{"a ruleset listed without updated_at is read from its history", "pass", standInShape{noUpdatedAt: true,
			refuse: map[string]int{"/repos/acme/widgets/rulesets/12331919/history": http.StatusForbidden}}, nil, 1, "FAIL: |rulesets/12331919/history|HTTP 403"},
		{"every source that cannot be read is named", "pass", standInShape{refuse: map[string]int{
			"/api/v2/workflow-changes":              http.StatusNotFound,
			"/repos/acme/widgets/rulesets/12331919": http.StatusForbidden,
			"/repos/acme/widgets/issues/13/events":  http.StatusGone,
		}}, nil, 1, "FAIL: Dispatch workflow-changes: HTTP 404|rulesets/12331919: HTTP 403|issues/13/events|HTTP 410|FAIL: rulesets unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, manifest := verdictRecordedDay(t, tc.fixture)
			if tc.edit != nil {
				tc.edit(fixture)
			}
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, tc.shape, &byEnded)
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "verdict-time.json")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			at := func(h, m, s int) time.Time { return time.Date(2026, 12, 7, h, m, s, 0, time.UTC) }
			switch tc.name {
			case "rows journalled on the days either side of the day's midnights":
				manifest.Events = append(manifest.Events,
					verdictManifestEvent{Source: "github", Kind: "labeled", Number: 12, Head: "h12a", At: at(0, 0, 1)},
					verdictManifestEvent{Source: "github", Kind: "ready_for_review", Number: 13, Head: "h13a", At: at(23, 59, 59)})
			case "main's rules required lint from before the day's lint run":
				manifest.Events = append(manifest.Events,
					verdictManifestEvent{Source: "github", Kind: "check_run", SourceID: "902", Number: 12, Head: "h12b", At: at(10, 41, 0)})
			}
			code := run(ctx, append([]string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
			output := stdout.String() + stderr.String()
			for _, message := range strings.Split(tc.message, "|") {
				if code != tc.code || !strings.Contains(output, message) {
					t.Fatalf("live exit=%d, want %d naming %q: %s", code, tc.code, message, output)
				}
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
			if built, read := recorded["stagings_built"].([]any); !read || built == nil {
				t.Errorf("the stagings by build day were not recorded: %v", recorded["stagings_built"])
			}
			if changes, _ := recorded["workflow_changes"].([]any); len(changes) != 2 {
				t.Errorf("the workflow changes were not recorded: %v", recorded["workflow_changes"])
			}
			adjacent, read := recorded["adjacent_workflow_changes"].([]any)
			if want, _ := fixture["adjacent_workflow_changes"].([]any); !read || len(adjacent) != len(want) {
				t.Errorf("the workflow writes of the days beside the day were not recorded: %v, want %v", recorded["adjacent_workflow_changes"], want)
			}
			pull := recorded["issue_associations"].(map[string]any)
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

func TestVerdictTimeLiveNamesTheManifestItRead(t *testing.T) {
	fixture, manifest := verdictRecordedDay(t, "pass")
	var byEnded atomic.Int64
	server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
	t.Setenv("DISPATCH_URL", server.URL)
	manifestPath := writeTestVerdictManifest(t, manifest)
	saved, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	identity := fmt.Sprintf("independent source manifest %q SHA-256 %x", manifestPath, sha256.Sum256(saved))
	record := filepath.Join(t.TempDir(), "record.json")
	for _, args := range [][]string{
		append([]string{"verdict-time", "--repo", "acme/widgets", "--day", manifest.Day, "--github-api", server.URL,
			"--source-manifest", manifestPath, "--record", record}, verdictFixtureFlags(fixture)...),
		{"verdict-time", "--from-file", record},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), args, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), identity) {
			t.Fatalf("verdict-time exit %d: %s%s", code, &stdout, &stderr)
		}
	}
}

func TestVerdictTimeBounds(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	end := day.AddDate(0, 0, 1)
	opened, closed := day.Add(9*time.Hour), day.Add(17*time.Hour)
	pull := dayPull{CreatedAt: opened, ClosedAt: &closed}
	for _, tc := range []struct {
		name      string
		got, want bool
	}{
		{"the day's start is in the day", within(day, day, end), true},
		{"the next midnight is not", within(end, day, end), false},
		{"a nanosecond before the next midnight is", within(end.Add(-time.Nanosecond), day, end), true},
		{"a pull request is open when it opens", pull.open(opened), true},
		{"a pull request is not open when it closes", pull.open(closed), false},
		{"a pull request is open a nanosecond before it closes", pull.open(closed.Add(-time.Nanosecond)), true},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, tc.got, tc.want)
		}
	}
}

func TestVerdictIssuePullsReadsEveryPage(t *testing.T) {
	for _, mode := range []string{"complete", "truncated", "repeated", "missing", "null", "missing revision"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/api/v2/issues/ACME-1/pull-requests" {
					t.Errorf("association read used %s", req.URL.Path)
					http.NotFound(w, req)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				offset, _ := strconv.Atoi(req.URL.Query().Get("offset"))
				if offset == 200 && mode == "truncated" {
					fmt.Fprint(w, `{"items":[],"total":201,"limit":200,"offset":200,"revision":"stable"}`)
					return
				}
				if offset == 200 && mode == "missing" {
					fmt.Fprint(w, `{"total":201,"limit":200,"offset":200,"revision":"stable"}`)
					return
				}
				if offset == 200 && mode == "null" {
					fmt.Fprint(w, `{"items":null,"total":201,"limit":200,"offset":200,"revision":"stable"}`)
					return
				}
				items := make([]issuePull, min(200, 201-offset))
				for i := range items {
					items[i] = issuePull{Repo: "acme/widgets", Number: offset + i + 1}
				}
				if offset == 200 && mode == "repeated" {
					items[0].Number = 1
				}
				page := map[string]any{"items": items, "total": 201, "limit": 200, "offset": offset}
				if offset == 0 || mode != "missing revision" {
					page["revision"] = "stable"
				}
				_ = json.NewEncoder(w).Encode(page)
			}))
			defer server.Close()
			c := apiClient{http: server.Client(), dispatch: server.URL}
			pulls, err := c.verdictIssuePulls(t.Context(), "ACME-1")
			if mode == "complete" {
				if err != nil || len(pulls) != 201 || pulls[200].Number != 201 {
					t.Fatalf("last page absent: %d pulls, %v", len(pulls), err)
				}
			} else if err == nil {
				t.Fatalf("%s page was accepted as complete", mode)
			}
		})
	}
}

func TestVerdictIssueAssociationUsesTheEventTime(t *testing.T) {
	r := verdictTimeRecord{Repo: "acme/widgets", IssueAssociations: map[string][]issuePull{
		"ACME-1": {{Repo: "acme/widgets", Number: 12}},
	}}
	var move dispatchEvent
	if err := json.Unmarshal([]byte(`{"type":"issue.pull_request_attribution_changed","created_at":"2026-12-07T10:00:00Z",
		"payload":{"repo":"acme/widgets","number":7,"from":"ACME-1","to":null}}`), &move); err != nil {
		t.Fatal(err)
	}
	r.Events = []dispatchEvent{move}
	moves := r.associationMoves()
	at := move.CreatedAt.Add(-time.Second)
	numbers, read := r.issuesAt(moves, at, []string{"ACME-1"})
	slices.Sort(numbers)
	if !read || !slices.Equal(numbers, []int{7, 12}) {
		t.Fatalf("before unlink: %v, read=%v; want both pull requests", numbers, read)
	}
	numbers, read = r.issuesAt(moves, move.CreatedAt, []string{"ACME-1"})
	if !read || !slices.Equal(numbers, []int{12}) {
		t.Fatalf("after unlink: %v, read=%v; want the still linked pull request", numbers, read)
	}
	moves[0].Payload.From = nil
	if _, read := r.issuesAt(moves, at, []string{"ACME-1"}); read {
		t.Fatal("an incomplete historical move was treated as a complete association")
	}
}

func TestVerdictIssueAssociationRewindsBothSidesOfAMoveOnce(t *testing.T) {
	var r verdictTimeRecord
	if err := json.Unmarshal([]byte(`{
		"repo":"acme/widgets",
		"issue_associations":{"ACME-1":[],"ACME-2":[{"repo":"acme/widgets","number":7}]},
		"events":[
			{"id":1,"issue_key":"ACME-1","type":"issue.pull_request_attribution_changed","created_at":"2026-12-07T10:00:00Z",
			 "payload":{"repo":"acme/widgets","number":7,"from":"ACME-1","to":"ACME-2"}},
			{"id":2,"issue_key":"ACME-2","type":"issue.pull_request_attribution_changed","created_at":"2026-12-07T10:00:00Z",
			 "payload":{"repo":"acme/widgets","number":7,"from":"ACME-1","to":"ACME-2"}}
		]
	}`), &r); err != nil {
		t.Fatal(err)
	}
	before := r.Events[0].CreatedAt.Add(-time.Second)
	moves := r.associationMoves()
	left, leftRead := r.issuesAt(moves, before, []string{"ACME-1"})
	reached, reachedRead := r.issuesAt(moves, before, []string{"ACME-2"})
	if !leftRead || !slices.Equal(left, []int{7}) || !reachedRead || len(reached) != 0 {
		t.Fatalf("before reassignment: left %v (read %t), reached %v (read %t)", left, leftRead, reached, reachedRead)
	}
}

// TestVerdictTimeFailsWhereTheRecordCannotSay holds the check to FAIL on the pass fixture with one
// reading taken away: an issue's pull requests that were not read, a ruleset version that holds
// no state, and a decision journal that was not read. Each leaves times of the day unread.
func TestVerdictTimeFailsWhereTheRecordCannotSay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, failure string
		edit          func(*verdictTimeRecord)
	}{
		{"an issue's pull requests unread", "the pull requests of ACME-12 unread", func(r *verdictTimeRecord) { delete(r.IssuePulls, "ACME-12") }},
		{"a ruleset version with no state", "ruleset 12331919 version 1 holds no state", func(r *verdictTimeRecord) { r.Rulesets[0].Versions[0].State = nil }},
		{"the decision journal unread", "decision journal unread", func(r *verdictTimeRecord) { r.Decisions = nil }},
	} {
		r := verdictRecordWithManifest(t, "pass")
		if out := checkVerdictTime(&r, options{}); len(out.unknown) != 0 || len(out.failures) != 0 {
			t.Fatalf("the pass fixture reads %v, %v; want a pass", out.unknown, out.failures)
		}
		tc.edit(&r)
		if out := checkVerdictTime(&r, options{}); !slices.Contains(out.failures, tc.failure) || len(out.unknown) != 0 {
			t.Errorf("%s: failures %q, unknown %q; want FAIL naming %q and no UNKNOWN", tc.name, out.failures, out.unknown, tc.failure)
		}
	}
}

func TestVerdictTimeReadsGitHubBeforeDispatch(t *testing.T) {
	for _, pending := range []bool{true, false} {
		t.Run(fmt.Sprintf("pending=%t", pending), func(t *testing.T) {
			fixture, manifest := verdictRecordedDay(t, "pass")
			var byEnded atomic.Int64
			standIn := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
			defer standIn.Close()
			var mu sync.Mutex
			open, done, dispatched := 0, 0, false
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/v2/") {
					mu.Lock()
					if open > 0 || done == 0 {
						t.Errorf("Dispatch %s was read before GitHub's issue events ended (%d open, %d done)", r.URL.Path, open, done)
					}
					dispatched = true
					mu.Unlock()
					if pending && r.URL.Path == "/api/v2/merge-window/decisions" && r.URL.Query().Get("day") == "2026-12-08" {
						// The next day's journal holds the group's end again, still undecided:
						// the day's own row decides it.
						rows := []map[string]any{}
						for _, v := range fixture["decisions"].([]any) {
							if row := v.(map[string]any); row["kind"] == "group_ended" && row["number"] == float64(12) {
								rows = append(rows, map[string]any{"number": row["number"], "head": row["head"], "kind": row["kind"], "source": row["source"],
									"source_id": row["source_id"], "event_at": row["event_at"], "decided_at": nil})
							}
						}
						if len(rows) != 1 {
							t.Errorf("want the pending closing event, got %v", rows)
						}
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{"events": rows})
						return
					}
				}
				if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/issues/") && strings.HasSuffix(r.URL.Path, "/events") {
					mu.Lock()
					if dispatched {
						t.Errorf("GitHub %s was read after a Dispatch route", r.URL.Path)
					}
					open++
					mu.Unlock()
					defer func() {
						mu.Lock()
						open, done = open-1, done+1
						mu.Unlock()
					}()
				}
				standIn.Config.Handler.ServeHTTP(w, r)
			}))
			defer gateway.Close()
			t.Setenv("DISPATCH_URL", gateway.URL)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"verdict-time", "--repo", manifest.Repo, "--day", manifest.Day, "--github-api", gateway.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest)}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
			if code != 0 || done == 0 {
				t.Fatalf("exit %d after %d GitHub event reads, want 0: %s%s", code, done, &stdout, &stderr)
			}
		})
	}
}
