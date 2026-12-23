package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// concludedPayload is a settlement of statusesHead whose daemon-go and lint runs GitHub concluded
// skipped, each with its word, beside build's run, which passed; the listener's record kept an
// older run of daemon-go that failed and one of lint that was neutral, which concluded holds as
// the listener writes concluded_runs, or leaves out where it is nil.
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

// The listener names in concluded_runs, for a check whose latest run GitHub concluded skipped, the
// newest older run of that name that concluded otherwise, with its word and the group it put that
// run in. The daemon reads each entry into the fact's Concluded, sorted by name, with the
// conclusion of its group and its word. Build stays succeeded, the skipped runs stay skipped,
// and the failing and cancelled lists stay as the groups give them. Read
// without the field, the same settlement decodes to the same fact with no Concluded, which is what
// a daemon of the release before, whose decoder reads no such field, makes of it: a listener that
// sends it changes nothing such a daemon decides.
//
// Negative control: before rawConcludedRuns the decoder read no concluded_runs, so the fact held
// no Concluded and the first check fails.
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
		{Name: "build", ID: 11, Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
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

// The settlement of the shared fixture failed-run-under-skipped-run.json
// (packages/contracts/fixtures/checks-settlement), which Envoy's listener test publishes from the
// fixture's check runs, decodes to the concluded runs it names: go-tests and lint, whose failed
// runs sit under newer skipped runs, failed, and format, whose neutral run sits under a newer
// skipped run, skipped with its word neutral; each with its id and GitHub's word. The daemon and
// the listener read the one fixture, so the two cannot drift apart on the field's shape.
//
// Negative control: before rawConcludedRuns the decoder read no concluded_runs, so the fact held
// no Concluded.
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

// Nothing in concluded_runs is a field the daemon orders or judges a settlement by, so nothing in
// it refuses the settlement: a null list is none, a list that does not parse is none and is named
// unread, an entry with no name, an id not above 0, a group that is none of the four or a name
// given twice is left out and named unread, and a word that is not one is dropped from its run
// alone. The rest of the fact is what the settlement without the field decodes to.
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
