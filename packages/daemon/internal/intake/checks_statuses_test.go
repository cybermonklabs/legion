package intake

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const statusesSubject = "notifications.github.sjawhar.legion.pr.42.checks"

const statusesHead = "abcdef1234567890abcdef1234567890abcdef12"

func settlementPayload(runs []record.AttemptRun, failed, cancelled []string) map[string]any {
	listed := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		listed = append(listed, map[string]any{"name": run.Name, "id": run.ID})
	}
	return map[string]any{"kind": "checks", "repo": "sjawhar/legion", "number": "42", "sha": statusesHead,
		"check_runs": listed, "generation": 3, "snapshot": "snapshot-3", "settled_at": 1790124840596,
		"failed": checkGroup(failed), "cancelled": checkGroup(cancelled), "passed": checkGroup(nil), "running": checkGroup(nil),
		"queued": checkGroup(nil), "skipped": checkGroup(nil)}
}

func decodeSettlement(t *testing.T, payload map[string]any) decodedMessage {
	t.Helper()
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeMessage(statusesSubject, "CAPTURE", capturedRepositories, nil, envelopeJSON(t, "checks-statuses", "github", string(text)), nil)
	if err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	return decoded
}

func settledChecks(t *testing.T, decoded decodedMessage) PullRequestChecks {
	t.Helper()
	checks, ok := decoded.Fact.(PullRequestChecks)
	if !ok {
		t.Fatalf("the settlement decoded to %#v, want its checks", decoded.Fact)
	}
	return checks
}

func TestDecodeChecksReadsStatuses(t *testing.T) {
	t.Parallel()
	runs := []record.AttemptRun{{Name: "build", ID: 11}, {Name: "unit", ID: 12}}
	payload := settlementPayload(runs, []string{"unit"}, []string{})
	payload["statuses"] = []map[string]any{
		{"context": "unit", "state": "success", "created_at": "2026-11-17T05:01:00Z", "target_url": "https://example.test/statuses/1"},
		{"context": "ci/untested-draft", "state": "failure", "created_at": "2026-11-17T05:02:00Z"},
		{"context": "deploy", "state": "error", "created_at": "2026-11-17T07:03:00+02:00"},
	}
	decoded := decodeSettlement(t, payload)
	checks := settledChecks(t, decoded)
	want := []record.CommitStatus{{Context: "ci/untested-draft", State: record.CommitStatusFailure, CreatedAt: time.Date(2026, 11, 17, 5, 2, 0, 0, time.UTC)},
		{Context: "deploy", State: record.CommitStatusError, CreatedAt: time.Date(2026, 11, 17, 5, 3, 0, 0, time.UTC)},
		{Context: "unit", State: record.CommitStatusSuccess, CreatedAt: time.Date(2026, 11, 17, 5, 1, 0, 0, time.UTC)}}
	if !reflect.DeepEqual(checks.Statuses, want) || checks.StatusesUnread || len(decoded.Unread) != 0 {
		t.Fatalf("statuses = %+v, unread %t, reported %q; want %+v read whole", checks.Statuses, checks.StatusesUnread, decoded.Unread, want)
	}
	if !reflect.DeepEqual(checks.CheckRuns, runs) || !reflect.DeepEqual(checks.Failing, []string{"unit"}) || len(checks.Cancelled) != 0 {
		t.Fatalf("runs %+v, failing %v, cancelled %v; want the two runs and unit failing: a status named unit is no check run",
			checks.CheckRuns, checks.Failing, checks.Cancelled)
	}

	for _, tc := range []struct {
		name  string
		field any
	}{
		{"left out", nil},
		{"null", json.RawMessage("null")},
		{"empty", []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload(runs, []string{"unit"}, []string{})
			if tc.field != nil {
				payload["statuses"] = tc.field
			}
			decoded := decodeSettlement(t, payload)
			if checks := settledChecks(t, decoded); len(checks.Statuses) != 0 || checks.StatusesUnread || len(decoded.Unread) != 0 {
				t.Fatalf("statuses %s = %+v, unread %t, reported %q; want no status, read", tc.name, checks.Statuses, checks.StatusesUnread, decoded.Unread)
			}
		})
	}
}

type fixtureName string

func (n *fixtureName) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		*n = fixtureName(name)
		return nil
	}
	var built struct {
		Repeat string `json:"repeat"`
		Times  int    `json:"times"`
		Then   string `json:"then"`
	}
	if err := json.Unmarshal(data, &built); err != nil {
		return err
	}
	*n = fixtureName(strings.Repeat(built.Repeat, built.Times) + built.Then)
	return nil
}

func TestDecodeChecksReadsTheNewSettlementsCheckRunsAsToday(t *testing.T) {
	t.Parallel()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "listener-rules.json"))
	if err != nil {
		t.Fatalf("read the shared fixture: %v", err)
	}
	var fixture struct {
		Settlement struct {
			CheckRuns []struct {
				Name fixtureName `json:"name"`
				ID   int64       `json:"id"`
			} `json:"check_runs"`
			Failed    []fixtureName   `json:"failed"`
			Cancelled []fixtureName   `json:"cancelled"`
			Statuses  json.RawMessage `json:"statuses"`
		} `json:"settlement"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture: %v", err)
	}
	names := func(list []fixtureName) []string {
		out := make([]string, 0, len(list))
		for _, name := range list {
			out = append(out, string(name))
		}
		return out
	}
	runs := make([]record.AttemptRun, 0, len(fixture.Settlement.CheckRuns))
	for _, run := range fixture.Settlement.CheckRuns {
		runs = append(runs, record.AttemptRun{Name: string(run.Name), ID: run.ID})
	}
	failed, cancelled := names(fixture.Settlement.Failed), names(fixture.Settlement.Cancelled)
	var statuses []record.CommitStatus
	if err := json.Unmarshal(fixture.Settlement.Statuses, &statuses); err != nil {
		t.Fatalf("decode the shared fixture's statuses: %v", err)
	}
	if len(runs) == 0 || len(failed) == 0 || len(cancelled) == 0 || len(statuses) != 3 ||
		slices.ContainsFunc(statuses, func(status record.CommitStatus) bool { return status.CreatedAt.IsZero() }) {
		t.Fatalf("the fixture's settlement holds %d runs, %d failed, %d cancelled and statuses %+v; want some of each and its three statuses, each with its created_at",
			len(runs), len(failed), len(cancelled), statuses)
	}

	without := settlementPayload(runs, failed, cancelled)
	with := settlementPayload(runs, failed, cancelled)
	with["statuses"] = fixture.Settlement.Statuses
	today, withStatuses := decodeSettlement(t, without), decodeSettlement(t, with)
	before, after := settledChecks(t, today), settledChecks(t, withStatuses)

	wantRuns := slices.Clone(runs)
	slices.SortFunc(wantRuns, func(a, b record.AttemptRun) int { return strings.Compare(a.Name, b.Name) })
	for _, got := range []PullRequestChecks{before, after} {
		if !reflect.DeepEqual(got.CheckRuns, wantRuns) || !reflect.DeepEqual(got.Failing, failed) || !reflect.DeepEqual(got.Cancelled, cancelled) {
			t.Fatalf("decoded runs %+v, failing %v, cancelled %v; want the fixture's %+v, %v and %v", got.CheckRuns, got.Failing,
				got.Cancelled, wantRuns, failed, cancelled)
		}
	}
	if slices.Contains(after.Failing, "test") {
		t.Fatalf("failing %v names test, want the failing status named test kept out of the check runs", after.Failing)
	}
	if !reflect.DeepEqual(after.Statuses, statuses) || after.StatusesUnread || len(withStatuses.Unread) != 0 {
		t.Fatalf("the fixture's statuses decoded to %+v, unread %t, reported %q; want %+v", after.Statuses, after.StatusesUnread,
			withStatuses.Unread, statuses)
	}
	if len(before.Statuses) != 0 || before.StatusesUnread || len(today.Unread) != 0 {
		t.Fatalf("the settlement without the field decoded statuses %+v, unread %t, reported %q; want none, read",
			before.Statuses, before.StatusesUnread, today.Unread)
	}
}

func TestDecodeChecksKeepsTheCheckRunsOfAnUnreadableStatusList(t *testing.T) {
	t.Parallel()
	runs := []record.AttemptRun{{Name: "build", ID: 11}, {Name: "unit", ID: 12}}
	want := settledChecks(t, decodeSettlement(t, settlementPayload(runs, []string{"unit"}, []string{"build"})))
	want.StatusesUnread = true
	const at = "2026-11-17T05:01:00Z"
	for _, tc := range []struct {
		name  string
		field any
	}{
		{"a string", "ci failure"},
		{"an object", map[string]any{"context": "ci", "state": "failure", "created_at": at}},
		{"an entry with no context", []map[string]any{{"context": "", "state": "failure", "created_at": at}}},
		{"a pending status", []map[string]any{{"context": "ci", "state": "pending", "created_at": at}}},
		{"a state in capitals", []map[string]any{{"context": "ci", "state": "FAILURE", "created_at": at}}},
		{"a context twice", []map[string]any{{"context": "ci", "state": "failure", "created_at": at}, {"context": "ci", "state": "success", "created_at": at}}},
		{"an entry that is no object", []any{"ci"}},
		{"a context that is no string", []map[string]any{{"context": 7, "state": "failure", "created_at": at}}},
		{"an entry with no created_at", []map[string]any{{"context": "deploy", "state": "success", "created_at": at}, {"context": "ci", "state": "failure"}}},
		{"a created_at that is no RFC 3339 time", []map[string]any{{"context": "ci", "state": "failure", "created_at": "2026-11-17 05:01:00"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload(runs, []string{"unit"}, []string{"build"})
			payload["statuses"] = tc.field
			decoded := decodeSettlement(t, payload)
			if got := settledChecks(t, decoded); !reflect.DeepEqual(got, want) {
				t.Fatalf("the settlement with statuses %s decoded to %#v, want %#v: the rest as without the field, and the list unread", tc.name, got, want)
			}
			if len(decoded.Unread) != 1 || !strings.HasPrefix(decoded.Unread[0], "statuses ") || !strings.Contains(decoded.Unread[0], statusesHead) {
				t.Fatalf("reported %q, want the statuses field named once, with the head whose statuses stay", decoded.Unread)
			}
		})
	}
}

func TestDecodeChecksPreservesContradictorySameNamedRunDetails(t *testing.T) {
	t.Parallel()
	payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, []string{}, []string{})
	payload["passed"] = checkGroup([]string{"test"})
	payload["check_run_details"] = []map[string]any{
		{"name": "test", "id": 101, "status": "completed", "conclusion": "failure", "group": "failed", "disposition": "current",
			"app_id": 15368, "check_suite_id": "501", "workflow": "experiment-tests", "workflow_run_id": "701"},
		{"name": "test", "id": 102, "status": "completed", "conclusion": "success", "group": "passed", "disposition": "current",
			"app_id": 15368, "check_suite_id": "502", "workflow": "grade-tests", "workflow_run_id": "702"},
	}
	checks := settledChecks(t, decodeSettlement(t, payload))
	encoded, err := json.Marshal(checks)
	if err != nil {
		t.Fatal(err)
	}
	var observed struct {
		Report struct {
			Details []struct {
				ID            int64  `json:"id"`
				Conclusion    string `json:"conclusion"`
				Group         string `json:"group"`
				Workflow      string `json:"workflow"`
				WorkflowRunID string `json:"workflow_run_id"`
			} `json:"details"`
		}
	}
	if err := json.Unmarshal(encoded, &observed); err != nil {
		t.Fatal(err)
	}
	if len(observed.Report.Details) != 2 {
		t.Fatalf("decoded reporting details = %+v; want failed run 101 from experiment-tests/701 and successful run 102 from grade-tests/702 despite the green legacy projection", observed.Report.Details)
	}
	failed, passed := observed.Report.Details[0], observed.Report.Details[1]
	if failed.ID != 101 || failed.Conclusion != "failure" || failed.Group != "failed" ||
		failed.Workflow != "experiment-tests" || failed.WorkflowRunID != "701" ||
		passed.ID != 102 || passed.Conclusion != "success" || passed.Group != "passed" ||
		passed.Workflow != "grade-tests" || passed.WorkflowRunID != "702" {
		t.Fatalf("decoded reporting details = %+v; want the two planted identities with their actual outcomes", observed.Report.Details)
	}
	if len(checks.CheckRuns) != 1 || checks.CheckRuns[0].ID != 102 || len(checks.Failing) != 0 {
		t.Fatalf("legacy policy projection changed: runs %+v, failing %v", checks.CheckRuns, checks.Failing)
	}
}

type observedCheckReport struct {
	Head       string `json:"head"`
	Generation int64  `json:"generation"`
	Snapshot   string `json:"snapshot"`
	Unknown    bool   `json:"unknown"`
	Details    []struct {
		Name          string `json:"name"`
		ID            int64  `json:"id"`
		Status        string `json:"status"`
		Conclusion    string `json:"conclusion"`
		Group         string `json:"group"`
		Disposition   string `json:"disposition"`
		Workflow      string `json:"workflow"`
		WorkflowRunID string `json:"workflow_run_id"`
	} `json:"details"`
}

func observedReport(t *testing.T, checks PullRequestChecks) *observedCheckReport {
	t.Helper()
	encoded, err := json.Marshal(checks)
	if err != nil {
		t.Fatal(err)
	}
	var observed struct {
		Report *observedCheckReport
	}
	if err := json.Unmarshal(encoded, &observed); err != nil {
		t.Fatal(err)
	}
	return observed.Report
}

func contradictoryRunDetails() []map[string]any {
	return []map[string]any{
		{"name": "test", "id": 101, "status": "completed", "conclusion": "failure", "group": "failed", "disposition": "current",
			"app_id": 15368, "check_suite_id": "501", "workflow": "experiment-tests", "workflow_run_id": "701"},
		{"name": "test", "id": 102, "status": "completed", "conclusion": "success", "group": "passed", "disposition": "current",
			"app_id": 15368, "check_suite_id": "502", "workflow": "grade-tests", "workflow_run_id": "702"},
	}
}

func TestDecodeChecksRunEvidenceUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		details any
	}{
		{"absent", nil},
		{"empty", []any{}},
		{"null", json.RawMessage("null")},
		{"unreadable", "all green"},
		{"unreadable details and counts", map[string]any{"id": 101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
			payload["passed"] = checkGroup([]string{"test"})
			payload["run_counts"] = map[string]any{"passed": 20, "failed": 0, "cancelled": 0, "skipped": 0, "queued": 0, "running": 0, "unresolved": 0}
			if tc.details != nil {
				payload["check_run_details"] = tc.details
			}
			if tc.name == "unreadable details and counts" {
				payload["run_counts"] = "twenty passed"
			}
			checks := settledChecks(t, decodeSettlement(t, payload))
			report := observedReport(t, checks)
			if report == nil || !report.Unknown || len(report.Details) != 0 || report.Head != statusesHead ||
				report.Generation != 3 || report.Snapshot != "snapshot-3" {
				t.Fatalf("report = %+v, want unknown evidence at this head and version despite green legacy fields and positive counters", report)
			}
			if len(checks.CheckRuns) != 1 || checks.CheckRuns[0].ID != 102 || len(checks.Failing) != 0 {
				t.Fatalf("legacy policy observation changed: %+v", checks)
			}
		})
	}
}

func TestDecodeChecksDetailsSurviveUnreadableCounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		counts any
	}{
		{"absent", nil},
		{"null", json.RawMessage("null")},
		{"string", "two passed"},
		{"unreadable member", map[string]any{"passed": "two", "failed": 0}},
		{"negative member", map[string]any{"passed": 2, "failed": -1}},
		{"inconsistent readable counts", map[string]any{"passed": 100, "failed": 0, "cancelled": 0, "skipped": 0, "queued": 0, "running": 0, "unresolved": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
			payload["passed"] = checkGroup([]string{"test"})
			payload["check_run_details"] = contradictoryRunDetails()
			if tc.counts != nil {
				payload["run_counts"] = tc.counts
			}
			report := observedReport(t, settledChecks(t, decodeSettlement(t, payload)))
			if report == nil || report.Unknown || len(report.Details) != 2 {
				t.Fatalf("report with counts %s = %+v, want complete readable details independently of the counters", tc.name, report)
			}
			first, second := report.Details[0], report.Details[1]
			if first.ID != 101 || first.Group != "failed" || first.Conclusion != "failure" || first.WorkflowRunID != "701" ||
				second.ID != 102 || second.Group != "passed" || second.Conclusion != "success" || second.WorkflowRunID != "702" {
				t.Fatalf("report = %+v, want failed 101/701 and passed 102/702", report)
			}
		})
	}
}

func TestDecodeChecksRejectsIncompleteOrContradictoryRunDetails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func([]map[string]any) any
	}{
		{"no name", func(details []map[string]any) any { details[0]["name"] = ""; return details }},
		{"no run id", func(details []map[string]any) any { details[0]["id"] = 0; return details }},
		{"duplicate run id", func(details []map[string]any) any { details[1]["id"] = 101; return details }},
		{"bad status", func(details []map[string]any) any { details[0]["status"] = "finished"; return details }},
		{"bad conclusion", func(details []map[string]any) any { details[0]["conclusion"] = "not a conclusion"; return details }},
		{"no conclusion", func(details []map[string]any) any { delete(details[0], "conclusion"); return details }},
		{"wrong group", func(details []map[string]any) any { details[0]["group"] = "passed"; return details }},
		{"bad disposition", func(details []map[string]any) any { details[0]["disposition"] = "superseded"; return details }},
		{"no disposition", func(details []map[string]any) any { delete(details[0], "disposition"); return details }},
		{"bad app", func(details []map[string]any) any { details[0]["app_id"] = -1; return details }},
		{"bad suite", func(details []map[string]any) any { details[0]["check_suite_id"] = "suite"; return details }},
		{"bad workflow run", func(details []map[string]any) any { details[0]["workflow_run_id"] = 701; return details }},
		{"bad attempt", func(details []map[string]any) any { details[0]["run_attempt"] = 0; return details }},
		{"null member", func(details []map[string]any) any { return []any{details[0], nil} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
			payload["passed"] = checkGroup([]string{"test"})
			payload["check_run_details"] = tc.change(contradictoryRunDetails())
			decoded := decodeSettlement(t, payload)
			report := observedReport(t, settledChecks(t, decoded))
			if report == nil || !report.Unknown || len(report.Details) != 0 {
				t.Fatalf("report = %+v, want the complete result unknown rather than a readable prefix or green legacy result", report)
			}
			if len(decoded.Unread) == 0 {
				t.Fatal("the malformed detail list was not reported unread")
			}
		})
	}
}

func TestDecodeChecksRetainsUnresolvedRunIdentity(t *testing.T) {
	t.Parallel()
	payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
	details := contradictoryRunDetails()
	details[0]["disposition"] = "unresolved"
	delete(details[0], "workflow")
	delete(details[0], "workflow_run_id")
	payload["check_run_details"] = details
	report := observedReport(t, settledChecks(t, decodeSettlement(t, payload)))
	if report == nil || report.Unknown || len(report.Details) != 2 || report.Details[0].ID != 101 ||
		report.Details[0].Disposition != "unresolved" || report.Details[0].Conclusion != "failure" {
		t.Fatalf("report = %+v, want unresolved run 101 inspectable without turning it into a current failure", report)
	}
}

func TestDecodeChecksTakesSupersededRunsAllOrNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		given  any
		want   []int64
		unread bool
	}{
		{"ids", []any{92, 91, 92}, []int64{91, 92}, false},
		{"absent", nil, nil, false},
		{"null", json.RawMessage("null"), nil, false},
		{"empty", []any{}, nil, false},
		{"no list", "91", nil, true},
		{"an id that is text", []any{91, "92"}, nil, true},
		{"an id that is no id", []any{91, 0}, nil, true},
		{"a run it also lists", []any{91, 101}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
			payload["check_run_details"] = contradictoryRunDetails()
			if tc.given != nil {
				payload["superseded_run_ids"] = tc.given
			}
			decoded := decodeSettlement(t, payload)
			report := settledChecks(t, decoded).Report
			if report == nil || report.Unknown || len(report.Details) != 2 || !slices.Equal(report.Superseded, tc.want) {
				t.Fatalf("report = %+v, want both runs listed and %v superseded", report, tc.want)
			}
			if told := strings.Contains(strings.Join(decoded.Unread, " "), "superseded_run_ids"); told != tc.unread {
				t.Fatalf("unread fields = %v, want superseded_run_ids named: %t", decoded.Unread, tc.unread)
			}
		})
	}
}

func TestDecodeChecksReadsAnUnknownConclusionAsFailedAsTheListenerGroupsIt(t *testing.T) {
	t.Parallel()
	payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
	details := contradictoryRunDetails()
	details[0]["conclusion"] = "exploded"
	payload["check_run_details"] = details
	report := observedReport(t, settledChecks(t, decodeSettlement(t, payload)))
	if report == nil || report.Unknown || len(report.Details) != 2 || report.Details[0].Group != "failed" {
		t.Fatalf("report = %+v, want the run of a conclusion no table names kept as the failure the listener groups it", report)
	}
}

func TestDecodeChecksRetainsPendingAndNoResultRunDetails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ status, conclusion, group string }{
		{"queued", "", "queued"},
		{"in_progress", "", "running"},
		{"completed", "", "running"},
		{"completed", "skipped", "skipped"},
		{"completed", "neutral", "skipped"},
	} {
		t.Run(tc.status+"/"+tc.conclusion, func(t *testing.T) {
			payload := settlementPayload([]record.AttemptRun{{Name: "test", ID: 102}}, nil, nil)
			details := contradictoryRunDetails()
			details[0]["status"], details[0]["conclusion"], details[0]["group"] = tc.status, tc.conclusion, tc.group
			if tc.conclusion == "" {
				delete(details[0], "conclusion")
			}
			payload["check_run_details"] = details
			report := observedReport(t, settledChecks(t, decodeSettlement(t, payload)))
			if report == nil || report.Unknown || len(report.Details) != 2 || report.Details[0].Status != tc.status ||
				report.Details[0].Conclusion != tc.conclusion || report.Details[0].Group != tc.group {
				t.Fatalf("report = %+v, want the pending or no-result run kept without inventing a successful execution", report)
			}
		})
	}
}

func TestAReplacedRunWithNoEndIsNoSuccessToTheLegacyDecoder(t *testing.T) {
	t.Parallel()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "replaced-run-with-no-end.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Settlement map[string]any `json:"settlement"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatal(err)
	}
	payload := settlementPayload(nil, nil, nil)
	maps.Copy(payload, fixture.Settlement)
	checks := decodeSettlement(t, payload).Fact.(PullRequestChecks)
	want := []record.AttemptRun{{Name: "build (a)", ID: 101, Conclusion: record.RunSkipped, AppID: 15368}, {Name: "build (b)", ID: 201, GitHubConclusion: "success", AppID: 15368}}
	if !reflect.DeepEqual(checks.CheckRuns, want) || len(checks.Failing) != 0 || len(checks.Cancelled) != 0 {
		t.Fatalf("the settlement decodes to runs %+v, failing %v and cancelled %v; want %+v, since a run marked neither failed, cancelled nor skipped is recorded as succeeded", checks.CheckRuns, checks.Failing, checks.Cancelled, want)
	}
}

func TestEmittedDistinctRunFixtureKeepsTheLegacyDecoderCompatible(t *testing.T) {
	t.Parallel()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "distinct-workflow-runs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Settlement map[string]json.RawMessage `json:"settlement"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatal(err)
	}
	runs, unread, defect := rawCheckRuns(fixture.Settlement["check_runs"])
	if defect != "" || len(unread) != 0 || len(runs) != 1 || runs[0].Name != "test" || runs[0].ID != 102 {
		t.Fatalf("the emitted legacy check_runs decode to %+v, unread %v, defect %q; want the deployed decoder's one successful name-level run 102", runs, unread, defect)
	}
	var details []record.CheckRunDetail
	if err := json.Unmarshal(fixture.Settlement["check_run_details"], &details); err != nil || len(details) != 2 {
		t.Fatalf("the emitted details = %+v, %v, want both planted runs", details, err)
	}
	duplicateNames, err := json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, defect := rawCheckRuns(duplicateNames); defect == "" {
		t.Fatal("the legacy decoder accepted repeated names; the compatibility proof no longer exercises its deployed refusal")
	}
	report, unread := rawCheckReport(fixture.Settlement["check_run_details"], fixture.Settlement["superseded_run_ids"], fixture.Settlement["check_runs_by_app"], statusesHead, 1, "emitted")
	if report.Unknown || len(report.Details) != 2 || len(unread) != 0 || report.Details[0].ID != 101 ||
		report.Details[0].WorkflowRunID != "701" || report.Details[1].ID != 102 || report.Details[1].WorkflowRunID != "702" {
		t.Fatalf("the emitted run-level view = %+v, unread %v, want failed 101/701 and passed 102/702 alongside its compatible projection", report, unread)
	}
}
