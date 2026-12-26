package intake

import (
	"encoding/json"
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
