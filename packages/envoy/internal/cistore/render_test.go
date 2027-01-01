package cistore

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func mkChecks(spec map[string][2]string) map[string]Check {
	out := make(map[string]Check, len(spec))
	for i, name := range slices.Sorted(maps.Keys(spec)) {
		sc := spec[name]
		out[name] = Check{CheckRunID: checkRunID(i + 1), Status: sc[0], Conclusion: sc[1]}
	}
	return out
}

func renderOrFail(t *testing.T, s State) (string, Summary) {
	t.Helper()
	sum := SummaryOf(s)
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	return string(raw), sum
}

func assertGroup(t *testing.T, label string, g StatusGroup, want []string) {
	t.Helper()
	if g.Count != len(want) {
		t.Errorf("%s.count = %d, want %d", label, g.Count, len(want))
	}
	if strings.Join(g.Checks, ",") != strings.Join(want, ",") {
		t.Errorf("%s.checks = %v, want %v", label, g.Checks, want)
	}
}

func TestRenderSummaryJSON(t *testing.T) {
	t.Parallel()
	s := State{
		Owner: "sjawhar", Repo: "legion", Number: "13728", SHA: "a1b2c3d9999999",
		Checks: mkChecks(map[string][2]string{
			"infra-tests": {"completed", "failure"},
			"build-image": {"in_progress", ""},
			"snapshots":   {"in_progress", ""},
			"classify":    {"completed", "success"},
			"review":      {"completed", "neutral"},
			"task-tests":  {"queued", ""},
			"docs":        {"completed", "skipped"},
			"lint":        {"completed", "skipped"},
		}),
	}
	raw, sum := renderOrFail(t, s)

	if sum.Kind != "checks" || sum.Repo != "sjawhar/legion" || sum.Number != "13728" || sum.SHA != "a1b2c3d9999999" {
		t.Fatalf("identity wrong: %+v", sum)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode rendered summary: %v", err)
	}
	if got := string(payload["generation"]); got != "0" {
		t.Fatalf("generation = %s, want 0", got)
	}
	var checkRuns []CheckRunRef
	if err := json.Unmarshal(payload["check_runs"], &checkRuns); err != nil || len(checkRuns) != 8 {
		t.Fatalf("check_runs = %s, want one entry per check", payload["check_runs"])
	}
	for i := 1; i < len(checkRuns); i++ {
		if checkRuns[i-1].Name >= checkRuns[i].Name {
			t.Fatalf("check_runs not sorted by name: %+v", checkRuns)
		}
	}
	assertGroup(t, "failed", sum.Failed, []string{"infra-tests"})
	assertGroup(t, "running", sum.Running, []string{"build-image", "snapshots"})
	assertGroup(t, "passed", sum.Passed, []string{"classify"})
	assertGroup(t, "queued", sum.Queued, []string{"task-tests"})
	assertGroup(t, "skipped", sum.Skipped, []string{"docs", "lint", "review"})
}

func TestRenderSummaryCarriesTheAttemptSetSortedByName(t *testing.T) {
	t.Parallel()
	_, sum := renderOrFail(t, State{
		Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef",
		Checks: map[string]Check{
			"test":  {CheckRunID: 1024, Status: "completed", Conclusion: "success"},
			"build": {CheckRunID: 900, Status: "completed", Conclusion: "success"},
			"lint":  {CheckRunID: 901, Status: "in_progress"},
		},
	})
	want := []CheckRunRef{{Name: "build", ID: 900, Conclusion: "success"}, {Name: "lint", ID: 901, Status: "in_progress"}, {Name: "test", ID: 1024, Conclusion: "success"}}
	if len(sum.CheckRuns) != len(want) {
		t.Fatalf("check_runs = %+v, want %+v", sum.CheckRuns, want)
	}
	for i := range want {
		if sum.CheckRuns[i] != want[i] {
			t.Fatalf("check_runs[%d] = %+v, want %+v", i, sum.CheckRuns[i], want[i])
		}
	}
}

func TestRenderSummaryCarriesEachCheckConclusionWord(t *testing.T) {
	t.Parallel()
	words := []string{"neutral", "timed_out", "skipped", "success", "failure", "action_required", "startup_failure", "stale", "cancelled"}
	checks := map[string]Check{"unconcluded": {CheckRunID: 100, Status: "completed"}}
	for i, word := range words {
		checks["check-"+word] = Check{CheckRunID: checkRunID(101 + i), Status: "completed", Conclusion: word}
	}
	raw, _ := renderOrFail(t, State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef", Checks: checks})
	var payload struct {
		CheckRuns []map[string]json.RawMessage `json:"check_runs"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode rendered summary: %v", err)
	}
	got := map[string]map[string]json.RawMessage{}
	for _, entry := range payload.CheckRuns {
		var name string
		if err := json.Unmarshal(entry["name"], &name); err != nil {
			t.Fatalf("decode a check_runs entry's name: %v in %s", err, raw)
		}
		got[name] = entry
	}
	if len(got) != len(checks) {
		t.Fatalf("check_runs names %d checks, want %d: %s", len(got), len(checks), raw)
	}
	for _, word := range words {
		if conclusion := string(got["check-"+word]["conclusion"]); conclusion != `"`+word+`"` {
			t.Errorf("check-%s carries conclusion %s, want %q", word, conclusion, word)
		}
	}
	if conclusion, ok := got["unconcluded"]["conclusion"]; ok {
		t.Errorf("the check with no conclusion carries conclusion %s, want no conclusion key: %s", conclusion, raw)
	}
}

func TestRenderSummaryCarriesEachRunsApp(t *testing.T) {
	t.Parallel()
	checks := map[string]Check{
		"actions": {CheckRunID: 1, URL: "https://github.com/example-org/example-repo/actions/runs/70/job/1", Status: "completed", Conclusion: "success", AppID: "15368"},
		"none":    {CheckRunID: 2, Status: "completed", Conclusion: "success"},
		"zero":    {CheckRunID: 3, Status: "completed", Conclusion: "success", AppID: "0"},
		"padded":  {CheckRunID: 4, Status: "completed", Conclusion: "success", AppID: "015368"},
		"word":    {CheckRunID: 5, Status: "completed", Conclusion: "success", AppID: "app"},
	}
	state := State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef", Checks: checks}
	raw, sum := renderOrFail(t, state)
	var payload struct {
		CheckRuns []map[string]json.RawMessage `json:"check_runs"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode rendered summary: %v", err)
	}
	apps := map[string]string{}
	for _, entry := range payload.CheckRuns {
		var name string
		if err := json.Unmarshal(entry["name"], &name); err != nil {
			t.Fatalf("decode a check_runs entry's name: %v in %s", err, raw)
		}
		if app, ok := entry["app_id"]; ok {
			apps[name] = string(app)
		}
	}
	if want := map[string]string{"actions": "15368"}; !maps.Equal(apps, want) {
		t.Fatalf("check_runs carry the app_id keys %v, want %v: %s", apps, want, raw)
	}
	without := state
	without.Checks = maps.Clone(checks)
	actions := without.Checks["actions"]
	actions.AppID = ""
	without.Checks["actions"] = actions
	if other := SummaryOf(without); other.Snapshot != sum.Snapshot {
		t.Fatalf("a record that differs by an App alone settles in the snapshot %s, want %s", other.Snapshot, sum.Snapshot)
	}
}

// If this test fails because it is brittle, delete it.
func TestRenderSummaryCarriesSnapshot(t *testing.T) {
	t.Parallel()
	state := State{
		Owner:  "example-org",
		Repo:   "example-repo",
		Number: "42",
		SHA:    "abcdef",
		Checks: map[string]Check{
			"build": {CheckRunID: 900, Status: "completed", Conclusion: "success", ObservedAt: "2026-09-07T03:00:00Z"},
			"lint":  {CheckRunID: 901, Status: "completed", Conclusion: "failure", ObservedAt: "2026-09-07T03:01:00Z"},
			"test":  {CheckRunID: 902, Status: "in_progress", ObservedAt: "2026-09-07T03:02:00Z"},
		},
	}
	raw, _ := renderOrFail(t, state)
	var payload struct {
		Snapshot string `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode rendered summary: %v", err)
	}
	if payload.Snapshot != state.Hash() {
		t.Fatalf("snapshot = %q, want state hash %q", payload.Snapshot, state.Hash())
	}
}

func TestARecordKeepsTheRepositoryIDsOfTheNewestDeliveryThatChangedIt(t *testing.T) {
	t.Parallel()
	state := State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef"}
	delivered := contracts.RepositoryIDs{ID: "1296269", NodeID: "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"}
	before := state.Hash()
	if !identified(delivered, func(*State) bool { return true })(&state) {
		t.Fatal("a delivery that changed the record answers no change")
	}
	if state.RepositoryID != delivered.ID || state.RepositoryNodeID != delivered.NodeID || state.Hash() != before {
		t.Fatalf("after a delivery's write the record holds the ids %q %q and the snapshot %s, want %q %q and the snapshot %s",
			state.RepositoryID, state.RepositoryNodeID, state.Hash(), delivered.ID, delivered.NodeID, before)
	}
	if !identified(contracts.RepositoryIDs{}, func(*State) bool { return true })(&state) || state.RepositoryID != delivered.ID ||
		state.RepositoryNodeID != delivered.NodeID {
		t.Fatalf("a read's write, which names no ids, left the ids %q %q, want the delivery's", state.RepositoryID, state.RepositoryNodeID)
	}
	other := contracts.RepositoryIDs{ID: "7", NodeID: "R_other"}
	if identified(other, func(*State) bool { return false })(&state) || state.RepositoryID != delivered.ID {
		t.Fatalf("a delivery that changed nothing wrote the ids %q %q", state.RepositoryID, state.RepositoryNodeID)
	}
	sum := SummaryOf(state)
	if sum.RepositoryID != delivered.ID || sum.RepositoryNodeID != delivered.NodeID {
		t.Fatalf("the settlement names the ids %q %q, want %q %q", sum.RepositoryID, sum.RepositoryNodeID, delivered.ID, delivered.NodeID)
	}
	unnamed := State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef"}
	merged := MergeStates(unnamed, state)
	if merged.RepositoryID != delivered.ID || merged.RepositoryNodeID != delivered.NodeID {
		t.Fatalf("two records of one head, one with the ids, merge to the ids %q %q, want the delivery's", merged.RepositoryID, merged.RepositoryNodeID)
	}
}

func TestRenderSummaryMarksOnlyPreviouslyEmittedSettlementSuperseded(t *testing.T) {
	t.Parallel()
	state := State{
		Owner:      "example-org",
		Repo:       "example-repo",
		Number:     "42",
		SHA:        "abcdef",
		Generation: 7,
		Checks:     mkChecks(map[string][2]string{"build": {"completed", "success"}}),
	}
	_, neverEmittedSummary := renderOrFail(t, state)
	if neverEmittedSummary.SupersededSettlement != "" {
		t.Fatalf("never-emitted superseded_settlement = %q, want empty", neverEmittedSummary.SupersededSettlement)
	}

	state.Generation++
	_, changedButNeverEmitted := renderOrFail(t, state)
	if changedButNeverEmitted.SupersededSettlement != "" {
		t.Fatalf("generation-only superseded_settlement = %q, want empty", changedButNeverEmitted.SupersededSettlement)
	}

	if err := json.Unmarshal([]byte(`{"owner":"example-org","repo":"example-repo","number":"42","sha":"abcdef","generation":9,"emitted_count":1,"checks":{"build":{"check_run_id":900,"status":"completed","conclusion":"success"}}}`), &state); err != nil {
		t.Fatalf("decode previously emitted state: %v", err)
	}
	_, previouslyEmitted := renderOrFail(t, state)
	if previouslyEmitted.SupersededSettlement != "true" {
		t.Fatalf("previously emitted superseded_settlement = %q, want true", previouslyEmitted.SupersededSettlement)
	}
}

func TestRenderSummarySkippedKeepsAllNames(t *testing.T) {
	t.Parallel()
	spec := map[string][2]string{}
	for i := 0; i < 12; i++ {
		spec["skip-"+string(rune('a'+i))] = [2]string{"completed", "skipped"}
	}
	_, sum := renderOrFail(t, State{Owner: "o", Repo: "r", Number: "9", SHA: "sha", Checks: mkChecks(spec)})
	if sum.Skipped.Count != 12 || len(sum.Skipped.Checks) != 12 {
		t.Fatalf("skipped should keep all 12 names, got count=%d names=%d", sum.Skipped.Count, len(sum.Skipped.Checks))
	}
}

// If this test fails because it is brittle, delete it.
func TestRenderSummaryEmptyGroupsArePresent(t *testing.T) {
	t.Parallel()
	raw, sum := renderOrFail(t, State{
		Owner: "o", Repo: "r", Number: "1", SHA: "sha",
		Checks: mkChecks(map[string][2]string{"a": {"completed", "success"}, "b": {"completed", "success"}}),
	})
	assertGroup(t, "passed", sum.Passed, []string{"a", "b"})
	for _, empty := range []StatusGroup{sum.Failed, sum.Running, sum.Queued, sum.Skipped} {
		if empty.Count != 0 || len(empty.Checks) != 0 {
			t.Errorf("absent group should be count 0 / empty checks, got %+v", empty)
		}
	}
	if !strings.Contains(raw, `"failed":{"count":0,"checks":[]}`) {
		t.Errorf("expected empty failed group as {count:0,checks:[]} in %s", raw)
	}
}

func TestRenderSummaryIncludesReviewerVerdicts(t *testing.T) {
	t.Parallel()
	_, sum := renderOrFail(t, State{
		Owner: "sjawhar", Repo: "legion", Number: "42", SHA: "deadbeef",
		Checks: mkChecks(map[string][2]string{
			"tester":     {"completed", "success"},
			"architect":  {"completed", "failure"},
			"unit-tests": {"completed", "success"},
		}),
	})
	assertGroup(t, "passed", sum.Passed, []string{"tester", "unit-tests"})
	assertGroup(t, "failed", sum.Failed, []string{"architect"})
}

func TestClassify(t *testing.T) {
	t.Parallel()
	cases := []struct {
		status, conclusion string
		want               category
	}{
		{"completed", "failure", catFailed},
		{"completed", "timed_out", catFailed},
		{"completed", "cancelled", catCancelled},
		{"completed", "action_required", catFailed},
		{"completed", "startup_failure", catFailed},
		{"completed", "stale", catFailed},
		{"completed", "success", catPassed},
		{"completed", "neutral", catSkipped},
		{"completed", "skipped", catSkipped},
		{"completed", "some_future_conclusion", catFailed},
		{"completed", "", catRunning},
		{"completed", "pending", catRunning},
		{"completed", "waiting", catRunning},
		{"in_progress", "", catRunning},
		{"queued", "", catQueued},
		{"waiting", "", catQueued},
		{"requested", "", catQueued},
		{"weird_status", "", catQueued},
	}
	for _, c := range cases {
		if got := classify(Check{Status: c.status, Conclusion: c.conclusion}); got != c.want {
			t.Errorf("classify(%q,%q) = %v, want %v", c.status, c.conclusion, got, c.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestRenderSummaryCancelledAndFailingChecks(t *testing.T) {
	t.Parallel()
	state := State{
		Owner:  "example-org",
		Repo:   "example-repo",
		Number: "42",
		SHA:    "abcdef1234567",

		RunsWhole: true,
		Checks: map[string]Check{
			"cancelled-check": {CheckRunID: 1, Status: "completed", Conclusion: "cancelled"},
			"failed-check":    {CheckRunID: 2, Status: "completed", Conclusion: "failure", URL: "https://example.test/checks/failed"},
		},
	}

	raw, sum := renderOrFail(t, state)
	assertGroup(t, "cancelled", sum.Cancelled, []string{"cancelled-check"})
	_, passedSummary := renderOrFail(t, State{Checks: mkChecks(map[string][2]string{"passed": {"completed", "success"}})})
	assertGroup(t, "cancelled empty", passedSummary.Cancelled, []string{})
	if got := sum.FailingChecks; len(got) != 1 || got[0].Name != "failed-check" || got[0].URL != "https://example.test/checks/failed" {
		t.Fatalf("failing_checks = %+v", got)
	}
	if !strings.Contains(raw, `"cancelled":{"count":1,"checks":["cancelled-check"]}`) {
		t.Fatalf("cancelled group is not serialized: %s", raw)
	}
}

func TestFailedChecksMatchesTheSummary(t *testing.T) {
	t.Parallel()
	s := State{Checks: map[string]Check{}, Statuses: map[string]Status{"legacy": {State: "failure"}, "ok": {State: "success"}, "error": {State: "error"}}}
	for i := range 150 {
		s.Checks[fmt.Sprintf("check-%03d", i)] = Check{Status: "completed", Conclusion: "success"}
	}
	s.Checks["check-149"] = Check{Status: "completed", Conclusion: "failure"}
	s.Checks["check-148"] = Check{Status: "completed", Conclusion: "cancelled"}
	s.Checks["check-147"] = Check{Name: "timeout", Status: "completed", Conclusion: "timed_out"}
	want := []string{"check-148", "check-149", "error", "legacy", "timeout"}
	if got := SummaryOf(s).FailedChecks(); !slices.Equal(got, want) {
		t.Fatalf("FailedChecks = %v, want %v", got, want)
	}
	sum := SummaryOf(s)
	fromSummary := append(slices.Clone(sum.Failed.Checks), sum.Cancelled.Checks...)
	for _, status := range sum.Statuses {
		if status.State == "failure" || status.State == "error" {
			fromSummary = append(fromSummary, status.Context)
		}
	}
	sort.Strings(fromSummary)
	if !slices.Equal(fromSummary, want) {
		t.Fatalf("summary failures = %v, want %v", fromSummary, want)
	}
}
