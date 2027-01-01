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
	names := verdictFixtureNames(t)
	baseline := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
	if len(names) < 65 {
		t.Fatalf("read %d verdict-time recordings, want at least 65", len(names))
	}
	var exits [4]int
	var checked, precisionLoss int
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			data := verdictFixtureData(t, name)
			var record verdictTimeRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			count, loss := compareLabelReference(t, name, record, checkerLabelDecisions(record, true))
			checked, precisionLoss = checked+count, precisionLoss+loss
			want := referenceVerdictTimeExit(record, baseline.Events)
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			got := run(t.Context(), []string{"verdict-time", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{name: name, code: want}, got, stdout.String()+stderr.String())
			exits[want]++
			t.Logf("reference exit %d; %s", want, strings.TrimSpace(stdout.String()))
		})
	}
	if checked == 0 || exits[1] == 0 || exits[3] == 0 {
		t.Fatalf("insufficient replay population: %d decisions, exit counts %v", checked, exits)
	}
	if precisionLoss != 0 {
		t.Fatalf("the checker lost %d definite fixture results", precisionLoss)
	}
	t.Logf("%d recordings, %d decisions, %d precision losses, exits %v", len(names), checked, precisionLoss, exits)
}

func withoutVerdictLabelWriter(record verdictTimeRecord) verdictTimeRecord {
	record.LabelWrites = nil
	record.LabelsAbsent = true
	record.LabelWriter = &labelWriter{State: "open"}
	return record
}

func verdictRecordWithLabelCoverage(t *testing.T, name string) verdictTimeRecord {
	t.Helper()
	fixture, manifest := verdictLabelWriterDay(t, name)
	fixture["source_manifest"] = manifest.Events
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var record verdictTimeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return withoutVerdictLabelWriter(record)
}

func TestVerdictTimeReplayDay(t *testing.T) {
	t.Parallel()
	fixture := verdictRecordWithLabelCoverage(t, "pass")
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(record, data, 0o600); err != nil {
		t.Fatal(err)
	}
	code, output := runVerdict(t, "--from-file", record, "--day", "2026-12-08")
	t.Logf("exit %d: %s", code, output)
	wantVerdict(t, "conflicting day", code, output, 3, "UNKNOWN: --day", "2026-12-08", "2026-12-07")
	code, output = runVerdict(t, "--from-file", record, "--day", "2026-12-07")
	wantVerdict(t, "recorded day", code, output, 0, "PASS: verdict-time")
}

func TestVerdictTimeReplayLabelsFrom(t *testing.T) {
	t.Parallel()
	fixture := verdictRecordWithLabelCoverage(t, "pass")
	fixture.LabelsFrom = "2026-12-08T00:00:00Z"
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(record, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, value string
		code        int
		want        string
	}{
		{"same spelling", "2026-12-08T00:00:00Z", 0, "PASS: verdict-time"},
		{"same instant", "2026-12-08T01:00:00+01:00", 0, "PASS: verdict-time"},
		{"different instant", "2026-12-08T01:00:01+01:00", 3, `UNKNOWN: --labels-from="2026-12-08T01:00:01+01:00" differs from recorded "2026-12-08T00:00:00Z"`},
		{"explicitly empty against recorded cutoff", "", 3, `UNKNOWN: --labels-from="" differs from recorded "2026-12-08T00:00:00Z"`},
		{"malformed time", "not-a-time", 2, "--labels-from"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, output := runVerdict(t, "--from-file", record, "--labels-from", tc.value)
			t.Logf("exit %d: %s", code, output)
			if tc.code == 2 {
				checkReplayUsage(t, tc.want, code, output)
				return
			}
			wantVerdict(t, tc.name, code, output, tc.code, tc.want)
		})
	}
}

func TestVerdictTimeReplayWithoutLabelsFrom(t *testing.T) {
	t.Parallel()
	fixture := verdictRecordWithLabelCoverage(t, "pass")
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(record, data, 0o600); err != nil {
		t.Fatal(err)
	}
	code, output := runVerdict(t, "--from-file", record)
	wantVerdict(t, "omitted cutoff", code, output, 0, "PASS: verdict-time")
	code, output = runVerdict(t, "--from-file", record, "--labels-from=")
	t.Logf("exit %d: %s", code, output)
	wantVerdict(t, "explicitly unset cutoff", code, output, 0, "PASS: verdict-time")
}

func TestVerdictTimeReplayInvalidSelectors(t *testing.T) {
	t.Parallel()
	fixture := verdictRecordWithLabelCoverage(t, "pass")
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "record.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--day=", "--branch=", "--merge-bot-app-id=0"} {
		t.Run(arg, func(t *testing.T) {
			name, _, _ := strings.Cut(arg, "=")
			code, text := runVerdict(t, "--from-file", path, arg)
			checkReplayUsage(t, name, code, text)
		})
	}
}

func addFreeToUnreadLabelEvidence(fixture map[string]any, manifest *verdictSourceManifest) {
	pull := fixture["pull_requests"].([]any)[1].(map[string]any)
	events := []any{
		map[string]any{"id": 6099, "event": "labeled", "created_at": "2026-12-07T09:00:00Z",
			"label": map[string]any{"name": "merge-window:held"}, "performed_via_github_app": map[string]any{"id": fixture["merge_bot_app_id"]}},
		map[string]any{"id": 6100, "event": "unlabeled", "created_at": "2026-12-07T09:00:10Z",
			"label": map[string]any{"name": "merge-window:held"}, "performed_via_github_app": map[string]any{"id": fixture["merge_bot_app_id"]}},
	}
	pull["issue_events"] = append(events, pull["issue_events"].([]any)...)
	for _, raw := range fixture["decisions"].([]any) {
		row := raw.(map[string]any)
		if row["number"] != float64(13) {
			continue
		}
		switch row["kind"] {
		case "push":
			row["decided_at"] = "2026-12-07T09:00:16Z"
		case "ready_for_review":
			row["peer_read_until"] = "2026-12-07T09:30:12Z"
		}
	}
	fixture["decisions"] = append(fixture["decisions"].([]any),
		map[string]any{"number": 13, "head": "h13a", "kind": "labeled", "source": "github",
			"event_at": "2026-12-07T09:00:00Z", "decided_at": "2026-12-07T09:00:05Z", "verdict": "held"},
		map[string]any{"number": 13, "head": "h13a", "kind": "unlabeled", "source": "github",
			"event_at": "2026-12-07T09:00:10Z", "decided_at": "2026-12-07T09:00:18Z", "verdict": "free"})
	manifest.Events = append(manifest.Events,
		verdictManifestEvent{Source: "github", Kind: "labeled", Number: 13, Head: "h13a", At: verdictDayAt("09:00")},
		verdictManifestEvent{Source: "github", Kind: "unlabeled", Number: 13, Head: "h13a", At: verdictDayAt("09:00").Add(10 * time.Second)},
		verdictManifestEvent{Source: "github", Kind: "ready_for_review", Number: 13, Head: "h13a", At: verdictDayAt("09:30")})
}

func TestVerdictTimeSourceControls(t *testing.T) {
	t.Parallel()
	// coverage says the control's fixture carries the day's own GitHub label events and their
	// manifest entries, so the day's label decisions are judged. A fixture without them, such
	// as one whose day holds no event at all or whose issue events are unreadable, cannot have
	// coverage, and the label side of its answer is UNKNOWN whatever the control shows.
	for _, tc := range []struct {
		fixtureCase
		coverage bool
	}{
		{fixtureCase{"pass", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"}, true},
		{fixtureCase{"free-to-unread", 0, "label decisions on 2026-12-07: 19 met, 0 missed, 0 unknown"}, true},
		{fixtureCase{"p95-31s", 1, "95th percentile decision time 31s"}, false},
		{fixtureCase{"no-event", 3, "no event on 2026-12-07"}, false},
		{fixtureCase{"undecided", 1, "no decision for github approved of #12"}, false},
		{fixtureCase{"missing-row", 1, "no journal row for github push of #12"}, false},
		{fixtureCase{"missing-retarget", 1, "no journal row for github base_ref_changed of #12"}, false},
		{fixtureCase{"missing-overnight-group", 1, "no journal row for dispatch group_ended of #12"}, false},
		{fixtureCase{"rank-on-github-clock", 1, "dispatch rank row of #12"}, false},
		{fixtureCase{"unreadable-source", 3, "issue events of #12"}, false},
		{fixtureCase{"fork-push-missing", 1, "no journal row for github push of #14 at h14b (2026-12-07T13:00:00Z)"}, false},
		{fixtureCase{"missing-changes-requested", 1, "no journal row for github changes_requested of #14"}, false},
		{fixtureCase{"missing-plan-write", 1, "no journal row for dispatch result of #12 at h12b (2026-12-07T16:45:00.5Z)"}, false},
		{fixtureCase{"missing-step-write", 1, "no journal row for dispatch result of #12 at h12b (2026-12-07T15:30:00.25Z)"}, false},
		{fixtureCase{"plan-write-decided", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"}, true},
		{fixtureCase{"workflow-route-unreadable", 3, "workflow changes unread"}, false},
		{fixtureCase{"workflow-clock-gap", 0, ""}, true},
		{fixtureCase{"workflow-result-on-github-clock", 1, "dispatch result row of #12"}, false},
		{fixtureCase{"queue-move-no-row", 0, "events on 2026-12-07: 11 from GitHub, 7 from Dispatch"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := withoutVerdictLabelWriter(readFixture[verdictTimeRecord](t, "verdict-time", tc.name))
			if tc.coverage {
				record = verdictRecordWithLabelCoverage(t, tc.name)
			}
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
			checkResult(t, tc.fixtureCase, got, stdout.String()+stderr.String())
		})
	}
}

func TestVerdictTimeTakesABranchsCreationAndDeletionInEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for format, digits := range map[string]int{"sha1": 40, "sha256": 64} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			record := verdictRecordWithLabelCoverage(t, "pass")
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
			// The copy times the creation's push and decides no label fact.
			pushed.Verdict, pushed.Changed = "", false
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
	r := verdictRecordWithLabelCoverage(t, "pass")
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
			fixture, manifest := verdictLabelWriterDay(t, "pass")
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
			sourceRecord := withoutVerdictLabelWriter(r)
			got := checkVerdictTime(&sourceRecord, options{})
			want := fmt.Sprintf("no journal row for %s %s of #9101 at history-head (2026-12-07T13:00:00Z)", tc.source, tc.kind)
			if len(got.unknown) != 0 || !slices.Contains(got.failures, want) {
				t.Fatalf("collector lost the event: want %q, failures %v and unknown %v", want, got.failures, got.unknown)
			}
		})
	}
}

func TestVerdictTimeManifestAcceptsMainPush(t *testing.T) {
	r := verdictRecordWithLabelCoverage(t, "pass")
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

// verdictFixtureTarget is the branch, App and labels-route start a recorded fixture was read
// under. A fixture that names no labels_from gives the end of the fixtures' day, so a stand-in
// that refuses the labels route reads as a Dispatch that began to serve label writes after the
// day: the case each fixture was written for.
func verdictFixtureTarget(fixture map[string]any) verdictTimeTarget {
	branch, _ := fixture["branch"].(string)
	app, _ := fixture["merge_bot_app_id"].(float64)
	from, ok := fixture["labels_from"].(string)
	if !ok {
		from = verdictFixtureLabelsFrom
	}
	return verdictTimeTarget{Branch: branch, MergeBotAppID: int64(app), LabelsFrom: from}
}

// verdictFixtureLabelsFrom is the end of the day the verdict-time fixtures record.
const verdictFixtureLabelsFrom = "2026-12-08T00:00:00Z"

// verdictFixtureFlags gives a live run of a recorded fixture the settings it was read under.
func verdictFixtureFlags(fixture map[string]any) []string {
	target := verdictFixtureTarget(fixture)
	flags := []string{"--branch", target.Branch, "--merge-bot-app-id", strconv.FormatInt(target.MergeBotAppID, 10)}
	if target.LabelsFrom != "" {
		flags = append(flags, "--labels-from", target.LabelsFrom)
	}
	return flags
}

type standInShape struct {
	failSecondPage    bool
	eventsWithoutList bool
	pagedEvents       bool
	refuse            map[string]int
	noUpdatedAt       bool
}

func (shape standInShape) withoutLabelJournal() standInShape {
	if shape.refuse == nil {
		shape.refuse = make(map[string]int)
	}
	if _, specified := shape.refuse["/api/v2/merge-window/labels"]; !specified {
		shape.refuse["/api/v2/merge-window/labels"] = http.StatusNotFound
	}
	return shape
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

func TestVerdictTimeLiveWithoutIndependentCaptureIsUnknown(t *testing.T) {
	fixture := readFixture[map[string]any](t, "verdict-time", "pass")
	var byEnded atomic.Int64
	server := verdictTimeStandIn(t, fixture, standInShape{}, &byEnded)
	t.Setenv("DISPATCH_URL", server.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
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
			fixture, manifest := verdictLabelWriterDay(t, "pass")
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
			server := verdictTimeStandIn(t, fixture, (standInShape{}).withoutLabelJournal(), &byEnded)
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
			fixture, manifest := verdictLabelWriterDay(t, tc.fixture)
			if tc.edit != nil {
				tc.edit(fixture)
			}
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, tc.shape.withoutLabelJournal(), &byEnded)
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

func TestVerdictTimeLiveWithLabelWriterAndCompleteManifest(t *testing.T) {
	fixture, manifest := verdictLabelWriterDay(t, "pass")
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
		if code != 0 || !strings.Contains(stdout.String(), identity) ||
			!strings.Contains(stdout.String(), "label decisions on 2026-12-07: 16 met, 0 missed, 0 unknown") {
			t.Fatalf("verdict-time exit %d: %s%s", code, &stdout, &stderr)
		}
	}
}

// TestVerdictTimeLabelDecisionTable exercises the labels route, whether the App wrote the held
// label on the day's pull requests, and the operator's --labels-from setting.
func TestVerdictTimeLabelDecisionTable(t *testing.T) {
	const (
		judgedUnknown = "label decisions|a decision missing from the journal"
		judgedFail    = "#12 changed to free"
		notJudged     = "serves label writes only from 2026-12-08T00:00:00Z, after 2026-12-07 ended, so no label write is judged|PASS"
		notJudgedFail = "the label-write journal was not read, so its write rows are not judged"
		notKnown      = "whether this Dispatch served label writes on 2026-12-07 is not known: --labels-from says from when it does"
		served        = "though this Dispatch serves label writes from 2026-12-06T00:00:00Z, before 2026-12-07 ended"
		errorUnknown  = "Dispatch merge-window/labels: HTTP 502"
	)
	for _, tc := range []struct {
		route      int
		person     bool
		fixture    string
		labelsFrom string
		code       int
		message    string
	}{
		{route: http.StatusOK, fixture: "pass", code: 3, message: judgedUnknown},
		{route: http.StatusOK, fixture: "label-missing", code: 1, message: judgedFail},
		{route: http.StatusNotFound, fixture: "pass", labelsFrom: "none", code: 3, message: "the labels route answered 404, though App %d wrote merge-window:held on #12"},
		// With a journal start after the day, the App's own held-label write says nothing: it
		// writes the label whether or not a journal records the write.
		{route: http.StatusNotFound, fixture: "pass", code: 0, message: notJudged},
		{route: http.StatusNotFound, fixture: "label-missing", labelsFrom: "none", code: 3, message: "the labels route answered 404, though App %d wrote merge-window:held on #12"},
		{route: http.StatusNotFound, fixture: "label-missing", labelsFrom: "2026-12-06T00:00:00Z", code: 3, message: served},
		// The human writes leave no App event to rule out a reversal before the decision.
		{route: http.StatusNotFound, person: true, fixture: "pass", code: 3, message: "the labels route answered 404|S1: a person could have reversed a label-only change before the decision"},
		// No journal served the day, so no write row is judged, but the day's decisions are
		// still judged from GitHub: a verdict that changed with no label change there fails.
		{route: http.StatusNotFound, fixture: "label-missing", code: 1, message: notJudgedFail + "|" + judgedFail},
		{route: http.StatusNotFound, person: true, fixture: "label-missing", code: 1, message: notJudgedFail + "|" + judgedFail},
		{route: http.StatusNotFound, person: true, fixture: "pass", labelsFrom: "none", code: 3, message: "the labels route answered 404|" + notKnown},
		{route: http.StatusNotFound, person: true, fixture: "pass", labelsFrom: "2026-12-06T00:00:00Z", code: 3, message: "the labels route answered 404|" + served},
		{route: http.StatusBadGateway, fixture: "pass", code: 3, message: errorUnknown},
		{route: http.StatusBadGateway, fixture: "label-missing", code: 3, message: errorUnknown},
		{route: http.StatusBadGateway, person: true, fixture: "pass", code: 3, message: errorUnknown},
		{route: http.StatusBadGateway, person: true, fixture: "label-missing", code: 3, message: errorUnknown},
	} {
		t.Run(fmt.Sprintf("route %d, held label by a person %t, %s, labels from %q", tc.route, tc.person, tc.fixture, tc.labelsFrom), func(t *testing.T) {
			fixture := readFixture[map[string]any](t, "verdict-time", tc.fixture)
			manifest := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
			if tc.route == http.StatusNotFound && tc.fixture == "pass" && tc.labelsFrom == "" {
				fixture, manifest = verdictLabelWriterDay(t, "pass")
			}
			if tc.person {
				heldLabelByPerson(fixture)
			}
			switch tc.labelsFrom {
			case "":
			case "none":
				fixture["labels_from"] = ""
			default:
				fixture["labels_from"] = tc.labelsFrom
			}
			shape := standInShape{refuse: map[string]int{}}
			if tc.route != http.StatusOK {
				shape.refuse["/api/v2/merge-window/labels"] = tc.route
			}
			if tc.fixture == "label-missing" {
				addVerdictLabelMissCloser(fixture, &manifest)
			}
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, shape, &byEnded)
			t.Setenv("DISPATCH_URL", server.URL)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, append([]string{"verdict-time", "--repo", "acme/widgets", "--day", "2026-12-07", "--github-api", server.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest)}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
			output := stdout.String() + stderr.String()
			message := tc.message
			if strings.Contains(message, "%d") {
				message = fmt.Sprintf(message, verdictFixtureTarget(fixture).MergeBotAppID)
			}
			for _, message := range strings.Split(message, "|") {
				if code != tc.code || !strings.Contains(output, message) {
					t.Fatalf("exit=%d, want %d naming %q: %s", code, tc.code, message, output)
				}
			}
		})
	}
}

func addVerdictLabelMissCloser(fixture map[string]any, manifest *verdictSourceManifest) {
	manifest.Events = slices.DeleteFunc(manifest.Events, func(e verdictManifestEvent) bool { return e.Number == 12 && e.Kind == "unlabeled" })
	pull := fixture["pull_requests"].([]any)[0].(map[string]any)
	pull["issue_events"] = append(pull["issue_events"].([]any), map[string]any{
		"id": 6007, "event": "ready_for_review", "created_at": "2026-12-07T18:00:00Z",
	})
	fixture["decisions"] = append(fixture["decisions"].([]any), map[string]any{
		"number": 12, "head": "h12b", "kind": "ready_for_review", "source": "github", "source_id": "",
		"event_at": "2026-12-07T18:00:00Z", "decided_at": "2026-12-07T18:00:02Z", "verdict": "held", "changed": true,
	})
	manifest.Events = append(manifest.Events, verdictManifestEvent{
		Source: "github", Kind: "ready_for_review", Number: 12, Head: "h12b", At: verdictDayAt("18:00"),
	})
}

func TestVerdictTimeLabelsRouteAbsentNeedsCoverage(t *testing.T) {
	for _, tc := range []struct {
		fixture, verdict string
		exit             int
	}{
		{"pass", "PASS: verdict-time", 0},
		{"label-missing", "FAIL: #12 changed to free", 1},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			fixture, manifest := verdictLabelWriterDay(t, tc.fixture)
			if tc.fixture == "label-missing" {
				addVerdictLabelMissCloser(fixture, &manifest)
			}
			var byEnded atomic.Int64
			server := verdictTimeStandIn(t, fixture, standInShape{refuse: map[string]int{"/api/v2/merge-window/labels": http.StatusNotFound}}, &byEnded)
			t.Setenv("DISPATCH_URL", server.URL)
			record := filepath.Join(t.TempDir(), "record.json")
			code, output := runVerdict(t, append([]string{"--repo", manifest.Repo, "--day", manifest.Day, "--github-api", server.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest), "--record", record}, verdictFixtureFlags(fixture)...)...)
			// Older recordings can hold the GitHub timeline without an independent capture of it.
			withoutCoverage := editRecord(t, record, func(r map[string]any) {
				delete(r, "source_manifest")
				delete(r, "source_manifest_path")
				delete(r, "source_manifest_sha256")
			})
			unknown, missingOutput := runVerdict(t, "--from-file", withoutCoverage)
			wantVerdict(t, "replay without coverage", unknown, missingOutput, 3, "the labels route answered 404",
				"UNKNOWN: #12's", "the independent source manifest and GitHub timeline do not establish label coverage")
			t.Logf("without coverage (exit %d)\n%s", unknown, strings.TrimSpace(missingOutput))
			wantVerdict(t, "live with coverage", code, output, tc.exit, "the labels route answered 404", tc.verdict)
			replay, coveredOutput := runVerdict(t, "--from-file", record)
			wantVerdict(t, "replay with coverage", replay, coveredOutput, tc.exit, "the labels route answered 404", tc.verdict)
			t.Logf("with coverage (exit %d)\n%s", replay, strings.TrimSpace(coveredOutput))
		})
	}
}

func TestVerdictTimeBounds(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	end := day.AddDate(0, 0, 1)
	opened, closed := day.Add(9*time.Hour), day.Add(17*time.Hour)
	pull := dayPull{CreatedAt: opened, ClosedAt: &closed}
	rank := sourceEvent{source: "dispatch", at: day.Add(14 * time.Hour)}
	write := sourceEvent{source: "dispatch", at: day.Add(16 * time.Hour), lag: workflowWriteLag}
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
		{"a rank row at its event's time is Dispatch's", timedByDispatch(rank, rank.at), true},
		{"a rank row a nanosecond later is not", timedByDispatch(rank, rank.at.Add(time.Nanosecond)), false},
		{"a workflow row 2s after its write is Dispatch's", timedByDispatch(write, write.at.Add(2*time.Second)), true},
		{"a workflow row a nanosecond past 2s is not", timedByDispatch(write, write.at.Add(2*time.Second+time.Nanosecond)), false},
		{"a workflow row an hour after its write is not", timedByDispatch(write, write.at.Add(time.Hour)), false},
		{"a workflow row before its write is not", timedByDispatch(write, write.at.Add(-time.Nanosecond)), false},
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
		pull := &dayPull{Number: 12, CreatedAt: day}
		r := &verdictTimeRecord{verdictTimeTarget: verdictTimeTarget{Branch: verdictWidgets.branch, MergeBotAppID: verdictWidgets.app}}
		for i := range n {
			at := day.Add(time.Duration(i) * 5 * time.Second)
			kind, verdict := "labeled", "held"
			if i%2 == 1 {
				kind, verdict = "unlabeled", "free"
			}
			decided := at.Add(time.Second)
			change := labelEvent(kind, at, r.MergeBotAppID)
			change.ID = int64(i + 1)
			pull.IssueEvents = append(pull.IssueEvents, change)
			r.SourceManifest = append(r.SourceManifest, verdictManifestEvent{Number: 12, Source: "github", Kind: kind, At: at})
			r.Decisions = append(r.Decisions, journalRow{Source: "github", Kind: kind, Number: 12, EventAt: at, DecidedAt: &decided, Verdict: verdict})
		}
		b.Run(fmt.Sprintf("placement/%d", n), func(b *testing.B) {
			for b.Loop() {
				labelTimeline(pull, day, end, manifestLabelPopulation(r.SourceManifest)[12], r.MergeBotAppID)
			}
		})
		b.Run(fmt.Sprintf("check/%d", n), func(b *testing.B) {
			for b.Loop() {
				var out result
				r.checkLabelWrites(day, end, map[int]*dayPull{12: pull}, nil, &out, true)
				if len(out.summary) == 0 {
					b.Fatal("the benchmark did not judge the supplied decision rows")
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
		r := verdictRecordWithLabelCoverage(t, "pass")
		if out := checkVerdictTime(&r, options{}); len(out.unknown) != 0 || len(out.failures) != 0 {
			t.Fatalf("the pass fixture reads %v, %v; want a pass", out.unknown, out.failures)
		}
		tc.edit(&r)
		if out := checkVerdictTime(&r, options{}); !slices.Contains(out.unknown, tc.unknown) || len(out.failures) != 0 {
			t.Errorf("%s: unknown %q, failures %q; want UNKNOWN naming %q and no failure", tc.name, out.unknown, out.failures, tc.unknown)
		}
	}
}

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
			code := run(t.Context(), append([]string{"verdict-time", "--repo", manifest.Repo, "--day", manifest.Day, "--github-api", gateway.URL,
				"--source-manifest", writeTestVerdictManifest(t, manifest)}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
			want := 3
			if code != want || done == 0 {
				t.Fatalf("exit %d after %d GitHub event reads, want %d: %s%s", code, done, want, &stdout, &stderr)
			}
		})
	}
}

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
	recordPath := filepath.Join(t.TempDir(), "record.json")
	code := run(t.Context(), append([]string{"verdict-time", "--repo", manifest.Repo, "--day", manifest.Day, "--github-api", standIn.URL,
		"--source-manifest", writeTestVerdictManifest(t, manifest), "--record", recordPath}, verdictFixtureFlags(fixture)...), &stdout, &stderr)
	if code != 3 {
		t.Fatalf("exit %d, want UNKNOWN: %s%s", code, &stdout, &stderr)
	}
	data, err = os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record verdictTimeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(record.LabelWrites, func(w labelWrite) bool {
		return w.Number == 12 && w.Action == "add" && w.WrittenAt.Format(time.DateOnly) == "2026-12-08"
	}) {
		t.Fatalf("missing the next day's add attempt: %v", record.LabelWrites)
	}
}

var sweepStamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z`)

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

func TestVerdictTimeLabelCheckIgnoresWhereMidnightFalls(t *testing.T) {
	t.Parallel()
	shifts, compared, preserved := 0, 0, 0
	for _, name := range verdictFixtureNames(t) {
		data := verdictFixtureData(t, name)
		var record verdictTimeRecord
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		midnight, err := time.Parse(time.DateOnly, record.Day)
		if err != nil {
			t.Fatal(err)
		}
		baseline := checkerLabelDecisions(record, true)
		var times []time.Time
		for _, stamp := range sweepStamp.FindAllString(string(data), -1) {
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatal(err)
			}
			times = append(times, at)
		}
		slices.SortFunc(times, time.Time.Compare)
		times = slices.CompactFunc(times, time.Time.Equal)
		for i := 1; i < len(times); i++ {
			second := times[i].Truncate(time.Second)
			if !second.After(times[i-1]) {
				continue
			}
			by := midnight.AddDate(0, 0, 1).Sub(second)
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
				days[row.EventAt.UTC().Truncate(24*time.Hour)] = true
			}
			for day := range days {
				if day.IsZero() {
					continue
				}
				view := shifted
				view.Day = day.Format(time.DateOnly)
				if shifted.SourceManifest != nil {
					view.SourceManifest = slices.DeleteFunc(slices.Clone(shifted.SourceManifest), func(source verdictManifestEvent) bool {
						return !within(source.At, day, day.AddDate(0, 0, 1))
					})
				}
				view.Decisions, view.LabelWrites = nil, nil
				begin, limit := day.AddDate(0, 0, -1), day.AddDate(0, 0, 2)
				for _, row := range shifted.Decisions {
					if within(row.EventAt, begin, limit) {
						view.Decisions = append(view.Decisions, row)
					}
				}
				for _, write := range shifted.LabelWrites {
					if within(write.WrittenAt, begin, limit) {
						view.LabelWrites = append(view.LabelWrites, write)
					}
				}
				answers := checkerLabelDecisions(view, true)
				cases, loss := compareLabelReference(t, fmt.Sprintf("%s shifted by %s, read on %s", name, by, view.Day), view, answers)
				if loss != 0 {
					t.Fatalf("%s shifted by %s lost %d definite answers", name, by, loss)
				}
				for key, answer := range answers {
					before := baseline[labelDecisionKey{key.number, key.at.Add(-by)}]
					preserve := before.verdict != labelUnresolved && midnightLabelEvidenceUnchanged(record, view, key, before, by)
					if preserve {
						preserved++
						if answer.verdict != before.verdict {
							t.Fatalf("%s shifted by %s changed %v from %v to %v with the same label evidence", name, by, key, before.verdict, answer.verdict)
						}
					}
				}
				compared += cases
			}
		}
	}
	if shifts == 0 || compared == 0 || preserved == 0 {
		t.Fatalf("the sweep made %d shifts, %d reference comparisons and %d comparisons with preserved evidence", shifts, compared, preserved)
	}
	t.Logf("%d shifts, %d reference comparisons, %d comparisons with preserved evidence", shifts, compared, preserved)
}

func midnightLabelEvidenceUnchanged(original, shifted verdictTimeRecord, key labelDecisionKey, answer labelDecisionAnswer, by time.Duration) bool {
	before, _ := time.Parse(time.DateOnly, original.Day)
	after, _ := time.Parse(time.DateOnly, shifted.Day)
	afterEnd := after.Add(24 * time.Hour)
	if len(original.SourceManifest) == 0 || len(shifted.SourceManifest) == 0 ||
		key.at.Before(after.Add(3*time.Second)) || !key.at.Before(afterEnd.Add(-3*time.Second)) {
		return false
	}
	if (answer.verdict == labelMissed || answer.row.PeerReadUntil != nil) &&
		(answer.closer.IsZero() || answer.closer.Add(by).After(afterEnd.Add(-3*time.Second))) {
		return false
	}
	for _, p := range original.PullRequests {
		if p.Number != key.number {
			continue
		}
		for _, event := range p.IssueEvents {
			if event.Event != "labeled" && event.Event != "unlabeled" {
				continue
			}
			inOriginal := within(event.CreatedAt, before, before.Add(24*time.Hour))
			inShifted := within(event.CreatedAt.Add(by), after, afterEnd)
			if inOriginal != inShifted {
				return false
			}
		}
	}
	for _, row := range original.Decisions {
		if row.Number == key.number &&
			within(row.EventAt, before.Add(-24*time.Hour), before.Add(48*time.Hour)) !=
				within(row.EventAt.Add(by), after.Add(-24*time.Hour), after.Add(48*time.Hour)) {
			return false
		}
	}
	return true
}
