package cistore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"
)

func mkChecks(spec map[string][2]string) map[string]Check {
	out := make(map[string]Check, len(spec))
	for name, sc := range spec {
		out[name] = Check{CheckRunID: 1, Status: sc[0], Conclusion: sc[1]}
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

// assertCounted fails unless g counts n checks and names none, as the passed group does.
func assertCounted(t *testing.T, label string, g StatusGroup, n int) {
	t.Helper()
	if g.Count != n || g.Checks == nil || len(g.Checks) != 0 {
		t.Errorf("%s = %+v, want count %d and an empty list of checks", label, g, n)
	}
}

// The passed group of a published settlement carries its count and names no check, while every
// other group keeps the full sorted list of its names beside its count: a reader names a passing
// check run from check_runs, by its conclusion word. Read from the payload's bytes, as a reader of
// the settlement reads it.
func TestThePassedGroupCarriesItsCountAndNoNames(t *testing.T) {
	state := State{
		Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef",
		Checks: mkChecks(map[string][2]string{
			"build":     {"completed", "success"},
			"review":    {"completed", "neutral"},
			"unit":      {"completed", "success"},
			"lint":      {"completed", "failure"},
			"image":     {"in_progress", ""},
			"e2e":       {"queued", ""},
			"deploy":    {"completed", "cancelled"},
			"docs":      {"completed", "skipped"},
			"bench":     {"completed", "skipped"},
			"typecheck": {"completed", "timed_out"},
		}),
	}
	env, err := settlementEnvelope(state, SummaryOf(state), 1)
	if err != nil {
		t.Fatalf("settlement: %v", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	for group, want := range map[string]string{
		"passed":    `{"count":2,"checks":[]}`,
		"failed":    `{"count":2,"checks":["lint","typecheck"]}`,
		"running":   `{"count":1,"checks":["image"]}`,
		"queued":    `{"count":1,"checks":["e2e"]}`,
		"cancelled": `{"count":1,"checks":["deploy"]}`,
		"skipped":   `{"count":3,"checks":["bench","docs","review"]}`,
	} {
		if got := string(payload[group]); got != want {
			t.Errorf("the settlement's %s group is %s, want %s", group, got, want)
		}
	}
	if !strings.HasPrefix(env.PayloadSummary, "checks settled on example-org/example-repo#42 @ abcdef: 2 passed, 2 failed, 1 cancelled, 3 skipped") {
		t.Errorf("the settlement's line %q does not count the 2 passed checks", env.PayloadSummary)
	}
}

func TestRenderSummaryJSON(t *testing.T) {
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
	assertCounted(t, "passed", sum.Passed, 1)
	assertGroup(t, "queued", sum.Queued, []string{"task-tests"})
	assertGroup(t, "skipped", sum.Skipped, []string{"docs", "lint", "review"})
}

func TestRenderSummaryCarriesTheAttemptSetSortedByName(t *testing.T) {
	_, sum := renderOrFail(t, State{
		Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef",
		Checks: map[string]Check{
			"test":  {CheckRunID: 1024, Status: "completed", Conclusion: "success"},
			"build": {CheckRunID: 900, Status: "completed", Conclusion: "success"},
			"lint":  {CheckRunID: 901, Status: "in_progress"},
		},
	})
	want := []CheckRunRef{{Name: "build", ID: 900, Conclusion: "success"}, {Name: "lint", ID: 901}, {Name: "test", ID: 1024, Conclusion: "success"}}
	if len(sum.CheckRuns) != len(want) {
		t.Fatalf("check_runs = %+v, want %+v", sum.CheckRuns, want)
	}
	for i := range want {
		if sum.CheckRuns[i] != want[i] {
			t.Fatalf("check_runs[%d] = %+v, want %+v", i, sum.CheckRuns[i], want[i])
		}
	}
}

// Each check the settlement lists in check_runs carries GitHub's own conclusion word of its run,
// as the record holds it, so a consumer names a timed-out check timed_out rather than by the
// group the listener puts it in; a completed check whose record holds no conclusion carries no
// conclusion key at all, read from the marshalled bytes rather than the struct.
func TestRenderSummaryCarriesEachCheckConclusionWord(t *testing.T) {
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

// Each check_runs entry carries the id of the App that posted its run, as a number, where the
// record names one; a record that names none, or one that is no App id, writes no app_id key,
// read from the marshalled bytes. The App is no part of the snapshot, so a record that differs from
// another by an App alone settles in the same snapshot.
func TestRenderSummaryCarriesEachRunsApp(t *testing.T) {
	t.Parallel()
	checks := map[string]Check{
		"actions": {CheckRunID: 1, Status: "completed", Conclusion: "success", AppID: "15368"},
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

func TestRenderSummaryCarriesSnapshot(t *testing.T) {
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

func TestRenderSummaryMarksOnlyPreviouslyEmittedSettlementSuperseded(t *testing.T) {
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
	// Regression: skipped must list every name, never collapse to a bare count.
	spec := map[string][2]string{}
	for i := 0; i < 12; i++ {
		spec["skip-"+string(rune('a'+i))] = [2]string{"completed", "skipped"}
	}
	_, sum := renderOrFail(t, State{Owner: "o", Repo: "r", Number: "9", SHA: "sha", Checks: mkChecks(spec)})
	if sum.Skipped.Count != 12 || len(sum.Skipped.Checks) != 12 {
		t.Fatalf("skipped should keep all 12 names, got count=%d names=%d", sum.Skipped.Count, len(sum.Skipped.Checks))
	}
}

func TestRenderSummaryEmptyGroupsArePresent(t *testing.T) {
	raw, sum := renderOrFail(t, State{
		Owner: "o", Repo: "r", Number: "1", SHA: "sha",
		Checks: mkChecks(map[string][2]string{"a": {"completed", "success"}, "b": {"completed", "success"}}),
	})
	assertCounted(t, "passed", sum.Passed, 2)
	for _, empty := range []StatusGroup{sum.Failed, sum.Running, sum.Queued, sum.Skipped} {
		if empty.Count != 0 || len(empty.Checks) != 0 {
			t.Errorf("absent group should be count 0 / empty checks, got %+v", empty)
		}
	}
	// Absent groups serialize with count + [] (stable schema), never null.
	if !strings.Contains(raw, `"failed":{"count":0,"checks":[]}`) {
		t.Errorf("expected empty failed group as {count:0,checks:[]} in %s", raw)
	}
}

func TestRenderSummaryIncludesReviewerVerdicts(t *testing.T) {
	_, sum := renderOrFail(t, State{
		Owner: "sjawhar", Repo: "legion", Number: "42", SHA: "deadbeef",
		Checks: mkChecks(map[string][2]string{
			"tester":     {"completed", "success"},
			"architect":  {"completed", "failure"},
			"unit-tests": {"completed", "success"},
		}),
	})
	assertCounted(t, "passed", sum.Passed, 2)
	assertGroup(t, "failed", sum.Failed, []string{"architect"})
}

// TestClassify holds each conclusion of a completed check to its class's group in the one table
// (cievidence.Conclusion.Class): neutral, like skipped, is no result and so skipped, and a completed
// check whose conclusion has not completed (none, pending, waiting) is running, so it holds its
// head.
func TestClassify(t *testing.T) {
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

func TestRenderSummaryCancelledAndFailingChecks(t *testing.T) {
	state := State{
		Owner:  "example-org",
		Repo:   "example-repo",
		Number: "42",
		SHA:    "abcdef1234567",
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

// TestRenderSummaryExample prints the JSON for a realistic full CI run so the
// exact checks notification shape is visible in test output (go test -tags testhooks -run Example -v).
func TestRenderSummaryExample(t *testing.T) {
	spec := map[string][2]string{
		"infra-tests":      {"completed", "failure"},
		"build-image":      {"in_progress", ""},
		"snapshots":        {"in_progress", ""},
		"classify":         {"completed", "success"},
		"detect-changes":   {"completed", "success"},
		"review":           {"completed", "success"},
		"auto-approve":     {"completed", "success"},
		"vercel":           {"completed", "success"},
		"pr-checks-result": {"completed", "success"},
		"task-tests":       {"queued", ""},
	}
	for i := 1; i <= 12; i++ {
		spec["skip-"+string(rune('a'+i-1))] = [2]string{"completed", "skipped"}
	}
	raw, _ := renderOrFail(t, State{Owner: "citest", Repo: "citest", Number: "13728", SHA: "a1b2c3d9999999", Checks: mkChecks(spec)})
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, []byte(raw), "", "  ")
	t.Logf("EXAMPLE checks notification:\n%s", pretty.String())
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
