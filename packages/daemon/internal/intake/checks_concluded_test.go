package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func concludedPayload(concluded any) map[string]any {
	payload := settlementPayload([]record.AttemptRun{{Name: "build", ID: 11}, {Name: "daemon-go", ID: 20}, {Name: "lint", ID: 21}}, nil, nil)
	for _, entry := range payload["check_runs"].([]map[string]any) {
		entry["conclusion"] = "skipped"
		if entry["name"] == "build" {
			entry["conclusion"] = "success"
		}
	}
	payload["passed"], payload["skipped"] = checkGroup([]string{"build"}), checkGroup([]string{"daemon-go", "lint"})
	if concluded != nil {
		payload["concluded_runs"] = concluded
	}
	return payload
}

func TestDecodeChecksReadsTheConcludedRunsBesideTheSkippedOnes(t *testing.T) {
	t.Parallel()
	payload := concludedPayload([]map[string]any{
		{"name": "lint", "id": 15, "conclusion": "neutral", "group": "skipped"},
		{"name": "daemon-go", "id": 10, "conclusion": "failure", "group": "failed"},
	})
	decoded := decodeSettlement(t, payload)
	got := settledChecks(t, decoded)
	wantConcluded := []record.AttemptRun{
		{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed, GitHubConclusion: "failure"},
		{Name: "lint", ID: 15, Conclusion: record.RunSkipped, GitHubConclusion: "neutral"},
	}
	if !reflect.DeepEqual(got.Concluded, wantConcluded) || len(decoded.Unread) != 0 {
		t.Fatalf("decoded Concluded %+v, reported %q; want %+v and nothing unread", got.Concluded, decoded.Unread, wantConcluded)
	}
	wantRuns := []record.AttemptRun{
		{Name: "build", ID: 11, GitHubConclusion: "success"},
		{Name: "daemon-go", ID: 20, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
		{Name: "lint", ID: 21, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
	}
	if !reflect.DeepEqual(got.CheckRuns, wantRuns) || len(got.Failing) != 0 || len(got.Cancelled) != 0 {
		t.Fatalf("decoded runs %+v, failing %q, cancelled %q; want %+v and the groups' empty lists", got.CheckRuns, got.Failing, got.Cancelled, wantRuns)
	}
	without := settledChecks(t, decodeSettlement(t, concludedPayload(nil)))
	got.Concluded = nil
	if !reflect.DeepEqual(got, without) {
		t.Fatalf("the settlement decoded to %+v beside its concluded runs and to %+v without them; want the same fact", got, without)
	}
}

func TestDecodeChecksReadsTheConcludedRunsOfTheSharedFixture(t *testing.T) {
	t.Parallel()
	const file = "failed-run-under-skipped-run.json"
	settlement := fixtureSettlement(t, file)
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", file))
	if err != nil {
		t.Fatalf("read the shared fixture %s: %v", file, err)
	}
	var fixture struct {
		Settlement struct {
			ConcludedRuns json.RawMessage `json:"concluded_runs"`
		} `json:"settlement"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture %s: %v", file, err)
	}
	entries := make([]map[string]any, 0, len(settlement.CheckRuns))
	for _, run := range settlement.CheckRuns {
		entries = append(entries, map[string]any{"name": string(run.Name), "id": run.ID, "conclusion": run.Conclusion})
	}
	payload := settlementPayload(nil, fixtureNames(settlement.Failed), fixtureNames(settlement.Cancelled))
	payload["check_runs"], payload["skipped"] = entries, checkGroup(fixtureNames(settlement.Skipped))
	payload["concluded_runs"] = fixture.Settlement.ConcludedRuns
	decoded := decodeSettlement(t, payload)
	want := []record.AttemptRun{
		{Name: "format", ID: 230, Conclusion: record.RunSkipped, GitHubConclusion: "neutral"},
		{Name: "go-tests", ID: 200, Conclusion: record.RunFailed, GitHubConclusion: "failure"},
		{Name: "lint", ID: 210, Conclusion: record.RunFailed, GitHubConclusion: "failure"},
	}
	if got := settledChecks(t, decoded); !reflect.DeepEqual(got.Concluded, want) || len(got.Failing) != 0 || len(decoded.Unread) != 0 {
		t.Fatalf("the fixture's settlement decoded concluded runs %+v, failing %q, reported %q; want %+v, none failing and nothing unread",
			got.Concluded, got.Failing, decoded.Unread, want)
	}
}

func TestDecodeChecksKeepsTheSettlementOfAnUnreadableConcludedRun(t *testing.T) {
	t.Parallel()
	failed := map[string]any{"name": "daemon-go", "id": 10, "conclusion": "failure", "group": "failed"}
	with := func(changes map[string]any) map[string]any {
		entry := map[string]any{}
		for key, value := range failed {
			entry[key] = value
		}
		for key, value := range changes {
			entry[key] = value
		}
		return entry
	}
	for _, tc := range []struct {
		name      string
		concluded any
		want      []record.AttemptRun
		unread    string
	}{
		{"a null list", json.RawMessage("null"), nil, ""},
		{"a list that does not parse", "daemon-go", nil, "concluded_runs does not parse"},
		{"an entry with no name", []map[string]any{with(map[string]any{"name": ""})}, nil, "concluded_runs names a run with no name"},
		{"an id of 0", []map[string]any{with(map[string]any{"id": 0})}, nil, "concluded_runs[daemon-go] has the id 0"},
		{"a group of none of the four", []map[string]any{with(map[string]any{"group": "running"})}, nil, `concluded_runs[daemon-go] is in the group "running"`},
		{"a name given twice", []map[string]any{failed, with(map[string]any{"id": 9})},
			[]record.AttemptRun{{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}, `concluded_runs names "daemon-go" twice`},
		{"a word that is not one", []map[string]any{with(map[string]any{"conclusion": "Failure!"})},
			[]record.AttemptRun{{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed}}, "concluded_runs[daemon-go].conclusion is"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded := decodeSettlement(t, concludedPayload(tc.concluded))
			got := settledChecks(t, decoded)
			if !reflect.DeepEqual(got.Concluded, tc.want) {
				t.Fatalf("decoded Concluded %+v; want %+v", got.Concluded, tc.want)
			}
			if tc.unread == "" && len(decoded.Unread) != 0 || tc.unread != "" && (len(decoded.Unread) != 1 || !strings.Contains(decoded.Unread[0], tc.unread)) {
				t.Fatalf("reported %q unread; want one line holding %q", decoded.Unread, tc.unread)
			}
			without := settledChecks(t, decodeSettlement(t, concludedPayload(nil)))
			got.Concluded = nil
			if !reflect.DeepEqual(got, without) {
				t.Fatalf("the settlement decoded to %+v; want %+v, as without the field", got, without)
			}
		})
	}
}
