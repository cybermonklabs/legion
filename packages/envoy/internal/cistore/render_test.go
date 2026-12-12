package cistore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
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
	assertGroup(t, "passed", sum.Passed, []string{"classify"})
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
	assertGroup(t, "passed", sum.Passed, []string{"a", "b"})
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
	assertGroup(t, "passed", sum.Passed, []string{"tester", "unit-tests"})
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
// exact checks notification shape is visible in test output (go test -run Example -v).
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

// A run GitHub concluded neutral settles in skipped, by the one table of conclusion classes
// (cievidence.Conclusion.Class: neutral and skipped are no result), never in passed, and its
// check_runs entry carries its word, neutral, so a reader tells it from a skipped run.
func TestANeutralRunSettlesSkipped(t *testing.T) {
	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 100, "success")
	observeEvidence(t, r.store, o)
	observeEvidence(t, r.store, neutralRun(t))
	settled := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), Key(o.Owner, o.Repo, o.Number, o.SHA)), "the head")
	if !slices.Equal(settled.Skipped.Checks, []string{"advice"}) || !slices.Equal(settled.Passed.Checks, []string{o.CheckName}) {
		t.Fatalf("the neutral run settled skipped %v, passed %v; want advice skipped alone", settled.Skipped.Checks, settled.Passed.Checks)
	}
	if run := runOf(t, settled, "advice"); run.Conclusion != "neutral" || run.ID != 3002 {
		t.Fatalf("the neutral run's entry is %+v, want id 3002 with the word neutral", run)
	}
}

// A name two Apps' runs share is in failed when any App's newest run of it failed, and in
// cancelled when any was cancelled, whatever the name's run of highest id came to, so one App's
// pass never hides another App's failure; failing_checks then names the failed run's link. Only an
// App's newest run counts: App A's failure at id 100 is no failure once App A passes at id 300.
func TestASharedNameIsFailedWhenAnyAppsNewestRunFailed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		runs      func(t *testing.T) []contracts.CIObservation
		failed    []string
		cancelled []string
		passed    []string
		failing   []FailingCheck
	}{
		{"App A failed below App B's pass", func(t *testing.T) []contracts.CIObservation {
			return []contracts.CIObservation{sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success")}
		}, []string{"Octocoders-linter"}, []string{}, []string{},
			[]FailingCheck{{Name: "Octocoders-linter", URL: "https://github.com/Codertocat/Hello-World/runs/100"}}},
		{"App A cancelled below App B's pass", func(t *testing.T) []contracts.CIObservation {
			return []contracts.CIObservation{sharedRun(t, sharedAppA, 100, "cancelled"), sharedRun(t, sharedAppB, 200, "success")}
		}, []string{}, []string{"Octocoders-linter"}, []string{}, []FailingCheck{}},
		{"App A's newest run passed", func(t *testing.T) []contracts.CIObservation {
			return []contracts.CIObservation{sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success"), sharedRun(t, sharedAppA, 300, "success")}
		}, []string{}, []string{}, []string{"Octocoders-linter"}, []FailingCheck{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBridgeRig(t)
			runs := tc.runs(t)
			for _, run := range runs {
				observeEvidence(t, r.store, run)
			}
			o := runs[0]
			settled := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), Key(o.Owner, o.Repo, o.Number, o.SHA)), "the head")
			if !slices.Equal(settled.Failed.Checks, tc.failed) || !slices.Equal(settled.Cancelled.Checks, tc.cancelled) ||
				!slices.Equal(settled.Passed.Checks, tc.passed) || !slices.Equal(settled.FailingChecks, tc.failing) {
				t.Fatalf("the shared name settled failed %v, cancelled %v, passed %v, failing %+v; want %v, %v, %v, %+v",
					settled.Failed.Checks, settled.Cancelled.Checks, settled.Passed.Checks, settled.FailingChecks, tc.failed, tc.cancelled, tc.passed, tc.failing)
			}
		})
	}
}

// statusItems is a settlement's statuses and all_statuses as its payload writes them, each item
// with every key it carries.
type statusItems struct {
	Statuses    []map[string]any `json:"statuses"`
	AllStatuses []map[string]any `json:"all_statuses"`
}

// A settlement's statuses keep today's meaning, each context's newest success, failure or error,
// which every deployed reader reads; all_statuses holds each context's newest status in any state,
// pending included, with its context, state, created_at, target_url, description, creator_login and
// creator_id. The statuses are sharedStatuses': 175d7a85's success, and 72bdb00e's pending, created
// later, of the same context.
func TestASettlementKeepsTerminalStatusesInStatusesAndEveryStateInAllStatuses(t *testing.T) {
	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 100, "success")
	observeEvidence(t, r.store, o)
	key := Key(o.Owner, o.Repo, o.Number, o.SHA)
	success, pending := sharedStatuses(t, o)
	pub := &recPub{}
	itemsOf := func(t *testing.T, what string) statusItems {
		t.Helper()
		onlySettlement(t, r.settleNow(t, pub, logging.New("test"), key), what)
		var items statusItems
		if err := json.Unmarshal([]byte(pub.last().Payload), &items); err != nil {
			t.Fatal(err)
		}
		return items
	}
	terminal := []map[string]any{{"context": "legion/tester", "state": "success", "created_at": "2026-09-13T10:34:11Z"}}

	if _, err := r.writer.RecordStatus(t.Context(), success); err != nil {
		t.Fatal(err)
	}
	items := itemsOf(t, "the head with its success")
	if want := []map[string]any{{"context": "legion/tester", "state": "success", "created_at": "2026-09-13T10:34:11Z",
		"target_url":    "https://github.com/sjawhar/legion/pull/1019#issuecomment-5652735817",
		"description":   "LEGION-54 #1019 PASS: 3 docs files only; 1.20.1 = tag parent b3f5870a; one history 1.18.2; acceptance 7 first-try gh+push; CI green",
		"creator_login": "trajectory-s-legion-implementer[bot]", "creator_id": float64(271566630)}}; !reflect.DeepEqual(items.Statuses, terminal) || !reflect.DeepEqual(items.AllStatuses, want) {
		t.Fatalf("the settlement names statuses %v and all_statuses %v, want %v and %v", items.Statuses, items.AllStatuses, terminal, want)
	}

	if _, err := r.writer.RecordStatus(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	items = itemsOf(t, "the head with a newer pending status")
	if want := []map[string]any{{"context": "legion/tester", "state": "pending", "created_at": "2026-10-30T17:36:45Z", "target_url": "",
		"description": "held so the arm can be driven", "creator_login": "legion-implementer[bot]", "creator_id": float64(343353655)}}; !reflect.DeepEqual(items.Statuses, terminal) || !reflect.DeepEqual(items.AllStatuses, want) {
		t.Fatalf("the settlement names statuses %v and all_statuses %v, want %v and %v", items.Statuses, items.AllStatuses, terminal, want)
	}
}

// mainPublished is testdata/main-build's record name as it stood when main's summary loop
// published it, and the envelope main published of it: settled-with-claim.json is the record main
// read inside that publish, and verified-and-marked.json the record after its mark, which counted
// the settlement and marked it settled (capture.txt).
func mainPublished(t *testing.T, name string) (State, contracts.Envelope) {
	t.Helper()
	var st State
	if err := json.Unmarshal(mainBuildFile(t, name+".json"), &st); err != nil {
		t.Fatal(err)
	}
	if st.SettledEmitted {
		st.SettledEmitted, st.EmittedCount = false, st.EmittedCount-1
	}
	var env contracts.Envelope
	if err := json.Unmarshal(mainBuildFile(t, name+".envelope.json"), &env); err != nil {
		t.Fatal(err)
	}
	return st, env
}

// The settled checks envelope keeps main's identity and order fields: of each record main
// published (mainPublished), this build's envelope has main's topic, dedupe key, payload summary and
// payload byte for byte, its generation, snapshot and check runs among them. A record with a shared
// name settles under the name's run of highest id, App B's at id 400, and when App A's newest run of
// the name changes below it, from a failure at 100 to a pass at 300, the snapshot moves and the
// settlement that follows keeps the id 400 at the next generation.
func TestTheSettlementKeepsItsIdentityFields(t *testing.T) {
	for _, name := range []string{"settled-with-claim", "verified-and-marked"} {
		st, main := mainPublished(t, name)
		ours, err := settlementEnvelope(st, main.IssuedAt)
		if err != nil {
			t.Fatal(err)
		}
		if ours.Topic != main.Topic || ours.DedupeKey != main.DedupeKey || ours.PayloadSummary != main.PayloadSummary || ours.Payload != main.Payload {
			t.Fatalf("%s: this build's envelope\n%+v\nis not main's\n%+v", name, ours, main)
		}
	}

	r := newBridgeRig(t)
	o := sharedRun(t, sharedAppA, 100, "failure")
	observeEvidence(t, r.store, o)
	observeEvidence(t, r.store, sharedRun(t, sharedAppB, 400, "success"))
	key := Key(o.Owner, o.Repo, o.Number, o.SHA)
	pub := &recPub{}
	first := onlySettlement(t, r.settleNow(t, pub, logging.New("test"), key), "the shared name")
	observeEvidence(t, r.store, sharedRun(t, sharedAppA, 300, "success"))
	second := onlySettlement(t, r.settleNow(t, pub, logging.New("test"), key), "the shared name after App A's newest run changed")
	if !slices.Equal(first.CheckRuns, second.CheckRuns) || runOf(t, second, o.CheckName).ID != 400 || second.Snapshot == first.Snapshot ||
		second.Generation <= first.Generation || !slices.Equal(first.Failed.Checks, []string{o.CheckName}) || !slices.Equal(second.Passed.Checks, []string{o.CheckName}) {
		t.Fatalf("App A's newest run changed below the name's run of highest id:\nfirst  %+v\nsecond %+v", first, second)
	}
	if want := fmt.Sprintf("github.checks.%s/%s.pr.%s.%s.g%d", o.Owner, o.Repo, o.Number, o.SHA, second.Generation); pub.last().DedupeKey != want {
		t.Fatalf("the second settlement's dedupe key is %s, want %s", pub.last().DedupeKey, want)
	}
}

// mainClassify is main's classify (testdata/main-build/render.go.txt, captured verbatim from
// main at the merge base), read with go/parser: the group named by each conclusion word its
// switch over a completed check's conclusion names and the group of any other word, and the same
// for its switch over the status of a check that has not completed.
type mainClassify struct {
	conclusions, statuses        map[string]string
	otherConclusion, otherStatus string
}

func readMainClassify(t *testing.T) mainClassify {
	t.Helper()
	captured := string(mainBuildFile(t, "render.go.txt"))
	_, source, _ := strings.Cut(captured, "\n")
	file, err := parser.ParseFile(token.NewFileSet(), "render.go.txt", "package cistore\n"+source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	read := mainClassify{conclusions: map[string]string{}, statuses: map[string]string{}}
	cases := func(sw *ast.SwitchStmt, named map[string]string, other *string) {
		for _, stmt := range sw.Body.List {
			clause := stmt.(*ast.CaseClause)
			group := clause.Body[0].(*ast.ReturnStmt).Results[0].(*ast.Ident).Name
			if clause.List == nil {
				*other = group
			}
			for _, expr := range clause.List {
				word, err := strconv.Unquote(expr.(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				named[word] = group
			}
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "classify" {
			continue
		}
		completed := fn.Body.List[0].(*ast.IfStmt).Body.List[0].(*ast.SwitchStmt)
		cases(completed, read.conclusions, &read.otherConclusion)
		cases(fn.Body.List[1].(*ast.SwitchStmt), read.statuses, &read.otherStatus)
	}
	if len(read.conclusions) == 0 || len(read.statuses) == 0 || read.otherConclusion == "" || read.otherStatus == "" {
		t.Fatalf("render.go.txt holds no classify of main's: %+v", read)
	}
	return read
}

// categoryNames is each group's name as main's source spells it.
var categoryNames = map[category]string{
	catPassed: "catPassed", catFailed: "catFailed", catRunning: "catRunning",
	catQueued: "catQueued", catCancelled: "catCancelled", catSkipped: "catSkipped",
}

// funcSource is the source of function name of the Go file src, from its parameters to its closing
// brace: everything but its doc comment, the word func and its name.
func funcSource(t *testing.T, src []byte, name string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return string(src[fset.Position(fn.Type.Params.Pos()).Offset:fset.Position(fn.End()).Offset])
		}
	}
	t.Fatalf("the source declares no function %s", name)
	return ""
}

// The groups this build computes main's settlement of a record with are main's fold of the same
// record: buildBeforeClassify is main's classify (testdata/main-build/render.go.txt) word for
// word, but for its name; for each record main published (mainPublished), the settlement main's
// groups give it (BuildBeforesSettlement) is main's payload byte for byte; and buildBeforeClassify
// groups each conclusion word and status main's classify names, any other word and status among
// them, as main's classify does (readMainClassify), a neutral run in passed among them. This build
// decides by these groups only whether its own differ from a settlement main published (D13).
func TestTheBuildBeforesGroupsAreItsFoldOfTheSameRecord(t *testing.T) {
	_, captured, _ := strings.Cut(string(mainBuildFile(t, "render.go.txt")), "\n")
	ours, err := os.ReadFile("render.go")
	if err != nil {
		t.Fatal(err)
	}
	if main, copied := funcSource(t, []byte("package cistore\n"+captured), "classify"), funcSource(t, ours, "buildBeforeClassify"); copied != main {
		t.Fatalf("buildBeforeClassify is not main's classify word for word:\n%s\nmain's:\n%s", copied, main)
	}
	for _, name := range []string{"settled-with-claim", "verified-and-marked"} {
		st, main := mainPublished(t, name)
		payload, err := json.Marshal(BuildBeforesSettlement(st))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(payload, []byte(main.Payload)) {
			t.Fatalf("%s: main's groups give\n%s\nmain published\n%s", name, payload, main.Payload)
		}
	}

	main := readMainClassify(t)
	const unknownWord, unknownStatus = "a_conclusion_github_adds_later", "a_status_github_adds_later"
	for word, want := range main.conclusions {
		if got := categoryNames[buildBeforeClassify(Check{Status: "completed", Conclusion: word})]; got != want {
			t.Errorf("main groups a completed run concluded %q %s, buildBeforeClassify %s", word, want, got)
		}
	}
	if got := categoryNames[buildBeforeClassify(Check{Status: "completed", Conclusion: unknownWord})]; got != main.otherConclusion {
		t.Errorf("main groups a word it does not name %s, buildBeforeClassify %s", main.otherConclusion, got)
	}
	for status, want := range main.statuses {
		if got := categoryNames[buildBeforeClassify(Check{Status: status})]; got != want {
			t.Errorf("main groups a run in status %q %s, buildBeforeClassify %s", status, want, got)
		}
	}
	if got := categoryNames[buildBeforeClassify(Check{Status: unknownStatus})]; got != main.otherStatus {
		t.Errorf("main groups a status it does not name %s, buildBeforeClassify %s", main.otherStatus, got)
	}
	if main.conclusions["neutral"] != "catPassed" {
		t.Fatalf("main's captured classify groups neutral %s, want passed: the capture is not main's", main.conclusions["neutral"])
	}
}
