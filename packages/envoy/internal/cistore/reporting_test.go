package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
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
			if len(tc.unresolved) > 0 && SettlementReady(st) {
				t.Fatal("incomplete attempt is ready to settle")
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
		incomplete           bool
		want                 []uint64
	}{
		{"later whole group replaces cancellation", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{201}},
		{"overlapping siblings preserve earlier failure", []string{"2026-12-18T21:55:12Z", "2026-12-18T23:01:00Z"}, []string{"2026-12-18T23:00:16Z", "2026-12-18T23:02:00Z"}, []string{"success", "success"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{101, 102, 201, 202}},
		{"late partial rerun includes copied earlier sibling", []string{"2026-12-18T21:56:00Z"}, []string{"2026-12-18T21:55:12Z", "2026-12-18T23:00:16Z"}, []string{"success", "success"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{101, 201, 202}},
		{"equal starts preserve both groups", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T21:55:12Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{101, 201}},
		{"missing old start preserves both groups", []string{""}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{101, 201}},
		{"missing new start preserves both groups", []string{"2026-12-18T21:55:12Z"}, []string{""}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{101, 201}},
		{"passed and skipped cannot hide earlier failure", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z", "2026-12-18T23:00:17Z"}, []string{"success", "skipped"}, ".github/workflows/ci.yaml", "pull_request", false, []uint64{101, 201, 202}},
		{"different file remains independent", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/grade.yaml", "pull_request", false, []uint64{101, 201}},
		{"different trigger remains independent", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "push", false, []uint64{101, 201}},
		{"incomplete later group cannot replace", []string{"2026-12-18T21:55:12Z"}, []string{"2026-12-18T23:00:16Z"}, []string{"success"}, ".github/workflows/ci.yaml", "pull_request", true, []uint64{101, 201}},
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
			if tc.incomplete {
				suite := st.Suites["502"]
				suite.LatestRuns++
				st.Suites["502"] = suite
			}
			current, unresolved := reportingIDs(t, st)
			if !slices.Equal(current, tc.want) || len(unresolved) != 0 {
				t.Fatalf("current %v unresolved %v, want %v", current, unresolved, tc.want)
			}
		})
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
	if !waitsOnRun(currentRuns(st)) || !waitsOnAnEnd(st) {
		t.Fatal("another App's hidden queued run does not hold settlement")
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

func TestSupersededPrimaryResultDoesNotRearm(t *testing.T) {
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
	if got := r.settle(h); got != 1 {
		t.Fatalf("superseded high-ID primary update published %d settlements, want still 1", got)
	}
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.Hash() != before.Hash() || after.Generation != before.Generation || after.LastEventAt != before.LastEventAt || !after.SettledEmitted {
		t.Fatalf("superseded primary changed publication: before %+v after %+v", before, after)
	}
}

func TestRunDetailsAreNeverTrimmedToTheSettlementBound(t *testing.T) {
	name := strings.Repeat(`"`, 2048)
	runs := make([]Check, 300)
	for i := range runs {
		runs[i] = reportingCheck(checkRunID(1000+i), "501", "success", "2026-12-18T21:55:12Z", 1)
		runs[i].Name = name
	}
	runs[0].Conclusion = "failure"
	st := reportingState(runs...)
	sum := SummaryOf(st)
	if len(sum.CheckRunDetails) != len(runs) || sum.RunCounts.Failed != 1 || sum.RunCounts.Passed != len(runs)-1 {
		t.Fatalf("an oversized settlement lists %d of %d runs with counts %+v", len(sum.CheckRunDetails), len(runs), sum.RunCounts)
	}
	size, err := settlementSize(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := boundsRefusal("head", 0, size); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a settlement of %d bytes listing every run was not refused: %v", size, err)
	}
}

func TestSupersededAttemptConcludedEvidenceDoesNotRearm(t *testing.T) {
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
	if after.Hash() != before.Hash() || after.Generation != before.Generation ||
		after.LastEventAt != before.LastEventAt || !after.SettledEmitted {
		t.Fatalf("superseded concluded evidence changed publication: before %+v after %+v", before, after)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("superseded concluded evidence published %d settlements, want still 1", got)
	}
}

func TestSupersededActionsAppEvidenceDoesNotRearm(t *testing.T) {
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
	if after.Hash() != before.Hash() || after.Generation != before.Generation ||
		after.LastEventAt != before.LastEventAt || !after.SettledEmitted {
		t.Fatalf("superseded App evidence changed publication: before %+v after %+v", before, after)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("superseded App evidence published %d settlements, want still 1", got)
	}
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

func TestIncompleteRunCensusWithholdsPublicationUntilHeadRecovery(t *testing.T) {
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
			wantCounts := &RunCounts{Passed: 1}
			if tc.hidden {
				runs = []contracts.CIObservation{failed, passed}
				wantCounts.Failed = 1
			}
			r.record(runs...)
			whole, _ := recordRunsStored(t, r.store)
			if !whole.RunsWhole || !reflect.DeepEqual(SummaryOf(whole).RunCounts, wantCounts) {
				t.Fatalf("complete seed has the wrong census: %+v", SummaryOf(whole))
			}
			published := 0
			wantSuperseded := ""
			var previousEnv contracts.Envelope
			if tc.published {
				published, wantSuperseded = 1, "true"
				if got := r.settle(h); got != published {
					t.Fatalf("complete seed published %d settlements, want one", got)
				}
				previousEnv = r.pub.last()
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
			unknown := SummaryOf(incomplete)
			if unknown.RunCounts != nil || len(unknown.CheckRunDetails) != 0 ||
				!strings.Contains(settledPayloadSummary(unknown), "unknown") ||
				unknown.Passed.Count != 1 || unknown.Failed.Count != 0 || len(unknown.CheckRuns) != 1 || unknown.CheckRuns[0].ID != 102 {
				t.Fatalf("direct incomplete reporting lost its unknown boundary or legacy projection: %+v", unknown)
			}
			raw, err := json.Marshal(unknown)
			if err != nil {
				t.Fatal(err)
			}
			var directWire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &directWire); err != nil {
				t.Fatal(err)
			}
			if directWire["check_run_details"] != nil || directWire["run_counts"] != nil {
				t.Fatalf("direct incomplete summary serialized complete evidence: %s", raw)
			}
			t.Logf("direct incomplete summary (not published): %s", raw)
			awaitRowAtStored(t, r.store, h)
			row, held := r.store.cached(h.key())
			if !held || row.ready || row.Hash() != incomplete.Hash() || row.Generation != incomplete.Generation {
				t.Fatalf("cache did not withhold the incomplete snapshot: %+v", row)
			}
			if got := r.settle(h); got != published {
				t.Fatalf("incomplete census published another settlement: got %d, want %d", got, published)
			}
			if _, claimed, err := r.store.ClaimSettlement(h.key(), incomplete.Hash(), incomplete.Generation, r.fake.Now().UnixMilli(), heldDebounce); err != nil || claimed {
				t.Fatalf("claim an incomplete census = %t, %v, want refusal", claimed, err)
			}
			conn, cleanup := connectNATS(t)
			defer cleanup()
			writer := dispatchWriter(t, conn, WithWriterClock(r.fake))
			if carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || carriage.Carried || !carriage.Created.IsZero() || carriage.Overflowed {
				t.Fatalf("incomplete marked census remained carried: %+v, %v", carriage, err)
			}
			before, _ := recordRunsStored(t, r.store)
			r.fake.Advance(time.Second)
			if changed, err := writer.RecordHeadRuns(t.Context(), before.head(), runs); err != nil || !changed {
				t.Fatalf("full-head recovery = %t, %v, want a change", changed, err)
			}
			recovered, _ := recordRunsStored(t, r.store)
			wantSettledHash := ""
			if tc.published {
				wantSettledHash = before.SettledHash
				if wantSettledHash != before.Hash() {
					t.Fatal("completeness-only recovery did not start with matching verified evidence")
				}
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
			row, held = r.store.cached(h.key())
			if !held || !row.ready || row.Hash() != recovered.Hash() || row.Generation != recovered.Generation || row.SettledEmitted {
				t.Fatalf("cache did not observe recovery rearm: %+v", row)
			}
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			r.fake.Advance(heldDebounce - time.Millisecond)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			if got := r.pub.count(); got != published {
				t.Fatalf("recovery published before the quiet period ended: got %d, want %d", got, published)
			}
			r.fake.Advance(time.Millisecond)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			if got := r.pub.count(); got != published+1 {
				t.Fatalf("recovered census published %d settlements, want %d", got, published+1)
			}
			known := r.settled()
			knownEnv := r.pub.last()
			if !reflect.DeepEqual(known.RunCounts, wantCounts) || len(known.CheckRunDetails) != len(runs) ||
				known.Snapshot != recovered.Hash() || known.Generation != recovered.Generation || known.SupersededSettlement != wantSuperseded ||
				strings.Contains(knownEnv.PayloadSummary, "unknown") || !strings.Contains(knownEnv.PayloadSummary, "1 passed") {
				t.Fatalf("recovery published the wrong census or version: %+v %s", known, knownEnv.PayloadSummary)
			}
			if tc.published && (known.Generation <= whole.Generation || knownEnv.DedupeKey == previousEnv.DedupeKey) {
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
			if changed, err := writer.RecordHeadRuns(t.Context(), recovered.head(), runs); err != nil || changed {
				t.Fatalf("unchanged full-head redelivery = %t, %v, want no change", changed, err)
			}
			r.record(runs...)
			if got := r.settle(h); got != published+1 {
				t.Fatalf("unchanged recovery facts published %d settlements, want still %d", got, published+1)
			}
			again, _ := recordRunsStored(t, r.store)
			if again.Generation != settled.Generation || again.Hash() != settled.Hash() ||
				again.LastEventAt != settled.LastEventAt || !again.SettledEmitted || again.EmittedCount != uint64(published+1) {
				t.Fatalf("unchanged recovery facts rearmed publication: before %+v after %+v", settled, again)
			}
		})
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
	incomplete, _ := recordRunsStored(t, r.store)
	awaitRowAtStored(t, r.store, h)
	row, held := r.store.cached(h.key())
	if incomplete.RunsWhole || !held || row.ready || row.Hash() != claimed.Hash() || incomplete.Hash() != claimed.Hash() ||
		incomplete.Generation != claimed.Generation || len(SummaryOf(incomplete).CheckRunDetails) != 0 || SummaryOf(incomplete).RunCounts != nil {
		t.Fatalf("claimed census loss was not withheld at the same canonical identity: %+v %+v", incomplete, row)
	}
	if _, held, err := r.store.ClaimStillHeld(h.key(), claimed.Generation, claimed.Hash(), "", claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli(), heldDebounce); err != nil || held {
		t.Fatalf("complete claim survived census loss: held=%t err=%v", held, err)
	}
	if outcome := r.z.publish(r.pub, r.logger, h.key(), h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli()); outcome != publishRefused || r.pub.count() != 0 {
		t.Fatal("obsolete complete claim published an incomplete census")
	}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := dispatchWriter(t, conn, WithWriterClock(r.fake))
	r.fake.Advance(time.Second)
	if changed, err := writer.RecordHeadRuns(t.Context(), before.head(), []contracts.CIObservation{passed}); err != nil || !changed {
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
	if outcome := r.z.publish(r.pub, r.logger, h.key(), h.sha, claimed.Generation, claimed.Hash(), claimed.Claim.ClaimedAt, 0, r.fake.Now().UnixMilli()); outcome != publishRefused || r.pub.count() != 0 {
		t.Fatal("obsolete claim published after completeness recovery")
	}
	if got := r.settle(h); got != 0 {
		t.Fatalf("reclaiming the obsolete claim published %d settlements", got)
	}
	reclaimed, _ := recordRunsStored(t, r.store)
	if reclaimed.Claim != nil || reclaimed.Generation <= recovered.Generation || reclaimed.Hash() != recovered.Hash() {
		t.Fatalf("obsolete claim was not reclaimed at the recovered snapshot: %+v", reclaimed)
	}
	awaitRowAtStored(t, r.store, h)
	if got := r.settle(h); got != 1 || !reflect.DeepEqual(r.settled().RunCounts, &RunCounts{Passed: 1}) {
		t.Fatalf("recovered census did not publish under a new claim: %d", got)
	}
	if r.settled().Generation <= claimed.Generation || r.settled().Snapshot != recovered.Hash() {
		t.Fatalf("new claim published the obsolete census version: %+v", r.settled())
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("unchanged recovered claim published %d settlements", got)
	}
}

func TestIncompleteRunCensusRemainsUnknownAfterMerge(t *testing.T) {
	whole := reportingState(reportingCheck(101, "501", "failure", "", 1), reportingCheck(102, "501", "success", "", 1))
	incomplete := whole
	incomplete.RunsWhole = false
	for _, states := range [][]State{{whole, incomplete}, {incomplete, whole}} {
		merged := MergeStates(states...)
		sum := SummaryOf(merged)
		if merged.RunsWhole || len(sum.CheckRunDetails) != 0 || sum.RunCounts != nil ||
			!strings.Contains(settledPayloadSummary(sum), "unknown") {
			t.Fatalf("merging an incomplete census asserted complete reporting: %+v", sum)
		}
	}
	sum := SummaryOf(MergeStates(whole, whole))
	if !reflect.DeepEqual(sum.RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
		t.Fatalf("merging complete censuses lost current runs: %+v", sum)
	}
}

func TestEarlierWriterCensusLossWithholdsPublicationUntilHeadRecovery(t *testing.T) {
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
	row, held := r.store.cached(h.key())
	if !held || row.ready || row.SettledEmitted || row.Hash() != incomplete.Hash() || row.Generation != incomplete.Generation {
		t.Fatalf("cache did not withhold the rearmed incomplete census: %+v", row)
	}
	if got := r.settle(h); got != 1 {
		t.Fatalf("incomplete census replaced the published report: %d settlements", got)
	}
	unknown := SummaryOf(incomplete)
	if len(unknown.CheckRunDetails) != 0 || unknown.RunCounts != nil || unknown.Passed.Count != 2 ||
		!strings.Contains(settledPayloadSummary(unknown), "unknown") {
		t.Fatalf("direct census-loss summary retained complete reporting: %+v", unknown)
	}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	writer := dispatchWriter(t, conn, WithWriterClock(r.fake))
	runs := []contracts.CIObservation{failed, passed, lint}
	if changed, err := writer.RecordHeadRuns(t.Context(), incomplete.head(), runs); err != nil || !changed {
		t.Fatalf("recover the published census = %t, %v", changed, err)
	}
	rearmed, _ := recordRunsStored(t, r.store)
	if rearmed.Generation <= incomplete.Generation || rearmed.SettledEmitted || rearmed.SettledHash != "" {
		t.Fatalf("recovery did not rearm the previously published census: %+v", rearmed)
	}
	if got := r.settle(h); got != 2 {
		t.Fatalf("recovered census did not update the published report: %d settlements", got)
	}
	recovered := r.settled()
	if !reflect.DeepEqual(recovered.RunCounts, &RunCounts{Passed: 2, Failed: 1}) || len(recovered.CheckRunDetails) != 3 ||
		recovered.CheckRunDetails[0].ID != 103 || recovered.CheckRunDetails[1].ID != 101 || recovered.CheckRunDetails[2].ID != 102 ||
		recovered.Generation <= complete.Generation || recovered.Generation != rearmed.Generation || recovered.Snapshot != rearmed.Hash() ||
		recovered.SupersededSettlement != "true" || r.pub.last().DedupeKey == completeEnv.DedupeKey ||
		!strings.Contains(r.pub.last().PayloadSummary, "1 failed") {
		t.Fatalf("recovery did not restore failed run 101: %+v", recovered)
	}
	recoveredEnv := r.pub.last()
	t.Run("recovered_envelope", func(t *testing.T) {
		saveEmittedEnvelope(t, recoveredEnv)
	})
	if changed, err := writer.RecordHeadRuns(t.Context(), incomplete.head(), runs); err != nil || changed {
		t.Fatalf("unchanged recovered census = %t, %v", changed, err)
	}
	r.record(runs...)
	if got := r.settle(h); got != 2 {
		t.Fatalf("unchanged recovered census published %d settlements", got)
	}
}
