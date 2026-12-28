package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
		{"fork-push-missing", 1, "no journal row for github push of #14 at h14b (2026-12-07T13:00:00Z)"},
		{"missing-changes-requested", 1, "no journal row for github changes_requested of #14"},
		{"missing-plan-write", 1, "no journal row for dispatch result of #12 at h12b (2026-12-07T16:45:00.5Z)"},
		{"missing-step-write", 1, "no journal row for dispatch result of #12 at h12b (2026-12-07T15:30:00.25Z)"},
		{"plan-write-decided", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"},
		{"workflow-route-unreadable", 3, "workflow changes unread"},
		{"workflow-clock-gap", 0, "PASS: verdict-time"},
		{"workflow-result-on-github-clock", 1, "dispatch result row of #12"},
		{"label-not-repaired", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it"},
		{"label-repaired", 0, ""},
		{"peer-gap-label-kept", 0, ""},
		{"peer-gap-label-rewritten", 1, "#12 read unread at 2026-12-07T14:00:01Z in a gap in another pull request's facts"},
		{"peer-gap-ended-label-kept", 1, "#12 changed to unread at 2026-12-07T14:00:01Z"},
		{"label-write-two-decisions", 1, "#12 changed to free at 2026-12-07T14:00:01Z"},
		{"label-write-before-tamper", 1, "#12 stayed held at 2026-12-07T00:00:00.7Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its held decision at 2026-12-07T10:00:04Z on another head, h12b"},
		{"repair-in-the-decisions-second", 0, "PASS: verdict-time"},
		{"peer-gap-opening-second-rewritten", 3, "#12's unread decision at 2026-12-07T14:00:01.1Z in a gap in another pull request's facts cannot be ordered against App 5341240's merge-window:held unlabeled at 2026-12-07T14:00:01Z"},
		{"write-before-tamper-in-one-second", 0, "PASS: verdict-time"},
		{"write-before-tamper-unjournalled", 0, "PASS: verdict-time"},
		{"queue-move-no-row", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"},
		{"label-unrelated-removal-in-its-second", 0, "PASS: verdict-time"},
		{"label-unrelated-addition-in-its-second", 0, "PASS: verdict-time"},
		{"label-journal-empty-unrepaired", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it"},
		{"label-journal-failed-unrepaired", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it"},
		{"label-journal-time-after-tamper", 1, "#12 stayed held at 2026-12-07T00:00:00.7Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its held decision at 2026-12-07T10:00:04Z on another head, h12b"},
		{"peer-gap-placed-write-after-unplaced", 3, "#12's unread decision at 2026-12-07T14:00:01.1Z in a gap in another pull request's facts cannot be ordered against App 5341240's merge-window:held unlabeled at 2026-12-07T14:00:01Z"},
		{"label-skewed-trigger-after-tamper", 1, "#12 stayed held at 2026-12-07T00:00:01.7Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its held decision at 2026-12-07T10:00:04Z on another head, h12b"},
		{"label-aligned-trigger-after-tamper", 1, "#12 stayed held at 2026-12-07T00:00:01.7Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its held decision at 2026-12-07T10:00:04Z on another head, h12b"},
		{"label-unrelated-removal-distinct-rows", 0, "PASS: verdict-time"},
		{"label-unnamed-removal-in-its-second", 3, "unlabeled event at 2026-12-07T17:20:05Z with no label name"},
		{"label-unrelated-removal-second-before", 0, "PASS: verdict-time"},
		{"label-unrelated-removal-second-before-aligned", 0, "PASS: verdict-time"},
		{"label-competing-events-insert-after-decision", 0, "PASS: verdict-time"},
		{"label-competing-events-insert-before-decision", 0, "PASS: verdict-time"},
		{"label-write-in-the-decisions-second", 0, "PASS: verdict-time"},
		{"label-write-in-the-next-second", 0, "PASS: verdict-time"},
		{"label-write-after-opposite-decision", 1, "#12 changed to held at 2026-12-07T10:00:06.3Z, and no merge-window:held labeled by App 5341240 follows it in its timeline before its free decision at 2026-12-07T10:40:05Z"},
		{"label-closer-next-day", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its free decision at 2026-12-08T00:05:03Z"},
		{"label-closer-same-day", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its free decision at 2026-12-07T17:20:03Z"},
		{"label-write-after-read-decisions", 3, "#12's held decision at 2026-12-07T17:10:02Z cannot tell whether App 5341240's merge-window:held labeled at 2026-12-09T00:20:00Z came before the decisions from 2026-12-09T00:00:00Z on, which it does not read"},
		{"label-write-before-unread-decisions", 0, "PASS: verdict-time"},
		{"peer-gap-rewritten-after-midnight", 1, "#12 read unread at 2026-12-07T23:59:52Z in a gap in another pull request's facts, before its peer_read_until 2026-12-08T00:05:00Z, and App 5341240's merge-window:held unlabeled at 2026-12-08T00:00:02Z came before its next decision: the gap keeps the label"},
		{"peer-gap-rewritten-before-midnight", 1, "#12 read unread at 2026-12-07T23:59:52Z in a gap in another pull request's facts, before its peer_read_until 2026-12-08T00:05:00Z, and App 5341240's merge-window:held unlabeled at 2026-12-07T23:59:57Z came before its next decision: the gap keeps the label"},
		{"peer-gap-write-after-deadline", 0, "PASS: verdict-time"},
		{"peer-gap-write-before-deadline", 1, "#12 read unread at 2026-12-07T14:00:01Z in a gap in another pull request's facts, before its peer_read_until 2026-12-07T14:05:00Z, and App 5341240's merge-window:held unlabeled at 2026-12-07T14:04:59Z came before its next decision: the gap keeps the label"},
		{"label-closer-next-day-own-trigger", 0, "PASS: verdict-time"},
		{"label-closer-next-day-write-second-before", 0, "PASS: verdict-time"},
		{"peer-gap-next-day-own-trigger", 1, "#12 read unread at 2026-12-07T23:59:52Z in a gap in another pull request's facts, before its peer_read_until 2026-12-08T00:05:00Z, and App 5341240's merge-window:held unlabeled at 2026-12-08T00:00:02Z came before its next decision: the gap keeps the label"},
		{"label-read-closer-decided-after-limit", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its free decision at 2026-12-09T00:05:03Z"},
		{"label-read-closer-decided-before-limit", 1, "#12 stayed held at 2026-12-07T17:10:02Z while merge-window:held did not match it, and no merge-window:held labeled by App 5341240 follows it in its timeline before its free decision at 2026-12-08T23:59:59.9Z"},
		{"label-write-at-read-limit", 3, "#12's held decision at 2026-12-07T17:10:02Z cannot tell whether App 5341240's merge-window:held labeled at 2026-12-09T00:00:00Z came before the decisions from 2026-12-09T00:00:00Z on, which it does not read"},
		{"label-write-second-before-read-limit", 0, "PASS: verdict-time"},
		{"label-closer-next-day-journalled-add", 0, "PASS: verdict-time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkFixture(t, "verdict-time", tc)
		})
	}
}

// TestVerdictTimeRejectsAMissingManifestEvent supplies an independent capture
// whose extra event has no corresponding timing input.
func TestVerdictTimeRejectsAMissingManifestEvent(t *testing.T) {
	t.Parallel()
	r := readFixture[verdictTimeRecord](t, "verdict-time", "pass")
	capture := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
	r.SourceManifest = append(capture.Events, verdictManifestEvent{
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
			fixture := readFixture[map[string]any](t, "verdict-time", "pass")
			pull := map[string]any{"number": number, "head": "history-head", "head_ref": "history-branch",
				"created_at": "2026-12-06T00:00:00Z", "issue_events": []any{}, "reviews": []any{}, "check_runs": []any{}}
			fixture["pull_requests"] = append(fixture["pull_requests"].([]any), pull)
			if tc.source == "github" {
				pull["closed_at"] = "2026-12-08T00:00:00Z"
				pull["issue_events"] = []any{map[string]any{"id": 9102, "event": tc.kind, "created_at": at}}
			} else {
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
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
			client := apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
			r := verdictTimeRecord{Repo: repo, Day: day.Format(time.DateOnly)}
			client.collectVerdictDispatch(t.Context(), &r, day)
			client.collectVerdictGitHub(t.Context(), &r, day)
			got := checkVerdictTime(&r, options{})
			want := fmt.Sprintf("no journal row for %s %s of #9101 at history-head (2026-12-07T13:00:00Z)", tc.source, tc.kind)
			if len(got.unknown) != 0 || !slices.Contains(got.failures, want) {
				t.Fatalf("collector lost the event: want %q, failures %v and unknown %v", want, got.failures, got.unknown)
			}
		})
	}
}

func TestVerdictTimeManifestAcceptsMainPush(t *testing.T) {
	r := readFixture[verdictTimeRecord](t, "verdict-time", "pass")
	r.SourceManifest = readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest").Events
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
	for _, args := range [][]string{{"verdict-time"}, {"verdict-time", "--day", "2026-13-07"}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--day must be YYYY-MM-DD") {
			t.Errorf("%v: exit=%d stdout=%s stderr=%s", args, code, &stdout, &stderr)
		}
	}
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
		case path == fmt.Sprintf("/repos/%s/pulls/%d", labelWriterRepo, labelWriterPull):
			writer, _ := fixture["label_writer"].(map[string]any)
			if writer == nil {
				writer = map[string]any{"state": "open", "merged_at": nil}
			}
			write(map[string]any{"number": labelWriterPull, "state": writer["state"], "merged_at": writer["merged_at"]})
		case path == "/api/v2/merge-window/decisions":
			rows := []any{}
			for _, row := range fixture["decisions"].([]any) {
				if strings.HasPrefix(row.(map[string]any)["event_at"].(string), query.Get("day")) {
					rows = append(rows, row)
				}
			}
			write(map[string]any{"events": rows})
		case path == "/api/v2/merge-window/labels":
			writes := []any{}
			for _, w := range fixture["label_writes"].([]any) {
				if strings.HasPrefix(w.(map[string]any)["written_at"].(string), query.Get("day")) {
					writes = append(writes, w)
				}
			}
			write(map[string]any{"writes": writes})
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
			state := query.Get("state")
			items := []any{}
			for _, p := range pulls {
				if pull := p.(map[string]any); (pull["closed_at"] == nil) == (state == "open") {
					items = append(items, map[string]any{"number": pull["number"], "state": state,
						"created_at": pull["created_at"], "closed_at": pull["closed_at"], "updated_at": fixture["day"].(string) + "T23:59:59Z"})
				}
			}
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
			pull["issue_events"] = append(pull["issue_events"].([]any), map[string]any{"id": float64(6005), "event": "labeled",
				"created_at": "2026-12-07T00:00:01Z", "label": map[string]any{"name": "triage"}})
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

func TestVerdictTimeLiveWithoutIndependentCaptureIsUnknown(t *testing.T) {
	fixture := readFixture[map[string]any](t, "verdict-time", "pass")
	var byEnded atomic.Int64
	server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL}, &stdout, &stderr)
	if code != 3 || !strings.Contains(stderr.String(), "independent source manifest") {
		t.Fatalf("live verdict without independent source manifest: exit=%d, want UNKNOWN (3): %s%s", code, &stdout, &stderr)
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
		{"event missing from manifest", 3, "independent source manifest is missing github approved of #12"},
		{"manifest for another repository", 3, "independent source manifest is for"},
		{"empty manifest", 3, "source manifest holds no events"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[map[string]any](t, "verdict-time", "pass")
			manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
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
			code := run(t.Context(), []string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07",
				"--github-api", server.URL, "--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, &stdout, &stderr)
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
		{"second activity page unreadable", "pass", standInShape{failSecondPage: true}, nil, 3, "activity"},
		{"a plan write with no journal row", "missing-plan-write", standInShape{}, nil, 1, "no journal row for dispatch result of #12"},
		{"an event log answer with no list", "pass", standInShape{eventsWithoutList: true}, nil, 3, "Dispatch events: the answer holds no items list"},
		{"a rank row on GitHub's clock on the event log's second page", "rank-on-github-clock", standInShape{pagedEvents: true}, nil, 1, "dispatch rank row of #12"},
		{"rows journalled on the days either side of the day's midnights", "pass", standInShape{}, withMidnightRows, 0, "PASS"},
		{"main's rules changed after the day", "pass", standInShape{}, withLintRequiredFrom("2026-12-10T00:00:00Z"), 0, "PASS"},
		{"main's rules required lint from before the day's lint run", "pass", standInShape{}, withLintRequiredFrom("2026-12-07T10:30:00Z"), 1, "no journal row for github check_run of #12"},
		{"main's rules required lint only after the day's lint run", "pass", standInShape{}, withLintRequiredFrom("2026-12-07T10:45:00Z"), 0, "PASS"},
		{"a ruleset written before the day is read without its history", "pass", standInShape{refuse: map[string]int{"/repos/acme/widgets/rulesets/12331919/history": http.StatusForbidden}}, nil, 0, "PASS"},
		{"an organization's ruleset unchanged since the day is read through the repository", "pass", standInShape{}, func(fixture map[string]any) {
			ruleset := fixture["rulesets"].([]any)[0].(map[string]any)
			ruleset["source_type"], ruleset["source"] = "Organization", "acme"
		}, 0, "PASS"},
		{"a ruleset listed without updated_at is read from its history", "pass", standInShape{noUpdatedAt: true,
			refuse: map[string]int{"/repos/acme/widgets/rulesets/12331919/history": http.StatusForbidden}}, nil, 3, "rulesets/12331919/history|HTTP 403"},
		{"every source that cannot be read is named", "pass", standInShape{refuse: map[string]int{
			"/api/v2/merge-window/labels":           http.StatusBadGateway,
			"/api/v2/workflow-changes":              http.StatusNotFound,
			"/repos/acme/widgets/rulesets/12331919": http.StatusForbidden,
			"/repos/acme/widgets/issues/13/events":  http.StatusGone,
		}}, nil, 3, "Dispatch merge-window/labels: HTTP 502|Dispatch workflow-changes: HTTP 404|rulesets/12331919: HTTP 403|issues/13/events|HTTP 410|rulesets unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readFixture[map[string]any](t, "verdict-time", tc.fixture)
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
			manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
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
			code := run(ctx, []string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, &stdout, &stderr)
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
			if changes, _ := recorded["workflow_changes"].([]any); len(changes) != 2 {
				t.Errorf("the workflow changes were not recorded: %v", recorded["workflow_changes"])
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

// TestVerdictTimeLabelDecisionTable holds the labels part of the check to its decision table, one
// live run per cell. The labels route answers, answers 404, or answers 502. The label writer's pull
// request merged before the day ended, merged after it, is open, or is closed unmerged. The day's
// label writes are complete (the pass fixture) or one is missing (label-missing).
// If this test fails because it is brittle, delete it.
func TestVerdictTimeLabelDecisionTable(t *testing.T) {
	writers := map[string]map[string]any{
		"merged before": {"state": "closed", "merged_at": "2026-12-01T00:00:00Z"},
		"merged after":  {"state": "closed", "merged_at": "2026-12-09T00:00:00Z"},
		"open":          {"state": "open", "merged_at": nil},
		"closed":        {"state": "closed", "merged_at": nil},
	}
	const (
		judgedPass    = "the CI gate wrote|labels that day|PASS"
		judgedFail    = "#12 changed to free"
		notJudged     = "had not merged when the day ended, so no label write is judged|PASS"
		mergedUnknown = "the labels route answered 404, though the label writer, #11123, merged at 2026-12-01T00:00:00Z, before the day ended"
		closedUnknown = "the labels route answered 404, and the label writer's pull request, #11123, is closed unmerged"
		errorUnknown  = "Dispatch merge-window/labels: HTTP 502"
	)
	for _, tc := range []struct {
		route   int
		writer  string
		fixture string
		code    int
		message string
	}{
		{http.StatusOK, "merged before", "pass", 0, judgedPass},
		{http.StatusOK, "merged before", "label-missing", 1, judgedFail},
		{http.StatusOK, "merged after", "pass", 0, judgedPass},
		{http.StatusOK, "merged after", "label-missing", 1, judgedFail},
		{http.StatusOK, "open", "pass", 0, judgedPass},
		{http.StatusOK, "open", "label-missing", 1, judgedFail},
		{http.StatusOK, "closed", "pass", 0, judgedPass},
		{http.StatusOK, "closed", "label-missing", 1, judgedFail},
		{http.StatusNotFound, "merged before", "pass", 3, mergedUnknown},
		{http.StatusNotFound, "merged before", "label-missing", 3, mergedUnknown},
		{http.StatusNotFound, "merged after", "pass", 0, notJudged},
		{http.StatusNotFound, "merged after", "label-missing", 0, notJudged},
		{http.StatusNotFound, "open", "pass", 0, notJudged},
		{http.StatusNotFound, "open", "label-missing", 0, notJudged},
		{http.StatusNotFound, "closed", "pass", 3, closedUnknown},
		{http.StatusNotFound, "closed", "label-missing", 3, closedUnknown},
		{http.StatusBadGateway, "merged before", "pass", 3, errorUnknown},
		{http.StatusBadGateway, "merged before", "label-missing", 3, errorUnknown},
		{http.StatusBadGateway, "merged after", "pass", 3, errorUnknown},
		{http.StatusBadGateway, "merged after", "label-missing", 3, errorUnknown},
		{http.StatusBadGateway, "open", "pass", 3, errorUnknown},
		{http.StatusBadGateway, "open", "label-missing", 3, errorUnknown},
		{http.StatusBadGateway, "closed", "pass", 3, errorUnknown},
		{http.StatusBadGateway, "closed", "label-missing", 3, errorUnknown},
		{http.StatusNotFound, "unreadable", "pass", 3, "repos/cybermonklabs/legion/pulls/11123: HTTP 502|the labels route answered 404, and the label writer's pull request is unread"},
		{http.StatusOK, "unreadable", "label-missing", 1, judgedFail},
	} {
		t.Run(fmt.Sprintf("route %d, writer %s, %s", tc.route, tc.writer, tc.fixture), func(t *testing.T) {
			fixture := readFixture[map[string]any](t, "verdict-time", tc.fixture)
			fixture["label_writer"] = writers[tc.writer]
			shape := standInShape{refuse: map[string]int{}}
			if tc.route != http.StatusOK {
				shape.refuse["/api/v2/merge-window/labels"] = tc.route
			}
			if tc.writer == "unreadable" {
				shape.refuse[fmt.Sprintf("/repos/%s/pulls/%d", labelWriterRepo, labelWriterPull)] = http.StatusBadGateway
			}
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, shape, &byEnded)
			t.Setenv("DISPATCH_URL", server.URL)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
			if tc.fixture == "label-missing" {
				manifest.Events = slices.DeleteFunc(manifest.Events, func(e verdictManifestEvent) bool { return e.Kind == "unlabeled" })
			}
			code := run(ctx, []string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest)}, &stdout, &stderr)
			output := stdout.String() + stderr.String()
			for _, message := range strings.Split(tc.message, "|") {
				if code != tc.code || !strings.Contains(output, message) {
					t.Fatalf("exit=%d, want %d naming %q: %s", code, tc.code, message, output)
				}
			}
		})
	}
}

// TestVerdictTimeBounds holds each time bound of the check at its value and one step past it.
func TestVerdictTimeBounds(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	end := day.AddDate(0, 0, 1)
	opened, closed := day.Add(9*time.Hour), day.Add(17*time.Hour)
	pull := dayPull{CreatedAt: opened, ClosedAt: &closed, IssueEvents: []issueEvent{
		labelEvent("labeled", day.Add(10*time.Hour+4*time.Second), labelWriterAppID),
		labelEvent("unlabeled", day.Add(12*time.Hour+4*time.Second), labelWriterAppID+1),
	}}
	decided := day.Add(10*time.Hour + 4*time.Second + 600*time.Millisecond)
	unjournalled := (&verdictTimeRecord{}).placedLabels(&pull, nil, nil)
	journalled := (&verdictTimeRecord{LabelWrites: []labelWrite{
		{Action: "add", Outcome: "written", WrittenAt: decided.Add(-100 * time.Millisecond)},
		{Action: "remove", Outcome: "written", WrittenAt: day.Add(12*time.Hour + 4*time.Second)},
	}}).placedLabels(&pull, nil, nil)
	rank := sourceEvent{source: "dispatch", at: day.Add(14 * time.Hour)}
	write := sourceEvent{source: "dispatch", at: day.Add(16 * time.Hour), lag: workflowWriteLag}
	second := day.Add(18 * time.Hour)
	ms := func(n int) time.Time { return second.Add(time.Duration(n) * time.Millisecond) }
	own := func(kind string, decided time.Time) journalRow {
		return journalRow{Source: "github", Kind: kind, EventAt: second, DecidedAt: &decided}
	}
	written := func(action string, at time.Time) labelWrite {
		return labelWrite{Action: action, Outcome: "written", WrittenAt: at}
	}
	tamper := dayPull{IssueEvents: []issueEvent{labelEvent("labeled", second, labelWriterAppID), labelEvent("unlabeled", second, 0)}}
	tamperDecided := []journalRow{own("labeled", ms(700)), own("unlabeled", ms(700))}
	contradicted := (&verdictTimeRecord{LabelWrites: []labelWrite{written("add", ms(800))}}).placedLabels(&tamper, nil, tamperDecided)
	consistent := (&verdictTimeRecord{LabelWrites: []labelWrite{written("add", ms(600))}}).placedLabels(&tamper, nil, tamperDecided)
	other := labelEvent("unlabeled", second, 0)
	other.Label.Name = "review-needed"
	held := labelEvent("unlabeled", second, labelWriterAppID)
	unrelatedFirst := (&verdictTimeRecord{}).placedLabels(&dayPull{IssueEvents: []issueEvent{other, held}}, nil, []journalRow{own("unlabeled", ms(200))})
	heldFirst := (&verdictTimeRecord{}).placedLabels(&dayPull{IssueEvents: []issueEvent{held, other}}, nil, []journalRow{own("unlabeled", ms(200))})
	reversed := (&verdictTimeRecord{LabelWrites: []labelWrite{written("add", ms(800)), written("remove", ms(400))}}).placedLabels(
		&dayPull{IssueEvents: []issueEvent{labelEvent("labeled", second, labelWriterAppID), labelEvent("unlabeled", second, labelWriterAppID)}}, nil, nil)
	reversedLabeled, reversedKnown, _ := placeAt(reversed, ms(600)).labeled()
	beforePlaced := placeAt((&verdictTimeRecord{LabelWrites: []labelWrite{written("remove", ms(400))}}).placedLabels(
		&dayPull{IssueEvents: []issueEvent{labelEvent("labeled", second, labelWriterAppID), labelEvent("unlabeled", second, labelWriterAppID)}}, nil, nil), ms(600))
	skewed := func(skew time.Duration) placedLabel {
		row := own("unlabeled", ms(900))
		row.EventAt = second.Add(skew)
		return (&verdictTimeRecord{}).placedLabels(&dayPull{IssueEvents: []issueEvent{held}}, nil, []journalRow{row})[0]
	}
	nameless := labelEvent("unlabeled", second, 0)
	nameless.Label = nil
	afterRemoval := func(removal issueEvent) heldAt {
		return placeAt((&verdictTimeRecord{}).placedLabels(&dayPull{IssueEvents: []issueEvent{labelEvent("labeled", second, labelWriterAppID), removal}}, nil, nil), ms(1000))
	}
	_, namelessKnown, namelessAt := afterRemoval(nameless).labeled()
	otherLabeled, otherKnown, _ := afterRemoval(other).labeled()
	bothRemovals := (&verdictTimeRecord{}).placedLabels(&dayPull{IssueEvents: []issueEvent{other, held}}, nil,
		[]journalRow{own("unlabeled", ms(200)), own("unlabeled", ms(200))})
	overnight := labelEvent("unlabeled", day.Add(-500*time.Millisecond), labelWriterAppID)
	midnightDecided := day.Add(300 * time.Millisecond)
	midnightRow := journalRow{Source: "github", Kind: "unlabeled", EventAt: day, DecidedAt: &midnightDecided}
	previousDay := (&verdictTimeRecord{}).placedLabels(&dayPull{IssueEvents: []issueEvent{overnight}}, nil, []journalRow{midnightRow})
	tampered := day.Add(20 * time.Hour)
	tamperRead := tampered.Add(500 * time.Millisecond)
	repairWith := func(add issueEvent, writes ...labelWrite) result {
		var out result
		r := &verdictTimeRecord{LabelWrites: writes, Decisions: []journalRow{{Source: "github", Kind: "unlabeled", Number: 12, EventAt: tampered, DecidedAt: &tamperRead, Verdict: "held"}}}
		r.checkLabelWrites(day, end, map[int]*dayPull{12: {Number: 12, IssueEvents: []issueEvent{
			labelEvent("labeled", tampered.Add(-10*time.Second), labelWriterAppID), labelEvent("unlabeled", tampered, 0), add,
		}}}, nil, &out)
		return out
	}
	namedRepair := repairWith(labelEvent("labeled", tampered.Add(2*time.Second), labelWriterAppID))
	unnamedAdd := labelEvent("labeled", tampered.Add(2*time.Second), labelWriterAppID)
	unnamedAdd.Label = nil
	unnamedRepair := repairWith(unnamedAdd)
	sameSecondRepair := repairWith(labelEvent("labeled", tampered, labelWriterAppID),
		labelWrite{Number: 12, Action: "add", Outcome: "written", WrittenAt: tampered.Add(800 * time.Millisecond)})
	boundDecided, boundGapEnds := tampered.Add(5500*time.Millisecond), tampered.Add(15*time.Minute)
	boundedBy := func(add time.Duration, verdict string, until *time.Time, heads ...string) result {
		var out result
		heads = append(heads, "h1", "h1")
		(&verdictTimeRecord{Decisions: []journalRow{
			{Source: "github", Kind: "unlabeled", Number: 12, Head: heads[0], EventAt: tampered, DecidedAt: &tamperRead, Verdict: "held"},
			{Source: "dispatch", Kind: "rank", Number: 12, Head: heads[1], EventAt: tampered.Add(5 * time.Second), DecidedAt: &boundDecided, Verdict: verdict, PeerReadUntil: until},
		}}).checkLabelWrites(day, end, map[int]*dayPull{12: {Number: 12, Head: "h1", IssueEvents: []issueEvent{
			labelEvent("labeled", tampered.Add(-10*time.Second), labelWriterAppID), labelEvent("unlabeled", tampered, 0),
			labelEvent("labeled", tampered.Add(add), labelWriterAppID), labelEvent("unlabeled", tampered.Add(8*time.Second), labelWriterAppID),
		}}}, nil, &out)
		return out
	}
	names := func(out result, text string) bool {
		return slices.ContainsFunc(slices.Concat(out.failures, out.unknown), func(line string) bool { return strings.Contains(line, text) })
	}
	addBeforeFree, addInFreeSecond, addAfterFree := boundedBy(4*time.Second, "free", nil), boundedBy(5*time.Second, "free", nil), boundedBy(6*time.Second, "free", nil)
	addAfterGap, addAfterHeld := boundedBy(6*time.Second, "unread", &boundGapEnds), boundedBy(6*time.Second, "held", nil)
	addAfterHeadChange, addAfterUnreadHead := boundedBy(6*time.Second, "held", nil, "h1", "h2"), boundedBy(6*time.Second, "held", nil, "h1", "")
	addBeforeHeadChange := boundedBy(4*time.Second, "held", nil, "h1", "h2")
	removalOnly := repairWith(labelEvent("unlabeled", tampered.Add(2*time.Second), labelWriterAppID))
	gapOpened, gapEnds, nextDecided := day.Add(14*time.Hour+1100*time.Millisecond), day.Add(14*time.Hour+5*time.Minute), day.Add(14*time.Hour+5*time.Second)
	var gapScan result
	(&verdictTimeRecord{Decisions: []journalRow{
		{Source: "dispatch", Kind: "rank", Number: 12, EventAt: day.Add(14 * time.Hour), DecidedAt: &gapOpened, Verdict: "unread", PeerReadUntil: &gapEnds},
		{Source: "github", Kind: "labeled", Number: 12, EventAt: day.Add(14*time.Hour + 3*time.Second), DecidedAt: &nextDecided, Verdict: "unread", PeerReadUntil: &gapEnds},
	}}).checkLabelWrites(day, end, map[int]*dayPull{12: {Number: 12, IssueEvents: []issueEvent{
		labelEvent("labeled", day.Add(10*time.Hour), labelWriterAppID),
		labelEvent("unlabeled", day.Add(14*time.Hour+time.Second), labelWriterAppID),
		labelEvent("labeled", day.Add(14*time.Hour+3*time.Second), labelWriterAppID),
	}}}, nil, &gapScan)
	gapWrite := func(opened, until, write time.Time, later ...time.Time) result {
		var out result
		rows := []journalRow{{Source: "dispatch", Kind: "rank", Number: 12, EventAt: opened.Add(-time.Second), DecidedAt: &opened, Verdict: "unread", PeerReadUntil: &until}}
		for _, at := range later {
			at, ends := at, at.Add(15*time.Minute)
			rows = append(rows, journalRow{Source: "dispatch", Kind: "rank", Number: 12, EventAt: at.Add(-time.Second), DecidedAt: &at, Verdict: "unread", PeerReadUntil: &ends})
		}
		(&verdictTimeRecord{Decisions: rows}).checkLabelWrites(day, end, map[int]*dayPull{12: {Number: 12, IssueEvents: []issueEvent{
			labelEvent("labeled", day.Add(10*time.Hour), labelWriterAppID), labelEvent("unlabeled", write, labelWriterAppID),
		}}}, nil, &out)
		return out
	}
	deadline := day.Add(14*time.Hour + 5*time.Minute)
	atDeadline := gapWrite(gapOpened, deadline, deadline)
	inDeadlineSecond := gapWrite(gapOpened, deadline.Add(500*time.Millisecond), deadline)
	nightGap := end.Add(-8 * time.Second)
	afterNextDayDecision := gapWrite(nightGap, end.Add(5*time.Minute), end.Add(6*time.Second), end.Add(4*time.Second))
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
		{"a 95th percentile of 30s is within the bound", overLimit(30 * time.Second), false},
		{"a 95th percentile a nanosecond over 30s is over it", overLimit(30*time.Second + time.Nanosecond), true},
		{"an App label write in the decision's second with no journal entry cannot be ordered against it", unjournalled[0].side(decided) == 0, true},
		{"an App label write in the second before the decision is before it", unjournalled[0].side(decided.Add(time.Second)) < 0, true},
		{"a journal time is only an upper bound: it places no write after a time at or before it", journalled[0].side(decided.Add(-100*time.Millisecond)) == 0, true},
		{"a journalled App label write is before a time a nanosecond after its journal time", journalled[0].side(decided.Add(-100*time.Millisecond+time.Nanosecond)) < 0, true},
		{"another App's label write is not the label writer's, journal or not", journalled[1].app || !journalled[1].writtenBy.IsZero(), false},
		{"a rank row at its event's time is Dispatch's", timedByDispatch(rank, rank.at), true},
		{"a rank row a nanosecond later is not", timedByDispatch(rank, rank.at.Add(time.Nanosecond)), false},
		{"a workflow row 2s after its write is Dispatch's", timedByDispatch(write, write.at.Add(2*time.Second)), true},
		{"a workflow row a nanosecond past 2s is not", timedByDispatch(write, write.at.Add(2*time.Second+time.Nanosecond)), false},
		{"a workflow row an hour after its write is not", timedByDispatch(write, write.at.Add(time.Hour)), false},
		{"a workflow row before its write is not", timedByDispatch(write, write.at.Add(-time.Nanosecond)), false},
		{"an App label write that GitHub lists before a decision's own label event is before the decision, though journalled after it", contradicted[0].side(ms(700)) < 0, true},
		{"that journal time places the write after no earlier decision in its second", contradicted[0].side(ms(500)) == 0, true},
		{"a journal time puts its write before a later time and after no earlier one", consistent[0].side(ms(500)) == 0 && consistent[0].side(ms(650)) < 0, true},
		{"a decision's own label event, where GitHub first lists another label's event of its verb and second, puts no held-label event of that second before it", unrelatedFirst[0].side(ms(200)) == 0, true},
		{"where GitHub first lists the held label's event, the decision follows that event", heldFirst[0].side(ms(200)) < 0, true},
		{"an add journalled after a decision is not after it, and is before it where GitHub lists it before a write journalled before the decision", reversed[0].side(ms(600)) == 0 && placeAt(reversed, ms(600)).side(0) < 0, true},
		{"the later write's journal time still puts both before a decision after it", reversedKnown && !reversedLabeled, true},
		{"an unjournalled App write that GitHub lists before a write journalled before a decision is before the decision", beforePlaced.side(0) < 0, true},
		{"a decision's own label row timed 2s before GitHub's event, the timing join's slack, still follows that event", skewed(-2*time.Second).side(ms(900)) < 0, true},
		{"a row a nanosecond past that slack cannot be the event's, so it orders nothing in the event's second", skewed(-2*time.Second-time.Nanosecond).side(ms(900)) == 0, true},
		{"a row timed 2s after GitHub's event, the other edge of the slack, still follows that event", skewed(2*time.Second).side(ms(900)) < 0, true},
		{"a row a nanosecond past that edge orders nothing in the event's second", skewed(2*time.Second+time.Nanosecond).side(ms(900)) == 0, true},
		{"a removal GitHub lists with no label name after the held label's addition leaves the label unknown", !namelessKnown && namelessAt == 1, true},
		{"a removal of another named label leaves the held label on", otherKnown && otherLabeled, true},
		{"two removals in one decision take two of GitHub's events, so the held label's removal listed second is before it", bothRemovals[0].side(ms(200)) < 0, true},
		{"an event of the day before is a timing candidate too, so a row at midnight follows it", previousDay[0].side(midnightDecided) < 0, true},
		{"an App label event with no label name after a decision answers no needed write, so the decision reads UNKNOWN", len(unnamedRepair.unknown) == 1 && len(unnamedRepair.failures) == 0, true},
		{"the same App add of the held label answers it", len(namedRepair.unknown)+len(namedRepair.failures) == 0, true},
		{"an App add that GitHub lists after the tamper a decision follows, in that decision's second, meets it in each place: before the add the add follows it, after the add the label matches", len(sameSecondRepair.unknown)+len(sameSecondRepair.failures) == 0, true},
		{"an App add before the next decision that wants the label off meets the held decision", len(addBeforeFree.unknown)+len(addBeforeFree.failures) == 0, true},
		{"an App add in that decision's second may come after it, so the held decision reads UNKNOWN", len(addInFreeSecond.failures) == 0 && len(addInFreeSecond.unknown) == 1 && names(addInFreeSecond, "cannot tell whether App 5341240's merge-window:held labeled"), true},
		{"an App add after that decision does not meet the held decision", len(addAfterFree.unknown) == 0 && len(addAfterFree.failures) == 1 && names(addAfterFree, "follows it in its timeline before its free decision at"), true},
		{"a decision in a gap in another pull request's facts also closes the held decision's window", names(addAfterGap, "follows it in its timeline before its unread decision at"), true},
		{"a later held decision does not close it: one App add meets both", len(addAfterHeld.unknown)+len(addAfterHeld.failures) == 0, true},
		{"a decision on another head closes it: an App add after it does not meet the held decision", len(addAfterHeadChange.unknown) == 0 && len(addAfterHeadChange.failures) == 1 && names(addAfterHeadChange, "before its held decision at 2026-12-07T20:00:05.5Z on another head, h2"), true},
		{"an App add before that decision meets the held decision", len(addBeforeHeadChange.unknown)+len(addBeforeHeadChange.failures) == 0, true},
		{"a later decision whose head is not read may close it, so an add after it leaves the held decision UNKNOWN", len(addAfterUnreadHead.failures) == 0 && len(addAfterUnreadHead.unknown) == 1 && names(addAfterUnreadHead, "whose head is not read"), true},
		{"an App removal does not meet a held decision that needs the label added", len(removalOnly.unknown) == 0 && len(removalOnly.failures) == 1, true},
		{"in a gap, an App write GitHub puts after the decision fails though one in the decision's second cannot be ordered", len(gapScan.failures) == 1 && len(gapScan.unknown) == 0, true},
		{"a gap ends at its peer_read_until, so an App write at that instant is outside it", len(atDeadline.failures)+len(atDeadline.unknown) == 0, true},
		{"an App write in the second of a peer_read_until within it cannot be ordered against it", len(inDeadlineSecond.failures) == 0 && len(inDeadlineSecond.unknown) == 1, true},
		{"a decision of the next day ends a gap, so an App write after it is outside the gap", len(afterNextDayDecision.failures)+len(afterNextDayDecision.unknown) == 0, true},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, tc.got, tc.want)
		}
	}
}

func labelEvent(kind string, at time.Time, app int64) issueEvent {
	e := issueEvent{Event: kind, CreatedAt: at}
	e.Label = &struct {
		Name string `json:"name"`
	}{heldLabel}
	e.App = &struct {
		ID int64 `json:"id"`
	}{app}
	return e
}

func BenchmarkVerdictTimeLabelPlacement(b *testing.B) {
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	end := day.AddDate(0, 0, 1)
	for _, n := range []int{256, 1024, 4096} {
		pull := &dayPull{Number: 12}
		r := &verdictTimeRecord{}
		for i := range n {
			at := day.Add(time.Duration(i) * 5 * time.Second)
			kind, verdict := "labeled", "held"
			if i%2 == 1 {
				kind, verdict = "unlabeled", "free"
			}
			decided := at.Add(time.Second)
			pull.IssueEvents = append(pull.IssueEvents, labelEvent(kind, at, labelWriterAppID))
			r.Decisions = append(r.Decisions, journalRow{Source: "github", Kind: kind, Number: 12, EventAt: at, DecidedAt: &decided, Verdict: verdict})
		}
		b.Run(fmt.Sprintf("placement/%d", n), func(b *testing.B) {
			for b.Loop() {
				r.placedLabels(pull, nil, r.Decisions)
			}
		})
		b.Run(fmt.Sprintf("check/%d", n), func(b *testing.B) {
			for b.Loop() {
				var out result
				r.checkLabelWrites(day, end, map[int]*dayPull{12: pull}, nil, &out)
				if len(out.failures)+len(out.unknown) > 0 {
					b.Fatalf("a consistent day reads %v %v", out.failures, out.unknown)
				}
			}
		})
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

// TestVerdictTimeReadsUnknownWhereTheRecordCannotSay holds the check to UNKNOWN, not a verdict, on
// the pass fixture with one reading taken away: an issue's pull request that was not read, and a
// ruleset version that holds no state.
func TestVerdictTimeReadsUnknownWhereTheRecordCannotSay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, unknown string
		edit          func(*verdictTimeRecord)
	}{
		{"an issue's pull requests unread", "the pull requests of ACME-12 unread", func(r *verdictTimeRecord) { delete(r.IssuePulls, "ACME-12") }},
		{"a ruleset version with no state", "ruleset 12331919 version 1 holds no state", func(r *verdictTimeRecord) { r.Rulesets[0].Versions[0].State = nil }},
	} {
		r := readFixture[verdictTimeRecord](t, "verdict-time", "pass")
		if out := checkVerdictTime(&r, options{}); len(out.unknown) != 0 || len(out.failures) != 0 {
			t.Fatalf("the pass fixture reads %v, %v; want a pass", out.unknown, out.failures)
		}
		tc.edit(&r)
		if out := checkVerdictTime(&r, options{}); !slices.Contains(out.unknown, tc.unknown) || len(out.failures) != 0 {
			t.Errorf("%s: unknown %q, failures %q; want UNKNOWN naming %q and no failure", tc.name, out.unknown, out.failures, tc.unknown)
		}
	}
}

// TestVerdictTimeReadsGitHubBeforeDispatch holds the collector to reading every pull request's
// GitHub events before any Dispatch route. An App write that GitHub lists then came before the
// Dispatch read, so a decision still pending there decides after that write.
func TestVerdictTimeReadsGitHubBeforeDispatch(t *testing.T) {
	for _, pending := range []bool{true, false} {
		t.Run(fmt.Sprintf("pending=%t", pending), func(t *testing.T) {
			fixture := readFixture[map[string]any](t, "verdict-time", "label-closer-next-day")
			manifest := verdictSourceManifest{Repo: fixture["repo"].(string), Day: fixture["day"].(string)}
			data, err := json.Marshal(fixture["source_manifest"])
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &manifest.Events); err != nil {
				t.Fatal(err)
			}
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
						rows := []map[string]any{}
						for _, v := range fixture["decisions"].([]any) {
							if row := v.(map[string]any); row["kind"] == "group_ended" && row["number"] == float64(12) {
								rows = append(rows, map[string]any{"number": row["number"], "head": row["head"], "kind": row["kind"], "source": row["source"],
									"source_id": row["source_id"], "event_at": row["event_at"], "decided_at": nil, "verdict": ""})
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
			code := run(t.Context(), []string{"verdict-time", "--repo", manifest.Repo, "--day", manifest.Day, "--github-api", gateway.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest)}, &stdout, &stderr)
			want := 1
			if pending {
				want = 0
			}
			if code != want || done == 0 {
				t.Fatalf("exit %d after %d GitHub event reads, want %d: %s%s", code, done, want, &stdout, &stderr)
			}
		})
	}
}

// TestVerdictTimeReadsTheNextDaysLabelWrites runs the live command on a day whose App add after
// midnight is put before the next day's closing decision, in its second, only by the write that
// Dispatch journalled the next day.
func TestVerdictTimeReadsTheNextDaysLabelWrites(t *testing.T) {
	fixture := readFixture[map[string]any](t, "verdict-time", "label-closer-next-day-journalled-add")
	manifest := verdictSourceManifest{Repo: fixture["repo"].(string), Day: fixture["day"].(string)}
	data, err := json.Marshal(fixture["source_manifest"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &manifest.Events); err != nil {
		t.Fatal(err)
	}
	var byEnded atomic.Int64
	standIn := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
	defer standIn.Close()
	t.Setenv("DISPATCH_URL", standIn.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"verdict-time", "--repo", manifest.Repo, "--day", manifest.Day, "--github-api", standIn.URL,
		"--source-manifest", writeTestVerdictManifest(t, manifest)}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, want 0: %s%s", code, &stdout, &stderr)
	}
}

var (
	sweepStamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z`)
	sweepKey   = regexp.MustCompile(`^#(\d+)(?:'s \w+ decision| changed to \w+| stayed \w+| read unread| has a decision) at (` + sweepStamp.String() + `)`)
	sweepClose = regexp.MustCompile(`before its \w+ decision at (` + sweepStamp.String() + `)`)
)

func sweepShift(text string, by time.Duration) string {
	return sweepStamp.ReplaceAllStringFunc(text, func(s string) string {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return s
		}
		return t.Add(by).Format(time.RFC3339Nano)
	})
}

func sweepShiftJSON(v any, by time.Duration) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			v[k] = sweepShiftJSON(x, by)
		}
	case []any:
		for i, x := range v {
			v[i] = sweepShiftJSON(x, by)
		}
	case string:
		if sweepStamp.FindString(v) == v {
			return sweepShift(v, by)
		}
	}
	return v
}

func sweepLines(out result) map[string][]string {
	lines := map[string][]string{}
	for _, group := range []struct {
		mark  string
		lines []string
	}{{"FAIL ", out.failures}, {"UNKNOWN ", out.unknown}} {
		for _, line := range group.lines {
			key := "unattributed"
			if m := sweepKey.FindStringSubmatch(line); m != nil {
				key = "#" + m[1] + "@" + m[2]
			}
			lines[key] = append(lines[key], group.mark+line)
		}
	}
	for _, l := range lines {
		slices.Sort(l)
	}
	return lines
}

func sweepCheck(r verdictTimeRecord, day, end time.Time) map[string][]string {
	pulls, pushes := map[int]*dayPull{}, map[int][]repoActivity{}
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		pulls[p.Number], pushes[p.Number] = p, p.pushes(r.activityOf(*p))
	}
	var out result
	r.checkLabelWrites(day, end, pulls, pushes, &out)
	return sweepLines(out)
}

func sweepPlaces(r verdictTimeRecord, day, end, from, until time.Time, by time.Duration) map[string]string {
	pulls, pushes := map[int]*dayPull{}, map[int][]repoActivity{}
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		pulls[p.Number], pushes[p.Number] = p, p.pushes(r.activityOf(*p))
	}
	rows, own := r.readDecisions(day, end)
	labels, places := map[int][]placedLabel{}, map[string]string{}
	for _, row := range rows {
		if pulls[row.Number] == nil || !within(*row.DecidedAt, from, until) {
			continue
		}
		if _, ok := labels[row.Number]; !ok {
			labels[row.Number] = r.placedLabels(pulls[row.Number], pushes[row.Number], own[row.Number])
		}
		h := placeAt(labels[row.Number], *row.DecidedAt)
		places[fmt.Sprintf("#%d@%s", row.Number, row.DecidedAt.Add(-by).Format(time.RFC3339Nano))] = fmt.Sprintf("after %d and before %d of %d", h.lo, h.hi, len(h.labels))
	}
	return places
}

var sweepSkip []string

// TestVerdictTimeLabelCheckIgnoresWhereMidnightFalls shifts each recorded day so that a UTC
// midnight falls in each gap between two of its times, and judges each shifted day on what the
// collector reads for it: decisions and label writes of the day before, the day and the day after.
// Each decision read is held to its place among the label events, and each decision judged to its
// lines, as the label check gives them with every row read and no day bound. Where a time of the
// record falls at or past the read limit, a failure that names a read closer must stay, and any
// other line may also become UNKNOWN.
func TestVerdictTimeLabelCheckIgnoresWhereMidnightFalls(t *testing.T) {
	t.Parallel()
	names, err := filepath.Glob(filepath.Join("testdata", "verdict-time", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	shifts, compared := 0, 0
	for _, path := range names {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		if name == "source-manifest" || slices.Contains(sweepSkip, name) {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var record verdictTimeRecord
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		day, err := time.Parse(time.DateOnly, record.Day)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reference := sweepCheck(record, day.AddDate(-1, 0, 0), day.AddDate(1, 0, 0))
		placed := sweepPlaces(record, day.AddDate(-1, 0, 0), day.AddDate(1, 0, 0), day.AddDate(-1, 0, 0), day.AddDate(1, 0, 0), 0)
		var times []time.Time
		for _, s := range sweepStamp.FindAllString(string(data), -1) {
			if at, err := time.Parse(time.RFC3339Nano, s); err == nil {
				times = append(times, at)
			}
		}
		slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
		times = slices.CompactFunc(times, func(a, b time.Time) bool { return a.Equal(b) })
		failed := 0
		for i := 1; i < len(times) && failed < 3; i++ {
			second := times[i].Truncate(time.Second)
			if !second.After(times[i-1]) {
				continue
			}
			by := day.AddDate(0, 0, 1).Sub(second)
			var raw any
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatal(err)
			}
			moved, err := json.Marshal(sweepShiftJSON(raw, by))
			if err != nil {
				t.Fatal(err)
			}
			var shifted verdictTimeRecord
			if err := json.Unmarshal(moved, &shifted); err != nil {
				t.Fatal(err)
			}
			shifts++
			days := map[time.Time]bool{}
			for _, row := range shifted.Decisions {
				days[row.EventAt.Truncate(24*time.Hour)] = true
			}
			for k := range days {
				limit := k.AddDate(0, 0, 2)
				bites := times[len(times)-1].Add(by).Compare(limit) >= 0
				view := shifted
				view.Decisions, view.LabelWrites = nil, []labelWrite{}
				for _, row := range shifted.Decisions {
					if within(row.EventAt, k.AddDate(0, 0, -1), limit) {
						view.Decisions = append(view.Decisions, row)
					}
				}
				for _, w := range shifted.LabelWrites {
					if within(w.WrittenAt, k.AddDate(0, 0, -1), limit) {
						view.LabelWrites = append(view.LabelWrites, w)
					}
				}
				got := sweepCheck(view, k, k.AddDate(0, 0, 1))
				for key, place := range sweepPlaces(view, k, k.AddDate(0, 0, 1), k, limit, by) {
					compared++
					if place != placed[key] {
						failed++
						t.Errorf("%s shifted by %s, read on %s: %s is placed %s; with every row read, %s", name, by, k.Format(time.DateOnly), key, place, placed[key])
					}
				}
				read := func(line string) bool {
					m := sweepClose.FindStringSubmatch(line)
					return m == nil || slices.ContainsFunc(view.Decisions, func(row journalRow) bool {
						return row.DecidedAt != nil && row.DecidedAt.Format(time.RFC3339Nano) == m[1]
					})
				}
				judged := map[string]bool{}
				for _, row := range view.Decisions {
					if row.Verdict != "" && row.DecidedAt != nil && within(row.EventAt, k, k.AddDate(0, 0, 1)) {
						judged[fmt.Sprintf("#%d@%s", row.Number, row.DecidedAt.Format(time.RFC3339Nano))] = true
					}
				}
				for key := range got {
					judged[key] = true
				}
				for key := range judged {
					compared++
					var want []string
					for _, line := range reference[sweepShift(key, -by)] {
						want = append(want, sweepShift(line, by))
					}
					slices.Sort(want)
					have := got[key]
					ok := slices.Equal(have, want)
					switch {
					case ok || !bites:
					case len(want) == 1 && strings.HasPrefix(want[0], "FAIL "):
						ok = !read(want[0]) && len(have) == 1
					default:
						ok = !slices.ContainsFunc(have, func(line string) bool { return !strings.HasPrefix(line, "UNKNOWN ") })
					}
					if !ok {
						failed++
						t.Errorf("%s shifted by %s, judged on %s: %s reads %q; with every row read it reads %q", name, by, k.Format(time.DateOnly), key, have, want)
					}
				}
			}
		}
	}
	if shifts == 0 || compared == 0 {
		t.Fatalf("the sweep made %d shifts and %d comparisons", shifts, compared)
	}
	t.Logf("%d shifts, %d comparisons", shifts, compared)
}
