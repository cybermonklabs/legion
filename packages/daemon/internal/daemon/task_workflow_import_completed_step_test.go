package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before moved a task past a step only when the step passed, sent the step's result to
// Dispatch alone, and kept the step's completed handoff in its phase row. A step it ran before it
// counted starts has no run; one it counted keeps an ended run with its start's record and no result.
// The import gives either the pass its one completed phase row kept, at that row's handoff commit, so
// the step after it starts from that work and no step its task walked past runs again.
func TestTheImportKeepsThePassOfAStepTheReleaseBeforeWalkedPast(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-72"
		done    = "4f6f2a3e-5c55-4d0e-9a51-7a7c9b0e4d11"
		tested  = "a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33"
		builder = "legion-p-legion-72-implementer"
		checker = "legion-p-legion-72-tester"
		head    = "e322e40000000000000000000000000000000000"
	)
	uncounted := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, 0)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1},
			{"id":"a.2","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"]}
		]`),
	}
	started := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	completed, testedFrom := started.Add(time.Hour), started.Add(2*time.Hour)
	counted := func(s *legacyTaskWorkflow) {
		s.Runs = append([]store.LegacyTaskRun{{Generation: 1, Task: "a", Kind: "step", Place: 1, Starts: 1, Claim: builder,
			Role: "implementer", State: "ended", StartedAt: &started}}, s.Runs...)
		s.Runs[0].Record.ID = done
	}
	for _, tc := range []struct {
		name   string
		edit   func(*legacyTaskWorkflow)
		walked string
		passed bool
	}{
		{name: "a step run before starts were counted keeps the pass of its phase row", walked: uncounted, passed: true},
		{name: "an ended counted run of the step keeps the pass of its phase row", edit: counted, walked: done, passed: true},
		{name: "a counted phase completion survives while its task is merging", walked: done, passed: true,
			edit: func(s *legacyTaskWorkflow) {
				counted(s)
				s.Tasks[0].RunningKind = "merge"
			}},
		{name: "an uncounted phase completion survives while its task is in retro", walked: uncounted, passed: true,
			edit: func(s *legacyTaskWorkflow) { s.Tasks[0].RunningKind = "retro" }},
		{name: "a counted phase completion survives after its task is delivered", walked: done, passed: true,
			edit: func(s *legacyTaskWorkflow) {
				counted(s)
				s.Tasks[0].State, s.Tasks[0].RunningKind = "done", ""
			}},
		{name: "a step with no completed phase row keeps no result", walked: uncounted,
			edit: func(s *legacyTaskWorkflow) { s.Phases = nil }},
		{name: "a counted run's phase row with no handoff commit keeps no result", walked: done,
			edit: func(s *legacyTaskWorkflow) {
				counted(s)
				s.Phases[0].Commit = ""
			}},
		{name: "two completed phase rows keep no result", walked: uncounted,
			edit: func(s *legacyTaskWorkflow) { s.Phases = append(s.Phases, s.Phases[0]) }},
		{name: "another role's phase row keeps no result", walked: uncounted,
			edit: func(s *legacyTaskWorkflow) { s.Phases[0].Role = "tester" }},
		{name: "the step its task still stands at keeps no result", walked: uncounted,
			edit: func(s *legacyTaskWorkflow) { s.Tasks[0].Position = 1 }},
		{name: "a counted run that started after its phase row completed keeps no result", walked: done,
			edit: func(s *legacyTaskWorkflow) {
				counted(s)
				s.Runs[0].StartedAt = new(completed.Add(time.Minute))
			}},
		{name: "a counted run of another claim keeps no result", walked: done,
			edit: func(s *legacyTaskWorkflow) {
				counted(s)
				s.Runs[0].Claim = checker
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2}],
				"runs":[{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"run":"open","role":"tester","claim":%q,
					"started_at":%q,"record":{"id":%q}}],
				"phases":[{"step_task":"a","step_place":1,"role":"implementer","claim":%q,"handoff_commit":%q,
					"handoff_record":"implementer-record-LEGION-72","completed_at":%q}]
			}`, checker, testedFrom.Format(time.RFC3339Nano), tested, builder, head, completed.Format(time.RFC3339Nano))), &source); err != nil {
				t.Fatal(err)
			}
			if tc.edit != nil {
				tc.edit(&source)
			}
			kept := slices.Clone(source.Runs)
			staged := stage
			var err error
			staged.Legacy, err = json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeTaskImportSource(issue, staged)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, staged, stage.ID, decoded, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(source.Runs) != len(kept) || slices.ContainsFunc(source.Runs, func(run store.LegacyTaskRun) bool { return run.Record.Result != "" }) {
				t.Fatalf("the import changed the retained runs themselves: %+v", source.Runs)
			}
			walked, next := findImportAttempt(imported.Attempts, tc.walked), findImportAttempt(imported.Attempts, tested)
			if next == nil || !next.Current {
				t.Fatalf("the import lost the current run of the next step of %s: %+v", issue, imported.Attempts)
			}
			fromWalked := slices.ContainsFunc(next.Inputs, func(input dispatch.WorkflowInput) bool { return input.Attempt == tc.walked })
			if !tc.passed {
				if tc.walked == uncounted && walked != nil || walked != nil && (walked.Report != nil || walked.Decision != "") || fromWalked {
					t.Fatalf("the step with no completed handoff of its own imported as %+v, and the next step took it as input: %t", walked, fromWalked)
				}
				return
			}
			if walked == nil || walked.Report == nil || walked.Decision != "pass" || walked.Report.Facts.Verdict != "pass" ||
				walked.Report.Facts.Commit != head || walked.Role != "implementer" || len(walked.Launches) != 1 || walked.Launches[0].Agent != builder {
				t.Fatalf("the step its task walked past imported as %+v, want the pass of %s at the handoff commit %s", walked, builder, head)
			}
			if want := []dispatch.WorkflowInput{{Attempt: tc.walked}}; !slices.Equal(next.Inputs, want) {
				t.Fatalf("the next step's attempt has the inputs %+v, want %+v, the walked step's pass alone", next.Inputs, want)
			}
		})
	}
}

// A task the release before walked past two steps before it counted starts kept, for each, only its
// completed phase row: when the row's entry was raised and when it completed. The second step entered
// after the first completed, so the import gives the second's pass the first's as its input; a row that
// kept no entry time says nothing of when its step began, and its pass takes no input.
func TestTheImportKeepsTheInputBetweenTwoStepsTheReleaseBeforeWalkedPast(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-72"
		reviewed = "a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33"
		builder  = "legion-p-legion-72-implementer"
		checker  = "legion-p-legion-72-tester"
		reviewer = "legion-p-legion-72-reviewer"
		built    = "e322e40000000000000000000000000000000000"
		checked  = "e322e40000000000000000000000000000000001"
	)
	implemented := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, 0)
	tested := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, 0)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1},
			{"id":"a.2","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"]},
			{"id":"a.3","role":"reviewer","generation":1,"legacy_task":"a","legacy_place":3,"needs":["a.2"]}
		]`),
	}
	builtAt := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	testEntered, testedAt, reviewFrom := builtAt.Add(time.Minute), builtAt.Add(time.Hour), builtAt.Add(2*time.Hour)
	for _, tc := range []struct {
		name    string
		entered string
		want    []dispatch.WorkflowInput
	}{
		{name: "the second step entered after the first completed", entered: fmt.Sprintf(`,"entry_raised_at":%q`, testEntered.Format(time.RFC3339Nano)),
			want: []dispatch.WorkflowInput{{Attempt: implemented}}},
		{name: "the second step entered before the first completed",
			entered: fmt.Sprintf(`,"entry_raised_at":%q`, builtAt.Add(-time.Minute).Format(time.RFC3339Nano))},
		{name: "the second step's row kept no entry time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":3}],
				"runs":[{"task":"a","kind":"step","place":3,"starts":1,"generation":1,"run":"open","role":"reviewer","claim":%q,
					"started_at":%q,"record":{"id":%q}}],
				"phases":[
					{"step_task":"a","step_place":1,"role":"implementer","claim":%q,"handoff_commit":%q,"completed_at":%q},
					{"step_task":"a","step_place":2,"role":"tester","claim":%q,"handoff_commit":%q,"completed_at":%q%s}]
			}`, reviewer, reviewFrom.Format(time.RFC3339Nano), reviewed, builder, built, builtAt.Format(time.RFC3339Nano),
				checker, checked, testedAt.Format(time.RFC3339Nano), tc.entered)), &source); err != nil {
				t.Fatal(err)
			}
			staged := stage
			var err error
			staged.Legacy, err = json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeTaskImportSource(issue, staged)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, staged, stage.ID, decoded, nil)
			if err != nil {
				t.Fatal(err)
			}
			first, second := findImportAttempt(imported.Attempts, implemented), findImportAttempt(imported.Attempts, tested)
			if first == nil || first.Decision != "pass" || second == nil || second.Decision != "pass" {
				t.Fatalf("the import lost the pass of a walked step of %s: %+v", issue, imported.Attempts)
			}
			if !slices.Equal(second.Inputs, tc.want) {
				t.Fatalf("the second walked step's inputs are %+v, want %+v", second.Inputs, tc.want)
			}
		})
	}
}

func TestTheImportDoesNotPassARejectedOrReenteredEarlierStep(t *testing.T) {
	t.Parallel()
	const (
		issue = "LEGION-72"
		run   = "a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33"
		ended = `{"task":"a","kind":"step","place":1,"generation":1,"starts":1,"run":"ended",
			"role":"implementer","claim":"builder","started_at":"2026-12-30T08:00:00Z"},`
		review = `{"task":"a","kind":"step","place":2,"generation":1,"starts":1,"run":"open",
			"role":"tester","claim":"checker","started_at":"2026-12-30T12:00:00Z","record":{"id":"` + run + `"}}`
	)
	for _, test := range []struct {
		name, phaseEvidence string
		stopped             bool
	}{
		{name: "failed", phaseEvidence: `,"verdict":"fail"`},
		{name: "changes requested", phaseEvidence: `,"decision":{"state":"changes_requested"}`},
		{name: "entered again", phaseEvidence: `,"entry_raised_at":"2026-12-30T11:00:00Z"`},
		{name: "stopped", stopped: true},
	} {
		for _, history := range []struct{ name, earlier string }{
			{name: "no counted start"},
			{name: "counted start", earlier: ended},
		} {
			t.Run(test.name+"/"+history.name, func(t *testing.T) {
				t.Parallel()
				stage := store.TaskWorkflowImportStage{
					ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
					Tasks: json.RawMessage(fmt.Sprintf(`[
						{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1,"stopped":%t},
						{"id":"a.2","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"]}
					]`, test.stopped)),
					Legacy: json.RawMessage(fmt.Sprintf(`{
						"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2}],
						"runs":[%s%s],
						"phases":[{"step_task":"a","step_place":1,"role":"implementer","claim":"builder",
							"handoff_commit":"e322e40000000000000000000000000000000000","completed_at":"2026-12-30T10:00:00Z"%s}]
					}`, history.earlier, review, test.phaseEvidence)),
				}
				source, err := decodeTaskImportSource(issue, stage)
				if err != nil {
					t.Fatal(err)
				}
				imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, attempt := range imported.Attempts {
					if attempt.Task == "a.1" && attempt.Decision == "pass" {
						t.Fatalf("the import passed the earlier step despite %s: %+v", test.name, attempt)
					}
				}
				if next := findImportAttempt(imported.Attempts, run); next == nil || len(next.Inputs) != 0 {
					t.Fatalf("the next step received work from the earlier step despite %s: %+v", test.name, next)
				}
			})
		}
	}
}

func TestTaskWorkflowImportKeepsStoppedTaskBesideARunningTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1},
			{"id":"a.2","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"],"stopped":true},
			{"id":"b","role":"implementer","generation":1,"legacy_task":"b","legacy_place":1}
		]`),
		Legacy: json.RawMessage(`{
			"tasks":[
				{"task":"a","generation":1,"state":"stopped","running_kind":"step","position":2},
				{"task":"b","generation":1,"state":"running","running_kind":"step","position":1}],
			"runs":[
				{"task":"a","kind":"step","place":1,"generation":1,"starts":1,"run":"ended",
					"role":"implementer","claim":"builder","started_at":"2026-12-30T08:00:00Z"},
				{"task":"a","kind":"step","place":2,"generation":1,"starts":1,"run":"ended",
					"role":"tester","claim":"checker","started_at":"2026-12-30T10:00:00Z","record":{"result":"stopped"}},
				{"task":"b","kind":"step","place":1,"generation":1,"starts":1,"run":"open",
					"role":"implementer","claim":"other","started_at":"2026-12-30T10:00:00Z"}],
			"phases":[{"step_task":"a","step_place":1,"role":"implementer","claim":"builder",
				"handoff_commit":"e322e40000000000000000000000000000000000","completed_at":"2026-12-30T09:00:00Z"}]
		}`),
	}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(imported.Stopped, []string{"a.1", "a.2"}) {
		t.Errorf("closed task slots = %v; want every slot of a and no slot of b", imported.Stopped)
	}
	for _, run := range source.Runs {
		attempt := findImportAttempt(imported.Attempts, run.ID(issue))
		if attempt == nil {
			t.Fatalf("lost the retained attempt for %s.%d", run.Task, run.Place)
		}
		switch {
		case run.Task == "b":
			if !attempt.Current || attempt.Report != nil {
				t.Errorf("unrelated open attempt changed: %+v", attempt)
			}
		case run.Place == 1:
			if attempt.Report == nil || attempt.Report.Verdict != "pass" || attempt.Decision != "stale" {
				t.Errorf("the earlier pass was lost or still stands for the stopped task: %+v", attempt)
			}
		case attempt.Report != nil || attempt.Decision != "":
			t.Errorf("the stopped latest run acquired a result: %+v", attempt)
		}
	}
}

func TestImportKeepsAcceptedInputsAcrossIntermediateCommits(t *testing.T) {
	t.Parallel()
	const (
		issue  = "LEGION-72"
		built  = "e322e40000000000000000000000000000000000"
		fixed  = "e322e40000000000000000000000000000000001"
		later  = "e322e40000000000000000000000000000000002"
		merged = "e322e40000000000000000000000000000000003"
	)
	begin := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1},
			{"id":"a.2","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"],"attests":["a.1"]},
			{"id":"a.3","role":"reviewer","generation":1,"legacy_task":"a","legacy_place":3,"needs":["a.2"],"attests":["a.1"]}
		]`),
	}
	for _, tc := range []struct {
		name, reviewHead, mergedHead string
		retake, stoppedRetro         bool
		waitingForReturn, joined     bool
		waitingForAttestation        bool
		queuedEvidence               bool
		want                         string
	}{
		{name: "tester advances the head", reviewHead: fixed, want: "pass"},
		{name: "queued tester and reviewer keep the implementation edge", reviewHead: fixed, queuedEvidence: true, want: "pass"},
		{name: "reviewed head is merged", reviewHead: fixed, mergedHead: fixed, want: "pass"},
		{name: "merger advances the head and the old retro stops", reviewHead: later,
			mergedHead: merged, stoppedRetro: true, want: "pass"},
		{name: "another push precedes the review", reviewHead: later, want: "pass"},
		{name: "implementation is retaken after review starts", reviewHead: fixed, retake: true, want: "stale"},
		{name: "returned work waits for its implementer", reviewHead: fixed, waitingForReturn: true},
		{name: "queued pass does not credit returned work", reviewHead: fixed, waitingForReturn: true, queuedEvidence: true},
		{name: "a reported group member remains passed while the task waits", reviewHead: fixed,
			waitingForReturn: true, joined: true},
		{name: "the last check passed and waits for other tasks", reviewHead: later,
			waitingForAttestation: true, want: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := legacyTaskWorkflow{}
			source.Tasks = []store.LegacyTaskState{{Task: "a", Generation: 1, State: "passed"}}
			var steps []report.StepRecord
			if tc.mergedHead != "" {
				source.Issue.Repo = "example/work"
				source.Tasks[0].State, source.Tasks[0].PassedHead, source.Tasks[0].Branch = "done", tc.reviewHead, "work"
				source.PullRequests = []legacyPullRequest{{
					Repo: "example/work", Generation: 1, Number: 1, Branch: "work", HeadSHA: tc.mergedHead,
					State: "merged", MergeSHA: "e322e40000000000000000000000000000000004",
				}}
			}
			for i, fixture := range []struct{ role, start, end string }{
				{"implementer", "", built}, {"tester", built, fixed}, {"reviewer", tc.reviewHead, tc.reviewHead},
			} {
				at := begin.Add(time.Duration(i) * time.Minute)
				run := store.LegacyTaskRun{Task: "a", Generation: 1, Kind: "step", Place: i + 1, Starts: 1,
					Role: fixture.role, Claim: fixture.role, State: "ended",
					StartedAt: &at, StartCommit: fixture.start, EndCommit: fixture.end}
				source.Runs = append(source.Runs, run)
				steps = append(steps, report.StepRecord{ID: run.ID(issue), Issue: issue, Task: "a", Generation: 1,
					Kind: "step", Step: i + 1, Role: fixture.role, Agent: fixture.role, Session: fixture.role + "-session",
					StartedAt: &at, EndedAt: new(at.Add(time.Second)), Result: "passed", EndCommit: new(fixture.end)})
			}
			if tc.waitingForReturn {
				source.Tasks[0].State, source.Tasks[0].RunningKind = "running", "step"
				source.Tasks[0].Position, source.Tasks[0].StepWait = 1, "agent"
				steps[2].Result, steps[2].ReturnedTo = "failed", new(1)
				if tc.joined {
					source.Tasks[0].JoinReported = []int{1}
				}
			}
			if tc.waitingForAttestation {
				source.Tasks[0].State, source.Tasks[0].RunningKind = "running", "step"
				source.Tasks[0].Position, source.Tasks[0].StepWait = 3, "attestation"
			}
			if tc.retake {
				taken := source.Runs[0]
				taken.Starts, taken.State, taken.EndCommit = 2, "open", ""
				taken.StartedAt = new(begin.Add(2*time.Minute + time.Second))
				source.Runs = append(source.Runs, taken)
			}
			if tc.stoppedRetro {
				for i, fixture := range []struct{ kind, role, result string }{
					{"merge", "merger", "passed"}, {"retro", "retro", "stopped"},
				} {
					at := begin.Add(time.Duration(3+i) * time.Minute)
					run := store.LegacyTaskRun{Task: "a", Generation: 1, Kind: fixture.kind, Starts: 1,
						Role: fixture.role, Claim: fixture.role, State: "ended",
						StartedAt: &at, StartCommit: tc.reviewHead, EndCommit: tc.mergedHead, PRRepo: "example/work", PRNumber: 1}
					source.Runs = append(source.Runs, run)
					steps = append(steps, report.StepRecord{ID: run.ID(issue), Issue: issue, Task: "a", Generation: 1,
						Kind: run.Kind, Role: run.Role, Agent: run.Claim, Session: run.Role + "-session",
						StartedAt: &at, EndedAt: new(at.Add(time.Second)), Result: fixture.result, EndCommit: new(tc.mergedHead),
						Repo: new(run.PRRepo), PullRequest: new(run.PRNumber)})
				}
			}
			published := steps
			if tc.queuedEvidence {
				published = nil
				var writes []map[string]any
				for i, step := range steps {
					source.Runs[i].Record.ID = step.ID
					writes = append(writes, map[string]any{"kind": "step_record", "issue": issue, "payload": map[string]any{
						"id": step.ID, "task": step.Task, "generation": step.Generation, "kind": step.Kind,
						"step": step.Step, "role": step.Role, "agent": step.Agent, "result": step.Result,
						"session": step.Session, "started_at": step.StartedAt, "ended_at": step.EndedAt,
						"endCommit": step.EndCommit, "returned_to": step.ReturnedTo,
					}})
				}
				var err error
				source.Outbox, err = json.Marshal(writes)
				if err != nil {
					t.Fatal(err)
				}
			}
			imported, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil,
				func() ([]report.StepRecord, error) { return published, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.waitingForReturn {
				for i, step := range steps {
					attempt := findImportAttempt(imported.Attempts, step.ID)
					if attempt == nil {
						t.Fatalf("lost the old attempt of the %s", step.Role)
					}
					if got, want := attempt.Decision == "pass", i == 0 && tc.joined; got != want {
						t.Errorf("the old %s pass stands = %t, want %t", step.Role, got, want)
					}
				}
				return
			}
			review := findImportAttempt(imported.Attempts, steps[2].ID)
			if review == nil || review.Report == nil || review.Decision != tc.want || review.Report.Session != steps[2].Session {
				t.Fatalf("review = %+v; want original report and decision %s", review, tc.want)
			}
			if tc.want == "pass" {
				for _, step := range steps[:2] {
					attempt := findImportAttempt(imported.Attempts, step.ID)
					if attempt == nil || attempt.Report == nil || attempt.Decision != "pass" || attempt.Report.Session != step.Session {
						t.Errorf("the %s's original pass or reporting session was lost: %+v", step.Role, attempt)
					}
				}
				want := []dispatch.WorkflowInput{{Attempt: steps[1].ID}, {Attempt: steps[0].ID, Attests: true}}
				if !slices.Equal(review.Inputs, want) {
					t.Errorf("review inputs = %v; want %v", review.Inputs, want)
				}
			}
			if tc.stoppedRetro && (findImportAttempt(imported.Attempts, steps[4].ID) != nil ||
				slices.ContainsFunc(imported.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.Role == "retro" })) {
				t.Fatal("the stopped original retrospective was converted into a new duty")
			}
		})
	}
}

func TestImportKeepsExactReportsWhenDispatchProjectsIncompleteFacts(t *testing.T) {
	t.Parallel()
	const issue, head = "LEGION-72", "e322e40000000000000000000000000000000000"
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[{"id":"a","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1}]`),
	}
	for _, tc := range []struct {
		name                                                       string
		plan, partial, conflicting, renamed, owner, wrongOwnerRole bool
	}{
		{name: "the Step projects an older plan document", plan: true},
		{name: "a separate commit write has not reached Dispatch", partial: true},
		{name: "a different known end commit still contradicts the report", conflicting: true},
		{name: "Dispatch holds the repository name from before the confirmed move", renamed: true},
		{name: "the owner publishes the planned role rather than architect", owner: true},
		{name: "an owner report still has to name the planned role", owner: true, wrongOwnerRole: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
			end := at.Add(time.Minute)
			run := store.LegacyTaskRun{Task: "a", Generation: 1, Kind: "step", Place: 1, Starts: 1,
				Role: "implementer", Claim: "builder", State: "ended", StartedAt: &at, EndCommit: head,
				PlanVersion: new(2), PRRepo: "example/current", PRNumber: 1}
			run.Record.ID = run.ID(issue)
			step := report.StepRecord{ID: run.Record.ID, Issue: issue, Task: "a", Generation: 1, Kind: "step",
				Step: 1, Role: run.Role, Agent: run.Claim, Session: "original-session", StartedAt: &at,
				EndedAt: &end, Result: "passed", EndCommit: new(head), Repo: new(run.PRRepo), PullRequest: new(1)}
			source := legacyTaskWorkflow{}
			source.Tasks = []store.LegacyTaskState{{Task: "a", Generation: 1, State: "done"}}
			source.Runs = []store.LegacyTaskRun{run}
			staged := stage
			if tc.owner {
				staged.Tasks = json.RawMessage(`[{"id":"a","role":"implementer","agent":"owner","generation":1,"legacy_task":"a","legacy_place":1}]`)
				source.Runs[0].Role = "architect"
				if tc.wrongOwnerRole {
					step.Role = "reviewer"
				}
			}
			switch {
			case tc.plan:
				step.PlanDocument = &report.StepPlanDocument{Version: 1}
			case tc.partial, tc.conflicting:
				outbox, err := json.Marshal([]map[string]any{{"kind": "step_record", "issue": issue, "payload": map[string]any{
					"id": step.ID, "task": "a", "generation": 1, "kind": "step", "step": 1, "role": run.Role,
					"agent": run.Claim, "session": step.Session, "started_at": at, "ended_at": end, "result": "passed",
					"endCommit": head, "repo": run.PRRepo, "pull_request": run.PRNumber,
				}}})
				if err != nil {
					t.Fatal(err)
				}
				source.Outbox = outbox
				step.EndCommit = nil
				if tc.conflicting {
					step.EndCommit = new("e322e40000000000000000000000000000000001")
				}
			case tc.renamed:
				step.Repo = new("example/previous")
			}
			input, err := convertTaskWorkflowReadingSteps(issue, staged, staged.ID, source, nil,
				func() ([]report.StepRecord, error) { return []report.StepRecord{step}, nil },
				func(from, to string) bool { return tc.renamed && from == "example/previous" && to == "example/current" })
			if err != nil {
				t.Fatal(err)
			}
			got := findImportAttempt(input.Attempts, step.ID)
			if tc.conflicting || tc.wrongOwnerRole {
				if got == nil || got.Report != nil || got.Decision == "pass" {
					t.Fatalf("the contradictory report gained standing: %+v", got)
				}
				return
			}
			if got == nil || got.Report == nil || got.Decision != "pass" || got.Report.Session != step.Session ||
				got.Report.Commit != head || got.PlanVersion == nil || *got.PlanVersion != 2 {
				t.Fatalf("the original accepted report or its version was lost: %+v", got)
			}
		})
	}
}

func TestImportPreservesOnlyStandingLegacyInputResults(t *testing.T) {
	t.Parallel()
	const issue, head = "LEGION-72", "e322e40000000000000000000000000000000000"
	for _, tc := range []struct {
		name, state, wait                 string
		owner, earlier, withoutCommit     bool
		missingAttestation, needsDelivery bool
	}{
		{name: "an owner acceptance keeps its dependency without an attestation record", state: "done", owner: true},
		{name: "an ordinary reviewer still needs the other task's attestation", state: "done", missingAttestation: true},
		{name: "a stopped task keeps its report but cannot serve a dependent", state: "stopped"},
		{name: "a returned task waits for verification to clear", state: "passed", wait: "verifying"},
		{name: "a selected earlier result keeps its current dependent", state: "done", earlier: true},
		{name: "a dependency finished without a commit never needs a synthetic attempt", state: "done", withoutCommit: true},
		{name: "a completed no-commit need does not reopen a finished pass", state: "done", withoutCommit: true, needsDelivery: true},
		{name: "a dependency without a commit cannot satisfy an attestation edge", state: "done", withoutCommit: true, owner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 2}
			a := legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "a", BlockID: "first", Role: "implementer", Merges: new(false)},
				Generation: 2, LegacyTask: "a", Place: 1, Stopped: tc.state == "stopped"}
			if tc.needsDelivery {
				a.Merges = new(true)
			}
			b := legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "b", BlockID: "second", Role: "implementer", Needs: []string{"a"}},
				Generation: 2, LegacyTask: "b", Place: 1}
			role := b.Role
			if tc.owner {
				b.Role, b.Agent, b.Type, b.Attests, role = "acceptance", "owner", "review", []string{"a"}, "architect"
			}
			if tc.missingAttestation {
				b.Role, b.Type, b.Attests, role = "reviewer", "review", []string{"a"}, "reviewer"
			}
			var err error
			stage.Tasks, err = json.Marshal([]legacyTaskDefinition{a, b})
			if err != nil {
				t.Fatal(err)
			}
			source := legacyTaskWorkflow{}
			source.Tasks = []store.LegacyTaskState{
				{Task: "a", BlockID: a.BlockID, Generation: 2, State: tc.state, StepWait: tc.wait, PassedHead: head},
				{Task: "b", BlockID: b.BlockID, Generation: 2, State: "done"},
			}
			at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
			input := store.LegacyTaskRun{Task: "a", BlockID: a.BlockID, Generation: 2, Kind: "step", Place: 1,
				Role: a.Role, Claim: "builder", State: "ended", Starts: 1, StartedAt: &at, EndCommit: head}
			result := store.LegacyTaskRun{Task: "b", BlockID: b.BlockID, Generation: 2, Kind: "step", Place: 1,
				Role: role, Claim: "dependent", State: "ended", Starts: 1, StartedAt: new(at.Add(time.Minute)), EndCommit: head}
			var steps []report.StepRecord
			switch {
			case tc.withoutCommit:
				source.Tasks[0].EndedUnmerged, source.Tasks[0].PassedHead = true, ""
			case tc.earlier:
				older := source.Tasks[0]
				older.Generation = 1
				source.Tasks = append(source.Tasks, older)
				input.Generation, input.PRRepo, input.PRNumber = 1, "example/work", 1
				input.Record.Result, input.Record.Session, input.Record.EndedAt = "passed", "input-session", new(at.Add(time.Second))
				input.Record.Report = "7917c689-caa4-4f2b-bf86-3d6ace8dc7cf"
				source.Runs = append(source.Runs, input)
			default:
				source.Runs = append(source.Runs, input)
				steps = append(steps, report.StepRecord{ID: input.ID(issue), Issue: issue, Task: "a", Generation: 2,
					Kind: "step", Step: 1, Role: a.Role, Agent: input.Claim, Session: "input-session", StartedAt: &at,
					EndedAt: new(at.Add(time.Second)), Result: "passed", EndCommit: new(head)})
			}
			source.Runs = append(source.Runs, result)
			steps = append(steps, report.StepRecord{ID: result.ID(issue), Issue: issue, Task: "b", Generation: 2,
				Kind: "step", Step: 1, Role: b.Role, Agent: result.Claim, Session: "dependent-session", StartedAt: result.StartedAt,
				EndedAt: new(at.Add(2 * time.Minute)), Result: "passed", EndCommit: new(head)})
			imported, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil,
				func() ([]report.StepRecord, error) { return steps, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := findImportAttempt(imported.Attempts, result.ID(issue))
			blocked := tc.state == "stopped" || tc.wait != ""
			if blocked {
				prior := findImportAttempt(imported.Attempts, input.ID(issue))
				if prior == nil || prior.Report == nil || prior.Report.Session != "input-session" || prior.Decision == "pass" || prior.Result {
					t.Errorf("the earlier report was lost or still stands: %+v", prior)
				}
				if got == nil || got.Report == nil || got.Decision == "pass" {
					t.Errorf("the dependent passed on work whose pass no longer stands: %+v", got)
				}
				return
			}
			if tc.missingAttestation || tc.withoutCommit && tc.owner {
				if got == nil || got.Report == nil || got.Decision == "pass" || len(got.Inputs) != 0 {
					t.Errorf("a missing attestation gave the dependent standing: %+v", got)
				}
				return
			}
			var want []dispatch.WorkflowInput
			if tc.withoutCommit {
				if !slices.Contains(imported.CompletedWithoutCommit, "a") || findImportAttempt(imported.Attempts, input.ID(issue)) != nil {
					t.Errorf("the already-finished dependency did not remain complete without an attempt: %+v", imported)
				}
			} else {
				want = []dispatch.WorkflowInput{{Attempt: input.ID(issue), Attests: tc.owner}}
			}
			if got == nil || got.Report == nil || got.Decision != "pass" || !slices.Equal(got.Inputs, want) {
				t.Errorf("the dependent lost its original standing input: got %+v, want %v", got, want)
			}
		})
	}
}

func TestImportRejectsDeliveredResultsWithStaleTransitiveInputsInEitherTaskOrder(t *testing.T) {
	t.Parallel()
	const issue, head = "LEGION-72", "e322e40000000000000000000000000000000000"
	for _, row := range []struct{ dependent, needed string }{
		{dependent: "a", needed: "b"},
		{dependent: "b", needed: "a"},
	} {
		t.Run(row.dependent+" needs "+row.needed, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{
				ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
				Tasks: json.RawMessage(fmt.Sprintf(`[
					{"id":"c","role":"planner","generation":1,"legacy_task":"c","legacy_place":1},
					{"id":%q,"role":"implementer","generation":1,"legacy_task":%q,"legacy_place":1,"needs":["c"]},
					{"id":%q,"role":"implementer","generation":1,"legacy_task":%q,"legacy_place":1,"needs":[%q]}
				]`, row.needed, row.needed, row.dependent, row.dependent, row.needed)),
			}
			source := legacyTaskWorkflow{}
			source.Issue.Repo = "example/work"
			source.Tasks = []store.LegacyTaskState{
				{Task: row.needed, Generation: 1, State: "done"},
				{Task: row.dependent, Generation: 1, State: "done", PassedHead: head, Branch: "delivered-work"},
			}
			source.PullRequests = []legacyPullRequest{{Repo: "example/work", Generation: 1, Number: 1,
				Branch: "delivered-work", HeadSHA: head, State: "merged", MergeSHA: "e322e40000000000000000000000000000000001"}}
			base := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
			var steps []report.StepRecord
			for _, task := range []string{"a", "b"} {
				at := base
				if task == row.dependent {
					at = at.Add(time.Minute)
				}
				run := store.LegacyTaskRun{Task: task, Generation: 1, Kind: "step", Place: 1, Starts: 1,
					Role: "implementer", Claim: task + "-worker", State: "ended", StartedAt: &at, EndCommit: head}
				source.Runs = append(source.Runs, run)
				steps = append(steps, report.StepRecord{ID: run.ID(issue), Issue: issue, Task: task, Generation: 1,
					Kind: "step", Step: 1, Role: run.Role, Agent: run.Claim, Session: task + "-session", StartedAt: &at,
					EndedAt: new(at.Add(time.Second)), Result: "passed", EndCommit: new(head)})
			}
			_, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil,
				func() ([]report.StepRecord, error) { return steps, nil }, nil)
			if !errors.Is(err, store.ErrRetainedTaskInput) {
				t.Errorf("a delivered task with a stale transitive prerequisite was not refused: %v", err)
			}
		})
	}
}

func TestImportKeepsDeliveredDependentsOfMissingResultsInEitherTaskOrder(t *testing.T) {
	t.Parallel()
	const issue, repo = "LEGION-72", "example/work"
	const headA, headB = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1,"merges":true},
			{"id":"b","role":"implementer","generation":1,"legacy_task":"b","legacy_place":1,"merges":true,"needs":["a"]}
		]`)}
	for _, order := range []string{"forward", "reverse"} {
		for _, variant := range []string{"missing prerequisite", "exact prerequisite", "undelivered prerequisite", "undelivered dependent"} {
			t.Run(order+"/"+variant, func(t *testing.T) {
				t.Parallel()
				at := time.Unix(600, 0).UTC()
				a := store.LegacyTaskRun{Task: "a", Generation: 1, Kind: "step", Place: 1, Starts: 1,
					Role: "implementer", Claim: "builder-a", State: "ended", StartedAt: &at, EndCommit: headA}
				b := a
				b.Task, b.Claim, b.StartedAt, b.EndCommit = "b", "builder-b", new(at.Add(time.Minute)), headB
				passed := func(run store.LegacyTaskRun) report.StepRecord {
					return report.StepRecord{ID: run.ID(issue), Issue: issue, Task: run.Task, Generation: run.Generation,
						Kind: run.Kind, Step: run.Place, Role: run.Role, Agent: run.Claim, Session: run.Task + "-writer",
						StartedAt: run.StartedAt, EndedAt: new(run.StartedAt.Add(time.Second)), Result: "passed", EndCommit: new(run.EndCommit)}
				}
				source := legacyTaskWorkflow{
					LegacyTaskSource: store.LegacyTaskSource{
						Runs: []store.LegacyTaskRun{a, b},
						Tasks: []store.LegacyTaskState{
							{Task: "a", Generation: 1, State: "done", PassedHead: headA, Branch: "work-a"},
							{Task: "b", Generation: 1, State: "done", PassedHead: headB, Branch: "work-b"},
						},
					},
					PullRequests: []legacyPullRequest{
						{Repo: repo, Generation: 1, Number: 1, Branch: "work-a", HeadSHA: headA, State: "merged", MergeSHA: "3333333333333333333333333333333333333333"},
						{Repo: repo, Generation: 1, Number: 2, Branch: "work-b", HeadSHA: headB, State: "merged", MergeSHA: "4444444444444444444444444444444444444444"},
					},
				}
				source.Issue.Repo = repo
				steps := []report.StepRecord{passed(b)}
				switch variant {
				case "exact prerequisite":
					steps = append(steps, passed(a))
				case "undelivered prerequisite":
					source.PullRequests[0].State, source.PullRequests[0].MergeSHA = "open", ""
				case "undelivered dependent":
					source.PullRequests[1].State, source.PullRequests[1].MergeSHA = "open", ""
				}
				if order == "reverse" {
					slices.Reverse(source.Runs)
					slices.Reverse(source.Tasks)
					slices.Reverse(source.PullRequests)
				}
				input, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil,
					func() ([]report.StepRecord, error) { return steps, nil }, nil)
				if variant == "undelivered prerequisite" {
					if !errors.Is(err, store.ErrRetainedTaskInput) {
						t.Fatalf("an undelivered prerequisite was excused: %v", err)
					}
					return
				}
				if variant == "undelivered dependent" {
					if !errors.Is(err, store.ErrRetainedTaskInput) || !strings.Contains(err.Error(), `undelivered task b needs historical step a`) {
						t.Fatalf("the import would seal an unfinished dependent behind a historical gap: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				got := findImportAttempt(input.Attempts, b.ID(issue))
				if got == nil || got.Report == nil || got.Report.Session != "b-writer" || got.Report.Commit != headB {
					t.Fatalf("the dependent lost its exact report: %+v", got)
				}
				if variant == "exact prerequisite" {
					if !got.Current || got.Decision != string(report.TaskPass) ||
						!slices.Equal(got.Inputs, []dispatch.WorkflowInput{{Attempt: a.ID(issue)}}) {
						t.Fatalf("the original prerequisite or the dependent no longer stands: %+v", got)
					}
					return
				}
				if got.Current || got.Result || got.Decision != string(report.TaskStale) ||
					!slices.Contains(input.Stopped, "a") || !slices.Contains(input.Stopped, "b") ||
					len(input.CompletedWithoutCommit) != 0 {
					t.Fatalf("gaps must retain history without reviving work or serving a result: %+v", input)
				}
			})
		}
	}
}

func TestImportRefusesARequiredGapBeforeAnUnfinishedStepOfAMergedTask(t *testing.T) {
	t.Parallel()
	const issue, repo = "LEGION-72", "example/work"
	const head, merge = "e322e40000000000000000000000000000000000", "e322e40000000000000000000000000000000001"
	const id = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	stage := store.TaskWorkflowImportStage{ID: id, Generation: 7, Tasks: json.RawMessage(`[
		{"id":"check","legacy_task":"default","role":"tester","generation":7,"legacy_place":3},
		{"id":"accept","legacy_task":"default","role":"acceptance","agent":"owner","generation":7,"legacy_place":5,"needs":["check"]}
	]`)}
	source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{Tasks: []store.LegacyTaskState{
		{Task: "default", Generation: 7, State: "running", RunningKind: "step", Position: 5, Branch: "work", PassedHead: head},
	}}, PullRequests: []legacyPullRequest{{Repo: repo, Generation: 7, Number: 41, Branch: "work", HeadSHA: head, MergeSHA: merge,
		State: "merged", MergedAsOwn: true}}}
	source.Issue.Repo = repo
	_, err := convertTaskWorkflowReadingSteps(issue, stage, id, source, nil, func() ([]report.StepRecord, error) { return nil, nil }, nil)
	if !errors.Is(err, store.ErrRetainedTaskInput) || !strings.Contains(err.Error(), "accept needs historical step check") {
		t.Fatalf("the import sealed a still-owed acceptance behind a missing result: %v", err)
	}
}

func TestImportDoesNotRestartDeliveredStepsWithoutResults(t *testing.T) {
	t.Parallel()
	const issue, repo = "LEGION-72", "example/work"
	const head, mergedHead, merge = "e322e40000000000000000000000000000000000", "e322e40000000000000000000000000000000001", "e322e40000000000000000000000000000000002"
	for _, tc := range []struct {
		name, task, role, agent          string
		generation                       int64
		place                            int
		stopped, pending, advanced, open bool
	}{
		{name: "stopped acceptance of the delivered default", task: "default", role: "acceptance", agent: "owner", generation: 7, place: 4, stopped: true},
		{name: "queued stop cannot become a pass from a completed phase row", task: "default", role: "acceptance", agent: "owner", generation: 7, place: 4, stopped: true, pending: true},
		{name: "older authored task has no acceptance record", task: "t1", role: "acceptance", agent: "owner", generation: 2, place: 4},
		{name: "older default has no tester record", task: "default", role: "tester", generation: 2, place: 3},
		{name: "older default missing reviewer after own merge advanced", task: "default", role: "reviewer", generation: 3, place: 4, advanced: true},
		{name: "an open merge does not suppress the acceptance requirement", task: "default", role: "acceptance", agent: "owner", generation: 3, place: 5, stopped: true, open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{
				ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: tc.generation,
				Tasks: json.RawMessage(fmt.Sprintf(`[{"id":"check","legacy_task":%q,"role":%q,"agent":%q,"generation":%d,"legacy_place":%d}]`,
					tc.task, tc.role, tc.agent, tc.generation, tc.place)),
			}
			pull := legacyPullRequest{Repo: repo, Number: 1, Branch: "work", HeadSHA: head, State: "merged", MergeSHA: merge, Generation: tc.generation}
			if tc.advanced {
				if err := json.Unmarshal([]byte(`{"merged_as_own":true}`), &pull); err != nil {
					t.Fatal(err)
				}
				pull.HeadSHA = mergedHead
			}
			if tc.open {
				pull.State, pull.MergeSHA = "open", ""
			}
			source := legacyTaskWorkflow{PullRequests: []legacyPullRequest{pull}}
			source.Issue.Repo = repo
			source.Tasks = []store.LegacyTaskState{{Task: tc.task, Generation: tc.generation, State: "done", PassedHead: head, Branch: "work"}}
			if tc.open {
				source.Tasks[0].State, source.Tasks[0].RunningKind = "running", "merge"
			}
			var steps []report.StepRecord
			var runID string
			if tc.stopped {
				at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
				run := store.LegacyTaskRun{
					Generation: tc.generation, Task: tc.task, Kind: "step", Place: tc.place, Starts: 1,
					Claim: "owner-claim", Role: "architect", State: "ended", StartedAt: &at, EndCommit: head,
				}
				runID = run.ID(issue)
				run.Record.ID = runID
				source.Runs = []store.LegacyTaskRun{run}
				steps = []report.StepRecord{{
					ID: runID, Issue: issue, Task: tc.task, Generation: tc.generation, Kind: "step",
					Step: tc.place, Role: "acceptance", Agent: run.Claim, Session: "stopped-owner",
					StartedAt: &at, EndedAt: new(at.Add(time.Second)), Result: "stopped", EndCommit: new(head),
				}}
				if tc.pending {
					source.Phases = []store.LegacyTaskPhaseReport{{Task: run.Task, Place: run.Place, Role: run.Role,
						Claim: run.Claim, Session: steps[0].Session, Commit: head, CompletedAt: steps[0].EndedAt}}
					outbox, err := json.Marshal([]map[string]any{{"kind": "step_record", "issue": issue, "payload": map[string]any{
						"id": runID, "task": run.Task, "generation": run.Generation, "kind": run.Kind,
						"step": run.Place, "role": steps[0].Role, "agent": run.Claim, "session": steps[0].Session,
						"started_at": at, "ended_at": steps[0].EndedAt, "result": "stopped", "endCommit": head,
					}}})
					if err != nil {
						t.Fatal(err)
					}
					source.Outbox, steps = outbox, nil
				}
			}
			var gaps []string
			source.importResultGap = func(task string, place int, role, run, reason string) {
				gaps = append(gaps, fmt.Sprintf("%s.%d %s %s %s", task, place, role, run, reason))
			}
			read := func() ([]report.StepRecord, error) { return steps, nil }
			got, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil, read, nil)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(got.Stopped, "check") == tc.open {
				t.Fatalf("the gap must prevent starts only after delivery: stopped tasks %v", got.Stopped)
			}
			if gotAttempt := findImportAttempt(got.Attempts, runID); runID != "" &&
				(gotAttempt == nil || gotAttempt.Report != nil || gotAttempt.Decision != "" ||
					!tc.open && gotAttempt.Current || len(gotAttempt.Launches) != 0) {
				t.Fatalf("the stopped attempt gained custody, a start or a result: %+v", gotAttempt)
			}
			if len(got.Plan.Tasks) != 1 || len(got.CompletedWithoutCommit) != 0 {
				t.Fatalf("the missing phase granted work or a completed input: %+v", got)
			}
			if !tc.open {
				reason := "no-exact-terminal-report"
				if tc.stopped {
					reason = "stopped-step"
				}
				want := fmt.Sprintf("%s.%d %s %s %s", tc.task, tc.place, tc.role, runID, reason)
				if !slices.Equal(gaps, []string{want}) {
					t.Fatalf("the delivered evidence gap was not exposed once: got %v, want %q", gaps, want)
				}
			}
			replayed, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil, read, nil)
			first, firstErr := json.Marshal(got)
			second, secondErr := json.Marshal(replayed)
			if err != nil || firstErr != nil || secondErr != nil || !slices.Equal(first, second) {
				t.Fatalf("rebuilding the import changed its payload: %v, %v, %v", err, firstErr, secondErr)
			}
		})
	}
}

func TestImportKeepsOnlyAnAcceptedUnchangedResultBeforeAStop(t *testing.T) {
	t.Parallel()
	const issue, repo = "LEGION-74", "example/work"
	const head, changed = "e322e40000000000000000000000000000000000", "e322e40000000000000000000000000000000001"
	const handoff = "cd7e6d35-1dcb-445d-be79-92ab71953de7"
	stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a","block_id":"original-block","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1,"merges":true},
			{"id":"check","role":"tester","generation":1,"legacy_task":"a","legacy_place":2,"attests":["a"]}
		]`)}
	for _, name := range []string{"accepted earlier", "only submitted", "moved pull", "other work block"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := time.Unix(600, 0).UTC()
			built, checked, stopped := at.Add(time.Second), at.Add(2*time.Second), at.Add(3*time.Second)
			work := store.LegacyTaskRun{Task: "a", BlockID: "original-block", Generation: 1, Kind: "step", Place: 1,
				Role: "implementer", Claim: "original-implementer", Starts: 1, State: "ended", StartedAt: &at,
				EndCommit: head, PRRepo: repo, PRNumber: 41}
			check := store.LegacyTaskRun{Task: "a", BlockID: work.BlockID, Generation: 1, Kind: "step", Place: 2,
				Role: "tester", Claim: "original-tester", Starts: 1, State: "ended", StartedAt: &checked, EndCommit: head}
			oldTask := store.LegacyTaskState{Task: "a", BlockID: work.BlockID, Generation: 1, State: "stopped",
				Position: 2, RunningKind: "step", Branch: "work-a", PassedHead: head}
			pull := legacyPullRequest{Repo: repo, Number: 41, Generation: 1, Branch: oldTask.Branch, HeadSHA: head, State: "open"}
			steps := []report.StepRecord{
				{ID: work.ID(issue), Issue: issue, Task: "a", Generation: 1, Kind: "step", Step: 1,
					Role: work.Role, Agent: work.Claim, Session: "original-writer", StartedAt: &at, EndedAt: &built,
					Result: "passed", EndCommit: new(head), Report: new(handoff), Repo: new(repo), PullRequest: new(41)},
				{ID: check.ID(issue), Issue: issue, Task: "a", Generation: 1, Kind: "step", Step: 2,
					Role: check.Role, Agent: check.Claim, Session: "stopped-tester", StartedAt: &checked, EndedAt: &stopped,
					Result: "stopped", EndCommit: new(head)},
			}
			switch name {
			case "only submitted":
				steps[0].Result, steps[0].EndedAt = "", nil
			case "moved pull":
				pull.HeadSHA = changed
			case "other work block":
				oldTask.BlockID = "replacement-block"
			}
			source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{
				Runs: []store.LegacyTaskRun{work, check}, Tasks: []store.LegacyTaskState{oldTask},
			}, PullRequests: []legacyPullRequest{pull}}
			source.Issue.Repo = repo
			imported, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil,
				func() ([]report.StepRecord, error) { return steps, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			producer := findImportAttempt(imported.Attempts, work.ID(issue))
			if name == "accepted earlier" {
				if producer == nil || producer.Decision != "pass" || producer.Report == nil ||
					producer.Report.HandoffID != handoff || producer.Report.Commit != head {
					t.Fatalf("the stop lost the accepted result that reopening must retain: %+v", producer)
				}
			} else if producer != nil && (producer.Result || producer.Decision == "pass") {
				t.Fatalf("the stop granted credit for changed or unaccepted work: %+v", producer)
			}
			if !slices.Contains(imported.Stopped, "a") || !slices.Contains(imported.Stopped, "check") {
				t.Fatalf("the import reopened the stopped work: %v", imported.Stopped)
			}
			if tester := findImportAttempt(imported.Attempts, check.ID(issue)); tester == nil || tester.Report != nil ||
				tester.Decision != "" || tester.Result || len(tester.Launches) != 0 {
				t.Fatalf("the stopped tester gained a launch or result: %+v", tester)
			}
		})
	}
}

func TestImportKeepsExactUnmergedHandoffWithoutGivingItAPass(t *testing.T) {
	t.Parallel()
	const issue, head = "LEGION-73", "d522e40000000000000000000000000000000000"
	const handoff, session = "cd7e6d35-1dcb-445d-be79-92ab71953de7", "original-writer"
	for _, evidence := range []string{"exact", "exact with pending duties", "exact retained claim", "exact published handoff", "invalid ID",
		"wrong session", "two launch numbers", "two phase rows", "running", "earlier generation"} {
		t.Run(evidence, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 2,
				Tasks: json.RawMessage(`[{"id":"default","role":"implementer","generation":2,"legacy_task":"default","legacy_place":1}]`)}
			at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
			run := store.LegacyTaskRun{Task: "default", Generation: 2, Kind: "step", Place: 1, Starts: 2, Entry: 2,
				Role: "implementer", Claim: "writer-claim", State: "ended", StartedAt: &at, EndCommit: head}
			run.Record.Session, run.Record.Report = session, handoff
			switch evidence {
			case "invalid ID":
				run.Record.Report = "not-a-handoff"
			case "running":
				run.State = "open"
			case "earlier generation":
				run.Generation = 1
			}
			row := store.LegacyTaskPhaseReport{
				Task: run.Task, Place: run.Place, Entry: run.Entry, Role: run.Role, Claim: run.Claim,
				Session: session, Commit: head, Handoff: handoff, Version: 1,
				Summary: "Work ready to archive", Body: "The unmerged implementation remains on its branch.",
				CompletedAt: new(at.Add(time.Second)),
			}
			source := legacyTaskWorkflow{}
			source.Tasks = []store.LegacyTaskState{{Task: "default", Generation: 2, State: "running", RunningKind: "merge"}}
			source.Runs, source.Phases = []store.LegacyTaskRun{run}, []store.LegacyTaskPhaseReport{row}
			withDuties := evidence == "exact with pending duties"
			if withDuties {
				entered := at.Add(2 * time.Second)
				source.Runs = append(source.Runs,
					store.LegacyTaskRun{Task: "default", Generation: 2, Kind: "merge", Role: "merger",
						State: "open", StartedAt: &entered, Entry: 3, Starts: 1, PRRepo: "acme/widgets", PRNumber: 42},
					store.LegacyTaskRun{Task: "default", Generation: 2, Kind: "retro", Role: "retro",
						State: "open", StartedAt: &entered, Entry: 3, Starts: 1})
			}
			bindings := []store.LegacyTaskBinding{{ID: "a583dc74-5650-4b9d-8dbf-ac33a64464d3",
				Run: run.ID(issue), Claim: run.Claim, Number: 2, Session: session, Given: true, Retired: true}}
			if evidence == "wrong session" {
				bindings[0].Session = "replacement-writer"
			}
			if evidence == "two launch numbers" {
				another := bindings[0]
				another.ID, another.Number = "293c42ec-4209-42ec-99a3-0ff89998df50", 3
				bindings = append(bindings, another)
			}
			if evidence == "two phase rows" {
				source.Phases = append(source.Phases, row)
			}
			var published []report.StepRecord
			if evidence == "exact retained claim" {
				bindings = nil
				source.Claims = []store.LegacyTaskClaim{{Token: run.Claim, Session: session, Generation: 2,
					ServingGeneration: run.Generation, ServedEntry: run.Entry}}
			}
			if evidence == "exact published handoff" {
				source.Runs[0].Record.Report, source.Runs[0].Record.Session = "", ""
				source.Phases = nil
				published = []report.StepRecord{{ID: run.ID(issue), Issue: issue, Task: run.Task, Generation: run.Generation,
					Kind: run.Kind, Step: run.Place, Role: run.Role, Agent: run.Claim, Session: session,
					StartedAt: &at, Report: new(handoff), EndCommit: new(head)}}
			}
			got, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, bindings,
				func() ([]report.StepRecord, error) { return published, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			attempt := findImportAttempt(got.Attempts, run.ID(issue))
			if evidence != "exact" && !withDuties && evidence != "exact retained claim" && evidence != "exact published handoff" {
				if attempt != nil && (attempt.Report != nil || attempt.Decision != "" || attempt.Result) {
					t.Fatalf("an ambiguous or unauthorized handoff gained standing: %+v", attempt)
				}
				return
			}
			if attempt == nil || attempt.Report == nil || !attempt.Current || attempt.Result || attempt.Decision != "waiting" ||
				attempt.Report.Status != report.Applied || attempt.Report.Verdict != "" || attempt.Report.PullRequest != nil ||
				attempt.Report.HandoffID != handoff || attempt.Report.Session != session ||
				attempt.Report.Commit != head || attempt.Report.Launch != 2 {
				t.Fatalf("the original handoff or its neutral decision changed: %+v", attempt)
			}
			if len(attempt.Launches) != 1 || !attempt.Launches[0].Retired {
				t.Fatalf("the handoff changed its original launch: %+v", attempt.Launches)
			}
			if !withDuties {
				if len(got.Plan.Tasks) != 1 {
					t.Fatalf("the unmerged handoff created work: %+v", got.Plan.Tasks)
				}
				return
			}
			for _, pending := range source.Runs[1:] {
				saved := findImportAttempt(got.Attempts, pending.ID(issue))
				if saved == nil || !saved.Current || saved.Result || saved.Report != nil || len(saved.Launches) != 0 || saved.LegacyTask != "default" ||
					saved.TeamRun != attempt.TeamRun {
					t.Fatalf("the pending %s was lost or given a launch or result: %+v", pending.Role, saved)
				}
				i := slices.IndexFunc(got.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.ID == saved.Task })
				if i < 0 || got.Plan.Tasks[i].Role != pending.Role ||
					got.Plan.Tasks[i].Repository != pending.PRRepo || got.Plan.Tasks[i].PullRequest != pending.PRNumber {
					t.Fatalf("the pending %s changed its task or pull: %s", pending.Role, saved.Task)
				}
			}
		})
	}
}

func TestImportKeepsTheRecordedBindingOfAnUnmergedLegacyResult(t *testing.T) {
	t.Parallel()
	const issue, head = "LEGION-73", "d522e40000000000000000000000000000000000"
	const session, handoff = "original-writer", "cd7e6d35-1dcb-445d-be79-92ab71953de7"
	stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[{"id":"default","role":"implementer","generation":1,"legacy_task":"default","legacy_place":1}]`)}
	at := time.Unix(600, 0).UTC()
	run := store.LegacyTaskRun{Task: "default", Generation: 1, Kind: "step", Place: 1, Starts: 5, Entry: 3,
		Role: "implementer", Claim: "writer-claim", State: "ended", StartedAt: &at, EndCommit: head}
	id := run.ID(issue)
	step := report.StepRecord{ID: id, Issue: issue, Task: run.Task, Generation: 1, Kind: run.Kind, Step: run.Place,
		Role: run.Role, Agent: run.Claim, Session: session, StartedAt: &at, EndedAt: new(at.Add(time.Second)),
		Result: "passed", EndCommit: new(head), Report: new(handoff)}
	for _, name := range []string{"with a given binding", "without a given binding"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			worker := store.LegacyTaskClaim{Token: run.Claim, Session: session, Generation: 2, Role: run.Role,
				ServingGeneration: run.Generation, ServedEntry: run.Entry}
			var bindings []store.LegacyTaskBinding
			const bindingID = "a583dc74-5650-4b9d-8dbf-ac33a64464d3"
			if name == "with a given binding" {
				bindings = []store.LegacyTaskBinding{{Run: id, Claim: run.Claim, Session: session,
					Number: 7, ID: bindingID, Given: true, Retired: true}}
			}
			source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{
				Runs: []store.LegacyTaskRun{run}, Claims: []store.LegacyTaskClaim{worker},
				Tasks: []store.LegacyTaskState{{Task: run.Task, Generation: run.Generation, State: "running", RunningKind: "merge"}},
			}}
			input, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, bindings,
				func() ([]report.StepRecord, error) { return []report.StepRecord{step}, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := findImportAttempt(input.Attempts, id)
			if got == nil || got.Report == nil || got.Report.Session != session || got.Report.HandoffID != handoff ||
				got.Report.Commit != head || got.Report.PullRequest != nil ||
				len(got.Launches) != 1 || got.Launches[0].Number != got.Report.Launch || !got.Launches[0].Retired {
				t.Fatalf("the original result did not keep its own launch and unmerged report: %+v", got)
			}
			if len(bindings) != 0 && (got.Report.Launch != bindings[0].Number || got.Launches[0].BindingID != bindingID) {
				t.Fatalf("the exact old binding was replaced: %+v", got.Launches)
			}
		})
	}
}

func TestImportKeepsTheQueuedCompletionOfTheDefaultPlanner(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-74"
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	for _, role := range []string{"planner", "implementer"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
				Tasks: json.RawMessage(fmt.Sprintf(`[{"id":"default","role":%q,"generation":1,"legacy_task":"default","legacy_place":1}]`, role))}
			run := store.LegacyTaskRun{Task: "default", Generation: 1, Kind: "step", Place: 1, Starts: 1,
				Role: role, Claim: "worker", State: "ended", StartedAt: &at}
			run.Record.ID = run.ID(issue)
			outbox, err := json.Marshal([]map[string]any{{"kind": "step_record", "issue": issue, "payload": map[string]any{
				"id": run.Record.ID, "task": run.Task, "generation": 1, "kind": "step", "step": 1, "role": role,
				"agent": run.Claim, "session": "original-session", "started_at": at, "ended_at": at.Add(time.Second), "result": "passed",
			}}})
			if err != nil {
				t.Fatal(err)
			}
			source := legacyTaskWorkflow{}
			source.Tasks = []store.LegacyTaskState{{Task: "default", Generation: 1, State: "passed"}}
			source.Runs, source.Outbox = []store.LegacyTaskRun{run}, outbox
			input, err := convertTaskWorkflowReadingSteps(issue, stage, stage.ID, source, nil,
				func() ([]report.StepRecord, error) { return nil, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := findImportAttempt(input.Attempts, run.Record.ID)
			if got == nil {
				t.Fatal("the original attempt was lost")
			}
			if role == "planner" {
				if got.Report == nil || got.Report.Session != "original-session" || got.Report.Commit != "" || got.Decision != "pass" {
					t.Fatalf("lost the exact commit-free planner completion: %+v", got)
				}
			} else if got.Decision == "pass" || got.Report != nil {
				t.Fatalf("reported commit-free implementation as a pass: %+v", got)
			}
		})
	}
}
