package cistore

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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
	began := map[string]string{}
	for _, run := range runs {
		if at, held := began[run.SuiteID]; run.StartedAt != "" && (!held || run.StartedAt < at) {
			began[run.SuiteID] = run.StartedAt
		}
	}
	for _, run := range runs {
		suite := st.Suites[run.SuiteID]
		suite.ID, suite.AppID, suite.Status, suite.ObservedAt = run.SuiteID, run.AppID, "completed", "2026-12-18T23:10:00Z"
		suite.LatestRuns++
		suite.CompletedAttempt = max(suite.CompletedAttempt, run.RunAttempt)
		st.Suites[run.SuiteID] = suite
		st.SuiteFacts[run.SuiteID] = SuiteFacts{Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: run.SuiteID,
			Attempts: []Attempt{{Number: max(1, run.RunAttempt), StartedAt: cmp.Or(began[run.SuiteID], "2026-12-18T23:00:00Z")}}}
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

func runsBefore(runs []Check, attempt int) []uint64 {
	var before []uint64
	for _, run := range runs {
		if run.SuiteID == "501" && run.RunAttempt < attempt {
			before = append(before, uint64(run.CheckRunID))
		}
	}
	return before
}

func TestCurrentRunsUseWholeNewestAttemptMembership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		runs                []Check
		count               int
		attempts            []Attempt
		current, unresolved []uint64
	}{
		{"attempt one keeps every same named ID", []Check{reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 0), reportingCheck(102, "501", "success", "2026-12-18T21:56:00Z", 0)}, 2, []Attempt{{Number: 1}}, []uint64{101, 102}, nil},
		{"whole rerun retires cancelled job without a replacement name", []Check{reportingCheck(101, "501", "cancelled", "2026-12-18T21:55:12Z", 1), reportingCheck(201, "501", "success", "2026-12-18T23:00:16Z", 2)}, 1, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{201}, nil},
		{"a third attempt replaces a failure of each attempt before it", []Check{reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 0), reportingCheck(201, "501", "failure", "2026-12-18T22:30:16Z", 2), reportingCheck(301, "501", "success", "2026-12-18T23:00:16Z", 3)}, 1, []Attempt{{Number: 1}, {Number: 2}, {Number: 3, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{301}, nil},
		{"copied partial rerun keeps unchanged starts", []Check{reportingCheck(1000023, "501", "success", "2026-12-18T21:55:12Z", 1), reportingCheck(1000035, "501", "success", "2026-12-18T21:55:12Z", 2), reportingCheck(1000036, "501", "failure", "2026-12-18T23:00:16Z", 2)}, 2, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{1000035, 1000036}, nil},
		{"whole rerun replaces a failure beside another suite's run of the name", []Check{reportingCheck(101, "501", "failure", "2026-12-18T21:55:12Z", 0), reportingCheck(201, "501", "success", "2026-12-18T23:00:16Z", 2), reportingCheck(301, "502", "success", "2026-12-18T23:00:16Z", 0)}, 1, []Attempt{{Number: 1}, {Number: 2, StartedAt: "2026-12-18T23:00:00Z"}}, []uint64{201, 301}, nil},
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
			suite := st.Suites["501"]
			facts.Attempts = tc.attempts
			facts.Attempts[len(facts.Attempts)-1].EndedAt = suite.ObservedAt
			st.SuiteFacts["501"] = facts
			suite.LatestRuns = tc.count
			st.Suites["501"] = suite
			current, unresolved := reportingIDs(t, st)
			if !slices.Equal(current, tc.current) || !slices.Equal(unresolved, tc.unresolved) {
				t.Fatalf("current %v unresolved %v, want %v and %v", current, unresolved, tc.current, tc.unresolved)
			}
			if len(tc.unresolved) > 0 && publishable(st, "") {
				t.Fatal("incomplete attempt is ready to settle")
			}
			if n := len(tc.attempts); n > 1 {
				facts.Attempts = slices.Clone(tc.attempts)
				facts.Attempts[n-1].EndedAt = ""
				st.SuiteFacts["501"] = facts
				_, unresolved = reportingIDs(t, st)
				for _, run := range runsBefore(tc.runs, n) {
					if !slices.Contains(unresolved, run) || publishable(st, "") {
						t.Fatalf("while no end of attempt %d is on record, run %d of an earlier one is not unresolved, or the record settles: unresolved %v", n, run, unresolved)
					}
				}
			}
			st.RunsWhole = false
			if current, unresolved = reportingIDs(t, st); len(current) != 0 || len(unresolved) != len(tc.runs) {
				t.Fatalf("with its run list incomplete the record reports %v current and %v unresolved, want all %d runs unresolved", current, unresolved, len(tc.runs))
			}
		})
	}
}

func TestWorkflowReplacementRequiresEveryStrictlyLaterStart(t *testing.T) {
	t.Parallel()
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
		{"passed and neutral cannot hide earlier failure", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z", "2026-12-18T23:00:17Z"}, []string{"success", "neutral"}, ".github/workflows/ci.yaml", "pull_request", "", []uint64{101, 201, 202}},
		{"different file remains independent", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/grade.yaml", "pull_request", "", []uint64{101, 201}},
		{"different trigger remains independent", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "push", "", []uint64{101, 201}},
		{"incomplete later group cannot replace", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "502", []uint64{101, 201}},
		{"incomplete earlier group cannot be replaced", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", "501", []uint64{101, 201}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, oldConclusion := range []string{"failure", "cancelled"} {
				var runs []Check
				for i, start := range tc.oldStarts {
					runs = append(runs, reportingCheck(checkRunID(101+i), "501", oldConclusion, start, 1))
				}
				for i, start := range tc.newStarts {
					runs = append(runs, reportingCheck(checkRunID(201+i), "502", tc.newConclusions[i], start, 1))
				}
				st := reportingState(runs...)
				facts := st.SuiteFacts["502"]
				facts.Path, facts.Event = tc.path, tc.event
				st.SuiteFacts["502"] = facts
				if tc.incomplete != "" {
					suite := st.Suites[tc.incomplete]
					suite.LatestRuns++
					st.Suites[tc.incomplete] = suite
				}
				current, unresolved := reportingIDs(t, st)
				if !slices.Equal(current, tc.want) || len(unresolved) != 0 {
					t.Errorf("with the earlier runs' conclusion %q: current %v unresolved %v, want %v", oldConclusion, current, unresolved, tc.want)
				}
			}
		})
	}
}

func TestARunTheVerdictRuleLeavesOutStopsNoReplacement(t *testing.T) {
	t.Parallel()
	for _, suite := range []string{"501", "601"} {
		t.Run("in suite "+suite, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(99)
			cancelled := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			cancelled.Conclusion = "cancelled"
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.attempt(h, "601", 1, "2026-11-19T15:49:00Z")
			r.record(cancelled, actionsRun(h, "test", 201, "601", "2026-11-19T15:50:00Z", "2026-11-19T15:55:00Z"))
			if _, err := r.store.NoteDroppedRun(t.Context(), actionsRun(h, "tester", 299, suite, "2026-11-19T15:50:00Z", "2026-11-19T15:51:00Z")); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"501", "601"} {
				runs := 1
				if id == suite {
					runs = 2
				}
				r.record(completedSuite(h, id, runs, "2026-11-19T15:56:00Z"))
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("the head published %d settlements, want 1: a run left out still counts towards its suite's total", got)
			}
			if sum := r.settled(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1}) || !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("the head settled as %+v superseding %v, want run 201 alone and the cancelled run 101 named as replaced", sum.RunCounts, sum.SupersededRunIDs)
			}
		})
	}
}

func TestARunOfNoAppLeavesTheGroupsOfItsNameUnresolved(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
			if summary := settledPayloadSummary(SummaryOf(st)); !strings.Contains(summary, "incomplete, 2 unresolved") || !strings.Contains(summary, "0 passed, 0 failed") {
				t.Fatalf("the summary of two unresolved runs is %q, want it incomplete with no run counted by its result", summary)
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
	t.Parallel()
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
}

func TestRunSummaryRequiresReadableNonemptyDetails(t *testing.T) {
	t.Parallel()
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
	for _, counts := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`"unreadable"`), json.RawMessage(`{"passed":"unreadable"}`), json.RawMessage(`{"passed":2,"failed":0}`)} {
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
		if sum.RunCounts == nil || *sum.RunCounts != (RunCounts{Passed: 1, Failed: 1}) {
			t.Fatalf("readable pair with counts %s counts %+v", counts, sum.RunCounts)
		}
	}
}

func TestReportingSnapshotPreservesUnaffectedHashes(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	t.Run("run 700 rerun fails after run 701 passed, holds while queued or running and tells its run once its attempt ended", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(90)
		recordWorkflowDelivery(t, r, h, "501", "ci", 700, 1, "2026-11-19T15:29:00Z")
		r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
		recordWorkflowDelivery(t, r, h, "502", "ci", 701, 1)
		r.record(actionsRun(h, "test", 102, "502", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:46:00Z"))
		if got := r.settle(h); got != 1 || len(r.settled().CheckRunDetails) != 1 || r.settled().CheckRunDetails[0].ID != 102 {
			t.Fatalf("initial run 701 replacement published %d: %+v", got, r.settled().CheckRunDetails)
		}
		recordWorkflowDelivery(t, r, h, "501", "ci", 700, 2, "2026-11-19T16:00:00Z")
		queued := actionsRun(h, "test", 103, "501", "", "")
		queued.Status = "queued"
		r.record(queued)
		r.job(h, 103, 2)
		if got := r.settle(h); got != 1 {
			t.Fatalf("queued rerun 700 published %d settlements, want still 1", got)
		}
		running := actionsRun(h, "test", 103, "501", "2026-11-19T16:01:00Z", "")
		r.record(running)
		if got := r.settle(h); got != 1 {
			t.Fatalf("running rerun 700 published %d settlements, want still 1", got)
		}
		lint := actionsRun(h, "lint", 104, "503", "2026-11-19T15:50:00Z", "2026-11-19T15:55:00Z")
		lint.Conclusion = "failure"
		recordWorkflowDelivery(t, r, h, "503", "lint", 702, 1, "2026-11-19T15:49:00Z")
		r.record(lint, completedSuite(h, "503", 1, "2026-11-19T15:56:00Z"))
		if got := r.settle(h); got != 1 {
			t.Fatalf("beside the failure of run 702, running rerun 700 published %d settlements, want still 1", got)
		}
		if _, asked := readRequestOf(t, r.store, h); asked {
			t.Fatal("the listener asked for a read before rerun 700 ended")
		}
		end := func() {
			r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
			r.runEnds(h, "501", "700", 2, "2026-11-19T16:06:00Z")
		}
		end()
		if got := r.settle(h); got != 2 {
			t.Fatalf("rerun 700, whose attempt ended with its one run recorded as running, published %d settlements, want 2", got)
		}
		ended := r.settled()
		details := map[uint64]CheckRunDetail{}
		for _, detail := range ended.CheckRunDetails {
			details[detail.ID] = detail
		}
		if told := details[103]; len(ended.CheckRunDetails) != 2 || details[104].Group != "failed" || told.Status != "in_progress" || told.Conclusion != "" ||
			told.Group != "running" || told.Disposition != dispositionCurrent || told.WorkflowRunID != "700" || told.RunAttempt != 2 {
			t.Fatalf("the settlement lists %+v, want run 104 failed and run 103 current and still in progress", ended.CheckRunDetails)
		}
		if want := (RunCounts{Failed: 1, Running: 1}); *ended.RunCounts != want || len(ended.FailingChecks) != 1 || ended.FailingChecks[0].Name != "lint" ||
			!slices.Equal(ended.SupersededRunIDs, []uint64{101, 102}) {
			t.Fatalf("the settlement counts %+v, links %+v and names %v replaced; want %+v, lint, and runs 101 and 102", *ended.RunCounts, ended.FailingChecks, ended.SupersededRunIDs, want)
		}
		if summary := r.pub.last().PayloadSummary; !strings.Contains(summary, "0 passed, 1 failed, 0 cancelled, 0 skipped, 1 running") {
			t.Fatalf("the settlement reads %q, want it to say that one run is still running", summary)
		}
		r.record(running)
		end()
		if got := r.settle(h); got != 2 {
			t.Fatalf("a redelivery that changes nothing published %d settlements, want still 2", got)
		}
		r.fake.Advance(heldBound)
		runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		request, asked := readRequestOf(t, r.store, h)
		if !asked {
			t.Fatal("once it told run 103 without a result, the listener asked for no read that can bring one")
		}
		if err := (&Writer{store: r.store}).DoneReading(t.Context(), askedRead(contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, request)); err != nil {
			t.Fatal(err)
		}
		failed := actionsRun(h, "test", 103, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
		failed.Conclusion = "failure"
		r.record(failed)
		if got := r.settle(h); got != 3 {
			t.Fatalf("failed rerun 700 published %d settlements, want 3", got)
		}
		got := r.settled()
		if len(got.CheckRunDetails) != 2 || got.CheckRunDetails[0].ID != 104 || got.CheckRunDetails[1].ID != 103 || got.CheckRunDetails[1].WorkflowRunID != "700" || *got.RunCounts != (RunCounts{Failed: 2}) {
			t.Fatalf("rerun 700 did not replace run 701: %+v", got)
		}
		r.fake.Advance(24 * time.Hour)
		runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
		if _, asked := readRequestOf(t, r.store, h); asked {
			t.Fatal("with every result told the listener still asks for a read")
		}
	})

	t.Run("an unfinished run holds unless its rerun has ended and every run of it is recorded", func(t *testing.T) {
		for i, tc := range []struct {
			name             string
			attempt, counted int
			started          string
			completed, ended bool
			want             int
		}{
			{name: "the rerun ended", attempt: 2, counted: 1, started: "2026-11-19T16:01:00Z", completed: true, ended: true, want: 1},
			{name: "a first attempt runs and has no end", attempt: 1, counted: 1, started: "2026-11-19T16:01:00Z", completed: true},
			{name: "a first attempt ended", attempt: 1, counted: 1, started: "2026-11-19T16:01:00Z", completed: true, ended: true},
			{name: "the rerun's end is not recorded", attempt: 2, counted: 1, started: "2026-11-19T16:01:00Z", completed: true},
			{name: "its suite's completion is not recorded", attempt: 2, counted: 1, started: "2026-11-19T16:01:00Z", ended: true},
			{name: "GitHub counts a run that is not recorded", attempt: 2, counted: 2, started: "2026-11-19T16:01:00Z", completed: true, ended: true},
			{name: "the run started after that end", attempt: 2, counted: 1, started: "2026-11-19T16:07:00Z", completed: true, ended: true},
			{name: "GitHub counts no run beside a queued one", attempt: 2, completed: true, ended: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(190+i)
				recordWorkflowDelivery(t, r, h, "501", "ci", 700, tc.attempt, "2026-11-19T16:00:00Z")
				run := actionsRun(h, "test", 103, "501", tc.started, "")
				if tc.started == "" {
					run.Status = "queued"
				}
				r.record(run)
				r.job(h, 103, tc.attempt)
				if tc.completed {
					suite := completedSuite(h, "501", tc.counted, "2026-11-19T16:06:00Z")
					suite.SuiteNoRuns = tc.counted == 0
					r.record(suite)
				}
				if tc.ended {
					r.runEnds(h, "501", "700", tc.attempt, "2026-11-19T16:06:00Z")
				}
				if got := r.settle(h); got != tc.want {
					t.Fatalf("the head published %d settlements, want %d", got, tc.want)
				}
			})
		}
	})

	t.Run("no pass of its name stands for a run whose rerun ended without its result", func(t *testing.T) {
		for i, tc := range []struct {
			name           string
			passed, newest uint64
			whole          bool
			want           RunCounts
		}{
			{name: "the pass has the lower id", passed: 102, newest: 103, whole: true, want: RunCounts{Passed: 1, Running: 1}},
			{name: "the pass has the higher id", passed: 104, newest: 104, whole: true, want: RunCounts{Passed: 1, Running: 1}},
			{name: "the pass has the lower id and the run list is incomplete", passed: 102, newest: 103, want: RunCounts{Unresolved: 2}},
			{name: "the pass has the higher id and the run list is incomplete", passed: 104, newest: 104, want: RunCounts{Unresolved: 2}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(200+i)
				recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 700, 2, "2026-11-19T16:00:00Z")
				r.record(actionsRun(h, "test", 103, "501", "2026-11-19T16:01:00Z", ""))
				r.job(h, 103, 2)
				recordWorkflowDelivery(t, r, h, "502", "grade-tests", 701, 1, "2026-11-19T16:01:30Z")
				r.record(actionsRun(h, "test", tc.passed, "502", "2026-11-19T16:02:00Z", "2026-11-19T16:03:00Z"), completedSuite(h, "502", 1, "2026-11-19T16:04:00Z"))
				r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
				r.runEnds(h, "501", "700", 2, "2026-11-19T16:06:00Z")
				r.put(h, func(st *State) { st.RunsWhole = tc.whole })
				if got := r.settle(h); got != 1 {
					t.Fatalf("the head published %d settlements, want 1", got)
				}
				named := func(got Summary) string {
					told := fmt.Sprintf("passed %v, skipped %v", got.Passed.Checks, got.Skipped.Checks)
					for _, run := range got.CheckRuns {
						told += fmt.Sprintf(", run %d %q", run.ID, run.Conclusion)
					}
					return told
				}
				got := r.settled()
				if told, want := named(got), fmt.Sprintf(`passed [], skipped [test], run %d ""`, tc.newest); told != want {
					t.Fatalf("while run 103 has no result the name-level fields hold %s; want %s, since an earlier daemon reads any other as a pass of test", told, want)
				}
				if *got.RunCounts != tc.want {
					t.Fatalf("the settlement counts %+v, want %+v", *got.RunCounts, tc.want)
				}
				for _, detail := range got.CheckRunDetails {
					if detail.ID == tc.passed && detail.Conclusion != "success" {
						t.Fatalf("the settlement lists %+v, want the result of run %d kept", detail, tc.passed)
					}
				}
				r.record(actionsRun(h, "test", 103, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
				if published := r.settle(h); published != 2 {
					t.Fatalf("the result of run 103 published %d settlements, want 2", published)
				}
				if told, want := named(r.settled()), fmt.Sprintf(`passed [test], skipped [], run %d "success"`, tc.newest); told != want {
					t.Fatalf("once both runs passed the name-level fields hold %s, want %s", told, want)
				}
			})
		}
	})

	t.Run("a later run of its workflow replaces a run whose rerun ended without its result", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(204)
		recordWorkflowDelivery(t, r, h, "501", "ci", 700, 2, "2026-11-19T16:00:00Z")
		r.record(actionsRun(h, "test", 103, "501", "2026-11-19T16:01:00Z", ""))
		r.job(h, 103, 2)
		r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
		r.runEnds(h, "501", "700", 2, "2026-11-19T16:06:00Z")
		if got := r.settle(h); got != 1 {
			t.Fatalf("the ended rerun published %d settlements, want 1", got)
		}
		recordWorkflowDelivery(t, r, h, "502", "ci", 701, 1, "2026-11-19T16:10:00Z")
		r.record(actionsRun(h, "test", 104, "502", "2026-11-19T16:11:00Z", "2026-11-19T16:12:00Z"), completedSuite(h, "502", 1, "2026-11-19T16:13:00Z"))
		if got := r.settle(h); got != 2 {
			t.Fatalf("the later run published %d settlements, want 2", got)
		}
		got := r.settled()
		if len(got.CheckRunDetails) != 1 || got.CheckRunDetails[0].ID != 104 || *got.RunCounts != (RunCounts{Passed: 1}) ||
			!slices.Equal(got.SupersededRunIDs, []uint64{103}) || !slices.Equal(got.Passed.Checks, []string{"test"}) || got.CheckRuns[0].Conclusion != "success" {
			t.Fatalf("the settlement holds %+v, want run 104 alone, passed, and run 103 replaced", got)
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
		r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
		r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
	t.Parallel()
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
	t.Parallel()
	r, h := newMissedRig(t), missedHead(95)
	const passed = 140
	name := strings.Repeat(`"`, 2048)
	run := repeatedRunAt(h, 0, "success")
	run.suite.SuiteLatestRuns = passed + 1
	if _, err := r.store.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", r.store.marked(byWebhook, func(st *State) bool {
		for i := range passed {
			job := run.ended
			job.CheckRunID, job.Conclusion = uint64(2000+i), "success"
			r.store.applyCheckRun(st, job)
		}
		r.store.applyStatus(st, h.status("ci/held", "failure", "2026-11-19T15:30:00Z"))
		applySuiteEvent(st, run.end)
		applied, _ := r.store.applySuite(st, run.suite)
		return applied
	})); err != nil {
		t.Fatalf("record %d runs of one name at once: %v", passed, err)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if size, err := settlementSize(before); err != nil || size <= maxSettlementBytes || SettlementReady(before) {
		t.Fatalf("one run short, the event has %d bytes (%v) and the head is ready %t; want more than %d bytes and not ready, or this case tests nothing", size, err, SettlementReady(before), maxSettlementBytes)
	}

	last := checkRunBody(t, h, name, run.ended.CheckRunID, 15368, 5000, run.ended.URL, run.ended.CompletedAt)
	if code := postCheckRun(t, r.store, last); code != http.StatusOK {
		t.Fatalf("the delivery that makes the head ready was answered %d, want 200", code)
	}
	st := r.wantRefused(h, 1, "with an event past its bound")
	if held, _ := st.listed(checkRunID(run.ended.CheckRunID)); held.Conclusion != "success" || st.runCount() < passed+1 || st.Statuses["ci/held"].State != "failure" {
		t.Fatalf("the record holds %d runs, the last one as %+v and the status as %+v; want every run and the failed status", st.runCount(), held, st.Statuses["ci/held"])
	}

	r.record(appRun(h, "later", 9998, "failure"), appRun(h, "last", 9999, "success"))
	if st = r.wantRefused(h, 2, "after two later runs"); st.Checks["later"].Conclusion != "failure" || st.Checks["last"].Conclusion != "success" {
		t.Fatalf("the record holds the later runs as %+v and %+v, want a failure and a success", st.Checks["later"], st.Checks["last"])
	}
	head := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	changed, err := (&Writer{store: r.store}).RecordHeadEvidence(t.Context(), head,
		[]contracts.CIObservation{suiteObservation(h, "600", "57789", "completed", "success", "2026-11-19T15:40:00Z")}, []contracts.StatusObservation{h.status("ci/read", "failure", "2026-11-19T15:40:00Z")})
	if err != nil || !changed {
		t.Fatalf("a read's suite and status changed the record %t (%v), want both recorded", changed, err)
	}
	st = r.wantRefused(h, 3, "after a read")
	if _, held := st.Suites["600"]; !held || st.Statuses["ci/read"].State != "failure" || st.Statuses["ci/held"].State != "failure" {
		t.Fatalf("the record holds the read's suite %t and the statuses %+v, want the suite and both failures", held, st.Statuses)
	}

	r.put(h, func(st *State) { st.RefusedHash = "" })
	r.wantRefused(h, 4, "after an earlier listener's write, which drops what it does not know,")
	r.fake.Advance(heldBound)
	r.wantRefused(h, 4, "ten minutes later")
	if held := r.heldLines(); len(held) != 1 || held[0]["event_refused"] != true || held[0]["overflowed"] != false {
		t.Fatalf("the listener logged the held head as %v, want one line that names the refused event", held)
	}
	if _, asked := readRequestOf(t, r.store, h); asked {
		t.Fatal("the listener asks for a read of a head that lacks nothing")
	}
}

func TestHiddenRunningRunsHoldUntilTheirOwnCompletion(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
	t.Parallel()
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
				if _, err := r.store.RecordSuiteEvent(t.Context(), event); err != nil {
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
	t.Parallel()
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
	r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
	t.Parallel()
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
	if changed.Checks["test"].Conclusion != "failure" || changed.VerifiedSettlementStands() || publishable(changed, "") {
		t.Fatalf("the changed name-level result kept the earlier verification, or settles while no end of the rerun is on record: %+v", changed)
	}
	head := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	newest := contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: "501", Event: "pull_request",
		Attempt: newestAttempt(changed, "501"), RunEndedAt: st.Suites["501"].ObservedAt}
	if _, err := (&Writer{store: store}).RecordWorkflowRuns(t.Context(), head, []contracts.SuiteEventObservation{newest}, nil); err != nil {
		t.Fatal(err)
	}
	changed = getState(t, store, h.owner, h.repo, h.number, h.sha)
	if !slices.Contains(SummaryOf(changed).SupersededRunIDs, 301) || changed.VerifiedSettlementStands() {
		t.Fatalf("once a read brought the rerun's end run 301 is not replaced, or the earlier verification stands: %+v", changed)
	}
	fake.Advance(2 * heldDebounce)
	claimed, ok, err := store.ClaimSettlement(h.key(), changed.Hash(), changed.Generation, fake.Now().UnixMilli(), heldDebounce)
	if err != nil || !ok || !claimed.Claim.Verify {
		t.Fatalf("the changed result was not claimed for a new verification: claimed=%t %+v err=%v", ok, claimed.Claim, err)
	}
}

func TestAnUnplacedRunOfANewerRerunIsNeverReplaced(t *testing.T) {
	t.Parallel()
	settledSecondAttempt := func(t *testing.T, sha int) (*missedRig, head) {
		t.Helper()
		r, h := newMissedRig(t), missedHead(sha)
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
		r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"))
		recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
		r.record(actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
		r.job(h, 201, 2)
		r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
		r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
		r.attemptEnds(h, "501", 3, "2026-11-19T16:30:00Z")
		if got := r.settle(h); got != 3 {
			t.Fatalf("placing the failed rerun published %d settlements, want 3", got)
		}
		got = r.settled()
		if len(got.CheckRunDetails) != 1 || got.CheckRunDetails[0].ID != 301 || got.RunCounts.Failed != 1 || got.RunCounts.Unresolved != 0 {
			t.Fatalf("the placed rerun is not the one current failure: %+v %+v", got.CheckRunDetails, got.RunCounts)
		}
	})
}

func TestARecordedRerunWhoseAttemptsAreKnownReadsAsPassed(t *testing.T) {
	t.Parallel()
	type listing struct {
		CheckRuns []struct {
			ID          uint64 `json:"id"`
			Name        string `json:"name"`
			Conclusion  string `json:"conclusion"`
			StartedAt   string `json:"started_at"`
			CompletedAt string `json:"completed_at"`
			HTMLURL     string `json:"html_url"`
		} `json:"check_runs"`
	}
	for i, file := range []string{"suite-full-rerun-136214116973", "suite-partial-rerun-136193127280"} {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile("../../scripts/fixtures/github/recorded/" + file + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var recorded struct {
				Suite struct {
					UpdatedAt string `json:"updated_at"`
				} `json:"suite"`
				Latest listing `json:"latest"`
				All    listing `json:"all"`
			}
			if err := json.Unmarshal(raw, &recorded); err != nil {
				t.Fatal(err)
			}
			rerun, want := map[uint64]bool{}, RunCounts{}
			for _, run := range recorded.Latest.CheckRuns {
				rerun[run.ID] = true
				if run.Conclusion == "success" {
					want.Passed++
				} else {
					want.Skipped++
				}
			}
			const suite = "501"
			r, h := newMissedRig(t), missedHead(950+i)
			ended, first, jobs := "", 0, 0
			for _, run := range recorded.All.CheckRuns {
				if !rerun[run.ID] {
					first++
					ended = max(ended, run.CompletedAt)
				}
			}
			r.attempt(h, suite, 1, recorded.All.CheckRuns[0].StartedAt)
			last, err := time.Parse(time.RFC3339, ended)
			if err != nil {
				t.Fatal(err)
			}
			r.attempt(h, suite, 2, last.Add(time.Second).Format(time.RFC3339))
			for _, run := range recorded.All.CheckRuns {
				observed := actionsRun(h, run.Name, run.ID, suite, run.StartedAt, run.CompletedAt)
				observed.Conclusion = run.Conclusion
				observed.URL = strings.Replace(run.HTMLURL, "https://example.invalid/", "https://github.com/", 1)
				r.record(observed)
				if rerun[run.ID] && !contracts.GithubPostedRunURL(observed.URL) {
					jobs++
					r.job(h, run.ID, 2)
				}
			}
			r.record(completedSuite(h, suite, jobs, recorded.Suite.UpdatedAt))
			r.attemptEnds(h, suite, 2, recorded.Suite.UpdatedAt)
			if got := r.settle(h); got != 1 {
				t.Fatalf("the rerun published %d settlements, want 1", got)
			}
			if sum := r.settled(); *sum.RunCounts != want || len(sum.SupersededRunIDs) != first || saysIncomplete(sum) {
				t.Fatalf("the rerun reads %+v with %d runs replaced under %q, want %+v and %d", *sum.RunCounts, len(sum.SupersededRunIDs), r.pub.last().PayloadSummary, want, first)
			}
		})
	}
}

func TestRunDetailsAreNeverTrimmedToTheSettlementBound(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestTheCINewsNamesASkippedRunSkippedBesideASucceededOne(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(100)
	r.record(appRun(h, "build", 101, "success"), appRun(h, "docs", 102, "skipped"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("published %d settlements, want 1", got)
	}

	sum := r.settled()
	if sum.Kind != "checks" || sum.Repo != h.owner+"/"+h.repo || sum.Number != h.number || sum.SHA != h.sha {
		t.Fatalf("the settlement reports %s for %s#%s at %s, want checks for %s/%s#%s at %s",
			sum.Kind, sum.Repo, sum.Number, sum.SHA, h.owner, h.repo, h.number, h.sha)
	}
	assertGroup(t, "passed", sum.Passed, []string{"build"})
	assertGroup(t, "skipped", sum.Skipped, []string{"docs"})
	want := []CheckRunDetail{
		{Name: "build", ID: 101, Group: "passed", Conclusion: "success"},
		{Name: "docs", ID: 102, Group: "skipped", Conclusion: "skipped"},
	}
	if !slices.EqualFunc(sum.CheckRunDetails, want, func(got, want CheckRunDetail) bool {
		return got.Name == want.Name && got.ID == want.ID && got.Group == want.Group && got.Conclusion == want.Conclusion
	}) {
		t.Errorf("the settlement lists %+v, want build (101) as success and docs (102) as skipped", sum.CheckRunDetails)
	}
	if sum.RunCounts == nil || *sum.RunCounts != (RunCounts{Passed: 1, Skipped: 1}) {
		t.Errorf("the settlement counts %+v, want one passed check and one skipped check", sum.RunCounts)
	}
}

func TestASupersededConcludedRunRefreshesItsNameLevelResultOnce(t *testing.T) {
	t.Parallel()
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
	r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
	t.Parallel()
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
	r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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
	t.Parallel()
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
		if run.Conclusion == "failure" && !strings.Contains(headline, "; observed failing: "+run.CheckName) {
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
	t.Parallel()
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

func TestRunCensusCompletenessFencesObsoleteClaims(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestAFirstAttemptSettlesOnceTheMembershipOfItsSuiteIsKnown(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
			if tc.attempts > 1 {
				r.attemptEnds(h, "502", tc.attempts, empty.ObservedAt)
			}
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
	t.Parallel()
	r := newMissedRig(t)
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	failed := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	failed.Conclusion = "failure"
	r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
	r.record(failed, completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"),
		actionsRun(h, "test", 201, "601", "2026-11-19T15:50:00Z", "2026-11-19T15:55:00Z"), completedSuite(h, "601", 1, "2026-11-19T15:56:00Z"))
	r.settle(h)
	before := r.settled()
	if !reflect.DeepEqual(before.RunCounts, &RunCounts{Unresolved: 2}) || before.SupersededRunIDs != nil {
		t.Fatalf("with no source for run 201 the head settled as %+v superseding %v, want both runs unresolved", before.RunCounts, before.SupersededRunIDs)
	}
	r.fake.Advance(time.Second)
	r.attempt(h, "601", 1, "2026-11-19T15:49:00Z")
	awaitRowAtStored(t, r.store, h)
	r.settle(h)
	after := r.settled()
	if after.Generation <= before.Generation || !reflect.DeepEqual(after.RunCounts, &RunCounts{Passed: 1}) || !slices.Equal(after.SupersededRunIDs, []uint64{101}) {
		t.Fatalf("once run 201's source arrived the head settled at generation %d after %d as %+v superseding %v, want run 201 alone and 101 named", after.Generation, before.Generation, after.RunCounts, after.SupersededRunIDs)
	}
}

func TestALateRunOfTheMergeAppsThatWasReplacedIsNoNewsWithoutItsMark(t *testing.T) {
	t.Parallel()
	const own = "5341305"
	for _, name := range []string{"merge-window", "merge-bot"} {
		t.Run(name, func(t *testing.T) {
			r, h := newMissedRig(t, WithMergeWindowApp(own), WithMergeBotApp(own)), missedHead(97)
			of := func(id uint64, ended string) contracts.CIObservation {
				run := appRun(h, name, id, "success")
				run.AppID, run.CompletedAt, run.ObservedAt = own, ended, ended
				return run
			}
			r.store.mergeWindowApp, r.store.mergeBotApp = "", ""
			listed := []contracts.CIObservation{passedAppRun(h), of(301, "2026-11-19T15:40:00Z")}
			for _, late := range [][]contracts.CIObservation{nil, {of(300, "2026-11-19T15:35:00Z")}} {
				if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: append(listed, late...)}); err != nil {
					t.Fatal(err)
				}
				awaitRowAtStored(t, r.store, h)
				if got := r.settle(h); got != 1 {
					t.Fatalf("after a listing with %d older runs the head published %d settlements in all, want 1", len(late), got)
				}
			}
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if runs := st.Runs[name]; len(runs) != 1 || runs[0].CheckRunID != 300 || runs[0].MergeWindow || runs[0].MergeBot || !slices.Equal(SummaryOf(st).SupersededRunIDs, []uint64{300}) {
				t.Fatalf("the record holds %+v below run 301, want replaced run 300 without a mark, or this case tests nothing", runs)
			}
		})
	}
}

func TestALateRunThatWasReplacedIsNamedInOneMoreSettlement(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(98)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 1)
	recordWorkflowDelivery(t, r, h, "501", "ci", 701, 2)
	r.record(actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
	r.job(h, 201, 2)
	r.record(completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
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

func TestAnIncompleteCensusReportsTheFailureASkippedRunHides(t *testing.T) {
	t.Parallel()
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
		!strings.Contains(r.pub.last().PayloadSummary, "; observed failing: test") {
		t.Fatalf("the skipped run hides the failure below it: %+v %s", sum.CheckRunDetails, r.pub.last().PayloadSummary)
	}
}

func TestAnIncompleteCensusReportsTheRunTheCIOKEvidenceEndLeftBelowItsCheck(t *testing.T) {
	t.Parallel()
	sum := SummaryOf(State{Checks: map[string]Check{"ci-ok": {Name: "ci-ok", CheckRunID: 95, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
		BeforeCIOKEnd: CIOKRun{ConcludedRun: ConcludedRun{CheckRunID: 90, Conclusion: "failure", URL: "https://example-host/runs/90"}, StartedAt: "2026-11-19T15:30:00Z"}}}})
	if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].ID != 90 || sum.CheckRunDetails[0].Conclusion != "failure" ||
		sum.CheckRunDetails[0].Disposition != dispositionUnresolved {
		t.Fatalf("the incomplete census reports %+v, want the failed run 90 below its check too", sum.CheckRunDetails)
	}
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
	t.Parallel()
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

func listedRuns(sum Summary) map[uint64]CheckRunDetail {
	listed := map[uint64]CheckRunDetail{}
	for _, run := range sum.CheckRunDetails {
		listed[run.ID] = run
	}
	return listed
}

func TestAListAnEarlierBuildCalledWholeStillShowsTheResultItLacks(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	failed := appRun(h, "test", 101, "failure")
	failed.AppID, failed.SuiteID = "57789", "501"
	older := func(status, conclusion string) []contracts.CIObservation {
		run := failed
		run.Status, run.Conclusion, run.ObservedAt = status, conclusion, "2026-11-19T15:21:00Z"
		return []contracts.CIObservation{run}
	}
	for _, tc := range []struct {
		name   string
		listed []contracts.CIObservation
	}{
		{"the list leaves the run out", nil},
		{"the list holds an older pass of it", older("completed", "success")},
		{"the list holds it still running", older("in_progress", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			r.record(failed, passedAppRun(h))
			rewriteAsEarlierBuild(t, r.store, func(*State) {})
			awaitRowAtStored(t, r.store, h)
			r.put(h, func(st *State) {
				st.RunsWhole = true
				for _, run := range tc.listed {
					st.Runs = map[string][]Check{"test": {{Name: "test", CheckRunID: 101, AppID: run.AppID, SuiteID: run.SuiteID,
						Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}}
				}
			})
			r.record(appRun(h, "lint", 103, "success"))
			if got := r.settle(h); got != 1 {
				t.Fatalf("the head published %d settlements, want 1", got)
			}
			if sum := r.settled(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Unresolved: 3}) || listedRuns(sum)[101].Conclusion != "failure" {
				t.Fatalf("the head settled as %+v with runs %+v, want it incomplete and failed run 101 listed", sum.RunCounts, sum.CheckRunDetails)
			}
			bound := getState(t, r.store, h.owner, h.repo, h.number, h.sha).LastEventAt + heldBound.Milliseconds()
			awaitRowAtStored(t, r.store, h)
			r.pass(bound)
			if _, asked := readRequestOf(t, r.store, h); asked {
				t.Fatal("the head asked for a listing of its runs, though its settlement says that it is incomplete")
			}
			writer := &Writer{store: r.store}
			carried := func() bool {
				t.Helper()
				carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha)
				if err != nil {
					t.Fatal(err)
				}
				return carriage.Carried
			}
			if carried() {
				t.Fatal("the record carries its head by itself, so a pass of Dispatch would skip the listing that it lacks")
			}
			if !getState(t, r.store, h.owner, h.repo, h.number, h.sha).RunsWhole {
				t.Fatal("the stored mark changed, which Dispatch reads to decide required checks")
			}
			if _, err := writer.RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
				HeadListing{Runs: append(tc.listed, passedAppRun(h), appRun(h, "lint", 103, "success"))}); err != nil {
				t.Fatal(err)
			}
			awaitRowAtStored(t, r.store, h)
			if got := r.settle(h); got != 2 {
				t.Fatalf("after the listing the head published %d settlements in all, want 2", got)
			}
			if sum := r.settled(); !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 2, Failed: 1}) || listedRuns(sum)[101].Conclusion != "failure" || !carried() {
				t.Fatalf("after the listing the head settled as %+v with runs %+v, want it complete with failed run 101", sum.RunCounts, sum.CheckRunDetails)
			}
		})
	}
}

func TestAKeptRunKeepsItsLinkAndApp(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	failed, skipped := appRun(h, "test", 101, "failure"), appRun(h, "test", 102, "skipped")
	failed.AppID, failed.URL = "57789", "https://example-host/runs/101"
	sameApp := appRun(h, "test", 103, "skipped")
	sameApp.AppID = failed.AppID
	listing := func(r *missedRig) error {
		_, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			HeadListing{Runs: []contracts.CIObservation{skipped}})
		return err
	}
	for _, tc := range []struct {
		name  string
		write func(r *missedRig) error
	}{
		{"an earlier build's write", func(*missedRig) error { return nil }},
		{"a listing without it", listing},
		{"a newer run that takes its place as the concluded one", func(r *missedRig) error {
			return errorOf(r.store.Record(t.Context(), appRun(h, "test", 103, "success")))
		}},
		{"a newer run of its App that did not run", func(r *missedRig) error { return errorOf(r.store.Record(t.Context(), sameApp)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			r.record(failed, skipped)
			rewriteAsEarlierBuild(t, r.store, func(*State) {})
			if err := tc.write(r); err != nil {
				t.Fatal(err)
			}
			if run := listedRuns(SummaryOf(getState(t, r.store, h.owner, h.repo, h.number, h.sha)))[101]; run.Conclusion != "failure" || run.URL != failed.URL || run.AppID != 57789 {
				t.Fatalf("after %s failed run 101 is listed as %+v, want its link %s and its App", tc.name, run, failed.URL)
			}
		})
	}
}

func TestALateResultOfTheMergeWindowsOwnRunSettlesOnceMore(t *testing.T) {
	t.Parallel()
	for _, higher := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside higher runs of two other Apps %t", higher), func(t *testing.T) {
			r, h := newMissedRig(t, WithMergeWindowApp("5341305")), missedHead(93)
			window := func(id uint64, conclusion, ended string) contracts.CIObservation {
				run := appRun(h, "merge-window", id, conclusion)
				run.AppID, run.CompletedAt, run.ObservedAt = "5341305", ended, ended
				return run
			}
			r.record(passedAppRun(h), window(300, "success", "2026-11-19T15:35:00Z"))
			if higher {
				between := appRun(h, "merge-window", 390, "success")
				between.AppID = "57789"
				r.record(between, appRun(h, "merge-window", 400, "success"))
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("the head published %d settlements, want 1", got)
			}
			before := getState(t, r.store, h.owner, h.repo, h.number, h.sha).Hash()
			failed := window(301, "failure", "2026-11-19T15:50:00Z")
			r.record(failed)
			if got := r.settle(h); got != 2 || listedRuns(r.settled())[301].Conclusion != "failure" {
				t.Fatalf("after the window's run 301 failed the head published %d settlements in all, the last with runs %+v, want a second that lists it", got, r.settled().CheckRunDetails)
			}
			if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha).Hash(); after != before {
				t.Fatalf("the window's own run moved the snapshot from %s to %s", before, after)
			}
			r.record(failed)
			if got := r.settle(h); got != 2 {
				t.Fatalf("after the same run came again the head published %d settlements in all, want no third", got)
			}
		})
	}
}

func TestARepeatedDeliveryAfterAnEarlierBuildsWriteIsNoNews(t *testing.T) {
	t.Parallel()
	const window = "5341305"
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	of := func(name string, id uint64, app, conclusion, ended string) contracts.CIObservation {
		run := actionsRun(h, name, id, "", "2026-11-19T15:20:00Z", ended)
		run.AppID, run.Conclusion = app, conclusion
		return run
	}
	runs := []contracts.CIObservation{
		of("test", 101, "57789", "failure", "2026-11-19T15:35:00Z"), of("test", 102, "57789", "skipped", "2026-11-19T15:36:00Z"),
		of("lint", 111, "57789", "failure", "2026-11-19T15:35:00Z"), of("lint", 112, "271000", "skipped", "2026-11-19T15:36:00Z"),
		of("merge-window", 121, window, "failure", "2026-11-19T15:35:00Z"), of("merge-window", 122, window, "skipped", "2026-11-19T15:36:00Z"),
	}
	listed := of("test", 99, "57789", "success", "2026-11-19T15:30:00Z")
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("a list marked whole %t", marked), func(t *testing.T) {
			r := newMissedRig(t, WithMergeWindowApp(window))
			r.record(append([]contracts.CIObservation{listed}, runs...)...)
			older := getState(t, r.store, h.owner, h.repo, h.number, h.sha).Runs["test"][0]
			rewriteAsEarlierBuild(t, r.store, func(*State) {})
			awaitRowAtStored(t, r.store, h)
			r.put(h, func(st *State) { st.Runs, st.RunsWhole = map[string][]Check{"test": {older}}, marked })
			if got := r.settle(h); got != 1 || r.settled().RunCounts.Unresolved != len(runs)+1 {
				t.Fatalf("the head published %d settlements, the last counting %+v, want one with all %d runs unresolved", got, r.settled().RunCounts, len(runs)+1)
			}
			told := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			for _, run := range []contracts.CIObservation{runs[1], runs[1], listed, runs[3], runs[5], runs[1]} {
				r.record(run)
				if got := r.settle(h); got != 1 {
					t.Fatalf("after run %d came again unchanged the head published %d settlements in all, want no second", run.CheckRunID, got)
				}
			}
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if st.Hash() != told.Hash() || st.Generation != told.Generation || st.holdsEveryRun() {
				t.Fatalf("unchanged deliveries moved the snapshot from %.12s to %.12s, the generation from %d to %d, or left the record whole %t", told.Hash(), st.Hash(), told.Generation, st.Generation, st.holdsEveryRun())
			}
			r.pass(st.LastEventAt + heldBound.Milliseconds())
			if _, asked := readRequestOf(t, r.store, h); asked {
				t.Fatal("the head asked for a listing of its runs, though its settlement says that it is incomplete")
			}
			r.record(of("test", 103, "57789", "success", "2026-11-19T15:59:00Z"))
			details := listedRuns(SummaryOf(getState(t, r.store, h.owner, h.repo, h.number, h.sha)))
			if details[101].Conclusion != "failure" || details[111].Conclusion != "failure" || details[121].Conclusion != "failure" {
				t.Fatalf("after a newer run of test the report lists %+v, want the failures of runs 101, 111 and 121 kept", details)
			}
		})
	}
}

func TestNoWriteDropsARunThatOnlyARowHolds(t *testing.T) {
	t.Parallel()
	const window, other, third = "5341305", "271000", "57789"
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	of := func(id uint64, app, status, conclusion, at string) contracts.CIObservation {
		run := appRun(h, "merge-window", id, conclusion)
		run.AppID, run.Status, run.ObservedAt, run.CompletedAt = app, status, "2026-11-19T"+at+":00Z", "2026-11-19T"+at+":00Z"
		if status != "completed" {
			run.CompletedAt = ""
		}
		return run
	}
	for _, tc := range []struct {
		name string
		run  contracts.CIObservation
	}{
		{"the check's own run again", of(400, other, "completed", "success", "15:40")},
		{"the check's own run with a newer result", of(400, other, "completed", "failure", "15:45")},
		{"the check's own run again with no App", of(400, "", "completed", "success", "15:40")},
		{"a newer run of the same App", of(401, other, "completed", "success", "15:50")},
		{"a newer run of the row's App", of(402, window, "completed", "success", "15:50")},
		{"an older run of the row's App", of(299, window, "completed", "success", "15:20")},
		{"an older result of the row's run", of(300, window, "in_progress", "", "15:25")},
		{"a newer run of a third App", of(403, third, "completed", "success", "15:50")},
		{"a newer run that still runs", of(404, other, "in_progress", "", "15:50")},
	} {
		for _, app := range []string{window, third} {
			t.Run(tc.name+", the row of App "+app, func(t *testing.T) {
				r := newMissedRig(t, WithMergeWindowApp(window))
				r.record(of(400, other, "completed", "success", "15:40"))
				rewriteAsEarlierBuild(t, r.store, func(st *State) {
					st.ChecksByApp = map[string]map[string]AppRun{"merge-window": {app: {CheckRunID: 300, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-19T15:30:00Z"}}}
				})
				r.record(tc.run)
				st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				if run := listedRuns(SummaryOf(st))[300]; run.Conclusion != "failure" || strconv.FormatInt(int64(run.AppID), 10) != app {
					t.Fatalf("run 300 is listed as %+v, want its failure and App %s", run, app)
				}
				if run, listed := st.listed(300); listed && run.Conclusion != "failure" {
					t.Fatalf("the run list, which Dispatch reads alone, holds run 300 as %+v, want its newer failure", run)
				}
			})
		}
	}
}

func TestAMarkOnAStoredRunIsNoNews(t *testing.T) {
	t.Parallel()
	const own = "5341305"
	for _, name := range []string{"merge-window", "merge-bot"} {
		for _, whole := range []bool{true, false} {
			for _, higher := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, a whole run list %t, beside a higher run of another App %t", name, whole, higher), func(t *testing.T) {
					r, h := newMissedRig(t, WithMergeWindowApp(own), WithMergeBotApp(own)), missedHead(96)
					of := func(id uint64, app, conclusion, ended string) contracts.CIObservation {
						run := appRun(h, name, id, conclusion)
						run.AppID, run.CompletedAt, run.ObservedAt = app, ended, ended
						return run
					}
					replaced, newest := of(300, own, "success", "2026-11-19T15:35:00Z"), of(301, own, "success", "2026-11-19T15:40:00Z")
					r.record(passedAppRun(h), replaced, newest)
					if higher {
						r.record(of(400, "271000", "success", "2026-11-19T15:45:00Z"))
					}
					r.put(h, func(st *State) {
						check := st.Checks[name]
						check.MergeWindow, check.MergeBot = false, false
						st.Checks[name], st.RunsWhole = check, whole
						for i := range st.Runs[name] {
							st.Runs[name][i].MergeWindow, st.Runs[name][i].MergeBot = false, false
						}
					})
					if got := r.settle(h); got != 1 {
						t.Fatalf("the head published %d settlements, want 1", got)
					}
					for _, run := range []contracts.CIObservation{replaced, newest, replaced, newest} {
						r.record(run)
						if got := r.settle(h); got != 1 {
							t.Fatalf("after run %d came again with its mark the head published %d settlements in all, want no second", run.CheckRunID, got)
						}
					}
					for _, run := range getState(t, r.store, h.owner, h.repo, h.number, h.sha).Runs[name] {
						if run.AppID == own && !run.MergeWindow && !run.MergeBot {
							t.Fatalf("run %d is stored as %+v, want its mark, or this case tests nothing", run.CheckRunID, run)
						}
					}
					if name == "merge-bot" {
						return
					}
					r.record(of(302, own, "failure", "2026-11-19T15:50:00Z"))
					if got := r.settle(h); got != 2 || listedRuns(r.settled())[302].Conclusion != "failure" {
						t.Fatalf("after the window's run 302 failed the head published %d settlements in all, the last with runs %+v, want a second that lists it", got, r.settled().CheckRunDetails)
					}
				})
			}
		}
	}
}

func TestARenamedRunCountsUnderItsNewestNameAlone(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	of := func(name string, id uint64, conclusion, at string) contracts.CIObservation {
		run := appRun(h, name, id, conclusion)
		run.ObservedAt, run.CompletedAt = "2026-11-19T"+at+":00Z", "2026-11-19T"+at+":00Z"
		return run
	}
	otherApp := of("test", 103, "success", "15:31")
	otherApp.AppID = "57789"

	t.Run("a queued run of the old name holds the commit", func(t *testing.T) {
		r := newMissedRig(t)
		r.record(of("test", 102, "success", "15:30"), otherApp)
		r.record(of("lint", 102, "success", "15:35"))
		rewriteAsEarlierBuild(t, r.store, func(*State) {})
		queued := of("test", 101, "", "15:20")
		queued.Status, queued.CompletedAt = "queued", ""
		r.record(queued)
		awaitRowAtStored(t, r.store, h)
		if got := r.settle(h); got != 0 {
			t.Fatalf("beside queued run 101 of test the head published %d settlements, the last with runs %+v; want none, since run 102 is now named lint", got, r.settled().CheckRunDetails)
		}
	})

	t.Run("a rename that keeps the completion time brings the old name's failure back", func(t *testing.T) {
		r := newMissedRig(t)
		r.record(of("test", 101, "failure", "15:10"), of("test", 102, "success", "15:20"))
		if got := r.settle(h); got != 1 || !slices.Equal(r.settled().SupersededRunIDs, []uint64{101}) {
			t.Fatalf("the head published %d settlements, the last with %v replaced; want one that names run 101", got, r.settled().SupersededRunIDs)
		}
		r.record(of("lint", 102, "success", "15:20"))
		if got := r.settle(h); got != 2 || listedRuns(r.settled())[101].Conclusion != "failure" || !reflect.DeepEqual(r.settled().RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
			t.Fatalf("after run 102 became lint the head published %d settlements, the last with %+v and runs %+v; want a second that lists failed run 101", got, r.settled().RunCounts, r.settled().CheckRunDetails)
		}
		r.record(of("lint", 104, "success", "15:50"))
		if got := r.settle(h); got != 3 || len(listedRuns(r.settled())) != 3 || r.settled().SupersededRunIDs != nil {
			t.Fatalf("after run 104 of lint the head published %d settlements, the last with runs %+v and %v replaced; want a third that lists all three", got, r.settled().CheckRunDetails, r.settled().SupersededRunIDs)
		}
	})

	for _, app := range []string{"271000", ""} {
		t.Run(fmt.Sprintf("a rename by App %q that keeps the completion time does not hide its new failure", app), func(t *testing.T) {
			r := newMissedRig(t)
			passed, failed := of("test", 102, "success", "15:20"), of("lint", 102, "failure", "15:20")
			passed.AppID, failed.AppID = app, app
			r.record(passed, otherApp)
			r.record(failed)
			if got := r.settle(h); got != 1 || !saysIncomplete(r.settled()) || listedRuns(r.settled())[102].Conclusion != "failure" {
				t.Fatalf("the head published %d settlements, the last with %+v and runs %+v; want one that says it is incomplete and shows run 102's failure", got, r.settled().RunCounts, r.settled().CheckRunDetails)
			}
		})
	}

	t.Run("an unchanged result under its new name leaves the old name's failure", func(t *testing.T) {
		r := newMissedRig(t)
		other, failed := of("lint", 103, "success", "15:31"), of("test", 101, "failure", "15:10")
		other.AppID = otherApp.AppID
		r.record(of("test", 102, "success", "15:20"))
		r.record(of("lint", 102, "success", "15:30"), other)
		rewriteAsEarlierBuild(t, r.store, func(*State) {})
		if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: []contracts.CIObservation{failed, other}}); err != nil {
			t.Fatal(err)
		}
		awaitRowAtStored(t, r.store, h)
		if got := r.settle(h); got != 1 || listedRuns(r.settled())[101].Conclusion != "failure" {
			t.Fatalf("the head published %d settlements, the last with runs %+v and %v replaced; want failed run 101 of test, since run 102 is now named lint", got, r.settled().CheckRunDetails, r.settled().SupersededRunIDs)
		}
	})

	t.Run("a late delivery under its old name changes nothing", func(t *testing.T) {
		r := newMissedRig(t)
		running, queued, failed := of("test", 102, "", "15:30"), of("test", 102, "", "15:20"), of("lint", 102, "failure", "15:40")
		running.Status, running.CompletedAt, queued.Status, queued.CompletedAt = "in_progress", "", "queued", ""
		r.record(running, otherApp)
		r.record(failed)
		rewriteAsEarlierBuild(t, r.store, func(*State) {})
		if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{Runs: []contracts.CIObservation{failed, otherApp}}); err != nil {
			t.Fatal(err)
		}
		awaitRowAtStored(t, r.store, h)
		first := r.settle(h)
		r.record(queued)
		awaitRowAtStored(t, r.store, h)
		sum := SummaryOf(getState(t, r.store, h.owner, h.repo, h.number, h.sha))
		if got := r.settle(h); first != 1 || got != 1 || saysIncomplete(sum) || listedRuns(sum)[102].Conclusion != "failure" {
			t.Fatalf("the settlements went from %d to %d and run 102 is listed as %+v, incomplete %t; want one settlement and its failure, as lint", first, got, listedRuns(sum)[102], saysIncomplete(sum))
		}
	})

	t.Run("a newer result under its new name outlasts the old name's row", func(t *testing.T) {
		r := newMissedRig(t)
		r.record(of("test", 102, "success", "15:20"), otherApp)
		r.record(of("lint", 102, "success", "15:40"))
		r.put(h, func(st *State) {
			row := st.ChecksByApp["test"]["271000"]
			row.CheckRunID, row.Status, row.Conclusion, row.ObservedAt = 102, "completed", "failure", "2026-11-19T15:30:00Z"
			st.ChecksByApp["test"] = map[string]AppRun{"271000": row}
		})
		sum := SummaryOf(getState(t, r.store, h.owner, h.repo, h.number, h.sha))
		if saysIncomplete(sum) || listedRuns(sum)[102].Conclusion != "success" {
			t.Fatalf("run 102 is listed as %+v, incomplete %t; want its newest result, as lint", listedRuns(sum)[102], saysIncomplete(sum))
		}
	})

	t.Run("the newest of its other names decides", func(t *testing.T) {
		r := newMissedRig(t)
		r.record(of("lint", 102, "success", "15:20"))
		r.record(of("test", 102, "failure", "15:30"), otherApp)
		r.record(of("vet", 102, "success", "15:40"))
		rewriteAsEarlierBuild(t, r.store, func(*State) {})
		r.put(h, func(st *State) { st.RunsWhole = true })
		st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if st.ChecksByApp["test"]["271000"].CheckRunID != 102 {
			t.Fatalf("the rows of test are %+v, want run 102 in one, or this case tests nothing", st.ChecksByApp["test"])
		}
		for range 32 {
			if sum := SummaryOf(st); saysIncomplete(sum) || listedRuns(sum)[102].Conclusion != "success" {
				t.Fatalf("run 102 is listed as %+v, incomplete %t; want its newest result, as vet", listedRuns(sum)[102], saysIncomplete(sum))
			}
		}
	})
}

func appRunAt(h head, name string, id uint64, app, conclusion, at string) contracts.CIObservation {
	run := appRun(h, name, id, conclusion)
	run.AppID, run.ObservedAt, run.CompletedAt = app, "2026-11-19T"+at+":00Z", "2026-11-19T"+at+":00Z"
	return run
}

func TestAnErasedRecordOfARenameGivesOneAnswer(t *testing.T) {
	t.Parallel()
	const app, foreign = "57789", "271000"
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	s := &Store{clock: clock.Real()}
	erased := func(runs ...contracts.CIObservation) (before, after State) {
		st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{}, RunsWhole: true}
		for _, run := range runs {
			s.applyCheckRun(&st, run)
		}
		before = st
		st.Runs, st.RunsWhole = nil, false
		return before, st
	}

	t.Run("the old name of a passed run stays out of the run list that Dispatch reads by name", func(t *testing.T) {
		renamed, other := appRunAt(h, "test", 102, app, "success", "15:30"), appRunAt(h, "lint", 103, foreign, "success", "15:31")
		_, st := erased(appRunAt(h, "lint", 102, app, "success", "15:20"), renamed, other)
		s.wholeListing(HeadListing{Runs: []contracts.CIObservation{appRunAt(h, "lint", 101, app, "failure", "15:10"), renamed, other}})(&st)
		if runs := st.Runs["lint"]; len(runs) != 1 || runs[0].CheckRunID != 101 {
			t.Fatalf("lint holds %+v below run 103, want failed run 101 alone", runs)
		}
	})

	t.Run("an old name that only an App row holds still spares a failure", func(t *testing.T) {
		other := appRunAt(h, "lint", 103, foreign, "success", "15:31")
		reported := func(name string, id uint64, conclusion, at string) contracts.CIObservation {
			return appRunAt(h, name, id, app, conclusion, at)
		}
		posted := func(name string, id uint64, conclusion, at string) contracts.CIObservation {
			return postedRunAt(h, name, id, conclusion, at)
		}
		for _, run := range []func(name string, id uint64, conclusion, at string) contracts.CIObservation{reported, posted} {
			_, st := erased(run("lint", 102, "success", "15:20"), run("test", 102, "success", "15:20"), other)
			s.wholeListing(HeadListing{Runs: []contracts.CIObservation{run("test", 101, "failure", "15:10"), other}})(&st)
			if sum := SummaryOf(st); listedRuns(sum)[101].Conclusion != "failure" {
				t.Fatalf("the report lists %+v with %v replaced; want failed run 101 of test, since run 102 is on record as test and as lint", sum.CheckRunDetails, sum.SupersededRunIDs)
			}
		}
	})

	t.Run("a failure under an old name that ties with a pass is unresolved, and Dispatch reads one result", func(t *testing.T) {
		renamed, other := appRunAt(h, "test", 102, app, "success", "15:20"), appRunAt(h, "lint", 103, foreign, "success", "15:31")
		_, st := erased(appRunAt(h, "lint", 102, app, "failure", "15:20"), renamed, other)
		s.wholeListing(HeadListing{Runs: []contracts.CIObservation{renamed, other, appRunAt(h, "test", 104, foreign, "success", "15:32")}})(&st)
		if sum := SummaryOf(st); listedRuns(sum)[102].Disposition != dispositionUnresolved || len(st.Runs["lint"]) != 0 {
			t.Fatalf("run 102 is listed as %+v and lint holds %+v below run 103; want 102 unresolved and stored as test alone", listedRuns(sum)[102], st.Runs["lint"])
		}
	})

	t.Run("a whole listing completes a record that holds such a tie", func(t *testing.T) {
		last, other := appRunAt(h, "test", 101, app, "skipped", "15:10"), appRunAt(h, "test", 102, foreign, "skipped", "15:20")
		before, _ := erased(appRunAt(h, "test", 101, app, "failure", "15:10"), other, appRunAt(h, "lint", 101, app, "success", "15:10"), last)
		for range 2 {
			s.wholeListing(HeadListing{Runs: []contracts.CIObservation{last, other}})(&before)
		}
		if !before.holdsEveryRun() {
			t.Fatalf("after two whole listings the report lists %+v and still lacks a run", SummaryOf(before).CheckRunDetails)
		}
	})

	t.Run("the newest of two rows is listed, under its own name", func(t *testing.T) {
		for _, result := range []string{"failure", "success"} {
			_, st := erased(appRunAt(h, "lint", 102, app, "success", "15:20"), appRunAt(h, "test", 102, app, result, "15:30"), appRunAt(h, "lint", 103, foreign, "success", "15:31"), appRunAt(h, "test", 104, foreign, "success", "15:32"))
			if run := listedRuns(SummaryOf(st))[102]; run.Name != "test" || run.Conclusion != result {
				t.Fatalf("run 102 is listed as %+v, want its newer %s, as test", run, result)
			}
		}
	})

	t.Run("a newer name that only an App row holds is listed", func(t *testing.T) {
		_, st := erased(appRunAt(h, "test", 102, app, "success", "15:20"), appRunAt(h, "lint", 102, app, "success", "15:30"), appRunAt(h, "lint", 103, foreign, "success", "15:31"))
		if run := listedRuns(SummaryOf(st))[102]; run.Name != "lint" {
			t.Fatalf("run 102 is listed as %+v, want its newer name, lint", run)
		}
	})

	t.Run("a check stored without its name was not renamed", func(t *testing.T) {
		st, _ := erased(appRunAt(h, "test", 101, app, "failure", "15:10"), appRunAt(h, "test", 102, app, "success", "15:20"))
		check := st.Checks["test"]
		check.Name = ""
		st.Checks = map[string]Check{"test": check}
		st.ChecksByApp = map[string]map[string]AppRun{"test": {app: check.appRun()}}
		if sum := SummaryOf(st); !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
			t.Fatalf("the report lists %+v with %v replaced, want run 101 replaced by run 102 of its name", sum.CheckRunDetails, sum.SupersededRunIDs)
		}
	})

	t.Run("a run with one name keeps its App at a tie", func(t *testing.T) {
		before, after := erased(appRunAt(h, "test", 101, app, "failure", "15:10"), appRunAt(h, "test", 102, foreign, "skipped", "15:20"), appRunAt(h, "test", 101, app, "skipped", "15:10"))
		if was, is := listedRuns(SummaryOf(before))[101], listedRuns(SummaryOf(after))[101]; was.AppID != 57789 || is.AppID != was.AppID || is.Conclusion != was.Conclusion {
			t.Fatalf("run 101 is listed as %+v and, once the run list is erased, as %+v; want the same App and result", was, is)
		}
	})

	t.Run("every read of three tied rows shows one of them", func(t *testing.T) {
		_, st := erased(appRunAt(h, "test", 101, app, "failure", "15:10"), appRunAt(h, "test", 102, foreign, "skipped", "15:20"), appRunAt(h, "test", 101, app, "skipped", "15:10"),
			appRunAt(h, "lint", 101, app, "success", "15:10"), appRunAt(h, "lint", 103, foreign, "success", "15:20"))
		first := SummaryOf(st)
		if run, listed := listedRuns(first)[101]; !listed || run.Disposition != dispositionUnresolved {
			t.Fatalf("the report lists %+v, want run 101 unresolved among them", first.CheckRunDetails)
		}
		for range 64 {
			if again := SummaryOf(st); !reflect.DeepEqual(again, first) {
				t.Fatalf("one read reports %+v and another %+v", first.CheckRunDetails, again.CheckRunDetails)
			}
		}
	})
}

func TestALateOlderRunOfAnotherAppIsNewsUnderAnyName(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	for _, name := range []string{"test", "merge-window", "merge-bot"} {
		for _, erased := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, after an earlier build's write %t", name, erased), func(t *testing.T) {
				r := newMissedRig(t, WithMergeWindowApp("5341305"), WithMergeBotApp("5341240"))
				r.record(passedAppRun(h), appRun(h, "lint", 103, "success"), appRun(h, name, 400, "success"))
				if erased {
					rewriteAsEarlierBuild(t, r.store, func(*State) {})
				}
				if got := r.settle(h); got != 1 {
					t.Fatalf("the head published %d settlements, want 1", got)
				}
				late := appRun(h, name, 350, "failure")
				for range 2 {
					r.record(late)
					if got := r.settle(h); got != 2 || erased && listedRuns(r.settled())[350].Conclusion != "failure" || !erased && !slices.Contains(r.settled().SupersededRunIDs, 350) {
						t.Fatalf("after run 350 of the same App failed late the head published %d settlements in all, the last with runs %+v and %v replaced, want one more that names it", got, r.settled().CheckRunDetails, r.settled().SupersededRunIDs)
					}
				}
			})
		}
	}
}

func TestALateFailureOfAnOrdinaryJobNamedAsTheWindowsOrTheBotsRunIsNews(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"merge-window", "merge-bot"} {
		for _, whole := range []bool{true, false} {
			for _, higher := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, a whole run list %t, below a run of another App %t", name, whole, higher), func(t *testing.T) {
					r, h := newMissedRig(t, WithMergeWindowApp("5341305"), WithMergeBotApp("5341240")), missedHead(98)
					of := func(id uint64, suite, conclusion, ended string) contracts.CIObservation {
						run := actionsRun(h, name, id, suite, "2026-11-19T15:30:00Z", ended)
						run.Conclusion = conclusion
						return run
					}
					for i, suite := range []string{"501", "601", "701"} {
						r.attempt(h, suite, 1, "2026-11-19T15:29:00Z")
						r.record(of(uint64(201+100*i), suite, "success", "2026-11-19T15:35:00Z"), completedSuite(h, suite, 1, "2026-11-19T15:37:00Z"))
					}
					if higher {
						r.record(appRun(h, name, 900, "success"))
					}
					awaitRowAtStored(t, r.store, h)
					r.put(h, func(st *State) { st.RunsWhole = whole })
					if got := r.settle(h); got != 1 {
						t.Fatalf("the head published %d settlements, want 1", got)
					}
					for i, conclusion := range []string{"failure", "cancelled"} {
						r.record(of(201, "501", conclusion, fmt.Sprintf("2026-11-19T15:5%d:00Z", i)))
						if got := r.settle(h); got != 2+i || listedRuns(r.settled())[201].Conclusion != conclusion {
							t.Fatalf("after job run 201 ended as %s the head published %d settlements in all, the last with runs %+v, want one more that lists it", conclusion, got, r.settled().CheckRunDetails)
						}
					}
				})
			}
		}
	}
}

func TestALateRunHoldsOnlyWhereNothingReplacedIt(t *testing.T) {
	t.Parallel()
	const appA, appB = "57789", "271000"
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	inRow, own := appRun(h, "test", 102, "failure"), appRun(h, "test", 103, "success")
	inRow.AppID, own.AppID = appA, appB
	for _, tc := range []struct {
		name, app string
		id        uint64
		holds     bool
	}{
		{"an older run of the row's App", appA, 101, false},
		{"a newer run of the row's App", appA, 104, true},
		{"an older run of the check's own App", appB, 101, false},
		{"an older run of a third App", "99999", 101, true},
		{"an Actions run with no recorded facts", contracts.GithubActionsAppID, 101, true},
	} {
		for _, erased := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, after an earlier build's write %t", tc.name, erased), func(t *testing.T) {
				r := newMissedRig(t)
				r.record(inRow, own)
				if erased {
					rewriteAsEarlierBuild(t, r.store, func(*State) {})
				}
				late := appRun(h, "test", tc.id, "")
				late.AppID, late.Status, late.CompletedAt, late.ObservedAt = tc.app, "queued", "", "2026-11-19T15:15:00Z"
				r.record(late)
				if got := r.settle(h); got == 0 != tc.holds {
					t.Fatalf("beside queued run %d of App %s the head published %d settlements, want it held %t", tc.id, tc.app, got, tc.holds)
				}
				if !tc.holds && (listedRuns(r.settled())[102].Conclusion != "failure" || saysIncomplete(r.settled()) != erased) {
					t.Fatalf("the head settled as %+v with runs %+v, want run 102's failure, and incomplete %t", r.settled().RunCounts, r.settled().CheckRunDetails, erased)
				}
			})
		}
	}
}

type refusingPublisher struct {
	Publisher
	refusing func()
}

func (p *refusingPublisher) Publish(env contracts.Envelope) error {
	if p.refusing == nil {
		return p.Publisher.Publish(env)
	}
	meanwhile := p.refusing
	p.refusing = nil
	meanwhile()
	return fmt.Errorf("the settlement of %s: %w", env.Topic, bus.ErrRefused)
}

func TestARefusedSettlementStopsOnlyTheRecordItReported(t *testing.T) {
	t.Parallel()
	const (
		nothing = "nothing changes meanwhile"
		fails   = "a run fails meanwhile"
		listed  = "a full listing completes the run list meanwhile"
		passes  = "the merge window passes meanwhile"
		app     = "5341305"
	)
	for _, meanwhile := range []string{nothing, fails, listed, passes} {
		t.Run(meanwhile, func(t *testing.T) {
			r, h := newMissedRig(t, WithMergeWindowApp(app)), missedHead(94)
			window := func(id uint64, conclusion, ended string) contracts.CIObservation {
				run := appRun(h, "merge-window", id, conclusion)
				run.AppID, run.CompletedAt, run.ObservedAt = app, ended, ended
				return run
			}
			changes := meanwhile != nothing
			r.record(passedAppRun(h))
			if meanwhile == passes {
				r.record(window(300, "failure", "2026-11-19T15:35:00Z"))
			}
			if meanwhile == listed {
				rewriteHeadAsEarlierBuild(t, r.store, h, func(*State) {})
				r.record(passedAppRun(h))
			}
			awaitRowAtStored(t, r.store, h)
			pub := &refusingPublisher{Publisher: r.pub, refusing: func() {
				switch meanwhile {
				case fails:
					r.record(appRun(h, "test", 103, "failure"))
				case passes:
					before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
					r.record(window(301, "success", "2026-11-19T15:50:00Z"))
					if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); after.Hash() != before.Hash() || after.Generation != before.Generation {
						t.Fatalf("the window's pass took the hash from %s to %s and the generation from %d to %d; want both as they were",
							before.Hash(), after.Hash(), before.Generation, after.Generation)
					}
				case listed:
					before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
					if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), before.head(), HeadListing{Runs: []contracts.CIObservation{passedAppRun(h)}}); err != nil {
						t.Fatalf("record the full listing: %v", err)
					}
					if after := getState(t, r.store, h.owner, h.repo, h.number, h.sha); before.RunsWhole || !after.RunsWhole || after.Hash() != before.Hash() {
						t.Fatalf("the listing took the run list from whole %t to %t and the hash from %s to %s; want a completed list and the same hash",
							before.RunsWhole, after.RunsWhole, before.Hash(), after.Hash())
					}
				}
			}}
			for range 4 {
				r.fake.Advance(heldBound)
				runSummaryTick(r.store, pub, heldDebounce, r.logger)
				awaitRowAtStored(t, r.store, h)
			}
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if (st.RefusedHash == st.Hash()) == changes || st.Overflowed || (r.pub.count() > 0) != changes {
				t.Fatalf("after a refusal the record stops at %q of %s, overflowed %t, with %d settlements; want it stopped only where nothing changed", st.RefusedHash, st.Hash(), st.Overflowed, r.pub.count())
			}
			if meanwhile == fails && listedRuns(r.settled())[103].Conclusion != "failure" {
				t.Fatalf("the changed record settled with runs %+v, want failed run 103", r.settled().CheckRunDetails)
			}
		})
	}
}

type nameGroups struct{ failed, cancelled, passed, skipped []string }

func TestAReplacedRunWithNoEndIsNoPassInTheNameLevelFields(t *testing.T) {
	t.Parallel()
	belowFailure := func(r *missedRig, h head) {
		r.attempt(h, "502", 1, "2026-11-19T15:28:00Z")
		failed := actionsRun(h, "test", 102, "502", "2026-11-19T15:28:30Z", "2026-11-19T15:33:00Z")
		failed.Conclusion = "failure"
		r.record(failed, completedSuite(h, "502", 1, "2026-11-19T15:34:00Z"))
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.record(actionsRun(h, "test", 110, "501", "2026-11-19T15:30:00Z", ""))
		r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
		r.job(h, 201, 2)
		r.record(actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
		r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
	}
	belowBoth := func(conclusion, status string) func(*missedRig, head) {
		return func(r *missedRig, h head) {
			for i, path := range []string{"501", "502", "503"} {
				if _, err := r.store.RecordSuiteEvent(r.t.Context(), contracts.SuiteEventObservation{
					Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: path, Event: "pull_request",
					Path: ".github/workflows/" + path + ".yaml", RunID: "70" + strconv.Itoa(i), Attempt: 1, RunStartedAt: "2026-11-19T15:28:00Z",
				}); err != nil {
					r.t.Fatalf("record the start of suite %s: %v", path, err)
				}
			}
			bad := actionsRun(h, "test", 102, "502", "2026-11-19T15:28:30Z", "2026-11-19T15:33:00Z")
			unfinished := actionsRun(h, "test", 110, "501", "2026-11-19T15:30:00Z", "")
			bad.Conclusion, unfinished.Status = conclusion, status
			r.record(bad, completedSuite(h, "502", 1, "2026-11-19T15:34:00Z"), actionsRun(h, "test", 108, "503", "2026-11-19T15:28:40Z", "2026-11-19T15:35:00Z"),
				completedSuite(h, "503", 1, "2026-11-19T15:36:00Z"), unfinished)
			if _, err := r.store.RecordSuiteEvent(r.t.Context(), contracts.SuiteEventObservation{
				Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: "501", Event: "pull_request",
				Path: ".github/workflows/501.yaml", RunID: "700", Attempt: 2, RunStartedAt: "2026-11-19T16:00:00Z",
			}); err != nil {
				r.t.Fatalf("record the rerun of suite 501: %v", err)
			}
			r.job(h, 201, 2)
			r.record(actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
			r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
		}
	}
	for _, tc := range []struct {
		name  string
		build func(*missedRig, head)
		runs  []CheckRunRef
		want  nameGroups
	}{
		{"a job that the later attempt does not have", func(r *missedRig, h head) {
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", ""))
			r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
			r.job(h, 201, 2)
			r.record(actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
			r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
		}, []CheckRunRef{{Name: "lint", ID: 201, Conclusion: "success", AppID: 15368}, {Name: "test", ID: 101, AppID: 15368}},
			nameGroups{passed: []string{"lint"}, skipped: []string{"test"}}},
		{"below it a current failure of another workflow", belowFailure, []CheckRunRef{{Name: "lint", ID: 201, Conclusion: "success", AppID: 15368}, {Name: "test", ID: 110, AppID: 15368}},
			nameGroups{failed: []string{"test"}, passed: []string{"lint"}}},
		{"below it a current failure, with a check that has no run id", func(r *missedRig, h head) {
			r.record(appRun(h, "legacy", 0, "success"))
			belowFailure(r, h)
		}, []CheckRunRef{{Name: "lint", ID: 201, Conclusion: "success", AppID: 15368}, {Name: "test", ID: 110, AppID: 15368}},
			nameGroups{failed: []string{"test"}, passed: []string{"legacy", "lint"}}},
		{"below it a current failure and a newer current pass", belowBoth("failure", "in_progress"), []CheckRunRef{{Name: "lint", ID: 201, Conclusion: "success", AppID: 15368}, {Name: "test", ID: 110, AppID: 15368}},
			nameGroups{failed: []string{"test"}, passed: []string{"lint"}}},
		{"queued, below it a current cancelled run and a newer current pass", belowBoth("cancelled", "queued"), []CheckRunRef{{Name: "lint", ID: 201, Conclusion: "success", AppID: 15368}, {Name: "test", ID: 110, AppID: 15368}},
			nameGroups{cancelled: []string{"test"}, passed: []string{"lint"}}},
		{"below it the passed run that replaced it", func(r *missedRig, h head) {
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.attempt(h, "502", 1, "2026-11-19T15:29:30Z")
			r.record(actionsRun(h, "test", 105, "501", "2026-11-19T15:30:00Z", ""), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
			r.record(actionsRun(h, "test", 102, "502", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:46:00Z"))
		}, []CheckRunRef{{Name: "test", ID: 105, AppID: 15368}}, nameGroups{passed: []string{"test"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(973)
			tc.build(r, h)
			if got := r.settle(h); got != 1 {
				t.Fatalf("the commit published %d settlements, want 1: its unfinished run was replaced", got)
			}
			sum := r.settled()
			if !slices.Equal(sum.CheckRuns, tc.runs) {
				t.Errorf("check_runs = %+v, want %+v", sum.CheckRuns, tc.runs)
			}
			for _, group := range []struct {
				name string
				got  StatusGroup
				want []string
			}{{"failed", sum.Failed, tc.want.failed}, {"passed", sum.Passed, tc.want.passed}, {"skipped", sum.Skipped, tc.want.skipped},
				{"running", sum.Running, nil}, {"queued", sum.Queued, nil}, {"cancelled", sum.Cancelled, tc.want.cancelled}} {
				if !slices.Equal(group.got.Checks, group.want) || group.got.Count != len(group.want) {
					t.Errorf("the group %s holds %+v, want %v", group.name, group.got, group.want)
				}
			}
			if len(sum.SupersededRunIDs) != 1 {
				t.Errorf("the event names %v as replaced, want the one unfinished run", sum.SupersededRunIDs)
			}
		})
	}
}

func TestOnlyARunThatHoldsTheCommitHasAStatus(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		name       string
		unfinished uint64
		otherApps  uint64
		suiteRuns  int
		listLost   bool
	}{
		{"a job whose rerun ended without its result", 202, 90, 2, false},
		{"a replaced run below another App's run of its name", 101, 300, 1, false},
		{"a replaced run in a record that lost its run list", 101, 300, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(980+i)
			statuses := func(sum Summary) map[uint64]string {
				got := map[uint64]string{}
				for _, run := range slices.Concat(sum.CheckRuns, sum.CheckRunsByApp) {
					if run.Status != "" {
						got[run.ID] = run.Status
					}
				}
				return got
			}
			stored := func() Summary { return SummaryOf(getState(t, r.store, h.owner, h.repo, h.number, h.sha)) }
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", ""), appRunAt(h, "test", tc.otherApps, "57789", "success", "15:31"))
			if got := statuses(stored()); !maps.Equal(got, map[uint64]string{101: "in_progress"}) {
				t.Fatalf("while run 101 runs the record gives the statuses %v, want run 101 in progress", got)
			}
			sized, err := settlementEnvelope(getState(t, r.store, h.owner, h.repo, h.number, h.sha), 0)
			if err != nil {
				t.Fatalf("make the settlement whose size the record is bound by: %v", err)
			}
			var bound Summary
			if err := json.Unmarshal([]byte(sized.Payload), &bound); err != nil {
				t.Fatalf("decode that settlement: %v", err)
			}
			if got := statuses(bound); len(bound.CheckRuns) == 0 || len(got) != 0 {
				t.Errorf("the settlement whose size the record is bound by gives the statuses %v of %d checks, want none: no event carries them", got, len(bound.CheckRuns))
			}
			r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
			r.job(h, 201, 2)
			r.record(actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
			if tc.unfinished == 202 {
				r.job(h, 202, 2)
				r.record(actionsRun(h, "test", 202, "501", "2026-11-19T16:01:00Z", ""))
				if got := statuses(stored()); !maps.Equal(got, map[uint64]string{202: "in_progress"}) {
					t.Fatalf("while run 202 runs the record gives the statuses %v, want run 202 in progress", got)
				}
			}
			r.record(completedSuite(h, "501", tc.suiteRuns, "2026-11-19T16:06:00Z"))
			r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
			if tc.listLost {
				r.put(h, func(st *State) { st.RunsWhole = false })
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("the commit published %d settlements, want 1", got)
			}
			for view, sum := range map[string]Summary{"record": stored(), "settlement": r.settled()} {
				if !slices.ContainsFunc(sum.CheckRunsByApp, func(run CheckRunRef) bool { return run.ID == tc.unfinished && run.Conclusion == "" }) {
					t.Fatalf("the %s's check_runs_by_app is %+v, want run %d without a conclusion, or this case tests nothing", view, sum.CheckRunsByApp, tc.unfinished)
				}
				if got := statuses(sum); len(got) != 0 {
					t.Errorf("the %s gives the statuses %v, want none: nothing runs", view, got)
				}
			}
		})
	}
}

func TestAnUnresolvedPassBelowAnUnfinishedRunIsNoPassInTheNameLevelFields(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(974)
	r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
	r.record(actionsRun(h, "test", 102, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), actionsRun(h, "test", 110, "501", "2026-11-19T15:31:00Z", ""))
	r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
	r.job(h, 201, 2)
	r.record(actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), completedSuite(h, "501", 1, "2026-11-19T16:06:00Z"))
	r.attemptEnds(h, "501", 2, "2026-11-19T16:06:00Z")
	r.put(h, func(st *State) { st.RunsWhole = false })
	if got := r.settle(h); got != 1 {
		t.Fatalf("the commit published %d settlements, want 1", got)
	}
	sum := r.settled()
	if sum.RunCounts == nil || sum.RunCounts.Unresolved != 3 {
		t.Fatalf("the run counts are %+v, want three unresolved runs, or this case tests nothing", sum.RunCounts)
	}
	if !slices.Equal(sum.Passed.Checks, []string{"lint"}) || !slices.Equal(sum.Skipped.Checks, []string{"test"}) || sum.Running.Count != 0 {
		t.Fatalf("passed %+v, skipped %+v and running %+v, want lint, test and none", sum.Passed, sum.Skipped, sum.Running)
	}
}

func TestNeutralAndSkippedRunsAreCountedAsSkippedAndNeverAsPassed(t *testing.T) {
	t.Parallel()
	for i, conclusions := range [][3]string{
		{"success", "neutral", "skipped"}, {"neutral", "success", "skipped"}, {"skipped", "neutral", "success"}, {"neutral", "skipped", "neutral"},
	} {
		t.Run(strings.Join(conclusions[:], "-"), func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(620+i)
			var want RunCounts
			groups := map[uint64]string{}
			for j, name := range []string{"test", "test", "lint"} {
				suite, id := fmt.Sprint(501+j), uint64(101+j)
				r.attempt(h, suite, 1, "2026-11-19T15:39:00Z")
				run := actionsRun(h, name, id, suite, "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")
				run.Conclusion = conclusions[j]
				r.record(run, completedSuite(h, suite, 1, "2026-11-19T15:46:00Z"))
				if run.Conclusion == "success" {
					want.Passed++
					groups[id] = "success passed"
				} else {
					want.Skipped++
					groups[id] = run.Conclusion + " skipped"
				}
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("the commit published %d settlements, want 1", got)
			}
			var sent struct {
				RunCounts *RunCounts `json:"run_counts"`
			}
			if err := json.Unmarshal([]byte(r.pub.last().Payload), &sent); err != nil {
				t.Fatalf("decode the event's run counts: %v", err)
			}
			if sent.RunCounts == nil || *sent.RunCounts != want {
				t.Errorf("the event's run counts are %+v, want %+v", sent.RunCounts, want)
			}
			sum := r.settled()
			got := map[uint64]string{}
			for _, detail := range sum.CheckRunDetails {
				got[detail.ID] = detail.Conclusion + " " + detail.Group
			}
			if !maps.Equal(got, groups) {
				t.Errorf("the runs are listed as %v, want %v", got, groups)
			}
			line := fmt.Sprintf(": %d passed, 0 failed, 0 cancelled, %d skipped", want.Passed, want.Skipped)
			if text := r.pub.last().PayloadSummary; !strings.Contains(text, line) {
				t.Errorf("the headline is %q, want it to hold %q", text, line)
			}
		})
	}
}

func TestEachRuleThatKeepsPlacesOrDropsARunAnswersWhatItChanged(t *testing.T) {
	t.Parallel()
	const suite, started, ended, later = "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z", "2026-11-19T15:50:00Z"
	run := func(id uint64, edits ...func(*contracts.CIObservation)) contracts.CIObservation {
		observation := actionsRun(head{}, "test", id, suite, started, ended)
		for _, edit := range edits {
			edit(&observation)
		}
		return observation
	}
	running := func(o *contracts.CIObservation) {
		o.Status, o.Conclusion, o.CompletedAt, o.ObservedAt = "in_progress", "", "", o.StartedAt
	}
	older := func(o *contracts.CIObservation) { o.ObservedAt = started }
	again := func(o *contracts.CIObservation) { o.CompletedAt, o.ObservedAt = later, later }
	noApp := func(o *contracts.CIObservation) { o.AppID = "" }
	noSuite := func(o *contracts.CIObservation) { o.SuiteID = "" }
	noStart := func(o *contracts.CIObservation) { o.StartedAt = "" }
	noLink := func(o *contracts.CIObservation) { o.URL = "" }
	secondAttempt := func(o *contracts.CIObservation) { o.RunAttempt = 2 }
	otherLink := func(o *contracts.CIObservation) { o.URL = "https://example-host/runs/other" }
	event := func(edit func(*contracts.SuiteEventObservation)) contracts.SuiteEventObservation {
		observation := contracts.SuiteEventObservation{SuiteID: suite, Name: "ci", Event: "pull_request", Path: ".github/workflows/ci.yaml",
			RunID: "701", Attempt: 1, RunStartedAt: started}
		edit(&observation)
		return observation
	}
	asDelivered := func(*contracts.SuiteEventObservation) {}
	over := func(o *contracts.SuiteEventObservation) { o.RunEndedAt = ended }
	nameless := func(o *contracts.SuiteEventObservation) { o.Name = "" }
	counted := func(count int) contracts.CIObservation { return completedSuite(head{}, suite, count, ended) }

	type write func(r *missedRig, h head) (Decision, error)
	place := func(o contracts.CIObservation, h head) contracts.CIObservation {
		o.Owner, o.Repo, o.Number, o.SHA = h.owner, h.repo, h.number, h.sha
		return o
	}
	check := func(o contracts.CIObservation) write {
		return func(r *missedRig, h head) (Decision, error) { return r.store.Record(t.Context(), place(o, h)) }
	}
	dropped := func(o contracts.CIObservation) write {
		return func(r *missedRig, h head) (Decision, error) {
			return r.store.NoteDroppedRun(t.Context(), place(o, h))
		}
	}
	whole := func(o contracts.CIObservation) write {
		return func(r *missedRig, h head) (Decision, error) { return r.store.RecordSuite(t.Context(), place(o, h)) }
	}
	workflow := func(edit func(*contracts.SuiteEventObservation)) write {
		return func(r *missedRig, h head) (Decision, error) {
			observation := event(edit)
			observation.Owner, observation.Repo, observation.Number, observation.SHA = h.owner, h.repo, h.number, h.sha
			return r.store.RecordSuiteEvent(t.Context(), observation)
		}
	}
	edited := func(edit func(*State)) write {
		return func(r *missedRig, h head) (Decision, error) {
			r.put(h, edit)
			return "", nil
		}
	}

	own := func(st State) Check { return st.Checks["test"] }
	keptRun := func(st State) Check {
		for _, kept := range st.Runs["test"] {
			if kept.CheckRunID == 101 {
				return kept
			}
		}
		return Check{}
	}
	full := func(kept Check, attempt int) bool {
		return kept.CheckRunID == 101 && kept.Conclusion == "success" && kept.ObservedAt == ended && kept.AppID == contracts.GithubActionsAppID &&
			kept.SuiteID == suite && kept.StartedAt == started && kept.URL == "https://example-host/runs/101" && kept.RunAttempt == attempt
	}
	isKept := func(st State) bool { return own(st).CheckRunID == 102 && full(keptRun(st), 0) }
	isOwn := func(st State) bool { return full(own(st), 0) }
	inPlaces := func(edit func(*State)) func(*State) {
		return func(st *State) {
			st.Runs = nil
			edit(st)
		}
	}

	for i, tc := range []struct {
		name  string
		held  []write
		write write
		want  Decision
		holds func(State) bool
	}{
		{"a run the record did not hold", nil, check(run(101)), DecisionNew, isOwn},
		{"a redelivery of the name's own run", []write{check(run(101))}, check(run(101)), DecisionRepeat, isOwn},
		{"the result of the name's own run again, at a later time", []write{check(run(101))}, check(run(101, again)), DecisionTransition,
			func(st State) bool { return own(st).CheckRunID == 101 && own(st).ObservedAt == later }},
		{"the end of the name's own run", []write{check(run(101, running))}, check(run(101)), DecisionTransition, isOwn},
		{"an end that names no App, suite, start or attempt", []write{check(run(101, running, secondAttempt))}, check(run(101, noApp, noSuite, noStart)), DecisionTransition,
			func(st State) bool { return full(own(st), 2) }},
		{"a newer run of the name", []write{check(run(101))}, check(run(102)), DecisionTransition, isKept},
		{"a newer run beside one still in progress", []write{check(run(101, running))}, check(run(102)), DecisionTransition,
			func(st State) bool { return own(st).CheckRunID == 102 && keptRun(st).Status == "in_progress" }},
		{"an older run of the name", []write{check(run(102))}, check(run(101)), DecisionTransition, isKept},
		{"a redelivery of a kept run", []write{check(run(102)), check(run(101))}, check(run(101)), DecisionRepeat, isKept},
		{"the result of a kept run again, at a later time", []write{check(run(102)), check(run(101))}, check(run(101, again)), DecisionTransition,
			func(st State) bool { return own(st).CheckRunID == 102 && keptRun(st).ObservedAt == later }},
		{"the result of a kept run again, at a later time, while the newest still runs", []write{check(run(101)), check(run(102, running))}, check(run(101, again)), DecisionTransition,
			func(st State) bool {
				return own(st).CheckRunID == 102 && own(st).Concluded.CheckRunID == 101 && own(st).Concluded.ObservedAt == later && keptRun(st).ObservedAt == later
			}},
		{"the end of a kept run", []write{check(run(102)), check(run(101, running))}, check(run(101)), DecisionTransition, isKept},
		{"the late start of a kept run that ended", []write{check(run(102)), check(run(101))}, check(run(101, running)), DecisionRepeat, isKept},

		{"the App of the name's own run", []write{check(run(101, noApp))}, check(run(101, older)), DecisionRepeat, isOwn},
		{"the suite of the name's own run", []write{check(run(101, noSuite))}, check(run(101, older)), DecisionRepeat, isOwn},
		{"the start of the name's own run", []write{check(run(101, noStart))}, check(run(101, older)), DecisionRepeat, isOwn},
		{"the attempt of the name's own run", []write{check(run(101))}, check(run(101, older, secondAttempt)), DecisionRepeat, func(st State) bool { return full(own(st), 2) }},
		{"the link of the name's own run", []write{check(run(101, noLink))}, check(run(101, older)), DecisionRepeat, isOwn},
		{"another link of the name's own run", []write{check(run(101, otherLink))}, check(run(101)), DecisionTransition, isOwn},
		{"the App of a kept run", []write{check(run(102)), check(run(101, noApp))}, check(run(101, older)), DecisionRepeat, isKept},
		{"the suite of a kept run", []write{check(run(102)), check(run(101, noSuite))}, check(run(101, older)), DecisionRepeat, isKept},
		{"the start of a kept run", []write{check(run(102)), check(run(101, noStart))}, check(run(101, older)), DecisionRepeat, isKept},
		{"the attempt of a kept run", []write{check(run(102)), check(run(101))}, check(run(101, older, secondAttempt)), DecisionRepeat, func(st State) bool { return full(keptRun(st), 2) }},
		{"the link of a kept run", []write{check(run(102)), check(run(101, noLink))}, check(run(101, older)), DecisionRepeat, isKept},
		{"another link of a kept run", []write{check(run(102)), check(run(101, otherLink))}, check(run(101)), DecisionTransition, isKept},

		{"a run an earlier build held as the concluded one alone", []write{check(run(101)), check(run(102, running)), edited(inPlaces(func(*State) {}))}, check(run(101)), DecisionTransition, isKept},
		{"a run an earlier build held as its App's newest alone", []write{check(run(102)), edited(inPlaces(func(st *State) {
			st.ChecksByApp = map[string]map[string]AppRun{"test": {"271000": {CheckRunID: 101, Status: "completed", Conclusion: "success", ObservedAt: ended}}}
		}))}, check(run(101, func(o *contracts.CIObservation) { o.AppID = "271000" })), DecisionTransition,
			func(st State) bool { return keptRun(st).CheckRunID == 101 && keptRun(st).AppID == "271000" }},

		{"a run the webhook route dropped", []write{check(run(102))}, dropped(run(101)), DecisionTransition,
			func(st State) bool {
				return slices.Equal(st.DroppedRuns[suite], []checkRunID{101}) && keptRun(st).CheckRunID == 0
			}},
		{"a redelivery of a dropped run", []write{check(run(102)), dropped(run(101))}, dropped(run(101)), DecisionRepeat,
			func(st State) bool { return slices.Equal(st.DroppedRuns[suite], []checkRunID{101}) }},
		{"the attempt of a dropped run", []write{check(run(102)), dropped(run(101))}, dropped(run(101, secondAttempt)), DecisionTransition,
			func(st State) bool {
				return st.JobAttempts[101] == 2 && slices.Equal(st.DroppedRuns[suite], []checkRunID{101})
			}},
		{"a redelivery of a dropped run and its attempt", []write{check(run(102)), dropped(run(101, secondAttempt))}, dropped(run(101, secondAttempt)), DecisionRepeat,
			func(st State) bool { return st.JobAttempts[101] == 2 }},

		{"the end of an attempt", []write{check(run(101)), workflow(asDelivered)}, workflow(over), DecisionTransition,
			func(st State) bool {
				return slices.Equal(st.SuiteFacts[suite].Attempts, []Attempt{{Number: 1, StartedAt: started, EndedAt: ended}})
			}},
		{"a later end of an attempt that ended", []write{check(run(101)), workflow(over)}, workflow(func(o *contracts.SuiteEventObservation) { o.RunEndedAt = later }), DecisionRepeat,
			func(st State) bool { return st.SuiteFacts[suite].Attempts[0].EndedAt == ended }},
		{"the name of a workflow", []write{check(run(101)), workflow(nameless)}, workflow(asDelivered), DecisionTransition,
			func(st State) bool { return st.SuiteFacts[suite].Name == "ci" }},
		{"a delivery without the name of a named workflow", []write{check(run(101)), workflow(asDelivered)}, workflow(nameless), DecisionRepeat,
			func(st State) bool { return st.SuiteFacts[suite].Name == "ci" }},
		{"the count of a whole suite", []write{check(run(101)), whole(counted(1))}, whole(counted(2)), DecisionRepeat,
			func(st State) bool { return st.Suites[suite].LatestRuns == 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(400+i)
			for _, held := range tc.held {
				if _, err := held(r, h); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := tc.write(r, h); err != nil || got != tc.want {
				t.Errorf("the write answered %q, %v, want %q", got, err, tc.want)
			}
			if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); !tc.holds(st) {
				t.Errorf("the record does not hold what the write gave it: test %+v, runs %+v, dropped %v, job attempts %v, facts %+v, suites %+v",
					st.Checks["test"], st.Runs, st.DroppedRuns, st.JobAttempts, st.SuiteFacts, st.Suites)
			}
		})
	}
}

func suitesReplacedByPairs(suites map[string]actionsSuite, starts map[string]groupStarts) (replaced []string) {
	for oldID, old := range suites {
		for nextID, next := range suites {
			if starts[nextID].told && starts[oldID].told && starts[nextID].named && !starts[nextID].skips && starts[nextID].first.After(starts[oldID].last) &&
				next.whole && (old.whole || old.empty) && !next.lacks && !old.lacks && next.sourced() && next.path == old.path && next.event == old.event &&
				!old.began.IsZero() && next.began.After(old.began) {
				replaced = append(replaced, oldID)
				break
			}
		}
	}
	return replaced
}

func TestTheRunsThatOthersReplaceAreThoseThatAComparisonOfEachPairFinds(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	oneIn := func(n int) bool { return random.IntN(n) == 0 }
	replaced, kept := 0, 0
	for set := range 50_000 {
		times := 1 + random.IntN(12)
		at := func() time.Time { return time.Unix(int64(random.IntN(times)), 0) }
		suites, starts := map[string]actionsSuite{}, map[string]groupStarts{}
		for i := range 1 + random.IntN(12) {
			suite := actionsSuite{path: "ci.yaml", event: "push", began: at(), whole: !oneIn(3), empty: oneIn(4), lacks: oneIn(12)}
			if oneIn(6) {
				suite.path = "docs.yaml"
			}
			if oneIn(6) {
				suite.event = "pull_request"
			}
			if oneIn(12) {
				suite.path = ""
			}
			if oneIn(12) {
				suite.began = time.Time{}
			}
			start := groupStarts{told: !oneIn(12), named: !oneIn(12), skips: oneIn(12), first: at()}
			start.last = start.first.Add(time.Duration(random.IntN(3)) * time.Second)
			suites[strconv.Itoa(i)], starts[strconv.Itoa(i)] = suite, start
		}
		got, want := replacedSuites(suites, starts), suitesReplacedByPairs(suites, starts)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("set %d: suites %v are replaced, want %v\nsuites %+v\nstarts %+v", set, got, want, suites, starts)
		}
		replaced, kept = replaced+len(want), kept+len(suites)-len(want)
	}
	if replaced < 10_000 || kept < 10_000 {
		t.Fatalf("the sets hold %d replaced and %d kept suites, too few of one to compare the two", replaced, kept)
	}
}

// A commit holds hundreds of runs of one workflow, and each write of its record asks which of them
// others replaced, once for each check name. Eight times the runs may take about eight times as
// long, not sixty-four times.
func TestTheSearchForReplacedRunsGrowsWithTheirNumberNotItsSquare(t *testing.T) {
	t.Parallel()
	for name, kind := range map[string]actionsSuite{
		"no suite has ended":                           {},
		"runs that overlap, so that none replaces one": {whole: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fastest := func(runs int) time.Duration {
				suites, starts := map[string]actionsSuite{}, map[string]groupStarts{}
				for i := range runs {
					suite := kind
					suite.path, suite.event, suite.began = "ci.yaml", "push", time.Unix(int64(i+1), 0)
					suites[strconv.Itoa(i)] = suite
					starts[strconv.Itoa(i)] = groupStarts{told: true, named: true, first: time.Unix(int64(i+1), 0), last: time.Unix(int64(i+1+runs), 0)}
				}
				best := time.Hour
				for range 10 {
					began := time.Now()
					if replaced := replacedSuites(suites, starts); len(replaced) != 0 {
						t.Fatalf("%d of %d suites are replaced, want none", len(replaced), runs)
					}
					best = min(best, time.Since(began))
				}
				return best
			}
			if small, large := fastest(250), fastest(2_000); large > 32*small {
				t.Fatalf("2,000 suites took %s and 250 took %s, %.0f times as long, want about 8 times", large, small, float64(large)/float64(small))
			}
		})
	}
}
