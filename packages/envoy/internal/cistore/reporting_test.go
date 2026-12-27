package cistore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func reportingCheck(id checkRunID, suite, conclusion, start string, attempt int) Check {
	return Check{Name: "test", CheckRunID: id, AppID: contracts.GithubActionsAppID, SuiteID: suite,
		Status: "completed", Conclusion: conclusion, StartedAt: start, CompletedAt: "2026-12-18T23:05:00Z",
		ObservedAt: "2026-12-18T23:05:00Z", RunAttempt: attempt, URL: fmt.Sprintf("https://example.test/checks/%d", id)}
}

func reportingState(runs ...Check) State {
	st := State{Owner: "example-org", Repo: "example-repo", Number: "42", SHA: "abcdef1234567890", RunsWhole: true,
		Checks: map[string]Check{}, Runs: map[string][]Check{}, Suites: map[string]Suite{}, SuiteFacts: map[string]SuiteFacts{}}
	for _, run := range runs {
		if previous, held := st.Checks[run.Name]; held {
			if previous.CheckRunID > run.CheckRunID {
				st.Runs[run.Name] = append(st.Runs[run.Name], run)
				continue
			}
			st.Runs[run.Name] = append(st.Runs[run.Name], previous)
		}
		st.Checks[run.Name] = run
	}
	for _, run := range runs {
		suite := st.Suites[run.SuiteID]
		suite.ID, suite.AppID, suite.Status, suite.ObservedAt = run.SuiteID, run.AppID, "completed", "2026-12-18T23:10:00Z"
		suite.LatestRuns++
		suite.CompletedAttempt = max(suite.CompletedAttempt, run.RunAttempt)
		st.Suites[run.SuiteID] = suite
		st.SuiteFacts[run.SuiteID] = SuiteFacts{Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: run.SuiteID,
			Attempts: []Attempt{{Number: max(1, run.RunAttempt), StartedAt: "2026-12-18T23:00:00Z"}}}
	}
	return st
}

func reportingIDs(t *testing.T, st State) (current, unresolved []uint64) {
	t.Helper()
	raw, err := json.Marshal(SummaryOf(st))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Details []struct {
			ID          uint64 `json:"id"`
			Disposition string `json:"disposition"`
		} `json:"check_run_details"`
		Superseded []uint64 `json:"superseded_run_ids"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	accounted := slices.Clone(payload.Superseded)
	for _, detail := range payload.Details {
		accounted = append(accounted, detail.ID)
	}
	var recorded []uint64
	for run := range st.eachRun() {
		recorded = append(recorded, uint64(run.CheckRunID))
	}
	slices.Sort(accounted)
	slices.Sort(recorded)
	if !slices.IsSorted(payload.Superseded) || !slices.Equal(accounted, slices.Compact(recorded)) {
		t.Fatalf("the settlement lists or names as superseded %v, want each recorded run %v once", accounted, recorded)
	}
	for _, detail := range payload.Details {
		switch detail.Disposition {
		case "current":
			current = append(current, detail.ID)
		case "unresolved":
			unresolved = append(unresolved, detail.ID)
		default:
			t.Fatalf("run %d has disposition %q", detail.ID, detail.Disposition)
		}
	}
	return current, unresolved
}

func TestCurrentRunsUseWholeNewestAttemptMembership(t *testing.T) {
	for _, tc := range []struct {
		name                string
		runs                []Check
		count               int
		attempts            []Attempt
		current, unresolved []uint64
	}{
		{"attempt one keeps every same named ID", []Check{reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 0), reportingCheck(102, "501", "success", "2026-12-18T21:56:00Z", 0)}, 2, []Attempt{{Number: 1}}, []uint64{101, 102}, nil},
		{"whole rerun retires cancelled job without a replacement name", []Check{reportingCheck(101, "501", "cancelled", "2026-12-18T21:55:12Z", 1), reportingCheck(201, "501", "success", "2026-12-18T23:00:16Z", 2)}, 1, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{201}, nil},
		{"copied partial rerun keeps unchanged starts", []Check{reportingCheck(1000023, "501", "success", "2026-12-18T21:55:12Z", 1), reportingCheck(1000035, "501", "success", "2026-12-18T21:55:12Z", 2), reportingCheck(1000036, "501", "failure", "2026-12-18T23:00:16Z", 2)}, 2, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{1000035, 1000036}, nil},
		{"incomplete rerun retains unplaced sibling unresolved", []Check{reportingCheck(101, "501", "success", "2026-12-18T21:55:12Z", 0), reportingCheck(201, "501", "success", "2026-12-18T23:00:16Z", 2)}, 2, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{201}, []uint64{101}},
		{"incomplete rerun retains known earlier sibling unresolved", []Check{reportingCheck(101, "501", "success", "2026-12-18T21:55:12Z", 1), reportingCheck(201, "501", "success", "2026-12-18T23:00:16Z", 2)}, 2, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{201}, []uint64{101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := reportingState(tc.runs...)
			if strings.Contains(tc.name, "without a replacement name") {
				old := st.Runs["test"][0]
				delete(st.Runs, "test")
				old.Name = "retired-job"
				st.Checks[old.Name] = old
			}
			facts := st.SuiteFacts["501"]
			facts.Attempts = tc.attempts
			st.SuiteFacts["501"] = facts
			suite := st.Suites["501"]
			suite.LatestRuns = tc.count
			st.Suites["501"] = suite
			current, unresolved := reportingIDs(t, st)
			if !slices.Equal(current, tc.current) || !slices.Equal(unresolved, tc.unresolved) {
				t.Fatalf("current %v unresolved %v, want %v and %v", current, unresolved, tc.current, tc.unresolved)
			}
			if len(tc.unresolved) > 0 && publishable(st, "") {
				t.Fatal("incomplete attempt is ready to settle")
			}
			st.RunsWhole = false
			if current, unresolved = reportingIDs(t, st); len(current) != 0 || len(unresolved) != len(tc.runs) {
				t.Fatalf("with its run list incomplete the record reports %v current and %v unresolved, want all %d runs unresolved", current, unresolved, len(tc.runs))
			}
		})
	}
}

func TestWorkflowReplacementRequiresEveryStrictlyLaterStart(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		oldStarts, newStarts []string
		newConclusions       []string
		path, event          string
		incomplete           string
		want                 []uint64
	}{
		{"later whole group replaces cancellation", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{201}},
		{"overlapping siblings preserve earlier failure", []string{"2026-12-18T21:55:12Z", "2026-12-18T23:01:00Z"}, []string{"2026-12-18T23:00:16Z", "2026-12-18T23:02:00Z"}, []string{"success", "success"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 102, 201, 202}},
		{"late partial rerun includes copied earlier sibling", []string{"2026-12-18T21:56:00Z"}, []string{"2026-12-18T21:55:12Z", "2026-12-18T23:00:16Z"}, []string{"success", "success"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 201, 202}},
		{"equal starts preserve both groups", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T21:55:12Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 201}},
		{"missing old start preserves both groups", []string{""}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 201}},
		{"missing new start preserves both groups", []string{"2026-12-18T21:55:12Z"}, []string{""}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 201}},
		{"passed and skipped cannot hide earlier failure", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z", "2026-12-18T23:00:17Z"}, []string{"success", "skipped"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 201, 202}},
		{"different file remains independent", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/grade.yaml", "pull_request", "", []uint64{101, 201}},
		{"different trigger remains independent", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "push", "", []uint64{101, 201}},
		{"incomplete later group cannot replace", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "502", []uint64{101, 201}},
		{"a later group beside a run left out of its suite cannot replace", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "left out of 502", []uint64{101, 201}},
		{"an earlier group beside a run left out of its suite cannot be replaced", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "left out of 501", []uint64{101, 201}},
		{"incomplete earlier group cannot be replaced", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "501", []uint64{101, 201}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var runs []Check
			for i, start := range tc.oldStarts {
				runs = append(runs, reportingCheck(checkRunID(101+i), "501", "failure", start, 1))
			}
			for i, start := range tc.newStarts {
				runs = append(runs, reportingCheck(checkRunID(201+i), "502", tc.newConclusions[i], start, 1))
			}
			st := reportingState(runs...)
			facts := st.SuiteFacts["502"]
			facts.Path, facts.Event = tc.path, tc.event
			st.SuiteFacts["502"] = facts
			if id, found := strings.CutPrefix(tc.incomplete, "left out of "); found {
				suite := st.Suites[id]
				suite.LatestRuns++
				st.Suites[id], st.DroppedRuns = suite, map[string][]checkRunID{id: {299}}
			} else if tc.incomplete != "" {
				suite := st.Suites[tc.incomplete]
				suite.LatestRuns++
				st.Suites[tc.incomplete] = suite
			}
			current, unresolved := reportingIDs(t, st)
			if !slices.Equal(current, tc.want) || len(unresolved) != 0 {
				t.Fatalf("current %v unresolved %v, want %v", current, unresolved, tc.want)
			}
		})
	}
}

func TestARunOfNoAppLeavesTheGroupsOfItsNameUnresolved(t *testing.T) {
	unnamed := reportingCheck(90, "", "failure", "2026-12-18T20:00:00Z", 0)
	unnamed.AppID = ""
	st := reportingState(reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 1), reportingCheck(201, "502", "success", "2026-12-18T23:00:16Z", 1))
	if current, _ := reportingIDs(t, st); !slices.Equal(current, []uint64{201}) {
		t.Fatalf("current %v, want the later workflow run's group alone", current)
	}
	st.Runs["test"] = append(st.Runs["test"], unnamed)
	if current, unresolved := reportingIDs(t, st); len(current) != 0 || !slices.Equal(unresolved, []uint64{90, 101, 201}) {
		t.Fatalf("beside a run of no recorded App current %v and unresolved %v, want each run unresolved", current, unresolved)
	}
}

func TestMissingActionsFactsAreUnresolvedUntilKnown(t *testing.T) {
	for _, missing := range []string{"path", "event", "attempt"} {
		t.Run(missing, func(t *testing.T) {
			suite := "502"
			if missing == "attempt" {
				suite = "501"
			}
			st := reportingState(reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 0), reportingCheck(102, suite, "success", "2026-12-18T21:55:12Z", 0))
			facts := st.SuiteFacts[suite]
			switch missing {
			case "path":
				facts.Path = ""
			case "event":
				facts.Event = ""
			case "attempt":
				facts.Attempts = nil
			}
			st.SuiteFacts[suite] = facts
			current, unresolved := reportingIDs(t, st)
			if len(current) != 0 || !slices.Equal(unresolved, []uint64{101, 102}) {
				t.Fatalf("missing %s: current %v unresolved %v", missing, current, unresolved)
			}
			if strings.Contains(settledPayloadSummary(SummaryOf(st)), "2 passed") {
				t.Fatal("unresolved runs counted as passed")
			}
			facts.Path, facts.Event, facts.Attempts = ".github/workflows/ci.yaml", "pull_request", []Attempt{{Number: 1}}
			st.SuiteFacts[suite] = facts
			current, unresolved = reportingIDs(t, st)
			if !slices.Equal(current, []uint64{101, 102}) || len(unresolved) != 0 {
				t.Fatalf("resolved current %v unresolved %v", current, unresolved)
			}
		})
	}
}

func TestOtherAppsReportTheirNewestRunIndependently(t *testing.T) {
	first := reportingCheck(101, "501", "failure", "", 0)
	first.AppID = "57789"
	second := reportingCheck(102, "502", "success", "", 0)
	second.AppID = "271000"
	older := first
	older.CheckRunID = 100
	older.Conclusion = "cancelled"
	st := reportingState(older, first, second)
	current, unresolved := reportingIDs(t, st)
	if !slices.Equal(current, []uint64{101, 102}) || len(unresolved) != 0 {
		t.Fatalf("current %v unresolved %v", current, unresolved)
	}
	first.Status, first.Conclusion = "queued", ""
	st = reportingState(older, first, second)
	if !waitsOnRun(currentRuns(st)) || !waitsOnAnEnd(st) || publishable(st, "") {
		t.Fatal("another App's hidden queued run does not hold settlement")
	}
	if !SettlementReady(st) {
		t.Fatal("the exported readiness, which required checks read, asks more than the newest run of each name")
	}
}

func TestRunSummaryRequiresReadableNonemptyDetails(t *testing.T) {
	empty := SummaryOf(State{Checks: map[string]Check{"test": {Status: "completed", Conclusion: "success"}}})
	if empty.Passed.Count != 1 || len(empty.CheckRunDetails) != 0 || empty.RunCounts != nil || !strings.Contains(settledPayloadSummary(empty), "unknown") {
		t.Fatalf("green legacy observation without run identities became complete evidence: %+v", empty)
	}
	for _, details := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`[]`), json.RawMessage(`"unreadable"`)} {
		wire := map[string]any{
			"passed":     StatusGroup{Count: 2, Checks: []string{"build", "test"}},
			"run_counts": map[string]int{"passed": 2},
		}
		if details != nil {
			wire["check_run_details"] = details
		}
		raw, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		var sum Summary
		if err := json.Unmarshal(raw, &sum); err != nil {
			t.Fatalf("unreadable reporting evidence rejected legacy payload: %v", err)
		}
		headline := settledPayloadSummary(sum)
		if !strings.Contains(headline, "unknown") || strings.Contains(headline, "2 passed") {
			t.Fatalf("missing evidence reads %q", headline)
		}
	}
	st := reportingState(reportingCheck(101, "501", "failure", "", 1), reportingCheck(102, "501", "success", "", 1))
	raw, err := json.Marshal(SummaryOf(st))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, counts := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`"unreadable"`), json.RawMessage(`{"passed":"unreadable"}`)} {
		delete(wire, "run_counts")
		if counts != nil {
			wire["run_counts"] = counts
		}
		raw, err = json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		var sum Summary
		if err := json.Unmarshal(raw, &sum); err != nil {
			t.Fatalf("malformed counts discarded details: %v", err)
		}
		headline := settledPayloadSummary(sum)
		if !strings.Contains(headline, "1 passed") || !strings.Contains(headline, "1 failed") {
			t.Fatalf("readable pair with counts %s reads %q", counts, headline)
		}
	}
}

func TestReportingSnapshotPreservesUnaffectedHashes(t *testing.T) {
	st := reportingState(reportingCheck(101, "501", "success", "", 1))
	baseline := st.Hash()
	facts := st.SuiteFacts["501"]
	facts.Path = ".github/workflows/renamed.yaml"
	st.SuiteFacts["501"] = facts
	if st.Hash() != baseline {
		t.Fatal("single-run workflow label moved hash")
	}
	bot := reportingCheck(102, "502", "failure", "", 1)
	bot.Name = "merge-bot"
	bot.MergeBot = true
	st.Checks[bot.Name] = bot
	if st.Hash() != baseline {
		t.Fatal("merge-bot changed semantic hash")
	}
	window := bot
	window.Name = "merge-window"
	window.MergeBot = false
	window.MergeWindow = true
	st.Checks[window.Name] = window
	if st.Hash() != baseline {
		t.Fatal("merge-window changed semantic hash")
	}
	duplicate := st.Checks["test"]
	st.Runs["test"] = []Check{duplicate}
	if st.Hash() != baseline {
		t.Fatal("duplicate ID changed semantic hash")
	}
	want := []CheckRunRef{
		{Name: "merge-bot", ID: 102, Conclusion: "failure", AppID: 15368},
		{Name: "merge-window", ID: 102, Conclusion: "failure", AppID: 15368},
		{Name: "test", ID: 101, Conclusion: "success", AppID: 15368},
	}
	if got := SummaryOf(st).CheckRuns; !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy projection changed: %+v", got)
	}
	st.RunsWhole = false
	if st.Hash() != baseline {
		t.Fatal("census completeness changed the canonical hash")
	}
}

const (
	earlierRerunRecord = `{"owner":"example-org","repo":"example-repo","number":"42","sha":"abcdef1234567890","runs_whole":true,"webhook":true,"settled_emitted":true,
		"checks":{"test":{"name":"test","check_run_id":301,"app_id":"15368","suite_id":"501","status":"completed","conclusion":"cancelled","started_at":"2026-12-18T21:00:00Z"}},
		"runs":{"test":[{"name":"test","check_run_id":201,"app_id":"15368","suite_id":"501","status":"completed","conclusion":"success","started_at":"2026-12-18T22:01:00Z","run_attempt":2}]},
		"suites":{"501":{"id":"501","app_id":"15368","status":"completed","conclusion":"success","observed_at":"2026-12-18T22:06:00Z","latest_runs":1}},
		"suite_facts":{"501":{"path":".github/workflows/ci.yaml","event":"pull_request","run_id":"701","attempts":[{"number":1,"started_at":"2026-12-18T21:00:00Z"},{"number":2,"started_at":"2026-12-18T22:00:00Z"}]}}}`
	earlierRerunHash = "8930ebb9c77b3e139358d756c7f1b65b70f8dc913b9f8e368c92b5abcdc8a401"
)

func TestASettlementTheEarlierBuildVerifiedStandsUntilItsRecordChanges(t *testing.T) {
	for _, tc := range []struct{ name, record, settledHash string }{
		{"two workflows share a check name", `{"owner":"example-org","repo":"example-repo","number":"42","sha":"abcdef1234567890","runs_whole":true,"webhook":true,"settled_emitted":true,
		"checks":{"test":{"name":"test","check_run_id":102,"app_id":"15368","suite_id":"502","status":"completed","conclusion":"success","started_at":"2026-12-18T22:00:00Z"}},
		"runs":{"test":[{"name":"test","check_run_id":101,"app_id":"15368","suite_id":"501","status":"completed","conclusion":"failure","started_at":"2026-12-18T21:00:00Z"}]},
		"suites":{"501":{"id":"501","app_id":"15368","status":"completed","conclusion":"failure"},"502":{"id":"502","app_id":"15368","status":"completed","conclusion":"success"}}}`,
			"a677e1c5d245c118c7f2838c0c682792d5088f4e1700933ce8d8863c3dd75d1f"},
		{"a rerun replaced the run its name shows", earlierRerunRecord, earlierRerunHash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var st State
			if err := json.Unmarshal([]byte(tc.record), &st); err != nil {
				t.Fatal(err)
			}
			if st.Hash() == tc.settledHash {
				t.Fatal("the record hashes as the earlier build hashed it, so it does not exercise an upgrade")
			}
			st.SettledHash = tc.settledHash
			if !st.VerifiedSettlementStands() {
				t.Fatal("an unchanged record lost the settlement the earlier build verified")
			}
			settled := st
			settled.unverify()
			settled.verifiedAt(settled.Hash())
			if settled.SettledHash != tc.settledHash || !settled.VerifiedSettlementStands() || !settled.resettles(settled.Hash()) {
				t.Fatalf("this build's verified settlement leaves settled_hash %q, want the earlier build's own hash %q of the same record", settled.SettledHash, tc.settledHash)
			}
			hidden := slices.Clone(settled.Runs["test"])
			hidden[0].Conclusion = "timed_out"
			settled.Runs = map[string][]Check{"test": hidden}
			if settled.VerifiedSettlementStands() {
				t.Fatal("a changed hidden run kept the settlement verified before the change")
			}
			run := st.Checks["test"]
			run.Conclusion = "failure"
			st.Checks["test"] = run
			if st.VerifiedSettlementStands() {
				t.Fatal("a changed record kept the settlement verified before the change")
			}
		})
	}
	if (State{}).VerifiedSettlementStands() {
		t.Fatal("a record that names no verified settlement claims one")
	}
}

func TestDistinctRunLifecyclePublishesHiddenChangesAndRespectsBounds(t *testing.T) {
	t.Run("run 700 rerun fails after run 701 passed and holds while queued", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(90)
		recordWorkflowDelivery(t, r, h, "501", "ci", 700, 1)
		r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
		recordWorkflowDelivery(t, r, h, "502", "ci", 701, 1)
		r.record(actionsRun(h, "test", 102, "502", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:46:00Z"))
		if got := r.settle(h); got != 1 || len(r.settled().CheckRunDetails) != 1 || r.settled().CheckRunDetails[0].ID != 102 {
			t.Fatalf("initial run 701 replacement published %d: %+v", got, r.settled().CheckRunDetails)
		}
		recordWorkflowDelivery(t, r, h, "501", "ci", 700, 2)
		queued := actionsRun(h, "test", 103, "501", "", "")
		queued.Status = "queued"
		r.record(queued)
		r.job(h, 103, 2)
		if got := r.settle(h); got != 1 {
			t.Fatalf("queued rerun 700 published %d settlements, want still 1", got)
		}
		failed := actionsRun(h, "test", 103, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
		failed.Conclusion = "failure"
		r.record(failed, completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
		if got := r.settle(h); got != 2 {
			t.Fatalf("failed rerun 700 published %d settlements, want 2", got)
		}
		got := r.settled()
		if len(got.CheckRunDetails) != 1 || got.CheckRunDetails[0].ID != 103 || got.CheckRunDetails[0].WorkflowRunID != "700" || got.RunCounts.Failed != 1 {
			t.Fatalf("rerun 700 did not replace run 701: %+v", got)
		}
	})

	t.Run("partial newest attempt holds then settles once missing failure arrives", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(91)
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
		r.record(
			actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"),
			actionsRun(h, "test", 102, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"),
			completedSuite(h, "501", 2, "2026-11-19T15:37:00Z"),
		)
		if got := r.settle(h); got != 1 {
			t.Fatalf("attempt 1 published %d settlements, want 1", got)
		}
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
		r.record(actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
		r.job(h, 201, 2)
		r.record(completedSuite(h, "501", 2, "2026-11-19T16:06:00Z"))
		if got := r.settle(h); got != 1 {
			t.Fatalf("partial attempt 2 published %d settlements, want still 1", got)
		}
		failed := actionsRun(h, "test", 202, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:30Z")
		failed.Conclusion = "failure"
		r.record(failed)
		r.job(h, 202, 2)
		if got := r.settle(h); got != 2 {
			t.Fatalf("completed attempt 2 published %d settlements, want 2", got)
		}
		got := r.settled()
		if len(got.CheckRunDetails) != 2 || got.CheckRunDetails[0].ID != 201 || got.CheckRunDetails[1].ID != 202 || got.RunCounts.Failed != 1 || got.RunCounts.Unresolved != 0 {
			t.Fatalf("settled attempt 2 retained old runs or lost failure: %+v", got)
		}
	})

	t.Run("newest rerun without a member count holds until counted", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(104)
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
		r.record(actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
		r.job(h, 201, 2)
		r.record(completedSuite(h, "501", 0, "2026-11-19T16:06:00Z"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("newest attempt with unknown membership published %d settlements, want none", got)
		}
		r.record(completedSuite(h, "501", 1, "2026-11-19T16:07:00Z"))
		if got := r.settle(h); got != 1 || len(r.settled().CheckRunDetails) != 1 ||
			r.settled().CheckRunDetails[0].ID != 201 || r.settled().RunCounts.Passed != 1 {
			t.Fatalf("counted newest attempt published %d settlements with %+v", got, r.settled())
		}
	})

	t.Run("late hidden failure, label no-rearm, unresolved hold and restart roundtrip", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(92)
		recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 701, 1)
		recordWorkflowDelivery(t, r, h, "502", "grade-tests", 702, 1)
		r.record(
			actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"),
			actionsRun(h, "test", 102, "502", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"),
			completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"),
			completedSuite(h, "502", 1, "2026-11-19T15:37:00Z"),
		)
		if got := r.settle(h); got != 1 {
			t.Fatalf("initial pair published %d settlements, want 1", got)
		}
		before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		recordWorkflowDelivery(t, r, h, "501", "renamed-label", 701, 1)
		if got := r.settle(h); got != 1 {
			t.Fatalf("label-only update published %d settlements, want still 1", got)
		}
		afterLabel := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if afterLabel.Generation != before.Generation || afterLabel.SuiteFacts["501"].Name != "renamed-label" {
			t.Fatalf("label update moved generation %d->%d or dropped name %q", before.Generation, afterLabel.Generation, afterLabel.SuiteFacts["501"].Name)
		}
		late := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:40:00Z")
		late.Conclusion = "failure"
		r.record(late)
		if got := r.settle(h); got != 2 {
			t.Fatalf("late hidden failure published %d settlements, want 2", got)
		}
		got := r.settled()
		if got.RunCounts.Failed != 1 || got.CheckRunDetails[0].Workflow != "renamed-label" {
			t.Fatalf("late settlement lost failure or preserved name: %+v", got)
		}
		var roundtrip State
		raw, _ := json.Marshal(getState(t, r.store, h.owner, h.repo, h.number, h.sha))
		if err := json.Unmarshal(raw, &roundtrip); err != nil {
			t.Fatalf("restart roundtrip decode: %v", err)
		}
		if SummaryOf(roundtrip).CheckRunDetails[0].Workflow != "renamed-label" {
			t.Fatalf("restart roundtrip lost workflow label: %+v", SummaryOf(roundtrip).CheckRunDetails)
		}
	})

	t.Run("unresolved queued run prevents settlement until completed and resolved", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(93)
		queued := actionsRun(h, "test", 101, "501", "", "")
		queued.Status = "queued"
		r.record(queued, actionsRun(h, "test", 102, "502", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"),
			completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:37:00Z"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("hidden queued unresolved run published %d settlements, want 0", got)
		}
		failed := actionsRun(h, "test", 101, "501", "2026-11-19T15:31:00Z", "2026-11-19T15:38:00Z")
		failed.Conclusion = "failure"
		r.record(failed)
		if got := r.settle(h); got != 1 || r.settled().RunCounts.Unresolved != 2 {
			t.Fatalf("unresolved pair published %d with %+v", got, r.settled().RunCounts)
		}
		recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 701, 1)
		recordWorkflowDelivery(t, r, h, "502", "grade-tests", 702, 1)
		if got := r.settle(h); got != 2 || r.settled().RunCounts.Unresolved != 0 || r.settled().RunCounts.Failed != 1 {
			t.Fatalf("late workflow facts published %d with %+v", got, r.settled().RunCounts)
		}
	})
}

func TestDistinctRunReportingSurvivesStoreReopen(t *testing.T) {
	r, h := newMissedRig(t), missedHead(94)
	first := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	first.Conclusion = "failure"
	r.record(first, actionsRun(h, "test", 102, "502", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"),
		completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:37:00Z"))
	recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 701, 1)
	recordWorkflowDelivery(t, r, h, "502", "grade-tests", 702, 1)
	if got := r.settle(h); got != 1 {
		t.Fatalf("initial pair published %d settlements, want 1", got)
	}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reopened := openStore(t, conn, WithClock(r.fake), WithVerify(false))
	awaitRowAtStored(t, reopened, h)
	pub := &recPub{}
	runSummaryTick(reopened, pub, heldDebounce, r.logger)
	if pub.count() != 0 {
		t.Fatalf("reopened store republished unchanged settled pair %d times", pub.count())
	}
	first.Conclusion, first.CompletedAt, first.ObservedAt = "cancelled", "2026-11-19T15:40:00Z", "2026-11-19T15:40:00Z"
	if err := record(reopened, first); err != nil {
		t.Fatal(err)
	}
	awaitRowAtStored(t, reopened, h)
	runSummaryTick(reopened, pub, heldDebounce, r.logger)
	r.fake.Advance(2 * heldDebounce)
	runSummaryTick(reopened, pub, heldDebounce, r.logger)
	if pub.count() != 1 {
		t.Fatalf("reopened store published %d updates for hidden cancellation, want 1", pub.count())
	}
	var sum Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].Workflow != "experiment-tests" ||
		sum.CheckRunDetails[1].WorkflowRunID != "702" || sum.RunCounts.Cancelled != 1 || sum.RunCounts.Passed != 1 {
		t.Fatalf("reopened store lost identities or cancellation: %+v", sum)
	}
}

func TestDistinctRunOverflowRefusesRatherThanTruncates(t *testing.T) {
	r, h := newMissedRig(t), missedHead(95)
	name := strings.Repeat(`"`, 2048)
	var refused error
	recorded := 0
	for i := range 120 {
		run := actionsRun(h, name, uint64(100+i), "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
		if i == 0 {
			run.Conclusion = "failure"
		}
		if err := record(r.store, run); err != nil {
			refused = err
			break
		}
		recorded++
	}
	if !errors.Is(refused, bus.ErrTooLarge) {
		t.Fatalf("after %d same-name runs, refusal=%v, want explicit overflow", recorded, refused)
	}
	st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if !st.Overflowed || len(st.Runs[name])+1 != recorded {
		t.Fatalf("overflow truncated or forgot accepted runs: held %d, accepted %d, overflowed %t", len(st.Runs[name])+1, recorded, st.Overflowed)
	}
	if got := r.settle(h); got != 0 {
		t.Fatalf("overflowed structured list published %d settlements, want none", got)
	}
}

func TestHiddenRunningRunsHoldUntilTheirOwnCompletion(t *testing.T) {
	for _, app := range []string{contracts.GithubActionsAppID, "57789"} {
		for _, status := range []string{"queued", "in_progress"} {
			t.Run(app+"/"+status, func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(96)
				hidden := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "")
				hidden.Status, hidden.AppID = status, app
				r.record(hidden, actionsRun(h, "test", 102, "502", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"),
					completedSuite(h, "502", 1, "2026-11-19T15:37:00Z"))
				if app == contracts.GithubActionsAppID {
					r.record(completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"))
					recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 701, 1)
				}
				recordWorkflowDelivery(t, r, h, "502", "grade-tests", 702, 1)
				before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				if !waitsOnAnEnd(before) || cachedOf(before, 1, "").ready {
					t.Fatal("hidden nonterminal run is not waiting or is ready")
				}
				if got := r.settle(h); got != 0 {
					t.Fatalf("hidden %s run published %d settlements", status, got)
				}
				hidden.Status, hidden.Conclusion = "completed", "failure"
				hidden.CompletedAt, hidden.ObservedAt = "2026-11-19T15:38:00Z", "2026-11-19T15:38:00Z"
				r.fake.Advance(time.Second)
				r.record(hidden)
				if got := r.settle(h); got != 1 || r.settled().RunCounts.Failed != 1 || r.settled().RunCounts.Passed != 1 {
					t.Fatalf("completion published %d with counts %+v", got, r.settled().RunCounts)
				}
				after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				if after.Hash() == before.Hash() || after.Generation <= before.Generation {
					t.Fatalf("hidden completion moved no snapshot/generation: before %s/%d after %s/%d", before.Hash(), before.Generation, after.Hash(), after.Generation)
				}
			})
		}
	}
}

func TestSupersededExecutionNewsDoesNotRearm(t *testing.T) {
	r, h := newMissedRig(t), missedHead(97)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
	old := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	old.Conclusion = "cancelled"
	r.record(old)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
	current := actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
	r.record(current)
	r.job(h, 201, 2)
	r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("newest attempt published %d settlements, want 1", got)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	old.Conclusion, old.CompletedAt, old.ObservedAt = "failure", "2026-11-19T16:07:00Z", "2026-11-19T16:07:00Z"
	r.fake.Advance(time.Second)
	r.record(old, current)
	if got := r.settle(h); got != 1 {
		t.Fatalf("superseded update/redelivery published %d settlements, want still 1", got)
	}
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if before.Hash() != after.Hash() || before.Generation != after.Generation || before.LastEventAt != after.LastEventAt || !after.SettledEmitted {
		t.Fatalf("superseded execution changed publication: before %+v after %+v", before, after)
	}
}

func TestMissingWorkflowSourceAndAttemptFactsRepublishWhenResolved(t *testing.T) {
	for _, missing := range []string{"path", "event", "attempt"} {
		t.Run(missing, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(98)
			secondSuite := "502"
			if missing == "attempt" {
				secondSuite = "501"
			}
			first := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			first.Conclusion = "failure"
			r.record(first, actionsRun(h, "test", 102, secondSuite, "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"))
			count := 1
			if secondSuite == "501" {
				count = 2
			}
			r.record(completedSuite(h, "501", count, "2026-11-19T15:37:00Z"))
			if secondSuite != "501" {
				r.record(completedSuite(h, secondSuite, 1, "2026-11-19T15:37:00Z"))
			}
			for _, suite := range []string{"501", secondSuite} {
				event := contracts.SuiteEventObservation{
					Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: suite,
					Event: "pull_request", Path: ".github/workflows/" + suite + ".yaml", RunID: "7" + suite, Attempt: 1,
				}
				switch missing {
				case "path":
					event.Path = ""
				case "event":
					continue
				case "attempt":
					event.Attempt = 0
				}
				if err := r.store.RecordSuiteEvent(t.Context(), event); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("terminal unresolved runs published %d settlements, want 1", got)
			}
			unknown := r.settled()
			if unknown.RunCounts.Unresolved != 2 || unknown.RunCounts.Failed != 0 || unknown.RunCounts.Passed != 0 {
				t.Fatalf("missing %s treated unresolved evidence as an outcome: %+v", missing, unknown.RunCounts)
			}
			for i, want := range []CheckRunDetail{{ID: 101, Conclusion: "failure", CheckSuiteID: "501"}, {ID: 102, Conclusion: "success", CheckSuiteID: secondSuite}} {
				got := unknown.CheckRunDetails[i]
				if got.ID != want.ID || got.Name != "test" || got.AppID != 15368 || got.CheckSuiteID != want.CheckSuiteID ||
					got.Status != "completed" || got.Conclusion != want.Conclusion || got.Disposition != dispositionUnresolved {
					t.Fatalf("missing %s lists run %d as %+v, want its own App, suite %s and %s, unresolved", missing, want.ID, got, want.CheckSuiteID, want.Conclusion)
				}
			}
			before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 701, 1)
			if secondSuite != "501" {
				recordWorkflowDelivery(t, r, h, "502", "grade-tests", 702, 1)
			}
			if got := r.settle(h); got != 2 {
				t.Fatalf("late %s facts published %d settlements, want 2", missing, got)
			}
			known := r.settled()
			if known.RunCounts.Unresolved != 0 || known.RunCounts.Failed != 1 || known.RunCounts.Passed != 1 {
				t.Fatalf("late %s facts lost mixed results: %+v", missing, known.RunCounts)
			}
			after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if after.Hash() == before.Hash() || after.Generation <= before.Generation {
				t.Fatalf("resolved %s changed no snapshot or generation", missing)
			}
		})
	}
}

func TestASupersededPrimaryRefreshesItsNameLevelResultOnce(t *testing.T) {
	r, h := newMissedRig(t), missedHead(100)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
	old := actionsRun(h, "test", 301, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	old.Conclusion = "cancelled"
	r.record(old)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
	current := actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
	r.record(current)
	r.job(h, 201, 2)
	r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	if got := r.settle(h); got != 1 || r.settled().CheckRunDetails[0].ID != 201 {
		t.Fatalf("newest attempt published %d settlements with %+v", got, r.settled().CheckRunDetails)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	old.Conclusion, old.CompletedAt, old.ObservedAt = "failure", "2026-11-19T16:07:00Z", "2026-11-19T16:07:00Z"
	r.fake.Advance(time.Second)
	r.record(old)
	if sum := requireLegacyRefresh(t, r, h, before, old); sum.Failed.Count != 1 || sum.CheckRuns[0].ID != 301 {
		t.Fatalf("the name-level result does not show run 301's failure: %+v", sum)
	}
}

func requireLegacyRefresh(t *testing.T, r *missedRig, h head, before State, superseded contracts.CIObservation) Summary {
	t.Helper()
	reported, published := r.settled(), r.pub.count()
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.Hash() != before.Hash() || after.Generation <= before.Generation || after.LastEventAt <= before.LastEventAt ||
		after.SettledEmitted || after.SettledHash != "" {
		t.Fatalf("a superseded run's name-level change did not invalidate its settlement: before %+v after %+v", before, after)
	}
	if got := r.settle(h); got != published+1 {
		t.Fatalf("a superseded run's name-level change published %d settlements, want %d", got, published+1)
	}
	sum := r.settled()
	if sum.Generation != after.Generation || !reflect.DeepEqual(sum.CheckRunDetails, reported.CheckRunDetails) ||
		!reflect.DeepEqual(sum.RunCounts, reported.RunCounts) || len(sum.FailingChecks) != len(reported.FailingChecks) {
		t.Fatalf("a superseded run changed the current report: before %+v after %+v", reported, sum)
	}
	r.fake.Advance(time.Second)
	r.record(superseded)
	if got := r.settle(h); got != published+1 {
		t.Fatalf("an unchanged redelivery of the superseded run published %d settlements, want still %d", got, published+1)
	}
	return sum
}

func TestASupersededRunsChangeIsVerifiedAgainAfterAnUpgrade(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	store := openVerifyingStore(t, conn, fake)
	var st State
	if err := json.Unmarshal([]byte(earlierRerunRecord), &st); err != nil {
		t.Fatal(err)
	}
	st.SettledHash, st.LastEventAt = earlierRerunHash, fake.Now().UnixMilli()
	h := head{st.Owner, st.Repo, st.Number, st.SHA}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
		t.Fatal(err)
	}
	if !st.VerifiedSettlementStands() {
		t.Fatal("the earlier build's settlement does not stand before the change")
	}
	superseded := actionsRun(h, "test", 301, "501", "2026-12-18T21:00:00Z", "2026-12-18T22:07:00Z")
	superseded.Conclusion, superseded.ObservedAt = "failure", "2026-12-18T22:07:00Z"
	fake.Advance(time.Second)
	if err := record(store, superseded); err != nil {
		t.Fatal(err)
	}
	changed := getState(t, store, h.owner, h.repo, h.number, h.sha)
	if changed.Checks["test"].Conclusion != "failure" || changed.Hash() != st.Hash() || changed.VerifiedSettlementStands() {
		t.Fatalf("the changed name-level result kept the earlier verification: %+v", changed)
	}
	fake.Advance(2 * heldDebounce)
	claimed, ok, err := store.ClaimSettlement(h.key(), changed.Hash(), changed.Generation, fake.Now().UnixMilli(), heldDebounce)
	if err != nil || !ok || !claimed.Claim.Verify {
		t.Fatalf("the changed result was not claimed for a new verification: claimed=%t %+v err=%v", ok, claimed.Claim, err)
	}
}

func TestAnUnplacedRunOfANewerRerunIsNeverReplaced(t *testing.T) {
	settledSecondAttempt := func(t *testing.T, sha int) (*missedRig, head) {
		t.Helper()
		r, h := newMissedRig(t), missedHead(sha)
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
		r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"))
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
		r.record(actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
		r.job(h, 201, 2)
		r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
		if got := r.settle(h); got != 1 || len(r.settled().CheckRunDetails) != 1 || r.settled().CheckRunDetails[0].ID != 201 {
			t.Fatalf("whole attempt 2 published %d settlements with %+v, want run 201 alone", got, r.settled().CheckRunDetails)
		}
		return r, h
	}

	for _, started := range []string{"", "2026-11-19T16:20:00Z"} {
		t.Run("a queued run started at "+strconv.Quote(started)+" holds the settlement", func(t *testing.T) {
			r, h := settledSecondAttempt(t, 120)
			queued := actionsRun(h, "test", 301, "501", started, "")
			queued.Status = "queued"
			r.record(queued)
			if got := r.settle(h); got != 1 {
				t.Fatalf("a queued rerun of no recorded attempt published %d settlements, want still 1: %+v", got, r.settled())
			}
		})
	}

	t.Run("a failed run is unresolved until its attempt is recorded", func(t *testing.T) {
		r, h := settledSecondAttempt(t, 121)
		failed := actionsRun(h, "test", 301, "501", "2026-11-19T16:20:00Z", "2026-11-19T16:25:00Z")
		failed.Conclusion = "failure"
		r.record(failed, completedSuite(h, "501", 1, "2026-11-19T16:30:00Z"))
		if got := r.settle(h); got != 2 {
			t.Fatalf("a failed rerun of no recorded attempt published %d settlements, want 2", got)
		}
		got := r.settled()
		if len(got.CheckRunDetails) != 2 || got.CheckRunDetails[1].ID != 301 || got.CheckRunDetails[1].Disposition != dispositionUnresolved ||
			got.CheckRunDetails[1].RunAttempt != 0 || got.RunCounts.Unresolved != 1 || got.RunCounts.Passed != 1 {
			t.Fatalf("a failed rerun of no recorded attempt is not reported as unresolved: %+v %+v", got.CheckRunDetails, got.RunCounts)
		}
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 3)
		r.job(h, 301, 3)
		if got := r.settle(h); got != 3 {
			t.Fatalf("placing the failed rerun published %d settlements, want 3", got)
		}
		got = r.settled()
		if len(got.CheckRunDetails) != 1 || got.CheckRunDetails[0].ID != 301 || got.RunCounts.Failed != 1 || got.RunCounts.Unresolved != 0 {
			t.Fatalf("the placed rerun is not the one current failure: %+v %+v", got.CheckRunDetails, got.RunCounts)
		}
	})
}

func TestRunDetailsAreNeverTrimmedToTheSettlementBound(t *testing.T) {
	name := strings.Repeat(`"`, 2048)
	runs := make([]Check, 300)
	for i := range runs {
		runs[i] = reportingCheck(checkRunID(1000+i), "501", "success", "2026-12-18T21:55:12Z", 1)
		runs[i].Name = name
	}
	runs[len(runs)-1].Conclusion = "failure"
	st := reportingState(runs...)
	sum := SummaryOf(st)
	if len(sum.CheckRunDetails) != len(runs) || sum.RunCounts.Failed != 1 || sum.RunCounts.Passed != len(runs)-1 {
		t.Fatalf("an oversized settlement lists %d of %d runs with counts %+v", len(sum.CheckRunDetails), len(runs), sum.RunCounts)
	}
	if last := sum.CheckRunDetails[len(runs)-1]; last.ID != uint64(1000+len(runs)-1) || last.Conclusion != "failure" {
		t.Fatalf("an oversized settlement ends with %+v, want its one failure", last)
	}
	size, err := settlementSize(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := settlementRefusal("head", size); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a settlement of %d bytes listing every run was not refused: %v", size, err)
	}
}

func TestAPublishedSettlementListsTheFailureAfterEveryPass(t *testing.T) {
	r, h := newMissedRig(t), missedHead(99)
	const passed = 101
	for i := range passed {
		r.record(appRun(h, fmt.Sprintf("pass-%03d", i), uint64(1000+i), "success"))
	}
	r.record(appRun(h, "zz-failure", 9999, "failure"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("published %d settlements, want 1", got)
	}
	sum := r.settled()
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: passed, Failed: 1}) || len(sum.CheckRunDetails) != passed+1 || len(sum.FailingChecks) != 1 {
		t.Fatalf("the settlement lists %d runs, counts %+v and links %+v, want %d passes and the failure", len(sum.CheckRunDetails), sum.RunCounts, sum.FailingChecks, passed)
	}
	if last := sum.CheckRunDetails[passed]; last.ID != 9999 || last.Name != "zz-failure" || last.Conclusion != "failure" {
		t.Fatalf("the settlement's last run is %+v, want run 9999's failure", last)
	}
}

func TestOneSettlementOfSeveralRecordsIsHeldToTheBound(t *testing.T) {
	const each, others = 42, 20
	named := func(prefix string, i int) string {
		return fmt.Sprintf("%s-%d-%s", prefix, i, strings.Repeat(`"`, 1500))
	}
	settle := func(t *testing.T, pad int) (*missedRig, head) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		var own []contracts.CIObservation
		for i := range each {
			run := actionsRun(h, named("own", i), uint64(200+i), "", "", "2026-11-19T15:35:00Z")
			run.AppID = "271000"
			own = append(own, run)
		}
		r.record(own[0])
		if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: own}); err != nil {
			t.Fatal(err)
		}
		alias, _ := putRunCensusAlias(t, r.store, func(st *State) {
			st.RunsWhole, st.Webhook, st.WebhookAt = true, false, 0
			old := st.Checks[own[0].CheckName]
			old.CheckRunID, old.Conclusion = 100, "failure"
			st.Checks, st.ChecksByApp, st.Runs = map[string]Check{old.Name: old}, nil, nil
			for i := range others {
				st.Checks[named("other", i)] = Check{Name: named("other", i), CheckRunID: checkRunID(300 + i), AppID: "271000", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T15:35:00Z"}
			}
			last := st.Checks[named("other", others-1)]
			last.URL = "https://example-host/runs/" + strings.Repeat(`"`, pad/4) + strings.Repeat("x", pad%4)
			st.Checks[last.Name] = last
		})
		raw, err := json.Marshal(alias)
		if err != nil {
			t.Fatal(err)
		}
		size, err := settlementSize(alias)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmp.Or(evidenceRefusal("the other record", alias, len(raw)), settlementRefusal("the other record", size)); err != nil {
			t.Fatalf("the head's other record is not one the store would hold: %v", err)
		}
		awaitRowAtStored(t, r.store, head{alias.Owner, alias.Repo, alias.Number, alias.SHA})
		r.settle(h)
		return r, h
	}
	settlements := func(r *missedRig, repo string) (found []contracts.Envelope) {
		for _, env := range r.pub.all() {
			if strings.Contains(env.DedupeKey, "/"+repo+".pr.") {
				found = append(found, env)
			}
		}
		return found
	}
	only := func(t *testing.T, r *missedRig, h head) int {
		t.Helper()
		found := settlements(r, h.repo)
		if len(found) != 1 {
			t.Fatalf("the requested record published %d settlements, want 1", len(found))
		}
		size, err := envelopeSize(found[0])
		if err != nil {
			t.Fatal(err)
		}
		return size
	}
	room := 0
	t.Run("below the bound", func(t *testing.T) {
		r, h := settle(t, 0)
		room = maxSettlementBytes - only(t, r, h)
	})
	t.Run("at the bound", func(t *testing.T) {
		r, h := settle(t, room)
		if size := only(t, r, h); size != maxSettlementBytes {
			t.Fatalf("the padded settlement is %d bytes, want the bound of %d", size, maxSettlementBytes)
		}
		sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
		if len(sum.CheckRunDetails) != each+others || !slices.Equal(sum.SupersededRunIDs, []uint64{100}) {
			t.Fatalf("at the bound the settlement lists %d runs superseding %v, want %d and run 100", len(sum.CheckRunDetails), sum.SupersededRunIDs, each+others)
		}
	})
	t.Run("one byte past the bound", func(t *testing.T) {
		r, h := settle(t, room+1)
		st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if !st.Overflowed || st.SettledEmitted || !strings.Contains(r.logs.String(), "past its") {
			t.Fatalf("one byte past the bound left the record overflowed %t and settled %t, want a logged refusal", st.Overflowed, st.SettledEmitted)
		}
		r.settle(h)
		r.fake.Advance(time.Hour)
		runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		if got := len(settlements(r, h.repo)); got != 0 {
			t.Fatalf("the refused record published %d settlements within an hour, want none", got)
		}
		if sum := latestSettlements(t, r.pub)["Example-Org/Example-Repo"]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: each + others + 1}) {
			t.Fatalf("beside the refused record the head's other record last settled as %+v, want every run unresolved", sum.RunCounts)
		}
	})
}

func TestASupersededConcludedRunRefreshesItsNameLevelResultOnce(t *testing.T) {
	r, h := newMissedRig(t), missedHead(101)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
	old := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	old.RunAttempt = 1
	r.record(old)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
	current := actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
	current.Conclusion = "skipped"
	r.record(current)
	r.job(h, 201, 2)
	r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("current skipped attempt published %d settlements, want 1", got)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	old.Conclusion, old.CompletedAt, old.ObservedAt = "failure", "2026-11-19T16:07:00Z", "2026-11-19T16:07:00Z"
	r.fake.Advance(time.Second)
	r.record(old)
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	sum := SummaryOf(after)
	if len(sum.ConcludedRuns) != 1 || sum.ConcludedRuns[0].ID != 101 || sum.ConcludedRuns[0].Conclusion != "failure" {
		t.Fatalf("legacy concluded evidence was not preserved: %+v", sum.ConcludedRuns)
	}
	if len(sum.CheckRunDetails) != 1 || sum.CheckRunDetails[0].ID != 201 || sum.RunCounts.Skipped != 1 || sum.RunCounts.Failed != 0 {
		t.Fatalf("superseded failure changed the current result: %+v", sum)
	}
	requireLegacyRefresh(t, r, h, before, old)
}

func TestASupersededAppRowRefreshesItsNameLevelResultOnce(t *testing.T) {
	r, h := newMissedRig(t), missedHead(102)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
	old := actionsRun(h, "test", 251, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	old.RunAttempt = 1
	other := actionsRun(h, "test", 301, "", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	other.AppID = "57789"
	r.record(old, other)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
	current := actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
	r.record(current)
	r.job(h, 201, 2)
	r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("current Actions and other-App runs published %d settlements, want 1", got)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if before.ChecksByApp["test"][contracts.GithubActionsAppID].CheckRunID != 251 {
		t.Fatalf("test needs superseded Actions row 251: %+v", before.ChecksByApp)
	}
	old.Conclusion, old.CompletedAt, old.ObservedAt = "failure", "2026-11-19T16:07:00Z", "2026-11-19T16:07:00Z"
	r.fake.Advance(time.Second)
	r.record(old)
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.ChecksByApp["test"][contracts.GithubActionsAppID].Conclusion != "failure" {
		t.Fatalf("legacy App row dropped its late result: %+v", after.ChecksByApp)
	}
	sum := SummaryOf(after)
	if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].ID != 201 ||
		sum.CheckRunDetails[1].ID != 301 || sum.RunCounts.Passed != 2 || sum.RunCounts.Failed != 0 {
		t.Fatalf("superseded App row changed current results: %+v", sum)
	}
	requireLegacyRefresh(t, r, h, before, old)
}

func TestUnknownAppsPreserveSameNamedRunEvidence(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse=%t", reverse), func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(103)
			failed := actionsRun(h, "test", 101, "", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			failed.AppID, failed.Conclusion = "", "failure"
			passed := actionsRun(h, "test", 102, "", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z")
			passed.AppID = ""
			runs := []contracts.CIObservation{failed, passed}
			if reverse {
				slices.Reverse(runs)
			}
			r.record(runs...)
			if got := r.settle(h); got != 1 {
				t.Fatalf("terminal unknown-App pair published %d settlements, want 1", got)
			}
			sum := r.settled()
			if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].ID != 101 ||
				sum.CheckRunDetails[0].Conclusion != "failure" || sum.CheckRunDetails[1].ID != 102 ||
				sum.RunCounts.Unresolved != 2 || sum.RunCounts.Passed != 0 || sum.RunCounts.Failed != 0 {
				t.Fatalf("unknown App identity silently replaced possible Actions evidence: %+v", sum)
			}
			if len(sum.CheckRuns) != 1 || sum.CheckRuns[0].ID != 102 || sum.Passed.Count != 1 {
				t.Fatalf("legacy name-level projection changed: %+v", sum.CheckRuns)
			}
		})
	}
}

func requireIncompleteReport(t *testing.T, sum Summary, observed []contracts.CIObservation) {
	t.Helper()
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: len(observed)}) || len(sum.CheckRunDetails) != len(observed) || len(sum.FailingChecks) != 0 {
		t.Fatalf("the incomplete census reports %+v with counts %+v and failing %+v, want each of %d runs unresolved",
			sum.CheckRunDetails, sum.RunCounts, sum.FailingChecks, len(observed))
	}
	headline := settledPayloadSummary(sum)
	for i, run := range observed {
		detail := sum.CheckRunDetails[i]
		if detail.ID != run.CheckRunID || detail.Name != run.CheckName || detail.Status != run.Status || detail.Conclusion != run.Conclusion ||
			strconv.FormatUint(detail.AppID, 10) != run.AppID || detail.Disposition != dispositionUnresolved {
			t.Fatalf("detail %d = %+v, want run %+v unresolved", i, detail, run)
		}
		if run.Conclusion == "failure" && !strings.Contains(headline, "failing: "+run.CheckName) {
			t.Fatalf("the headline hides the observed failure: %q", headline)
		}
	}
	incomplete, counts := strings.Index(headline, "incomplete"), strings.Index(headline, "0 failed")
	if incomplete < 0 || counts < 0 || incomplete > counts {
		t.Fatalf("the headline gives counts before it says the result is incomplete: %q", headline)
	}
	if sum.Passed.Count != 1 || sum.Failed.Count != 0 || len(sum.CheckRuns) != 1 || sum.CheckRuns[0].ID != 102 {
		t.Fatalf("the incomplete census changed the name-level result: %+v", sum)
	}
}

func TestAnIncompleteRunCensusPublishesUnresolvedRunsUntilHeadRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hidden    bool
		eraseApps bool
		published bool
	}{
		{name: "retained_app_failure", hidden: true},
		{name: "erased_failure", hidden: true, eraseApps: true},
		{name: "completeness_only"},
		{name: "completeness_only_published", published: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			failed := actionsRun(h, "test", 101, "", "", "2026-11-19T15:35:00Z")
			failed.AppID, failed.Conclusion = "57789", "failure"
			passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
			passed.AppID = "271000"
			runs := []contracts.CIObservation{passed}
			surviving := runs
			wantCounts := &RunCounts{Passed: 1}
			if tc.hidden {
				runs = []contracts.CIObservation{failed, passed}
				wantCounts.Failed = 1
				if !tc.eraseApps {
					surviving = runs
				}
			}
			r.record(runs...)
			whole, _ := recordRunsStored(t, r.store)
			if !whole.RunsWhole || !reflect.DeepEqual(SummaryOf(whole).RunCounts, wantCounts) {
				t.Fatalf("complete seed has the wrong census: %+v", SummaryOf(whole))
			}
			if tc.published {
				if got := r.settle(h); got != 1 {
					t.Fatalf("complete seed published %d settlements, want one", got)
				}
			}
			rewriteAsEarlierBuild(t, r.store, func(st *State) {
				if tc.eraseApps {
					st.ChecksByApp = nil
				}
				if tc.published {
					st.SettledHash = st.Hash()
				}
			})
			incomplete, _ := recordRunsStored(t, r.store)
			if incomplete.RunsWhole || len(incomplete.Runs) != 0 || incomplete.Checks["test"].CheckRunID != 102 {
				t.Fatalf("earlier rewrite did not remove the census: %+v", incomplete)
			}
			if tc.hidden && !tc.eraseApps && incomplete.ChecksByApp["test"]["57789"].Conclusion != "failure" {
				t.Fatal("the earlier rewrite did not retain the hidden App failure")
			}
			if tc.eraseApps && len(incomplete.ChecksByApp) != 0 {
				t.Fatal("the earlier rewrite left a copy of the erased failure")
			}
			if !tc.hidden && incomplete.Hash() != whole.Hash() {
				t.Fatal("loss of census completeness changed unchanged run evidence's hash")
			}
			r.record(passed)
			incomplete, _ = recordRunsStored(t, r.store)
			if incomplete.RunsWhole || !SettlementReady(incomplete) {
				t.Fatal("an ordinary delivery changed completeness or legacy settlement readiness")
			}
			requireIncompleteReport(t, SummaryOf(incomplete), surviving)
			awaitRowAtStored(t, r.store, h)
			if row, held := r.store.cached(h.key()); !held || !row.ready || row.Hash() != incomplete.Hash() || row.Generation != incomplete.Generation {
				t.Fatalf("the cache withholds the incomplete snapshot: %+v", row)
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("the head published %d settlements, want one: an unsettled incomplete census publishes, a settled one is no news", got)
			}
			if !tc.published {
				requireIncompleteReport(t, r.settled(), surviving)
				env := r.pub.last()
				t.Run("incomplete_envelope", func(t *testing.T) { saveEmittedEnvelope(t, env) })
			}
			previousEnv := r.pub.last()
			r.record(passed)
			if got := r.settle(h); got != 1 {
				t.Fatalf("an unchanged redelivery to the incomplete census published %d settlements, want still 1", got)
			}
			conn, cleanup := connectNATS(t)
			defer cleanup()
			writer := dispatchWriter(t, conn, WithWriterClock(r.fake))
			if carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || carriage.Carried || !carriage.Created.IsZero() || carriage.Overflowed {
				t.Fatalf("incomplete marked census remained carried: %+v, %v", carriage, err)
			}
			before, _ := recordRunsStored(t, r.store)
			r.fake.Advance(time.Second)
			if changed, err := writer.RecordHeadRuns(t.Context(), before.head(), HeadListing{Runs: runs}); err != nil || !changed {
				t.Fatalf("full-head recovery = %t, %v, want a change", changed, err)
			}
			recovered, _ := recordRunsStored(t, r.store)
			wantSettledHash := ""
			if tc.published {
				wantSettledHash = before.SettledHash
				if wantSettledHash != before.Hash() {
					t.Fatal("completeness-only recovery did not start with matching verified evidence")
				}
			} else if before.SettledHash != "" {
				t.Fatalf("a settlement no read verified left verified evidence: %+v", before)
			}
			if !recovered.RunsWhole || recovered.Hash() != whole.Hash() || recovered.Generation <= before.Generation ||
				recovered.SettledEmitted || recovered.SettledHash != wantSettledHash || recovered.LastEventAt != r.fake.Now().UnixMilli() {
				t.Fatalf("full-head recovery did not rearm publication: before %+v after %+v", before, recovered)
			}
			if !tc.hidden && (recovered.Hash() != before.Hash() || !reflect.DeepEqual(recovered.Checks, before.Checks) ||
				!reflect.DeepEqual(recovered.Runs, before.Runs) || !reflect.DeepEqual(recovered.ChecksByApp, before.ChecksByApp)) {
				t.Fatal("completeness-only recovery changed the surviving run evidence or canonical hash")
			}
			awaitRowAtStored(t, r.store, h)
			row, held := r.store.cached(h.key())
			if !held || !row.ready || row.Hash() != recovered.Hash() || row.Generation != recovered.Generation || row.SettledEmitted {
				t.Fatalf("cache did not observe recovery rearm: %+v", row)
			}
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			r.fake.Advance(heldDebounce - time.Millisecond)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			if got := r.pub.count(); got != 1 {
				t.Fatalf("recovery published before the quiet period ended: got %d, want 1", got)
			}
			r.fake.Advance(time.Millisecond)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			if got := r.pub.count(); got != 2 {
				t.Fatalf("recovered census published %d settlements, want 2", got)
			}
			known := r.settled()
			knownEnv := r.pub.last()
			if !reflect.DeepEqual(known.RunCounts, wantCounts) || len(known.CheckRunDetails) != len(runs) ||
				known.Snapshot != recovered.Hash() || known.Generation != recovered.Generation || known.SupersededSettlement != "true" ||
				strings.Contains(knownEnv.PayloadSummary, "incomplete") || !strings.Contains(knownEnv.PayloadSummary, "1 passed") {
				t.Fatalf("recovery published the wrong census or version: %+v %s", known, knownEnv.PayloadSummary)
			}
			if known.Generation <= whole.Generation || knownEnv.DedupeKey == previousEnv.DedupeKey {
				t.Fatalf("completeness-only recovery reused the published episode: %+v", known)
			}
			for i, run := range runs {
				detail := known.CheckRunDetails[i]
				if detail.ID != run.CheckRunID || detail.Name != run.CheckName || detail.Status != run.Status ||
					detail.Conclusion != run.Conclusion || detail.Disposition != dispositionCurrent || detail.URL != run.URL {
					t.Fatalf("recovery detail %d = %+v, want run %+v", i, detail, run)
				}
			}
			if tc.hidden && (len(known.FailingChecks) != 1 || known.FailingChecks[0].URL != failed.URL ||
				!strings.Contains(knownEnv.PayloadSummary, "1 failed")) {
				t.Fatalf("recovery hid failed run 101: %+v %s", known, knownEnv.PayloadSummary)
			}
			t.Run("recovered_envelope", func(t *testing.T) {
				saveEmittedEnvelope(t, knownEnv)
			})
			settled, _ := recordRunsStored(t, r.store)
			if changed, err := writer.RecordHeadRuns(t.Context(), recovered.head(), HeadListing{Runs: runs}); err != nil || changed {
				t.Fatalf("unchanged full-head redelivery = %t, %v, want no change", changed, err)
			}
			r.record(runs...)
			if got := r.settle(h); got != 2 {
				t.Fatalf("unchanged recovery facts published %d settlements, want still 2", got)
			}
			again, _ := recordRunsStored(t, r.store)
			if again.Generation != settled.Generation || again.Hash() != settled.Hash() ||
				again.LastEventAt != settled.LastEventAt || !again.SettledEmitted || again.EmittedCount != 2 {
				t.Fatalf("unchanged recovery facts rearmed publication: before %+v after %+v", settled, again)
			}
		})
	}
}

func TestAListingThatAnswersADoubtFencesObsoleteClaims(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	publish := r.claimed(h)
	if held := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held.Others == nil || !held.RunsWhole {
		t.Fatalf("the claimed record holds %+v, whole %t, want the other record's doubt alone, or the case tests nothing", held.Others, held.RunsWhole)
	}
	if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: []contracts.CIObservation{passedAppRun(h)}}); err != nil {
		t.Fatal(err)
	}
	publish()
	if got := r.pub.count(); got != 0 {
		t.Fatalf("a claim taken before the listing answered the doubt published %d settlements, want none", got)
	}
	for range 3 {
		awaitRowAtStored(t, r.store, h)
		r.settle(h)
	}
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1}) {
		t.Fatalf("after the listing the head settled as %+v, want it complete", sum.RunCounts)
	}
}

func TestRunCensusCompletenessFencesObsoleteClaims(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	passed := actionsRun(h, "test", 102, "", "", "")
	passed.AppID, passed.Status, passed.Conclusion = "57789", "completed", "success"
	r.record(passed)
	before, _ := recordRunsStored(t, r.store)
	r.fake.Advance(2 * heldDebounce)
	claimed, ok, err := r.store.ClaimSettlement(h.key(), before.Hash(), before.Generation, r.fake.Now().UnixMilli(), heldDebounce)
	if err != nil || !ok {
		t.Fatalf("take the complete census claim = %t, %v", ok, err)
	}
	if _, held, err := r.store.ClaimStillHeld(h.key(), claimed.Generation, claimed.Hash(), "", claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli(), heldDebounce); err != nil || !held {
		t.Fatalf("complete census claim was not authorized: held=%t err=%v", held, err)
	}
	rewriteAsEarlierBuild(t, r.store, func(*State) {})
	if outcome := r.z.publish(r.pub, r.logger, h.key(), h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli()); outcome != publishEnded || r.pub.count() != 1 {
		t.Fatalf("a claim that outlived its census ended as %d with %d settlements, want one", outcome, r.pub.count())
	}
	requireIncompleteReport(t, r.settled(), []contracts.CIObservation{passed})

	r.fake.Advance(time.Second)
	lint := actionsRun(h, "lint", 103, "", "", "2026-11-19T17:05:00Z")
	lint.AppID = "57789"
	r.record(lint)
	before, _ = recordRunsStored(t, r.store)
	r.fake.Advance(2 * heldDebounce)
	claimed, ok, err = r.store.ClaimSettlement(h.key(), before.Hash(), before.Generation, r.fake.Now().UnixMilli(), heldDebounce)
	if err != nil || !ok || claimed.RunsWhole {
		t.Fatalf("take a claim of the incomplete census = %t, %+v, %v", ok, claimed, err)
	}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := dispatchWriter(t, conn, WithWriterClock(r.fake))
	r.fake.Advance(time.Second)
	if changed, err := writer.RecordHeadRuns(t.Context(), before.head(), HeadListing{Runs: []contracts.CIObservation{passed, lint}}); err != nil || !changed {
		t.Fatalf("restore the claimed census = %t, %v", changed, err)
	}
	recovered, _ := recordRunsStored(t, r.store)
	if !recovered.RunsWhole || recovered.Generation <= claimed.Generation || recovered.Hash() != claimed.Hash() ||
		recovered.SettledEmitted || recovered.SettledHash != "" || recovered.LastEventAt != r.fake.Now().UnixMilli() {
		t.Fatalf("completeness-only recovery did not invalidate the claim at the same hash: %+v", recovered)
	}
	if _, held, err := r.store.ClaimStillHeld(h.key(), claimed.Generation, claimed.Hash(), "", claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli(), heldDebounce); err != nil || held {
		t.Fatalf("obsolete claim authorized recovered census: held=%t err=%v", held, err)
	}
	if outcome := r.z.publish(r.pub, r.logger, h.key(), h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli()); outcome != publishRefused || r.pub.count() != 1 {
		t.Fatal("obsolete claim published after completeness recovery")
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("reclaiming the obsolete claim published %d settlements", got)
	}
	reclaimed, _ := recordRunsStored(t, r.store)
	if reclaimed.Claim != nil || reclaimed.Generation <= recovered.Generation || reclaimed.Hash() != recovered.Hash() {
		t.Fatalf("obsolete claim was not reclaimed at the recovered snapshot: %+v", reclaimed)
	}
	awaitRowAtStored(t, r.store, h)
	if got := r.settle(h); got != 2 || !reflect.DeepEqual(r.settled().RunCounts, &RunCounts{Passed: 2}) {
		t.Fatalf("recovered census did not publish under a new claim: %d", got)
	}
	if r.settled().Generation <= claimed.Generation || r.settled().Snapshot != recovered.Hash() {
		t.Fatalf("new claim published the obsolete census version: %+v", r.settled())
	}
	if got := r.settle(h); got != 2 {
		t.Fatalf("unchanged recovered claim published %d settlements", got)
	}
}

func TestAnIncompleteRunCensusStaysIncompleteAfterAMerge(t *testing.T) {
	whole := reportingState(reportingCheck(101, "501", "failure", "", 1), reportingCheck(102, "501", "success", "", 1))
	incomplete := whole
	incomplete.RunsWhole = false
	for _, states := range [][]State{{whole, incomplete}, {incomplete, whole}} {
		merged := MergeStates(states...)
		sum := SummaryOf(merged)
		if merged.RunsWhole || len(sum.CheckRunDetails) != 2 || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 2}) ||
			!strings.Contains(settledPayloadSummary(sum), "incomplete") {
			t.Fatalf("merging an incomplete census asserted complete reporting or lost a run: %+v", sum)
		}
	}
	sum := SummaryOf(MergeStates(whole, whole))
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("merging complete censuses lost current runs: %+v", sum)
	}
}

func TestACensusAnEarlierWriterErasedSettlesAsIncompleteUntilHeadRecovery(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	failed := actionsRun(h, "test", 101, "", "", "2026-11-19T15:35:00Z")
	failed.AppID, failed.Conclusion = "57789", "failure"
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	r.record(failed, passed)
	if got := r.settle(h); got != 1 || !reflect.DeepEqual(r.settled().RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("initial complete census published %d settlements", got)
	}
	complete := r.settled()
	completeEnv := r.pub.last()
	rewriteAsEarlierBuild(t, r.store, func(st *State) {
		st.ChecksByApp = nil
	})
	lint := actionsRun(h, "lint", 103, "", "", "2026-11-19T15:37:00Z")
	lint.AppID = "57789"
	r.fake.Advance(time.Second)
	r.record(lint)
	incomplete, _ := recordRunsStored(t, r.store)
	if incomplete.RunsWhole || len(incomplete.Runs) != 0 || len(incomplete.ChecksByApp) != 0 {
		t.Fatalf("ordinary delivery repaired the lost census: %+v", incomplete)
	}
	awaitRowAtStored(t, r.store, h)
	if got := r.settle(h); got != 2 {
		t.Fatalf("a new run on the erased census published %d settlements, want 2", got)
	}
	partial := r.settled()
	if !reflect.DeepEqual(partial.RunCounts, &RunCounts{Unresolved: 2}) || len(partial.CheckRunDetails) != 2 ||
		partial.CheckRunDetails[0].ID != 103 || partial.CheckRunDetails[1].ID != 102 || partial.Generation <= complete.Generation ||
		!strings.Contains(r.pub.last().PayloadSummary, "incomplete") {
		t.Fatalf("the erased census did not settle as the two surviving runs, unresolved: %+v", partial)
	}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := dispatchWriter(t, conn, WithWriterClock(r.fake))
	runs := []contracts.CIObservation{failed, passed, lint}
	if changed, err := writer.RecordHeadRuns(t.Context(), incomplete.head(), HeadListing{Runs: runs}); err != nil || !changed {
		t.Fatalf("recover the published census = %t, %v", changed, err)
	}
	rearmed, _ := recordRunsStored(t, r.store)
	if rearmed.Generation <= incomplete.Generation || rearmed.SettledEmitted || rearmed.SettledHash != "" {
		t.Fatalf("recovery did not rearm the previously published census: %+v", rearmed)
	}
	if got := r.settle(h); got != 3 {
		t.Fatalf("recovered census did not update the published report: %d settlements", got)
	}
	recovered := r.settled()
	if !reflect.DeepEqual(recovered.RunCounts, &RunCounts{Passed: 2, Failed: 1}) || len(recovered.CheckRunDetails) != 3 ||
		recovered.CheckRunDetails[0].ID != 103 || recovered.CheckRunDetails[1].ID != 101 || recovered.CheckRunDetails[2].ID != 102 ||
		recovered.Generation <= partial.Generation || recovered.Generation != rearmed.Generation || recovered.Snapshot != rearmed.Hash() ||
		recovered.SupersededSettlement != "true" || r.pub.last().DedupeKey == completeEnv.DedupeKey ||
		!strings.Contains(r.pub.last().PayloadSummary, "1 failed") {
		t.Fatalf("recovery did not restore failed run 101: %+v", recovered)
	}
	recoveredEnv := r.pub.last()
	t.Run("recovered_envelope", func(t *testing.T) {
		saveEmittedEnvelope(t, recoveredEnv)
	})
	if changed, err := writer.RecordHeadRuns(t.Context(), incomplete.head(), HeadListing{Runs: runs}); err != nil || changed {
		t.Fatalf("unchanged recovered census = %t, %v", changed, err)
	}
	r.record(runs...)
	if got := r.settle(h); got != 3 {
		t.Fatalf("unchanged recovered census published %d settlements", got)
	}
}

func TestAnIncompleteCensusWaitsForAndReportsARunOnlyAnAppRowHolds(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	hidden := actionsRun(h, "test", 101, "", "", "2026-11-19T15:35:00Z")
	hidden.AppID, hidden.Status, hidden.Conclusion = "57789", "queued", ""
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	r.record(hidden, passed)
	rewriteAsEarlierBuild(t, r.store, func(*State) {})
	lost, _ := recordRunsStored(t, r.store)
	if lost.Checks["test"].CheckRunID != 102 || len(lost.Runs) != 0 || lost.ChecksByApp["test"]["57789"].Status != "queued" {
		t.Fatalf("the earlier build's record does not hold run 101 in its App row alone: %+v", lost)
	}
	if got := r.settle(h); got != 0 {
		t.Fatalf("a queued run that only an App row holds let %d settlements publish", got)
	}
	hidden.Status, hidden.Conclusion, hidden.ObservedAt = "completed", "cancelled", "2026-11-19T15:40:00Z"
	r.record(hidden)
	if got := r.settle(h); got != 1 {
		t.Fatalf("the finished run published %d settlements, want 1", got)
	}
	requireIncompleteReport(t, r.settled(), []contracts.CIObservation{hidden, passed})
	hidden.Conclusion, hidden.ObservedAt = "failure", "2026-11-19T15:45:00Z"
	r.record(hidden)
	if got := r.settle(h); got != 2 {
		t.Fatalf("a changed hidden result published %d settlements, want 2", got)
	}
	requireIncompleteReport(t, r.settled(), []contracts.CIObservation{hidden, passed})
}

func TestACompleteRecordReportsItsIncompleteAliasesRunsUnresolved(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	hidden := actionsRun(h, "test", 101, "", "", "2026-11-19T15:35:00Z")
	hidden.AppID, hidden.Status, hidden.Conclusion = "57789", "in_progress", ""
	r.record(passed)
	hold := func(run contracts.CIObservation) head {
		t.Helper()
		alias, _ := putRunCensusAlias(t, r.store, func(st *State) {
			st.Webhook, st.WebhookAt = false, 0
			st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: checkRunID(run.CheckRunID), AppID: run.AppID, URL: run.URL,
				Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}
			st.Runs = nil
		})
		at := head{alias.Owner, alias.Repo, alias.Number, alias.SHA}
		awaitRowAtStored(t, r.store, at)
		return at
	}
	alias := hold(hidden)
	if got := r.settle(h); got != 0 {
		t.Fatalf("a run its alias still runs let %d settlements of the head publish", got)
	}
	r.fake.Advance(heldBound)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	if _, asked := readRequestOf(t, r.store, h); !asked || r.pub.count() != 0 {
		t.Fatalf("the head its unmarked alias holds asked no read, or published %d settlements", r.pub.count())
	}
	hidden.Status, hidden.Conclusion = "completed", "failure"
	hold(hidden)
	r.settle(h)
	own := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
	requireIncompleteReport(t, own, []contracts.CIObservation{hidden, passed})

	writer := &Writer{store: r.store}
	listing := func(at head) []contracts.CIObservation {
		runs := []contracts.CIObservation{hidden, passed}
		for i := range runs {
			runs[i].Owner, runs[i].Repo = at.owner, at.repo
		}
		return runs
	}
	aliasHead := contracts.CIHead{Owner: alias.owner, Repo: alias.repo, Number: alias.number, SHA: alias.sha}
	r.fake.Advance(time.Second)
	r.store.casHook = func(key string) {
		if key == h.key() {
			r.fake.Advance(RecordWait)
		}
	}
	if _, err := writer.RecordHeadRuns(t.Context(), aliasHead, HeadListing{Runs: listing(alias)}); err == nil {
		t.Fatal("the whole record's write landed past the listing's deadline, so the case tests no half-done recovery")
	}
	r.store.casHook = nil
	if left := getState(t, r.store, alias.owner, alias.repo, alias.number, alias.sha); left.RunsWhole {
		t.Fatalf("a recovery that failed left nothing for the next one to repair: %+v", left)
	}
	if changed, err := writer.RecordHeadRuns(t.Context(), aliasHead, HeadListing{Runs: listing(alias)}); err != nil || !changed {
		t.Fatalf("recover the alias = %t, %v", changed, err)
	}
	awaitRowAtStored(t, r.store, alias)
	r.settle(h)
	after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
	if after.Generation <= own.Generation || !reflect.DeepEqual(after.RunCounts, &RunCounts{Passed: 1, Failed: 1}) || len(after.FailingChecks) != 1 {
		t.Fatalf("the alias's recovery left the head's settlement incomplete or without run 101's failure: before %+v after %+v", own, after)
	}

	settled := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	hold(hidden)
	r.fake.Advance(time.Second)
	if changed, err := writer.RecordHeadRuns(t.Context(), settled.head(), HeadListing{Runs: listing(h)}); err != nil || !changed {
		t.Fatalf("recover the alias again = %t, %v", changed, err)
	}
	if again := getState(t, r.store, h.owner, h.repo, h.number, h.sha); again.Generation != settled.Generation || !again.SettledEmitted {
		t.Fatalf("a settlement that reported the head complete was withdrawn: before %+v after %+v", settled, again)
	}
}

func latestSettlements(t *testing.T, pub *recPub) map[string]Summary {
	t.Helper()
	latest := map[string]Summary{}
	for _, env := range pub.all() {
		var sum Summary
		if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
			t.Fatal(err)
		}
		latest[sum.Repo] = sum
	}
	return latest
}

func TestARecoveredHeadSettlesCompleteUnderEverySpelling(t *testing.T) {
	for _, asked := range []string{"the incomplete spelling", "the whole spelling"} {
		t.Run(asked, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			failed := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			failed.Conclusion = "failure"
			passed := actionsRun(h, "test", 102, "502", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z")
			r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
			r.record(passed, completedSuite(h, "502", 1, "2026-11-19T15:37:00Z"))
			held, _ := putRunCensusAlias(t, r.store, func(st *State) {
				st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 101, AppID: failed.AppID, SuiteID: "501", URL: failed.URL, Status: failed.Status,
					Conclusion: failed.Conclusion, StartedAt: failed.StartedAt, CompletedAt: failed.CompletedAt, ObservedAt: failed.ObservedAt}}
				st.Suites = map[string]Suite{"501": {ID: "501", AppID: failed.AppID, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:37:00Z", LatestRuns: 1}}
				st.SuiteFacts = map[string]SuiteFacts{"501": {Path: ".github/workflows/other.yaml", Event: "pull_request", RunID: "701",
					Attempts: []Attempt{{Number: 1, StartedAt: "2026-11-19T15:29:00Z"}}}}
			})
			alias := head{held.Owner, held.Repo, held.Number, held.SHA}
			awaitRowAtStored(t, r.store, alias)
			r.settle(h)
			for repo, sum := range latestSettlements(t, r.pub) {
				if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 2}) {
					t.Fatalf("%s settled as %+v before its listing, want both runs unresolved", repo, sum.RunCounts)
				}
			}

			at := alias
			if asked == "the whole spelling" {
				at = h
			}
			runs := []contracts.CIObservation{failed, passed}
			suites := []contracts.CIObservation{completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:37:00Z")}
			for _, listed := range [][]contracts.CIObservation{runs, suites} {
				for i := range listed {
					listed[i].Owner, listed[i].Repo = at.owner, at.repo
				}
			}
			r.fake.Advance(time.Second)
			writer := &Writer{store: r.store}
			if changed, err := writer.RecordHeadRuns(t.Context(), contracts.CIHead{Owner: at.owner, Repo: at.repo, Number: at.number, SHA: at.sha}, HeadListing{Runs: runs, Suites: suites}); err != nil || !changed {
				t.Fatalf("record the listing = %t, %v", changed, err)
			}
			for _, suite := range suites {
				if _, err := writer.RecordSuite(t.Context(), suite); err != nil {
					t.Fatal(err)
				}
			}
			awaitRowAtStored(t, r.store, alias)
			r.settle(h)
			latest := latestSettlements(t, r.pub)
			for _, spelling := range []head{h, alias} {
				sum := latest[spelling.owner+"/"+spelling.repo]
				if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) || len(sum.FailingChecks) != 1 || sum.FailingChecks[0].URL != failed.URL {
					t.Fatalf("%s/%s last settled as %+v failing %+v, want the listing's one failure and one success", spelling.owner, spelling.repo, sum.RunCounts, sum.FailingChecks)
				}
			}
		})
	}
}

func TestAListingThatAddsNothingStillCompletesTheSettlementAnAliasLeftIncomplete(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	r.record(passed)
	held, _ := putRunCensusAlias(t, r.store, func(st *State) { st.Webhook, st.WebhookAt = false, 0 })
	awaitRowAtStored(t, r.store, head{held.Owner, held.Repo, held.Number, held.SHA})
	r.settle(h)
	own := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
	if !reflect.DeepEqual(own.RunCounts, &RunCounts{Unresolved: 1}) {
		t.Fatalf("the head settled as %+v beside its incomplete alias, want one unresolved run", own.RunCounts)
	}
	r.fake.Advance(time.Second)
	if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), getState(t, r.store, h.owner, h.repo, h.number, h.sha).head(), HeadListing{Runs: []contracts.CIObservation{passed}}); err != nil {
		t.Fatal(err)
	}
	awaitRowAtStored(t, r.store, head{held.Owner, held.Repo, held.Number, held.SHA})
	r.settle(h)
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; sum.Generation <= own.Generation || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1}) {
		t.Fatalf("after its listing the head's last settlement is %+v at generation %d, want a complete one after %d", sum.RunCounts, sum.Generation, own.Generation)
	}
}

func TestAFirstAttemptSettlesOnceTheMembershipOfItsSuiteIsKnown(t *testing.T) {
	const at = "2026-11-19T15:37:00Z"
	none := func(o contracts.CIObservation) contracts.CIObservation { o.SuiteNoRuns = true; return o }
	for _, tc := range []struct {
		name  string
		suite func(h head) contracts.CIObservation
		known bool
	}{
		{"a count of its one run", func(h head) contracts.CIObservation { return completedSuite(h, "501", 1, at) }, true},
		{"no count", func(h head) contracts.CIObservation { return completedSuite(h, "501", 0, at) }, false},
		{"a count past the runs held", func(h head) contracts.CIObservation { return completedSuite(h, "501", 2, at) }, false},
		{"a count of zero beside its run", func(h head) contracts.CIObservation { return none(completedSuite(h, "501", 0, at)) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			failed := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			failed.Conclusion = "failure"
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(failed, tc.suite(h))
			if got := r.settle(h); (got == 1) != tc.known {
				t.Fatalf("the head published %d settlements, want one only where its suite's runs are known: %t", got, tc.known)
			}
			sum := SummaryOf(getState(t, r.store, h.owner, h.repo, h.number, h.sha))
			if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Failed: 1}) || len(sum.FailingChecks) != 1 {
				t.Fatalf("the record reports %+v failing %+v, want run 101 current and failed whatever its suite's count", sum.RunCounts, sum.FailingChecks)
			}
			r.fake.Advance(time.Second)
			before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			r.record(completedSuite(h, "501", 1, at))
			after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if tc.known {
				if after.LastEventAt != before.LastEventAt || after.Generation != before.Generation {
					t.Fatalf("the same count again moved the settled record: before %+v after %+v", before, after)
				}
				return
			}
			if after.Hash() != before.Hash() || after.LastEventAt != r.fake.Now().UnixMilli() {
				t.Fatalf("the count that proves the suite whole left the quiet period at %d with a changed hash %t, want it restarted alone", after.LastEventAt, after.Hash() != before.Hash())
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("once its suite's runs are known the head published %d settlements, want 1", got)
			}
		})
	}
}

func TestASuiteOfNoRunsHoldsNoOtherResult(t *testing.T) {
	for _, tc := range []struct {
		counted  bool
		attempts int
	}{{true, 1}, {false, 1}, {true, 2}, {false, 2}} {
		counted := tc.counted
		t.Run(fmt.Sprintf("counted %t at attempt %d", counted, tc.attempts), func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			empty := completedSuite(h, "502", 0, "2026-11-19T15:37:00Z")
			empty.SuiteNoRuns = counted
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			for n := range tc.attempts {
				r.attempt(h, "502", n+1, fmt.Sprintf("2026-11-19T15:%d:00Z", 30+n))
			}
			r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"), empty)
			if got := r.settle(h); (got == 1) != counted {
				t.Fatalf("beside a finished suite whose zero runs GitHub counted: %t, the head published %d settlements", counted, got)
			}
		})
	}
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	alone := completedSuite(h, "502", 0, "2026-11-19T15:37:00Z")
	alone.SuiteNoRuns = true
	r.record(alone)
	if got := r.settle(h); got != 0 {
		t.Fatalf("a head with no run at all published %d settlements, want none", got)
	}
}

func TestASourceThatArrivesLateNamesTheRunItShowsReplaced(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sibling bool
	}{{"in the record that holds the runs", false}, {"in the head's other record", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			failed := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			failed.Conclusion = "failure"
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(failed, completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"),
				actionsRun(h, "test", 201, "601", "2026-11-19T15:50:00Z", "2026-11-19T15:55:00Z"), completedSuite(h, "601", 1, "2026-11-19T15:56:00Z"))
			at := h
			if tc.sibling {
				held, _ := putRunCensusAlias(t, r.store, func(st *State) {
					st.RunsWhole, st.Webhook, st.WebhookAt = true, false, 0
				})
				at = head{held.Owner, held.Repo, held.Number, held.SHA}
				awaitRowAtStored(t, r.store, at)
			}
			r.settle(h)
			before := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
			if !reflect.DeepEqual(before.RunCounts, &RunCounts{Unresolved: 2}) || before.SupersededRunIDs != nil {
				t.Fatalf("with no source for run 201 the head settled as %+v superseding %v, want both runs unresolved", before.RunCounts, before.SupersededRunIDs)
			}
			r.fake.Advance(time.Second)
			r.attempt(at, "601", 1, "2026-11-19T15:49:00Z")
			awaitRowAtStored(t, r.store, at)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			r.settle(h)
			after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
			if after.Generation <= before.Generation || !reflect.DeepEqual(after.RunCounts, &RunCounts{Passed: 1}) || !slices.Equal(after.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("once run 201's source arrived the head settled at generation %d after %d as %+v superseding %v, want run 201 alone and 101 named", after.Generation, before.Generation, after.RunCounts, after.SupersededRunIDs)
			}
		})
	}
}

func TestARecordNeverReadThatGoesDuringAPublicationLeavesItIncomplete(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	other, _ := siblingOf(t, r, func(st *State) { st.RunsWhole = false })
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	awaitRowAtStored(t, r.store, h)
	publish := r.claimed(h)
	r.expireRecord(other)
	publish()
	latest := func() Summary { return latestSettlements(t, r.pub)[h.owner+"/"+h.repo] }
	told := latest()
	if told.RunCounts == nil || told.RunCounts.Unresolved == 0 || told.RunCounts.Passed != 0 {
		t.Fatalf("a record whose runs were not all known went during the publication, which reports %+v, want every run unresolved", told.RunCounts)
	}
	r.settle(h)
	r.settle(h)
	if after := latest(); after.Generation != told.Generation {
		t.Fatalf("with nothing new the incomplete head settled again as %+v", after.RunCounts)
	}
}

func (r *missedRig) expire(key string) {
	r.t.Helper()
	stream, err := r.store.kv().Streams().Stream(testnats.Context(r.t), "KV_"+bus.CIStateBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := stream.Purge(testnats.Context(r.t), jetstream.WithPurgeSubject("$KV."+bus.CIStateBucket+"."+key)); err != nil {
		r.t.Fatal(err)
	}
}

func TestAHeadWithARecordThatCannotBeReadIsNeverReportedComplete(t *testing.T) {
	for _, leaves := range []string{"deleted", "expired"} {
		t.Run(leaves, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
			passed.AppID = "271000"
			r.record(passed)
			damaged := Key("Example-Org", "Example-Repo", h.number, h.sha)
			if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), damaged, []byte(`{"checks":[`)); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the copy to note the damaged record", func() ([]string, bool) {
				siblings := r.store.siblings(h.key(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha})
				return siblings, slices.Equal(siblings, []string{damaged})
			})
			r.settle(h)
			before := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
			if !reflect.DeepEqual(before.RunCounts, &RunCounts{Unresolved: 1}) {
				t.Fatalf("beside a record that cannot be read the head settled as %+v, want its run unresolved", before.RunCounts)
			}
			listed := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), listed, HeadListing{Runs: []contracts.CIObservation{passed}}); err != nil {
				t.Fatalf("a record that cannot be read refused the healthy one its listing: %v", err)
			}
			if leaves == "deleted" {
				if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), damaged); err != nil {
					t.Fatal(err)
				}
			} else {
				r.expire(damaged)
				r.store.maxAge.Store(time.Hour.Milliseconds())
				r.store.mu.Lock()
				r.store.unread[strings.ToLower(damaged)][damaged] = r.fake.Now().Add(-2 * time.Hour).UnixMilli()
				r.store.mu.Unlock()
				r.store.sweepExpired()
			}
			testwait.Until(t, "the copy to drop the damaged record", func() ([]string, bool) {
				siblings := r.store.siblings(h.key(), listed)
				return siblings, len(siblings) == 0
			})
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			r.settle(h)
			if after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; after.Generation != before.Generation {
				t.Fatalf("a damaged record that went, whose runs nobody read, settled the head again as %+v", after.RunCounts)
			}
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), listed, HeadListing{Runs: []contracts.CIObservation{passed}}); err != nil {
				t.Fatal(err)
			}
			r.settle(h)
			if after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; after.Generation <= before.Generation || !reflect.DeepEqual(after.RunCounts, &RunCounts{Passed: 1}) {
				t.Fatalf("GitHub's whole listing after the damaged record went settled the head at generation %d after %d as %+v, want its run current", after.Generation, before.Generation, after.RunCounts)
			}
		})
	}
}

func TestALateRunThatWasReplacedIsNamedInOneMoreSettlement(t *testing.T) {
	r, h := newMissedRig(t), missedHead(98)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
	r.record(actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
	r.job(h, 201, 2)
	r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	if got, sum := r.settle(h), r.settled(); got != 1 || sum.SupersededRunIDs != nil {
		t.Fatalf("the newest attempt published %d settlements superseding %v, want one that names no run", got, sum.SupersededRunIDs)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	old := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	old.Conclusion = "failure"
	for _, delivery := range []string{"first", "repeated"} {
		r.fake.Advance(time.Second)
		r.record(old)
		got := r.settle(h)
		if sum := r.settled(); got != 2 || !slices.Equal(sum.SupersededRunIDs, []uint64{101}) || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1}) {
			t.Fatalf("the %s delivery of a replaced run left %d settlements, the last %+v superseding %v, want one more that names run 101", delivery, got, sum.RunCounts, sum.SupersededRunIDs)
		}
	}
	if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); after.Hash() != before.Hash() || after.Generation <= before.Generation {
		t.Fatalf("a replaced run moved the snapshot or no generation: before %d, after %d", before.Generation, after.Generation)
	}
}

func TestAWriteToOneRecordOfAHeadWakesTheOthers(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	r.record(passed)
	running := func(status, conclusion string) {
		t.Helper()
		held, _ := putRunCensusAlias(t, r.store, func(st *State) {
			st.RunsWhole, st.Webhook, st.WebhookAt = true, false, 0
			st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 101, AppID: "57789", Status: status, Conclusion: conclusion, ObservedAt: "2026-11-19T15:35:00Z"}}
		})
		awaitRowAtStored(t, r.store, head{held.Owner, held.Repo, held.Number, held.SHA})
	}
	running("in_progress", "")
	if got := r.settle(h); got != 0 {
		t.Fatalf("a run of the head's other whole record still runs, and %d settlements published", got)
	}
	running("completed", "failure")
	r.settle(h)
	if sum, settled := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !settled || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("once the run ended the head settled %t as %+v, want the failure its other record holds beside its own success before the held bound", settled, sum.RunCounts)
	}
}

func TestAClaimPublishesNothingWhileAnAliasRunsOn(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	r.record(passed)
	r.fake.Advance(2 * heldDebounce)
	before, _ := recordRunsStored(t, r.store)
	claimed, ok, err := r.store.ClaimSettlement(h.key(), before.Hash(), before.Generation, r.fake.Now().UnixMilli(), heldDebounce)
	if err != nil || !ok {
		t.Fatalf("claim the head = %t, %v", ok, err)
	}
	alias, _ := putRunCensusAlias(t, r.store, func(st *State) {
		st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 101, AppID: "57789", Status: "queued", ObservedAt: "2026-11-19T15:37:00Z"}}
	})
	awaitRowAtStored(t, r.store, head{alias.Owner, alias.Repo, alias.Number, alias.SHA})
	if outcome := r.z.publish(r.pub, r.logger, h.key(), h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli()); outcome == publishEnded || r.pub.count() != 0 {
		t.Fatalf("a claim taken before the alias appeared published over its queued run: outcome %d, %d settlements", outcome, r.pub.count())
	}
}

func TestAnIncompleteCensusReportsTheFailureASkippedRunHides(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	failed := actionsRun(h, "test", 101, "", "", "2026-11-19T15:35:00Z")
	failed.Conclusion = "failure"
	skipped := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	skipped.Conclusion = "skipped"
	r.record(failed, skipped)
	rewriteAsEarlierBuild(t, r.store, func(*State) {})
	lost, _ := recordRunsStored(t, r.store)
	if lost.Checks["test"].Concluded.CheckRunID != 101 || len(lost.Runs) != 0 || len(lost.ChecksByApp) != 0 {
		t.Fatalf("the earlier build's record does not hold run 101 below its check alone: %+v", lost)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("the incomplete census published %d settlements, want 1", got)
	}
	sum := r.settled()
	if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].ID != 101 || sum.CheckRunDetails[0].Conclusion != "failure" ||
		sum.CheckRunDetails[0].URL != failed.URL || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 2}) ||
		!strings.Contains(r.pub.last().PayloadSummary, "failing: test") {
		t.Fatalf("the skipped run hides the failure below it: %+v %s", sum.CheckRunDetails, r.pub.last().PayloadSummary)
	}
}

func TestAHeadWaitsForARunOnlyItsAliasesAppRowNames(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(actionsRun(h, "test", 104, "", "", "2026-11-19T15:36:00Z"))
	hold := func(status, conclusion string) {
		t.Helper()
		held, _ := putRunCensusAlias(t, r.store, func(st *State) {
			st.Webhook, st.WebhookAt = false, 0
			st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 103, AppID: "57789", Status: "completed", Conclusion: "success"}}
			st.ChecksByApp = map[string]map[string]AppRun{"test": {contracts.GithubActionsAppID: {CheckRunID: 101, Status: status, Conclusion: conclusion}}}
		})
		awaitRowAtStored(t, r.store, head{held.Owner, held.Repo, held.Number, held.SHA})
	}
	hold("queued", "")
	r.settle(h)
	if sum, settled := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; settled {
		t.Fatalf("the head settled as %+v while run 101 of its alias's App row is queued", sum.CheckRunDetails)
	}
	hold("completed", "failure")
	r.settle(h)
	sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
	if !slices.ContainsFunc(sum.CheckRunDetails, func(run CheckRunDetail) bool {
		return run.ID == 101 && run.Conclusion == "failure" && run.Disposition == dispositionUnresolved
	}) {
		t.Fatalf("the head settled as %+v, want the App row's failed run 101 beside its own", sum.CheckRunDetails)
	}
}

func TestAnIncompleteCensusReportsTheRunTheCIOKEvidenceEndLeftBelowItsCheck(t *testing.T) {
	sum := SummaryOf(State{Checks: map[string]Check{"ci-ok": {Name: "ci-ok", CheckRunID: 95, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		BeforeCIOKEnd: CIOKRun{ConcludedRun: ConcludedRun{CheckRunID: 90, Conclusion: "failure", URL: "https://example-host/runs/90"}, StartedAt: "2026-11-19T15:30:00Z"}}}})
	if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].ID != 90 || sum.CheckRunDetails[0].Conclusion != "failure" ||
		sum.CheckRunDetails[0].Disposition != dispositionUnresolved {
		t.Fatalf("the incomplete census reports %+v, want the failed run 90 below its check too", sum.CheckRunDetails)
	}
}

func siblingOf(t *testing.T, r *missedRig, edit func(*State)) (State, uint64) {
	t.Helper()
	held, revision := putRunCensusAlias(t, r.store, func(st *State) {
		st.RunsWhole, st.Webhook, st.WebhookAt = true, false, 0
		st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 101, AppID: "57789", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:35:00Z"}}
		if edit != nil {
			edit(st)
		}
	})
	awaitRowAtStored(t, r.store, head{held.Owner, held.Repo, held.Number, held.SHA})
	return held, revision
}

func passedAppRun(h head) contracts.CIObservation {
	passed := actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	passed.AppID = "271000"
	return passed
}

func appRun(h head, name string, id uint64, conclusion string) contracts.CIObservation {
	run := passedAppRun(h)
	run.CheckName, run.CheckRunID, run.Conclusion = name, id, conclusion
	return run
}

func (r *missedRig) expireRecord(st State) {
	r.t.Helper()
	key := Key(st.Owner, st.Repo, st.Number, st.SHA)
	r.expire(key)
	r.store.mu.Lock()
	r.store.dropExpiredLocked(key)
	r.store.mu.Unlock()
}

func (r *missedRig) loseRecord(st State) {
	r.t.Helper()
	if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(r.t), Key(st.Owner, st.Repo, st.Number, st.SHA)); err != nil {
		r.t.Fatal(err)
	}
	waitCacheStateMissing(r.t, r.store, st.Owner, st.Repo, st.Number, st.SHA)
}

func TestAFailureOutlivesTheRecordThatHeldIt(t *testing.T) {
	for _, tc := range []struct{ noticed, expired bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
		noticed := tc.noticed
		t.Run(fmt.Sprintf("noticed before the next result %t, expired %t", noticed, tc.expired), func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			other, _ := siblingOf(t, r, nil)
			r.settle(h)
			latest := func() Summary { return latestSettlements(t, r.pub)[h.owner+"/"+h.repo] }
			told := latest()
			if !reflect.DeepEqual(told.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
				t.Fatalf("the head settled as %+v, want the failure its other record holds beside its own success", told.RunCounts)
			}
			if tc.expired {
				r.expireRecord(other)
			} else {
				r.loseRecord(other)
			}
			if !noticed {
				r.restart()
			}
			if noticed {
				runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
				r.settle(h)
				if after := latest(); after.Generation != told.Generation {
					t.Fatalf("the loss of a record, no news of a check, settled the head again as %+v", after.RunCounts)
				}
			}
			for n, name := range []string{"lint", "docs"} {
				r.record(appRun(h, name, uint64(103+n), "success"))
				r.settle(h)
				after := latest()
				kept := slices.IndexFunc(after.CheckRunDetails, func(run CheckRunDetail) bool { return run.ID == 101 })
				if !reflect.DeepEqual(after.RunCounts, &RunCounts{Passed: 2 + n, Unresolved: 1}) || kept < 0 ||
					after.CheckRunDetails[kept].Conclusion != "failure" || after.CheckRunDetails[kept].AppID != 57789 {
					t.Fatalf("after the loss and %s's pass the head settled as %+v with %+v, want the known failure unresolved beside its own passes", name, after.RunCounts, after.CheckRunDetails)
				}
			}
			listed := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			own := []contracts.CIObservation{passedAppRun(h), appRun(h, "lint", 103, "success"), appRun(h, "docs", 104, "success")}
			before := latest()
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), listed, HeadListing{Runs: own}); err != nil {
				t.Fatal(err)
			}
			r.settle(h)
			if after := latest(); after.Generation != before.Generation || after.RunCounts.Unresolved != 1 {
				t.Fatalf("a listing that leaves the failure out settled the head as %+v, want it unresolved as before", after.RunCounts)
			}
			failed := appRun(h, "test", 101, "failure")
			failed.AppID, failed.ObservedAt = "57789", "2026-11-19T15:35:00Z"
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), listed, HeadListing{Runs: append(own, failed)}); err != nil {
				t.Fatal(err)
			}
			r.settle(h)
			if after := latest(); !reflect.DeepEqual(after.RunCounts, &RunCounts{Passed: 3, Failed: 1}) {
				t.Fatalf("a listing that holds the failure settled the head as %+v, want it current", after.RunCounts)
			}
		})
	}
}

func (r *missedRig) restart() {
	forgetTestSummarizer(r.store)
	r.store.detachSummary()
}

func TestARunThatHeldAHeadHoldsItAfterItsRecordIsGone(t *testing.T) {
	for _, settledFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("after a settlement %t", settledFirst), func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			published := 0
			if settledFirst {
				published = r.settle(h)
			}
			other, _ := siblingOf(t, r, func(st *State) {
				st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 101, AppID: "57789", Status: "queued", ObservedAt: "2026-11-19T15:35:00Z"}}
			})
			if got := r.settle(h); got != published {
				t.Fatalf("beside a queued run of its other record the head published %d settlements, want %d", got, published)
			}
			r.loseRecord(other)
			r.restart()
			r.fake.Advance(2 * heldBound)
			if got := r.settle(h); got != published {
				t.Fatalf("after its record went and the listener restarted, the queued run let %d settlements publish, want %d", got, published)
			}
			failed := appRun(h, "test", 101, "failure")
			failed.AppID, failed.ObservedAt = "57789", "2026-11-19T15:40:00Z"
			r.record(failed)
			if got := r.settle(h); got != published+1 {
				t.Fatalf("the end of the run published %d settlements, want %d", got, published+1)
			}
			if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
				t.Fatalf("once the run ended the head settled as %+v, want both runs current", sum.RunCounts)
			}
		})
	}
}

func TestARunThatOnlyAnOverflowedRecordHoldsHoldsNoHead(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	queued := map[string]Check{"test": {Name: "test", CheckRunID: 101, AppID: "57789", Status: "queued", ObservedAt: "2026-11-19T15:35:00Z"}}
	siblingOf(t, r, func(st *State) { st.Checks = queued })
	if got := r.settle(h); got != 0 {
		t.Fatalf("beside a queued run of its other record the head published %d settlements", got)
	}
	siblingOf(t, r, func(st *State) { st.Checks, st.Overflowed, st.Others = queued, true, nil })
	r.settle(h)
	if sum, settled := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !settled || !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 2}) {
		t.Fatalf("once that record takes no more results the head settled %t as %+v, want an incomplete result with the queued run in it", settled, sum.RunCounts)
	}
}

func TestARunThatARecordHoldsAgainIsReportedCurrent(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	other, _ := siblingOf(t, r, nil)
	r.settle(h)
	r.loseRecord(other)
	r.record(appRun(h, "lint", 103, "success"))
	r.settle(h)
	latest := func() Summary { return latestSettlements(t, r.pub)[h.owner+"/"+h.repo] }
	if sum := latest(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2, Unresolved: 1}) {
		t.Fatalf("after the loss of its other record the head settled as %+v", sum.RunCounts)
	}
	siblingOf(t, r, nil)
	r.settle(h)
	sum := latest()
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2, Failed: 1}) {
		t.Fatalf("a record that holds the failure again leaves the head settled as %+v, want it current", sum.RunCounts)
	}
	r.settle(h)
	if again := latest(); again.Generation != sum.Generation {
		t.Fatalf("with nothing new the head settled again at generation %d after %d", again.Generation, sum.Generation)
	}
}

func TestAFailureSeenBeforeItWasPublishedOutlivesItsRecord(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	r.settle(h)
	other, _ := siblingOf(t, r, nil)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	awaitRowAtStored(t, r.store, h)
	r.loseRecord(other)
	r.restart()
	r.settle(h)
	sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Unresolved: 1}) || !slices.ContainsFunc(sum.CheckRunDetails, func(run CheckRunDetail) bool { return run.ID == 101 && run.Conclusion == "failure" }) {
		t.Fatalf("a failure seen in a record that went before the next settlement leaves %+v with %+v, want it unresolved", sum.RunCounts, sum.CheckRunDetails)
	}
}

func TestAKeptRunEndsWhereTheProjectionShowsItReplaced(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	other, _ := siblingOf(t, r, nil)
	r.settle(h)
	r.loseRecord(other)
	newer := appRun(h, "test", 110, "success")
	newer.AppID = "57789"
	r.record(newer)
	r.settle(h)
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2}) || !slices.Contains(sum.SupersededRunIDs, 101) {
		t.Fatalf("a newer run of the lost failure's App and name settled the head as %+v replacing %v, want run 101 named as replaced", sum.RunCounts, sum.SupersededRunIDs)
	}
}

func TestAFailureThatOnlyALostThirdRecordHeldReachesTheOthers(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	lost, _ := siblingOf(t, r, nil)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	awaitRowAtStored(t, r.store, h)
	first := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	r.expireRecord(lost)
	later := first
	later.Owner, later.Repo, later.Others = "EXAMPLE-ORG", "EXAMPLE-REPO", nil
	later.Checks = map[string]Check{"lint": {Name: "lint", CheckRunID: 103, AppID: "271000", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T15:41:00Z"}}
	raw, err := json.Marshal(later)
	if err != nil {
		t.Fatal(err)
	}
	third := head{later.Owner, later.Repo, later.Number, later.SHA}
	if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), third.key(), raw); err != nil {
		t.Fatal(err)
	}
	awaitRowAtStored(t, r.store, third)
	r.settle(third)
	sum := latestSettlements(t, r.pub)[third.owner+"/"+third.repo]
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2, Unresolved: 1}) || !slices.ContainsFunc(sum.CheckRunDetails, func(run CheckRunDetail) bool { return run.ID == 101 && run.Conclusion == "failure" }) {
		t.Fatalf("a record made after the failure's own record went settled as %+v with %+v, want the failure another record remembers", sum.RunCounts, sum.CheckRunDetails)
	}
}

func TestARecordThatAddedNothingLeavesNothingBehind(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	other, _ := siblingOf(t, r, func(st *State) {
		st.Checks = map[string]Check{"test": {Name: "test", CheckRunID: 102, AppID: "271000", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T15:36:00Z"}}
	})
	r.settle(h)
	if own := getState(t, r.store, h.owner, h.repo, h.number, h.sha); own.Others != nil {
		t.Fatalf("beside a record that holds nothing more the head keeps %+v", own.Others)
	}
	r.loseRecord(other)
	r.record(appRun(h, "lint", 103, "success"))
	r.settle(h)
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2}) {
		t.Fatalf("the loss of a record that held no run of its own settled the head as %+v, want its two passes", sum.RunCounts)
	}
}

func filledChecks(first, count int) map[string]Check {
	checks := map[string]Check{}
	for id := first; id < first+count; id++ {
		name := fmt.Sprintf("check-%d", id)
		checks[name] = Check{Name: name, CheckRunID: checkRunID(id), AppID: "57789", Status: "completed", Conclusion: "failure",
			ObservedAt: "2026-11-19T15:35:00Z", URL: "https://example.test/" + strings.Repeat("x", 1400)}
	}
	return checks
}

func (r *missedRig) put(h head, edit func(*State)) uint64 {
	r.t.Helper()
	own := getState(r.t, r.store, h.owner, h.repo, h.number, h.sha)
	edit(&own)
	raw, err := json.Marshal(own)
	if err != nil {
		r.t.Fatal(err)
	}
	revision, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(r.t), h.key(), raw)
	if err != nil {
		r.t.Fatal(err)
	}
	awaitRowAtStored(r.t, r.store, h)
	return revision
}

func (r *missedRig) claimed(h head) func() {
	r.t.Helper()
	awaitRowAtStored(r.t, r.store, h)
	r.fake.Advance(2 * heldDebounce)
	now := r.fake.Now().UnixMilli()
	row, _ := r.store.cached(h.key())
	st, ok, err := r.store.ClaimSettlement(h.key(), row.Hash(), row.Generation, now, heldDebounce)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement: %t, %v", ok, err)
	}
	return func() {
		testSummarizer(r.store, heldDebounce).publish(r.pub, r.logger, h.key(), h.sha, st.Generation, st.Hash(), st.Claim.ClaimedAt, 0, now)
	}
}

func TestEvidenceARecordHasNoRoomForStopsItsHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		others int
		learns func(r *missedRig, h head, see func())
	}{
		{"seen at a review, with room", 20, func(r *missedRig, _ head, see func()) {
			see()
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		}},
		{"seen at a review", 200, func(r *missedRig, _ head, see func()) {
			see()
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		}},
		{"first seen at the publication", 200, func(r *missedRig, h head, see func()) {
			publish := r.claimed(h)
			see()
			publish()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			r.put(h, func(st *State) { maps.Copy(st.Checks, filledChecks(1000, 100)) })
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			tc.learns(r, h, func() { siblingOf(t, r, func(st *State) { st.Checks = filledChecks(2000, tc.others) }) })
			after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if fits := tc.others == 20; after.Overflowed == fits || r.pub.count() != 0 || after.SettledEmitted || len(after.Checks) != 101 {
				t.Fatalf("with %d runs of another record the head overflowed %t, published %d and holds %d checks; want it stopped only where its record cannot keep them", tc.others, after.Overflowed, r.pub.count(), len(after.Checks))
			}
		})
	}
}

func TestARecordIsHeldToItsBoundAsItsSettlementLeavesIt(t *testing.T) {
	settle := func(t *testing.T, shared bool, pad int) (published bool, size int) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		r.put(h, func(st *State) {
			run := st.Checks["test"]
			run.URL = "https://example.test/" + strings.Repeat("x", pad)
			st.Checks["test"] = run
		})
		if shared {
			siblingOf(t, r, nil)
		}
		r.settle(h)
		entry, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
		if err != nil {
			t.Fatal(err)
		}
		_, published = latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
		return published, len(entry.Value())
	}
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside another record %t", shared), func(t *testing.T) {
			_, small := settle(t, shared, 0)
			if published, size := settle(t, shared, maxEvidenceBytes-small); !published || size != maxEvidenceBytes {
				t.Fatalf("a record its settlement leaves at %d bytes, its bound of %d, published %t", size, maxEvidenceBytes, published)
			}
			if published, _ := settle(t, shared, maxEvidenceBytes-small+1); published {
				t.Fatal("a record its settlement would leave one byte past its bound published")
			}
		})
	}
}

func TestAHeadIsNotReadAgainstRecordsTheCopyHasNotLoaded(t *testing.T) {
	for first, name := range []string{"the head's own record first", "its other record first"} {
		t.Run(name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			other, revision := siblingOf(t, r, nil)
			awaitRowAtStored(t, r.store, h)
			heads := []head{h, {other.Owner, other.Repo, other.Number, other.SHA}}
			loaded := make([]kvwatch.Entry, 0, 2)
			for _, at := range heads {
				entry, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), at.key())
				if err != nil {
					t.Fatal(err)
				}
				loaded = append(loaded, kvwatch.Entry{Key: at.key(), Value: entry.Value(), Revision: entry.Revision(), Op: kvwatch.OpPut})
			}
			read := kvwatch.Read{Epoch: r.store.watcher.Epoch() + 1, Recreated: true, LastSeq: revision}
			r.store.mu.Lock()
			for _, at := range heads {
				r.store.dropExpiredLocked(at.key())
			}
			r.store.mu.Unlock()
			into := ciCache{r.store}
			into.BeginRead(read)
			into.Apply(loaded[first], read)
			if got := r.settle(heads[first]); got != 0 {
				t.Fatalf("a head whose other record is not loaded yet published %d settlements", got)
			}
			into.Apply(loaded[1-first], read)
			into.CompleteRead(read)
			r.settle(heads[first])
			for _, at := range heads {
				if sum := latestSettlements(t, r.pub)[at.owner+"/"+at.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
					t.Fatalf("once the copy holds every record %s settled as %+v, want both runs", at.key(), sum.RunCounts)
				}
			}
		})
	}
}

func TestADamagedRecordStaysKnownUntilItIsGone(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	listed := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	damaged := Key("Example-Org", "Example-Repo", h.number, h.sha)
	revision, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), damaged, []byte(`{"checks":[`))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the copy to note the damaged record", func() ([]string, bool) {
		siblings := r.store.siblings(h.key(), listed)
		return siblings, slices.Equal(siblings, []string{damaged})
	})
	read := kvwatch.Read{Epoch: r.store.watcher.Epoch()}
	into := ciCache{r.store}
	into.Apply(kvwatch.Entry{Key: damaged, Revision: revision - 1, Op: kvwatch.OpDelete}, read)
	if siblings := r.store.siblings(h.key(), listed); !slices.Equal(siblings, []string{damaged}) {
		t.Fatalf("a delete older than the damaged record left the head's other records as %v", siblings)
	}
	into.BeginRead(read)
	into.CompleteRead(read)
	if siblings := r.store.siblings(h.key(), listed); len(siblings) != 0 {
		t.Fatalf("a whole read of the bucket that holds no damaged record left %v", siblings)
	}
}

func TestAHeadHeldByItsOtherRecordsMissingCountSaysSoAndAsksForIt(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	siblingOf(t, r, func(st *State) {
		st.Checks = map[string]Check{"build": {Name: "build", CheckRunID: 101, AppID: contracts.GithubActionsAppID, SuiteID: "501", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:35:00Z"}}
		st.Suites = map[string]Suite{"501": {ID: "501", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:37:00Z"}}
		st.SuiteFacts = map[string]SuiteFacts{"501": {Attempts: []Attempt{{Number: 1, StartedAt: "2026-11-19T15:29:00Z"}}}}
	})
	if got := r.settle(h); got != 0 {
		t.Fatalf("a head whose other record lacks a suite's run count published %d settlements", got)
	}
	r.fake.Advance(heldBound)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	if _, asked := readRequestOf(t, r.store, h); !asked {
		t.Fatal("at the held-head bound the head asked for no read of the missing count")
	}
	line, logged := logtest.LineWhere(logtest.JSONLines(t, r.logs.String()), func(line map[string]any) bool {
		return line["msg"] == "checks held a head" && line["owner"] == h.owner
	})
	if !logged || !reflect.DeepEqual(line["held"], []any{"501 " + string(heldSuiteUnknown)}) {
		t.Fatalf("the held head's own log line is %+v (logged %t), want the suite of its other record that holds it", line, logged)
	}
	listed := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	build := actionsRun(h, "build", 101, "501", "", "2026-11-19T15:35:00Z")
	build.Conclusion = "failure"
	if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), listed, HeadListing{Runs: []contracts.CIObservation{build, passedAppRun(h)},
		Suites: []contracts.CIObservation{completedSuite(h, "501", 1, "2026-11-19T15:37:00Z")}}); err != nil {
		t.Fatal(err)
	}
	r.settle(h)
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("once the count is known the head settled as %+v, want both runs", sum.RunCounts)
	}
}

type earlierState struct {
	Owner            string                       `json:"owner"`
	Repo             string                       `json:"repo"`
	Number           string                       `json:"number"`
	SHA              string                       `json:"sha"`
	RepositoryID     string                       `json:"repository_id,omitempty"`
	RepositoryNodeID string                       `json:"repository_node_id,omitempty"`
	Checks           map[string]Check             `json:"checks"`
	ChecksByApp      map[string]map[string]AppRun `json:"checks_by_app,omitempty"`
	Suites           map[string]earlierSuite      `json:"suites"`
	Statuses         map[string]Status            `json:"statuses,omitempty"`
	LastEventAt      int64                        `json:"last_event_at"`
	Generation       uint64                       `json:"generation"`
	EmittedCount     uint64                       `json:"emitted_count"`
	SettledEmitted   bool                         `json:"settled_emitted"`
	Claim            *SettlementClaim             `json:"claim,omitempty"`
	Runs             map[string][]Check           `json:"runs,omitempty"`
	RunsWhole        bool                         `json:"runs_whole,omitempty"`
	SuiteFacts       map[string]earlierSuiteFacts `json:"suite_facts,omitempty"`
	JobAttempts      map[checkRunID]int           `json:"job_attempts,omitempty"`
	DroppedRuns      map[string][]checkRunID      `json:"dropped_runs,omitempty"`
	Overflowed       bool                         `json:"overflowed,omitempty"`
	Webhook          bool                         `json:"webhook,omitempty"`
	WebhookAt        int64                        `json:"webhook_at,omitempty"`
	Schema           int                          `json:"schema,omitempty"`
	VerifiedRev      uint64                       `json:"verified_rev,omitempty"`
	VerifiedStream   int64                        `json:"verified_stream,omitempty"`
	VerifyHeldRev    uint64                       `json:"verify_held_rev,omitempty"`
	VerifyHeldStream int64                        `json:"verify_held_stream,omitempty"`
	VerifyHeldAt     int64                        `json:"verify_held_at,omitempty"`
	VerifyStopped    string                       `json:"verify_stopped,omitempty"`
	VerifyStops      int                          `json:"verify_stops,omitempty"`
	VerifyRetryAt    int64                        `json:"verify_retry_at,omitempty"`
	SettledHash      string                       `json:"settled_hash,omitempty"`
}

type earlierSuite struct {
	ID               string `json:"id"`
	AppID            string `json:"app_id"`
	Status           string `json:"status"`
	Conclusion       string `json:"conclusion"`
	ObservedAt       string `json:"observed_at"`
	NoPullRequest    bool   `json:"no_pull_request,omitempty"`
	LatestRuns       int    `json:"latest_runs,omitempty"`
	CompletedAttempt int    `json:"completed_attempt,omitempty"`
}

type earlierSuiteFacts struct {
	Path     string    `json:"path,omitempty"`
	Event    string    `json:"event,omitempty"`
	RunID    string    `json:"run_id,omitempty"`
	Attempts []Attempt `json:"attempts,omitempty"`
	Listed   bool      `json:"listed,omitempty"`
}

func TestASuiteCountedAtZeroSurvivesAnEarlierBuildsVerifyAnswer(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	empty := completedSuite(h, "502", 0, "2026-11-19T15:37:00Z")
	empty.SuiteNoRuns = true
	r.record(passedAppRun(h), empty)
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	raw, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	var earlier earlierState
	if err := json.Unmarshal(raw, &earlier); err != nil {
		t.Fatal(err)
	}
	earlier.VerifiedRev, earlier.VerifiedStream = 7, 1
	if raw, err = json.Marshal(earlier); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
		t.Fatal(err)
	}
	awaitRowAtStored(t, r.store, h)
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.VerifiedRev != 7 || after.namesHash() != before.namesHash() || !SettlementReady(before) || !SettlementReady(after) {
		t.Fatalf("an earlier build's answer moved the name-level hash or readiness: before %+v, after %+v", before, after)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("after an earlier build wrote the record again the head published %d settlements, want 1", got)
	}
}

func TestEvidenceFoundDuringAPublicationOutlivesItsMark(t *testing.T) {
	failed := func(run CheckRunDetail) bool {
		return run.ID == 101 && run.Conclusion == "failure" && run.Disposition == dispositionUnresolved
	}
	for _, tc := range []struct {
		name    string
		earlier bool
		sibling func(*State)
		want    RunCounts
	}{
		{"a failure, as the head first settles", false, nil, RunCounts{Passed: 1, Unresolved: 1}},
		{"a failure, as the head settles again", true, nil, RunCounts{Passed: 2, Unresolved: 1}},
		{"a record whose runs were not all known", false, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() }, RunCounts{Unresolved: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			if tc.earlier {
				r.settle(h)
				r.record(appRun(h, "lint", 104, "success"))
			}
			publish := r.claimed(h)
			r.pub.beforePublish = func() {
				r.pub.beforePublish = nil
				other, _ := siblingOf(t, r, tc.sibling)
				row, _ := r.store.cached(h.key())
				if err := r.store.reviewHead(h.key(), row); err != nil {
					t.Fatal(err)
				}
				if held := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held.Others == nil || held.Claim == nil {
					t.Fatalf("the review left the claimed record with %+v and claim %+v, so the case tests nothing", held.Others, held.Claim)
				}
				r.loseRecord(other)
			}
			publish()
			sent := r.pub.count()
			told := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
			if told.RunCounts.Unresolved != 0 {
				t.Fatalf("the settlement built before the review reports %+v, so the case tests nothing", told.RunCounts)
			}
			for range 3 {
				awaitRowAtStored(t, r.store, h)
				r.settle(h)
			}
			after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
			if r.pub.count() != sent+1 || after.Generation <= told.Generation || !reflect.DeepEqual(after.RunCounts, &tc.want) ||
				tc.sibling == nil && !slices.ContainsFunc(after.CheckRunDetails, failed) {
				t.Fatalf("after the publication %d more settlements report %+v with %+v, want one that reports %+v", r.pub.count()-sent, after.RunCounts, after.CheckRunDetails, tc.want)
			}
			r.record(appRun(h, "other", 103, "success"))
			r.settle(h)
			if next := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; r.pub.count() != sent+2 || next.RunCounts.Unresolved == 0 || tc.sibling == nil && !slices.ContainsFunc(next.CheckRunDetails, failed) {
				t.Fatalf("the head's next own result reports %+v with %+v, want what the review found still in it", next.RunCounts, next.CheckRunDetails)
			}
		})
	}
	t.Run("what the settlement reported, where the record moves on", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		other, _ := siblingOf(t, r, nil)
		publish := r.claimed(h)
		r.pub.beforePublish = func() {
			r.pub.beforePublish = nil
			r.record(appRun(h, "other", 103, "success"))
		}
		publish()
		if told := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(told.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
			t.Fatalf("the settlement reports %+v, want the failure the other record holds", told.RunCounts)
		}
		r.loseRecord(other)
		awaitRowAtStored(t, r.store, h)
		r.settle(h)
		if next := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(next.RunCounts, &RunCounts{Passed: 2, Unresolved: 1}) || !slices.ContainsFunc(next.CheckRunDetails, failed) {
			t.Fatalf("the settlement after it reports %+v with %+v, want the failure it told still in it", next.RunCounts, next.CheckRunDetails)
		}
	})
	settledAgain := func(t *testing.T, r *missedRig, h head, publish func(), during func(), want RunCounts) {
		t.Helper()
		r.pub.beforePublish = func() {
			r.pub.beforePublish = nil
			during()
		}
		publish()
		told := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]
		for range 3 {
			awaitRowAtStored(t, r.store, h)
			r.settle(h)
		}
		if after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; after.Generation <= told.Generation || !reflect.DeepEqual(after.RunCounts, &want) {
			t.Fatalf("after a settlement of %+v the head last settled as %+v, want one more of %+v", told.RunCounts, after.RunCounts, want)
		}
	}
	t.Run("the doubt a lost record left, where the record moves on", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		other, _ := siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
		runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		awaitRowAtStored(t, r.store, h)
		publish := r.claimed(h)
		r.expireRecord(other)
		settledAgain(t, r, h, publish, func() { r.record(appRun(h, "other", 103, "success")) }, RunCounts{Unresolved: 2})
	})
	t.Run("what the settlement doubted, beside what a review found", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		doubted, _ := siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
		settledAgain(t, r, h, r.claimed(h), func() {
			r.loseRecord(doubted)
			found, _ := siblingOf(t, r, nil)
			row, _ := r.store.cached(h.key())
			if err := r.store.reviewHead(h.key(), row); err != nil {
				t.Fatal(err)
			}
			if held := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held.Others == nil || len(held.Others.Partial) != 0 || !held.RunsWhole {
				t.Fatalf("the review left %+v, whole %t, want the failure alone, or the case tests nothing", held.Others, held.RunsWhole)
			}
			r.loseRecord(found)
		}, RunCounts{Unresolved: 2})
	})
	t.Run("the runs an earlier build's write dropped", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		settledAgain(t, r, h, r.claimed(h), func() { rewriteAsEarlierBuild(t, r.store, func(*State) {}) }, RunCounts{Unresolved: 1})
	})
	for _, tc := range []struct {
		name        string
		gone, moves bool
		want        RunCounts
	}{
		{"a doubt that an earlier build's write dropped", false, false, RunCounts{Unresolved: 1}},
		{"a doubt that an earlier build's new run dropped", false, true, RunCounts{Unresolved: 2}},
		{"the doubt of a lost record that an earlier build's new run dropped", true, true, RunCounts{Unresolved: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			other, _ := siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			publish := r.claimed(h)
			if tc.gone {
				r.expireRecord(other)
			}
			r.pub.beforePublish = func() {
				r.pub.beforePublish = nil
				if tc.moves {
					r.record(appRun(h, "other", 103, "success"))
				}
				if held := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held.Others == nil || len(held.Others.Partial) != 1 || !held.RunsWhole {
					t.Fatalf("the claimed record holds %+v, whole %t, want the other record's doubt, or the case tests nothing", held.Others, held.RunsWhole)
				}
				r.put(h, func(st *State) { st.Others = nil })
			}
			publish()
			if !tc.gone {
				r.loseRecord(other)
			}
			for range 3 {
				awaitRowAtStored(t, r.store, h)
				r.settle(h)
			}
			if after := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(after.RunCounts, &tc.want) {
				t.Fatalf("after an earlier build's write and the loss of a record whose runs were not all known the head settled as %+v, want it incomplete", after.RunCounts)
			}
		})
	}
	list := func(t *testing.T, r *missedRig, h head, runs ...contracts.CIObservation) {
		t.Helper()
		if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: runs}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a doubt that a listing answered once its record was gone", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		other, _ := siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
		runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		settledAgain(t, r, h, r.claimed(h), func() {
			r.expireRecord(other)
			list(t, r, h, passedAppRun(h))
		}, RunCounts{Passed: 1})
	})
	for _, tc := range []struct {
		name  string
		noted bool
	}{{"a damaged record that the listing passed over", true}, {"a damaged record that the settlement saw first and the listing passed over", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
			damaged := Key("EXAMPLE-ORG", "EXAMPLE-REPO", h.number, h.sha)
			damage := func() {
				if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), damaged, []byte(`{"checks":[`)); err != nil {
					t.Fatal(err)
				}
				testwait.Until(t, "the copy to note the damaged record", func() (int, bool) {
					n := len(r.store.siblings(h.key(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}))
					return n, n == 2
				})
			}
			if tc.noted {
				damage()
			}
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			publish := r.claimed(h)
			if !tc.noted {
				damage()
			}
			settledAgain(t, r, h, publish, func() {
				list(t, r, h, passedAppRun(h))
				if err := r.store.watcher.KV().WatchHandle().Delete(testnats.Context(t), damaged); err != nil {
					t.Fatal(err)
				}
				testwait.Until(t, "the copy to drop the damaged record", func() (int, bool) {
					n := len(r.store.siblings(h.key(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}))
					return n, n == 1
				})
			}, RunCounts{Unresolved: 1})
		})
	}
	t.Run("a listing that completed the record itself", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		r.put(h, func(st *State) { st.RunsWhole = false })
		siblingOf(t, r, func(st *State) { st.Checks = sameAppCheck() })
		settledAgain(t, r, h, r.claimed(h), func() {
			list(t, r, h, passedAppRun(h))
		}, RunCounts{Passed: 1})
	})
	t.Run("a review that finds no other result leaves it settled", func(t *testing.T) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		publish := r.claimed(h)
		r.pub.beforePublish = func() {
			r.pub.beforePublish = nil
			siblingOf(t, r, func(st *State) {
				st.Checks, st.SuiteFacts = sameAppCheck(), map[string]SuiteFacts{"777": {Name: "ci", Path: ".github/workflows/ci.yaml", Event: "push", RunID: "701"}}
			})
			row, _ := r.store.cached(h.key())
			if err := r.store.reviewHead(h.key(), row); err != nil {
				t.Fatal(err)
			}
			if held := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held.Others == nil {
				t.Fatal("the review wrote nothing, so the case tests nothing")
			}
		}
		publish()
		for range 3 {
			awaitRowAtStored(t, r.store, h)
			r.settle(h)
		}
		own := func() (count int) {
			for _, env := range r.pub.all() {
				if strings.Contains(env.Payload, `"repo":"`+h.owner+"/"+h.repo+`"`) {
					count++
				}
			}
			return count
		}
		if got, st := own(), getState(t, r.store, h.owner, h.repo, h.number, h.sha); got != 1 || !st.SettledEmitted {
			t.Fatalf("a review that found no other result left %d settlements and the head settled %t, want one", got, st.SettledEmitted)
		}
	})
}

type hookedLeaderKV struct {
	nats.KeyValue
	kv     bus.KeyValue
	before func(key string)
}

func (k hookedLeaderKV) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	k.before(key)
	return k.kv.NewestFromLeader(ctx, key)
}

func TestOverlappingReviewsKeepWhatEachFound(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	other, _ := siblingOf(t, r, func(st *State) { st.Checks = sameAppCheck() })
	otherKey := Key(other.Owner, other.Repo, other.Number, other.SHA)
	awaitRowAtStored(t, r.store, h)
	row, _ := r.store.cached(h.key())
	base, overlapped := r.store.kv, false
	r.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(hookedLeaderKV{base().Legacy(), base(), func(key string) {
			if key != otherKey || overlapped {
				return
			}
			overlapped, r.store.kv = true, base
			third := other
			third.Owner, third.Repo = "EXAMPLE-ORG", "EXAMPLE-REPO"
			third.Checks = map[string]Check{"lint": {Name: "lint", CheckRunID: 201, AppID: "57789", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:35:00Z"}}
			raw, err := json.Marshal(third)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), Key(third.Owner, third.Repo, third.Number, third.SHA), raw); err != nil {
				t.Fatal(err)
			}
			awaitRowAtStored(t, r.store, head{third.Owner, third.Repo, third.Number, third.SHA})
			if err := r.store.reviewHead(h.key(), row); err != nil {
				t.Fatal(err)
			}
			r.loseRecord(third)
			siblingOf(t, r, func(st *State) { st.Others = nil })
		}}, base().WatchHandle(), base().Streams())
	}
	err := r.store.reviewHead(h.key(), row)
	r.store.kv = base
	if err != nil || !overlapped {
		t.Fatalf("the reviews overlapped %t: %v", overlapped, err)
	}
	r.loseRecord(other)
	for range 2 {
		awaitRowAtStored(t, r.store, h)
		r.settle(h)
	}
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Unresolved: 2}) {
		t.Fatalf("two reviews that overlapped left a settlement of %+v with %+v, want the failure that each found", sum.RunCounts, sum.CheckRunDetails)
	}
}

func TestAReviewKeepsNoRunThatTheRecordHasGained(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	other, _ := siblingOf(t, r, nil)
	otherKey := Key(other.Owner, other.Repo, other.Number, other.SHA)
	awaitRowAtStored(t, r.store, h)
	row, _ := r.store.cached(h.key())
	base, gained := r.store.kv, false
	r.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(hookedLeaderKV{base().Legacy(), base(), func(key string) {
			if key == otherKey && !gained {
				gained, r.store.kv = true, base
				run := appRun(h, "test", 101, "failure")
				run.AppID, run.ObservedAt = "57789", "2026-11-19T15:35:00Z"
				r.record(run)
			}
		}}, base().WatchHandle(), base().Streams())
	}
	err := r.store.reviewHead(h.key(), row)
	r.store.kv = base
	if err != nil || !gained {
		t.Fatalf("the record gained the run during the review %t: %v", gained, err)
	}
	if held := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held.Others != nil {
		t.Fatalf("the record holds run 101 itself and beside it %+v, which counts it twice against its bound", held.Others)
	}
}

func TestAReviewKeepsWhatItFoundOfARecordThatMovedOn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		moves func(*missedRig, head, func())
		want  RunCounts
	}{
		{"with a run of its own", func(r *missedRig, h head, _ func()) { r.record(appRun(h, "other", 103, "success")) }, RunCounts{Passed: 2, Unresolved: 1}},
		{"as it settled", func(_ *missedRig, _ head, publish func()) { publish() }, RunCounts{Passed: 1, Unresolved: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			other, _ := siblingOf(t, r, func(st *State) { st.Checks = sameAppCheck() })
			otherKey := Key(other.Owner, other.Repo, other.Number, other.SHA)
			publish := r.claimed(h)
			row, _ := r.store.cached(h.key())
			base, moved := r.store.kv, false
			r.store.kv = func() bus.KeyValue {
				return bus.NewKeyValue(hookedLeaderKV{base().Legacy(), base(), func(key string) {
					if key == otherKey && !moved {
						moved, r.store.kv = true, base
						tc.moves(r, h, publish)
						siblingOf(t, r, nil)
					}
				}}, base().WatchHandle(), base().Streams())
			}
			err := r.store.reviewHead(h.key(), row)
			r.store.kv = base
			if err != nil || !moved {
				t.Fatalf("the record moved on during the review %t: %v", moved, err)
			}
			r.loseRecord(other)
			for range 3 {
				awaitRowAtStored(t, r.store, h)
				r.settle(h)
			}
			if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &tc.want) {
				t.Fatalf("the head last settled as %+v with %+v, want %+v with the failure the review read", sum.RunCounts, sum.CheckRunDetails, tc.want)
			}
		})
	}
}

func TestAReviewThatLearnsNothingWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		see  func(t *testing.T, r *missedRig)
	}{
		{"an incomplete record that holds nothing more", func(t *testing.T, r *missedRig) {
			siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
		}},
		{"an overflowed record that holds nothing more", func(t *testing.T, r *missedRig) {
			siblingOf(t, r, func(st *State) { st.Overflowed, st.Checks = true, sameAppCheck() })
		}},
		{"a record that holds a failure", func(t *testing.T, r *missedRig) { siblingOf(t, r, nil) }},
		{"a damaged record", func(t *testing.T, r *missedRig) {
			key := Key("Example-Org", "Example-Repo", recordRunsNumber, recordRunsSHA)
			if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), key, []byte(`{"checks":[`)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			tc.see(t, r)
			testwait.Until(t, "the copy to know the head's other record", func() (int, bool) {
				n := len(r.store.siblings(h.key(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}))
				return n, n == 1
			})
			r.settle(h)
			r.settle(h)
			awaitRowAtStored(t, r.store, h)
			_, settled := recordRunsStored(t, r.store)
			published := r.pub.count()
			for range 5 {
				r.settle(h)
			}
			if _, revision := recordRunsStored(t, r.store); revision != settled || r.pub.count() != published {
				t.Fatalf("with nothing new the head's record moved from revision %d to %d and published %d more settlements", settled, revision, r.pub.count()-published)
			}
		})
	}
}

func sameAppCheck() map[string]Check {
	return map[string]Check{"test": {Name: "test", CheckRunID: 102, AppID: "271000", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T15:36:00Z"}}
}

func TestADamagedRecordThatArrivesLateMakesTheHeadIncomplete(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	r.settle(h)
	awaitRowAtStored(t, r.store, h)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	damaged := Key("Example-Org", "Example-Repo", h.number, h.sha)
	if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), damaged, []byte(`{"checks":[`)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the copy to note the damaged record", func() (int, bool) {
		n := len(r.store.siblings(h.key(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}))
		return n, n == 1
	})
	r.settle(h)
	if sum := r.settled(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 1}) {
		t.Fatalf("once a record of the head cannot be read it last settled as %+v, want its run unresolved", sum.RunCounts)
	}
}

func TestOnlyAListingMakesKnownWhatALostRecordHeld(t *testing.T) {
	for _, tc := range []struct {
		name             string
		generation       uint64
		damaged, noticed bool
		askedOther       bool
	}{
		{"an incomplete record made again", 1, false, true, false},
		{"one made again that many events moved on", 9, false, true, false},
		{"one listed before a review noticed", 9, false, false, false},
		{"one listed under its own key before a review noticed", 1, false, false, true},
		{"a damaged record made again", 9, true, true, false},
		{"a damaged one listed before a review noticed", 1, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			key := Key("Example-Org", "Example-Repo", h.number, h.sha)
			if tc.damaged {
				if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), key, []byte(`{"checks":[`)); err != nil {
					t.Fatal(err)
				}
				testwait.Until(t, "the copy to note the damaged record", func() (int, bool) {
					n := len(r.store.siblings(h.key(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}))
					return n, n == 1
				})
			} else {
				siblingOf(t, r, func(st *State) { st.RunsWhole, st.Generation, st.Checks = false, 4, sameAppCheck() })
			}
			r.settle(h)
			r.expire(key)
			again, _ := siblingOf(t, r, func(st *State) { st.Generation, st.Checks, st.Others = tc.generation, sameAppCheck(), nil })
			lint := appRun(h, "lint", 103, "success")
			latest := func() Summary { return latestSettlements(t, r.pub)[h.owner+"/"+h.repo] }
			if tc.noticed {
				r.record(lint)
				r.settle(h)
				if sum := latest(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 2}) {
					t.Fatalf("beside a new record under the lost one's key the head settled as %+v, want it still incomplete", sum.RunCounts)
				}
			}
			asked, runs := h, []contracts.CIObservation{passedAppRun(h), lint}
			if tc.askedOther {
				asked = head{again.Owner, again.Repo, again.Number, again.SHA}
				for i := range runs {
					runs[i].Owner, runs[i].Repo = asked.owner, asked.repo
				}
			}
			if changed, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: asked.owner, Repo: asked.repo, Number: asked.number, SHA: asked.sha}, HeadListing{Runs: runs}); err != nil || !changed {
				t.Fatalf("GitHub's whole listing changed the head: %t, %v", changed, err)
			}
			r.settle(h)
			r.settle(h)
			if sum := latest(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2}) {
				t.Fatalf("GitHub's whole listing settled the head as %+v, want its two passes current", sum.RunCounts)
			}
		})
	}
}

func (r *missedRig) through(t *testing.T, call func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	if err := testwait.Until(t, "the call to end, its retry's pause included", func() (err error, ended bool) {
		r.fake.Advance(time.Millisecond)
		select {
		case err = <-done:
			return err, true
		default:
			return nil, false
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAReviewDuringAListingLeavesTheHeadComplete(t *testing.T) {
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	other := head{"Example-Org", "Example-Repo", h.number, h.sha}
	review := func(r *missedRig, key string) error {
		st, _, _, _, err := leaderRecord(context.Background(), r.store.kv(), key)
		if err != nil {
			return err
		}
		return r.store.reviewHead(key, cachedOf(st, 1, ""))
	}

	reviewAt := func(t *testing.T, r *missedRig, at, reviewed string) {
		r.store.casHook = func(written string) {
			if written == at {
				r.store.casHook = nil
				if err := review(r, reviewed); err != nil {
					t.Errorf("review %s: %v", reviewed, err)
				}
			}
		}
	}
	remember := func(t *testing.T, r *missedRig) {
		siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
		r.settle(h)
	}
	remake := func(t *testing.T, r *missedRig) {
		remember(t, r)
		r.expire(other.key())
		siblingOf(t, r, func(st *State) { st.Checks, st.Others = sameAppCheck(), nil })
	}
	for _, tc := range []struct {
		name  string
		asked head
		adds  bool
		run   func(t *testing.T, r *missedRig, list func() error)
	}{
		{"between its writes to a whole record and an incomplete one", h, true, func(t *testing.T, r *missedRig, list func() error) {
			remember(t, r)
			reviewAt(t, r, other.key(), h.key())
			r.through(t, list)
		}},
		{"between its writes to two incomplete records", h, true, func(t *testing.T, r *missedRig, list func() error) {
			remember(t, r)
			r.put(h, func(st *State) { st.RunsWhole = false })
			r.settle(h)
			r.settle(h)
			reviewAt(t, r, h.key(), other.key())
			r.through(t, list)
		}},
		{"between its writes to a record made again and the one that remembers it", other, true, func(t *testing.T, r *missedRig, list func() error) {
			remake(t, r)
			reviewAt(t, r, h.key(), h.key())
			r.through(t, list)
		}},
		{"begun before it with a record that goes, and written after it", h, true, func(t *testing.T, r *missedRig, list func() error) {
			siblingOf(t, r, func(st *State) { st.RunsWhole, st.Checks = false, sameAppCheck() })
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			other, _ := siblingOf(t, r, func(st *State) {
				st.RunsWhole, st.Others = false, nil
				st.Checks = map[string]Check{"lint": {Name: "lint", CheckRunID: 103, AppID: "271000", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T15:36:00Z"}}
			})
			r.store.casHook = func(string) {
				r.store.casHook = nil
				r.expireRecord(other)
				if err := list(); err != nil {
					t.Error(err)
				}
			}
			r.through(t, func() error { return review(r, h.key()) })
		}},
		{"begun before it and written after it", h, false, func(t *testing.T, r *missedRig, list func() error) {
			remake(t, r)
			r.store.casHook = func(string) {
				r.store.casHook = nil
				if err := list(); err != nil {
					t.Error(err)
				}
			}
			r.through(t, func() error { return review(r, h.key()) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			r.record(passedAppRun(h))
			runs := []contracts.CIObservation{passedAppRun(tc.asked)}
			if tc.adds {
				runs = append(runs, appRun(tc.asked, "lint", 103, "success"))
			}
			tc.run(t, r, func() error {
				changed, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: tc.asked.owner, Repo: tc.asked.repo, Number: tc.asked.number, SHA: tc.asked.sha}, HeadListing{Runs: runs})
				if err == nil && !changed {
					err = errors.New("GitHub's whole listing changed no record")
				}
				return err
			})
			if r.store.casHook != nil {
				t.Fatal("the listing and the review did not overlap")
			}
			r.settle(h)
			r.settle(h)
			for repo, sum := range latestSettlements(t, r.pub) {
				if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: len(runs)}) {
					t.Errorf("GitHub's whole listing settled %s as %+v, want its passes current", repo, sum.RunCounts)
				}
			}
		})
	}
}

func TestAListingCarriesTheWorkflowFactsOfTheHeadsOtherRecords(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	listing := HeadListing{}
	for i, conclusion := range []string{"failure", "success"} {
		suite := strconv.Itoa(501 + i)
		run := actionsRun(h, "test", uint64(101+i), suite, "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
		run.Conclusion = conclusion
		listing.Runs = append(listing.Runs, run)
		listing.Suites = append(listing.Suites, completedSuite(h, suite, 1, "2026-11-19T15:37:00Z"))
		r.record(run)
		recordWorkflowDelivery(t, r, h, suite, "tests-"+suite, 701+i, 1)
	}
	own := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	other, _ := siblingOf(t, r, func(st *State) {
		st.RunsWhole, st.Checks, st.Runs, st.Suites, st.SuiteFacts = false, map[string]Check{"test": own.Checks["test"]}, nil, map[string]Suite{}, nil
	})
	if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, listing); err != nil {
		t.Fatal(err)
	}
	r.loseRecord(own)
	r.settle(head{other.Owner, other.Repo, other.Number, other.SHA})
	if sum := latestSettlements(t, r.pub)[other.Owner+"/"+other.Repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("the record the listing completed settled alone as %+v, want both workflows' runs current", sum.RunCounts)
	}
}

func TestAListingLeavesAnOverflowedRecordUnknown(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	siblingOf(t, r, func(st *State) { st.Overflowed, st.Checks = true, sameAppCheck() })
	r.settle(h)
	for i := range 2 {
		listing := HeadListing{Runs: []contracts.CIObservation{passedAppRun(h)}}
		if changed, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, listing); err != nil || changed {
			t.Fatalf("listing %d beside an overflowed record changed the head: %t, %v", i+1, changed, err)
		}
	}
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 1}) {
		t.Fatalf("beside an overflowed record the head settled as %+v, want it incomplete", sum.RunCounts)
	}
}

func TestASettlementIsMarkedOnlyInARecordItStillFits(t *testing.T) {
	settle := func(t *testing.T, pad int, late func(*missedRig, head, State)) (published int, size int, left State) {
		r := newMissedRig(t)
		h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
		r.record(passedAppRun(h))
		r.put(h, func(st *State) {
			run := st.Checks["test"]
			run.URL = "https://example.test/" + strings.Repeat("x", pad)
			st.Checks["test"] = run
		})
		other, _ := siblingOf(t, r, func(st *State) {
			run := st.Checks["test"]
			run.URL = "https://example.test/" + strings.Repeat("y", 2000)
			st.Checks["test"] = run
		})
		publish := r.claimed(h)
		if late != nil {
			r.pub.beforePublish = func() { late(r, h, other) }
		}
		publish()
		entry, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
		if err != nil {
			t.Fatal(err)
		}
		return r.pub.count(), len(entry.Value()), getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	}
	room := 0
	t.Run("the size its settlement leaves", func(t *testing.T) {
		_, small, _ := settle(t, 0, nil)
		room = maxEvidenceBytes - small
	})
	t.Run("at its bound", func(t *testing.T) {
		if published, size, left := settle(t, room, nil); published != 1 || size != maxEvidenceBytes || !left.SettledEmitted {
			t.Fatalf("a record its settlement leaves at %d bytes, its bound of %d, published %d settlements, settled %t", size, maxEvidenceBytes, published, left.SettledEmitted)
		}
	})
	for _, tc := range []struct {
		name string
		late func(*missedRig, head, State)
	}{
		{"grown by its own facts as its settlement goes out", func(r *missedRig, h head, _ State) {
			before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			recordWorkflowDelivery(t, r, h, "777", "ci", 701, 1)
			if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); after.Overflowed || after.Generation != before.Generation || len(after.SuiteFacts) != 1 {
				t.Errorf("the late workflow facts left the claimed record %+v, want them kept at its generation", after)
			}
		}},
		{"grown by what a review found as its settlement goes out", func(r *missedRig, h head, other State) {
			r.loseRecord(other)
			siblingOf(t, r, func(st *State) {
				st.Checks = map[string]Check{"lint": {Name: "lint", CheckRunID: 201, AppID: "57789", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:35:00Z"}}
			})
			row, _ := r.store.cached(h.key())
			if err := r.store.reviewHead(h.key(), row); err != nil {
				t.Error(err)
			}
			if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); after.Overflowed || after.Others == nil || after.Others.Live.Runs[0].CheckRunID != 201 {
				t.Errorf("the review left the claimed record %+v, want run 201 kept in it", after)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if published, size, left := settle(t, room, tc.late); published != 1 || size > maxEvidenceBytes || left.SettledEmitted || !left.Overflowed || left.Claim == nil {
				t.Fatalf("the record holds %d bytes of %d after %d settlements, settled %t, overflowed %t, want it stopped within its bound with its claim",
					size, maxEvidenceBytes, published, left.SettledEmitted, left.Overflowed)
			}
		})
	}
}

func TestAFullRecordOfAnEarlierBuildIsNeverOverfilled(t *testing.T) {
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	stop := len(`"overflowed":true,`)
	for _, tc := range []struct {
		name    string
		free    int
		stopped bool
	}{
		{"with no byte free", 0, false},
		{"a byte short of the stop's room", stop - 1, false},
		{"with room for the stop alone", stop, true},
		{"with room for its claim alone", 140, true},
		{"with room for its claim and the stop", 600, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			r.record(passedAppRun(h))
			filled := func(pad int) (size int) {
				r.put(h, func(st *State) {
					run := st.Checks["test"]
					run.URL = "https://example.test/" + strings.Repeat("x", pad)
					st.Checks["test"] = run
					raw, err := encodeRecord(st)
					if err != nil {
						t.Fatal(err)
					}
					size = len(raw)
				})
				return size
			}
			if size := filled(maxRecordBytes - tc.free - filled(0)); size != maxRecordBytes-tc.free {
				t.Fatalf("the record holds %d bytes, want %d", size, maxRecordBytes-tc.free)
			}
			largest := 0
			measure := func() {
				entry, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
				if err != nil {
					t.Error(err)
					return
				}
				largest = max(largest, len(entry.Value()))
			}
			r.pub.beforePublish = measure
			for i := range 4 {
				r.settle(h)
				measure()
				added := passedAppRun(h)
				added.CheckName, added.CheckRunID = "added", uint64(900+i)
				if err := r.store.Record(t.Context(), added); !errors.Is(err, bus.ErrTooLarge) {
					t.Fatalf("a run past the record's evidence budget: %v, want it refused", err)
				}
				measure()
			}
			left := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if largest > maxRecordBytes || left.Overflowed != tc.stopped || r.pub.count() != 0 || len(left.Checks) != 1 {
				t.Fatalf("the record reached %d bytes of %d, stopped %t, after %d settlements, want it kept within its bound", largest, maxRecordBytes, left.Overflowed, r.pub.count())
			}
		})
	}
}
func TestAClaimTakesNoRoomFromEvidence(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	size := func(st State) int {
		raw, err := encodeRecord(&st)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	r.put(h, func(st *State) {
		run := st.Checks["test"]
		run.URL = "https://example.test/" + strings.Repeat("x", maxEvidenceBytes-1000-size(*st))
		st.Checks["test"] = run
	})
	publish := r.claimed(h)
	claimed := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	pad := maxEvidenceBytes - size(claimed) + 100
	if changed, err := r.store.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", func(st *State) bool {
		run := st.Checks["test"]
		run.URL += strings.Repeat("x", pad)
		st.Checks["test"] = run
		return true
	}); err != nil || !changed {
		t.Fatalf("evidence that fits without its claim: changed %t, %v", changed, err)
	}
	if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); after.Overflowed || after.Claim == nil || size(after) <= maxEvidenceBytes || size(after) > maxRecordBytes {
		t.Fatalf("the claimed record holds %d bytes, stopped %t, want it kept past %d with its claim", size(after), after.Overflowed, maxEvidenceBytes)
	}
	publish()
	if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); r.pub.count() != 1 || !after.SettledEmitted || size(after) > maxEvidenceBytes {
		t.Fatalf("the record whose evidence fits published %d settlements and stands settled %t at %d bytes", r.pub.count(), after.SettledEmitted, size(after))
	}
}
func TestAFullRecordOfAnEarlierBuildKeepsItsCommitStatuses(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	r.settle(h)
	r.put(h, func(st *State) {
		st.Statuses = map[string]Status{"deploy": {Context: "deploy", State: "failure", Description: strings.Repeat("x", 4000)}}
		raw, err := encodeRecord(st)
		if err != nil {
			t.Fatal(err)
		}
		run := st.Checks["test"]
		run.URL = strings.Repeat("x", maxRecordBytes-500-len(raw))
		st.Checks["test"] = run
	})
	added := passedAppRun(h)
	added.CheckName, added.CheckRunID = "added", 900
	if err := r.store.Record(t.Context(), added); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a run past the record's evidence budget: %v, want it refused", err)
	}
	if left := getState(t, r.store, h.owner, h.repo, h.number, h.sha); !left.Overflowed || left.Statuses["deploy"].State != "failure" {
		t.Fatalf("the record stands stopped %t with statuses %+v, want it stopped with its failed status", left.Overflowed, left.Statuses)
	}
	published := r.pub.count()
	if r.settle(h) != published {
		t.Fatal("the head settled again without its failed status")
	}
}
func TestTheMarksOfAFullRecordFit(t *testing.T) {
	size := func(st State) int {
		raw, err := encodeRecord(&st)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	hash := strings.Repeat("a", 64)
	st := reportingState(reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 1))
	bare := size(st)
	st.Overflowed, st.Generation = true, math.MaxUint64
	st.Claim = &SettlementClaim{ID: strings.Repeat("a", 36), Hash: hash, Generation: math.MaxUint64, ClaimedAt: math.MaxInt64, Verify: true}
	st.VerifiedRev, st.VerifiedStream = math.MaxUint64, math.MaxInt64
	st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = math.MaxUint64, math.MaxInt64, math.MaxInt64
	st.VerifyStopped, st.VerifyStops, st.VerifyRetryAt = hash, math.MaxInt, math.MaxInt64
	if marks := size(st) - bare; maxEvidenceBytes+marks > maxRecordBytes {
		t.Fatalf("a full record's marks take %d bytes, past the %d kept for them", marks, maxRecordBytes-maxEvidenceBytes)
	}
}
func TestAStoppedRecordKeepsAllItHeld(t *testing.T) {
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	settled := func(t *testing.T, pad int) (*missedRig, State, int) {
		r := newMissedRig(t)
		r.record(passedAppRun(h))
		r.put(h, func(st *State) {
			run := st.Checks["test"]
			run.URL = "https://example.test/" + strings.Repeat("x", pad)
			st.Checks["test"] = run
		})
		r.settle(h)
		st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		raw, err := encodeRecord(&st)
		if err != nil {
			t.Fatal(err)
		}
		return r, st, len(raw)
	}
	_, _, small := settled(t, 0)
	r, before, size := settled(t, maxEvidenceBytes-small)
	if size != maxEvidenceBytes || !before.SettledEmitted || before.Claim != nil {
		t.Fatalf("the record holds %d bytes of %d, settled %t, claim %+v, want it settled at its bound", size, maxEvidenceBytes, before.SettledEmitted, before.Claim)
	}
	siblingOf(t, r, nil)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if raw, err := encodeRecord(&after); err != nil || len(raw) > maxRecordBytes {
		t.Fatalf("the stopped record holds %d bytes, past the %d that no record passes: %v", len(raw), maxRecordBytes, err)
	}
	if !after.Overflowed || r.pub.count() != 1 {
		t.Fatalf("a settled record with no room for another record's run stands overflowed %t after %d settlements, want it stopped", after.Overflowed, r.pub.count())
	}
	after.Overflowed = before.Overflowed
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the stop left %+v, want the record as it was", after)
	}
	if logged := r.logs.String(); strings.Count(logged, "head "+h.key()+"'s record would be") != 1 {
		t.Fatalf("the stop of %s is logged %d times, want once: %s", h.key(), strings.Count(logged, "head "+h.key()), logged)
	}
}
func TestARefusedWriteStopsOnlyTheRecordItSized(t *testing.T) {
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	grow := func(st *State) {
		st.SuiteFacts = map[string]SuiteFacts{"777": {Name: strings.Repeat("x", 100_000)}}
	}
	for _, tc := range []struct {
		name    string
		at      func(st State) bool
		refused func(t *testing.T, r *missedRig)
	}{
		{"as its settlement is marked", func(st State) bool { return st.Claim != nil }, func(t *testing.T, r *missedRig) {
			publish := r.claimed(h)
			r.pub.beforePublish = func() {
				r.pub.beforePublish = nil
				r.put(h, grow)
			}
			r.through(t, func() error { publish(); return nil })
		}},
		{"as its publication is refused", func(st State) bool { return st.Claim != nil }, func(t *testing.T, r *missedRig) {
			r.put(h, grow)
			publish := r.claimed(h)
			r.through(t, func() error { publish(); return nil })
		}},
		{"as a review keeps what another record holds", func(State) bool { return true }, func(t *testing.T, r *missedRig) {
			r.put(h, grow)
			r.through(t, func() error {
				st, _, _, _, err := leaderRecord(context.Background(), r.store.kv(), h.key())
				if err != nil {
					return err
				}
				return r.store.reviewHead(h.key(), cachedOf(st, 1, ""))
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			r.record(passedAppRun(h))
			r.put(h, func(st *State) {
				st.Statuses = map[string]Status{"filler": {Context: "filler", State: "success", Description: strings.Repeat("x", 150_000)}}
			})
			siblingOf(t, r, func(st *State) { st.Checks = filledChecks(2000, 100) })
			landed := false
			r.store.casHook = func(key string) {
				st, _, _, _, err := leaderRecord(context.Background(), r.store.kv(), key)
				if err != nil || key != h.key() || len(st.SuiteFacts) == 0 || !tc.at(st) {
					return
				}
				landed, r.store.casHook = true, nil
				r.put(h, func(st *State) { st.Statuses, st.Claim = nil, nil })
			}
			tc.refused(t, r)
			if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); !landed || after.Overflowed {
				t.Fatalf("a newer record that fits landed %t beside the refused write and stands overflowed %t, want it left to settle", landed, after.Overflowed)
			}
			if logged := r.logs.String(); strings.Contains(logged, "checks head stopped") {
				t.Fatalf("a head left to settle is logged as stopped: %s", logged)
			}
			before := r.pub.count()
			r.settle(h)
			if sum, settled := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !settled || r.pub.count() == before || len(sum.CheckRunDetails) != 101 {
				t.Fatalf("the newer record published %d settlements with %d runs, want its own and the 100 of the other record", r.pub.count()-before, len(sum.CheckRunDetails))
			}
		})
	}
}

func TestTheSizeCheckedIsTheSizeAVerifiedSettlementLeaves(t *testing.T) {
	st := reportingState(reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 1))
	st.Generation = 3
	sized := func(others *OtherRecords, pad int) (State, int) {
		published := st
		published.Others = others
		published.Checks = map[string]Check{"test": st.Checks["test"]}
		check := published.Checks["test"]
		check.URL = strings.Repeat("x", pad)
		published.Checks["test"] = check
		published.Claim = &SettlementClaim{Generation: published.Generation, Hash: published.Hash(), Verify: true}
		settled := published
		settled.SettledHash, settled.SettledRunsHash = published.namesHash(), ""
		if settled.SettledHash != published.Hash() {
			settled.SettledRunsHash = published.Hash()
		}
		settled.SettledEmitted, settled.EmittedCount, settled.Claim = true, published.EmittedCount+1, nil
		raw, err := encodeRecord(&settled)
		if err != nil {
			t.Fatal(err)
		}
		return published, len(raw)
	}
	for _, others := range []*OtherRecords{nil, {Partial: []string{"other"}}} {
		_, small := sized(others, 0)
		for over, refused := range []bool{false, true} {
			published, size := sized(others, maxEvidenceBytes-small+over)
			if err := publicationBound("the record", contracts.Envelope{}, published, published); size != maxEvidenceBytes+over || errors.Is(err, bus.ErrTooLarge) != refused {
				t.Fatalf("a verified settlement that keeps %+v of other records and leaves %d bytes of %d answered %v", others, size, maxEvidenceBytes, err)
			}
		}
	}
}

func TestAVerifiedRecordThatSettlesAgainIsHeldToItsBound(t *testing.T) {
	settle := func(t *testing.T, pad int) (published, size int, left State) {
		conn, cleanup := connectNATS(t)
		t.Cleanup(cleanup)
		fake := verifyFake()
		s := openVerifyingStore(t, conn, fake)
		if err := s.Record(t.Context(), recordRunsCheck("build", 7, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
			t.Fatal(err)
		}
		st, _ := recordRunsStored(t, s)
		run := st.Checks["build"]
		run.URL = "https://example.test/" + strings.Repeat("x", pad)
		st.Checks["build"] = run
		st.verifiedAt(st.Hash())
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), verifyRecordKey, raw); err != nil {
			t.Fatal(err)
		}
		waitHeadCached(t, func(st State) bool { return st.SettledHash != "" }, s)
		pub := &recPub{}
		testSummarizer(s, 0).pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
		entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyRecordKey)
		if err != nil {
			t.Fatal(err)
		}
		left, _ = recordRunsStored(t, s)
		return pub.count(), len(entry.Value()), left
	}
	_, small, _ := settle(t, 0)
	published, size, left := settle(t, maxEvidenceBytes-small)
	if published != 1 || size != maxEvidenceBytes || !left.SettledEmitted || left.SettledHash == "" || left.Others != nil {
		t.Fatalf("a verified record its settlement leaves at %d bytes, its bound of %d, published %d settlements, settled %t", size, maxEvidenceBytes, published, left.SettledEmitted)
	}
	published, _, left = settle(t, maxEvidenceBytes-small+1)
	if published != 0 || left.SettledEmitted || !left.Overflowed {
		t.Fatalf("a verified record its settlement would leave one byte past its bound published %d settlements, settled %t, overflowed %t, want it refused", published, left.SettledEmitted, left.Overflowed)
	}
}

func TestAHalfWrittenListingAnswersOnlyTheRecordItReached(t *testing.T) {
	for _, tc := range []struct {
		name string
		gone bool
		want RunCounts
	}{
		{"while the record it did not reach stays", false, RunCounts{Unresolved: 3}},
		{"once that record is gone before any review", true, RunCounts{Passed: 2, Failed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.record(passedAppRun(h))
			r.put(h, func(st *State) { st.RunsWhole = false })
			other, _ := siblingOf(t, r, nil)
			r.settle(h)
			r.settle(h)
			doubted := getState(t, r.store, other.Owner, other.Repo, other.Number, other.SHA)
			if doubted.Others == nil || !slices.Equal(doubted.Others.Partial, []string{h.key()}) {
				t.Fatalf("the other record keeps %+v of the requested one, want it remembered as incomplete", doubted.Others)
			}
			failed := passedAppRun(h)
			failed.CheckRunID, failed.AppID, failed.Conclusion = 101, "57789", "failure"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.store.casHook = func(key string) {
				if key == h.key() {
					cancel()
				}
			}
			listing := HeadListing{Runs: []contracts.CIObservation{passedAppRun(h), failed, appRun(h, "lint", 103, "success")}}
			changed, err := (&Writer{store: r.store}).RecordHeadRuns(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, listing)
			r.store.casHook = nil
			reached, own := getState(t, r.store, other.Owner, other.Repo, other.Number, other.SHA), getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if !changed || !errors.Is(err, context.Canceled) || !reached.RunsWhole || reached.Checks["lint"].CheckRunID != 103 || own.RunsWhole || own.Checks["lint"].CheckRunID != 0 {
				t.Fatalf("the listing changed %t, %v, reached %+v and left %+v, want it whole in the other record alone", changed, err, reached, own)
			}
			if tc.gone {
				r.expireRecord(own)
			}
			for range 2 {
				r.settle(head{other.Owner, other.Repo, other.Number, other.SHA})
			}
			sum, settled := latestSettlements(t, r.pub)[other.Owner+"/"+other.Repo]
			if !settled || !reflect.DeepEqual(sum.RunCounts, &tc.want) {
				t.Fatalf("the record that the listing reached settled as %+v, want %+v", sum.RunCounts, tc.want)
			}
		})
	}
}
func TestTheExpiryOfAnIncompleteRecordIsNotedAtOnce(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	partial, _ := siblingOf(t, r, func(st *State) { st.RunsWhole = false })
	r.settle(h)
	awaitRowAtStored(t, r.store, h)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	r.expireRecord(partial)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.RunsWhole {
		t.Fatal("the expiry of an incomplete record, with no other write, left the head's own run list whole")
	}
}

func TestAHeadIsNotReadAgainstACopyThatCannotBeServed(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	awaitRowAtStored(t, r.store, h)
	served := r.store.watcher
	r.store.watcher = kvwatch.New("cistore", served.KV(), ciCache{r.store})
	r.fake.Advance(2 * heldDebounce)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	r.store.watcher = served
	if got := r.pub.count(); got != 0 {
		t.Fatalf("while its copy could not be served the store published %d settlements", got)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("once its copy could be served the store published %d settlements, want 1", got)
	}
}

type unansweredLeaderKV struct{ nats.KeyValue }

func (unansweredLeaderKV) NewestFromLeader(context.Context, string) (nats.KeyValueEntry, error) {
	return nil, errors.New("the leader did not answer")
}

func TestNewsOfAnotherRecordOutlivesAFailedRead(t *testing.T) {
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.record(passedAppRun(h))
	if got := r.settle(h); got != 1 {
		t.Fatalf("the head alone published %d settlements, want 1", got)
	}
	base := r.store.kv
	siblingOf(t, r, nil)
	r.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(unansweredLeaderKV{base().Legacy()}, base().WatchHandle(), base().Streams())
	}
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	r.store.kv = base
	if logged := r.logs.String(); !strings.Contains(logged, "checks head's other records unread") {
		t.Fatalf("the failed read is not logged, so the case tested nothing: %s", logged)
	}
	r.fake.Advance(readAskRetry)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	awaitRowAtStored(t, r.store, h)
	r.settle(h)
	if sum := latestSettlements(t, r.pub)[h.owner+"/"+h.repo]; !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("after a failed read of the head's other record it last settled as %+v, want the failure that record holds", sum.RunCounts)
	}
}
