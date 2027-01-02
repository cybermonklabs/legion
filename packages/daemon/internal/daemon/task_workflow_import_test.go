package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func convertTaskWorkflow(issue string, stage store.TaskWorkflowImportStage, team string, source legacyTaskWorkflow, bindings []store.LegacyTaskBinding) (dispatch.TaskWorkflowImport, error) {
	return convertTaskWorkflowReadingSteps(issue, stage, team, source, bindings, nil, nil)
}

func TestTaskWorkflowImportCarriesCompletionWithoutAnEarlierRun(t *testing.T) {
	t.Parallel()
	const id = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	stage := store.TaskWorkflowImportStage{
		ID: id, Generation: 2,
		Tasks: json.RawMessage(`[
			{"id":"a","role":"implementer","generation":2,"legacy_task":"a","legacy_place":1},
			{"id":"x","role":"implementer","generation":2,"legacy_task":"x","legacy_place":1,"needs":["a"]}
		]`),
	}
	var source legacyTaskWorkflow
	if err := json.Unmarshal([]byte(`{
		"tasks":[
			{"task":"a","generation":2,"state":"done","ended_unmerged":true,"passed_head":""},
			{"task":"x","generation":2,"state":"waiting","ended_unmerged":false,"passed_head":""}
		],
		"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"closed",
			"role":"implementer","record":{"id":"1816ef6e-6fec-404e-a875-0676e003dfb2"}}]
	}`), &source); err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow("LEGION-209", stage, id, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Attempts) != 0 || imported.Plan == nil || len(imported.Plan.Tasks) != 2 ||
		!slices.Equal(imported.Plan.Tasks[1].Needs, []string{"a"}) {
		t.Fatalf("expected the carried dependency without an earlier attempt, got %+v", imported)
	}
	payload, err := json.Marshal(imported)
	if err != nil {
		t.Fatal(err)
	}
	var outcome struct {
		Completed []string `json:"completed_without_commit"`
	}
	if err := json.Unmarshal(payload, &outcome); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(outcome.Completed, []string{"a"}) {
		t.Fatalf("completed without a commit = %v, want just a", outcome.Completed)
	}
}

func TestTaskWorkflowImportCarriesAnEarlierMergeOnceAndItsDeliveryAsDone(t *testing.T) {
	t.Parallel()
	const (
		issue = "LEGION-209"
		run   = "5b0f2c4e-8f53-4c39-9a51-2d1c0f6f7d11"
	)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[{"id":"a","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1}]`),
	}
	for _, tc := range []struct {
		name, task, state, result string
		delivered                 bool
	}{
		{name: "a merge whose merger has not reported", task: "running", state: "open"},
		{name: "a merge the merger delivered", task: "done", state: "closed", result: "passed", delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":%q}],
				"runs":[{"task":"a","kind":"merge","place":0,"starts":1,"generation":1,"run":%q,"role":"merger",
					"pr_repo":"acme/widgets","pr_number":44,"record":{"id":%q,"result":%q,"session":"ses-merger"}}]
			}`, tc.task, tc.state, run, tc.result)), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
			if err != nil {
				t.Fatal(err)
			}
			again, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
			if err != nil {
				t.Fatal(err)
			}
			first, err := json.Marshal(imported)
			if err != nil {
				t.Fatal(err)
			}
			second, err := json.Marshal(again)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(first, second) {
				t.Fatalf("a second conversion of the same stage changed the import:\n%s\n%s", first, second)
			}
			var mergers []dispatch.TaskImportPlanTask
			if imported.Plan != nil {
				for _, task := range imported.Plan.Tasks {
					if task.Role == "merger" {
						mergers = append(mergers, task)
					}
				}
			}
			if len(mergers) != 1 || !strings.HasPrefix(mergers[0].ID, "converted-") {
				t.Fatalf("the earlier merge became the merger tasks %+v, want one converted merger task", mergers)
			}
			merger := mergers[0]
			var onMerger []dispatch.TaskImportAttempt
			for _, attempt := range imported.Attempts {
				if attempt.Task == merger.ID {
					onMerger = append(onMerger, attempt)
				}
			}
			if len(onMerger) != 1 || onMerger[0].ID != run || !onMerger[0].Current {
				t.Fatalf("the merger task %s holds the attempts %+v, want the earlier run %s alone as its current attempt", merger.ID, onMerger, run)
			}
			attempt := onMerger[0]
			if !tc.delivered {
				if attempt.Report != nil || attempt.Decision != "" || merger.Repository != "acme/widgets" || merger.PullRequest != 44 {
					t.Fatalf("the pending merge converted to task %+v with attempt %+v, want it still owed on acme/widgets#44 with no result", merger, attempt)
				}
				return
			}
			if attempt.Report == nil || attempt.Decision != "pass" || attempt.Report.PullRequest == nil ||
				attempt.Report.PullRequest.Repository != "acme/widgets" || attempt.Report.PullRequest.Number != 44 {
				t.Fatalf("the delivered merge converted to attempt %+v, want its passed delivery of acme/widgets#44 carried as the result", attempt)
			}
		})
	}
}

func TestTaskWorkflowImportKeepsEarlierWorkAsHistory(t *testing.T) {
	t.Parallel()
	const (
		issue  = "LEGION-209"
		older  = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		later  = "a52e5abc-fc81-470e-9db1-08c40dcd451d"
		report = "7917c689-caa4-4f2b-bf86-3d6ace8dc7cf"
		head   = "e322e40000000000000000000000000000000000"
	)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 4,
		Tasks: json.RawMessage(`[{"id":"default","role":"planner","generation":4,"legacy_task":"default","legacy_place":1}]`),
	}
	for _, tc := range []struct {
		name, passedHead, earlierBlock string
		retained, selected             bool
	}{
		{name: "exact earlier report", passedHead: head, retained: true, selected: true},
		{name: "different recorded head", passedHead: "ea11ed0000000000000000000000000000000000", retained: true},
		{name: "a different block using the same name", passedHead: head, earlierBlock: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"default","generation":3,"state":"done","passed_head":%q}],
				"runs":[
					{"task":"default","block_id":%q,"kind":"step","place":1,"starts":1,"generation":3,"run":"closed","role":"implementer",
					 "end_commit":%q,"pr_repo":"acme/widgets","pr_number":42,
					 "record":{"id":%q,"result":"passed","report":%q,"session":"old-worker","endCommit":%q}},
					{"task":"default","kind":"step","place":1,"starts":1,"generation":4,"run":"open","role":"planner","record":{"id":%q}}
				]
			}`, tc.passedHead, tc.earlierBlock, head, older, report, head, later)), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
			if err != nil {
				t.Fatal(err)
			}
			current := findImportAttempt(imported.Attempts, later)
			if current == nil || !current.Current || current.Result || current.Role != "planner" ||
				current.Previous != "" || current.Report != nil || len(current.Inputs) != 0 {
				t.Fatalf("the later planner gained earlier work or lost its original attempt: %+v", current)
			}
			history := findImportAttempt(imported.Attempts, older)
			if !tc.retained {
				if history != nil {
					t.Fatalf("an unrelated earlier report was kept: %+v", history)
				}
				return
			}
			if history == nil || history.Current || history.Result != tc.selected || history.Role != "implementer" || len(history.Inputs) != 0 ||
				history.Report == nil || history.Report.Run != older || history.Report.HandoffID != report || history.Report.Commit != head ||
				history.Report.Session != "old-worker" || history.Report.Launch != 1 || history.Report.PullRequest == nil ||
				history.Report.PullRequest.Repository != "acme/widgets" || history.Report.PullRequest.Number != 42 ||
				len(history.Launches) != 1 || !history.Launches[0].Retired ||
				history.Launches[0].Number != 1 || history.Launches[0].Session != "old-worker" {
				t.Fatalf("the original work did not survive as a retired report: %+v", history)
			}
		})
	}
}

func TestTaskWorkflowImportKeepsCompletedPlannerHandoff(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-209"
		id      = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		runID   = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		olderID = "a52e5abc-fc81-470e-9db1-08c40dcd451d"
		binding = "b9e7392a-2425-44a6-b64a-172f8e2ad45d"
		handoff = "7917c689-caa4-4f2b-bf86-3d6ace8dc7cf"
		worker  = "legion-legion-legion-209-planner"
		session = "original-planner-session"
		body    = `{"schemaVersion":1,"phase":"plan","issue":"LEGION-209","summary":"original plan"}`
	)
	stage := store.TaskWorkflowImportStage{ID: id, Generation: 2, Tasks: json.RawMessage(`[
		{"id":"planning","role":"planner","type":"planning","generation":2,"legacy_task":"default","legacy_place":1,"merges":false},
		{"id":"default","role":"implementer","type":"implementation","generation":2,"legacy_task":"default","legacy_place":2,"needs":["planning"]}
	]`)}
	earlierRun := func(s *legacyTaskWorkflow) {
		earlier := s.Runs[0]
		earlier.Starts, earlier.Entry, earlier.Record.ID = 1, 1, olderID
		s.Runs[0].Starts, s.Runs[0].Entry = 2, 2
		s.Runs = append([]store.LegacyTaskRun{earlier}, s.Runs...)
	}
	defaultOnEntry := func(s *legacyTaskWorkflow) {
		s.Runs[0].PlanVersion = new(0)
	}
	for _, row := range []struct {
		name   string
		change func(*legacyTaskWorkflow)
		bound  string
		launch uint64
	}{
		{name: "released writer without an entry or binding", launch: 1},
		{name: "default at start, owner selected during the planner run", change: defaultOnEntry, launch: 1},
		{name: "default missing at start", change: func(s *legacyTaskWorkflow) {
			defaultOnEntry(s)
			s.PlanVersions = s.PlanVersions[1:]
		}},
		{name: "owner was already selected at start", change: func(s *legacyTaskWorkflow) {
			defaultOnEntry(s)
			s.PlanVersions[1].GivenAt = s.Runs[0].StartedAt.Add(-time.Millisecond)
		}},
		{name: "owner selected after handoff", change: func(s *legacyTaskWorkflow) {
			defaultOnEntry(s)
			s.PlanVersions[1].GivenAt = s.Phases[0].CompletedAt.Add(time.Millisecond)
		}},
		{name: "another owner selection during the same run", change: func(s *legacyTaskWorkflow) {
			defaultOnEntry(s)
			other := s.PlanVersions[1]
			other.Version = 1
			s.PlanVersions = append(s.PlanVersions[:1], other, s.PlanVersions[1])
		}},
		{name: "exact entry and binding after an earlier run", change: func(s *legacyTaskWorkflow) {
			earlierRun(s)
			s.Phases[0].Entry = 2
		}, bound: session, launch: 3},
		{name: "zero entry after an earlier run", change: earlierRun},
		{name: "explicit entry names the earlier run", change: func(s *legacyTaskWorkflow) {
			earlierRun(s)
			s.Phases[0].Entry = 1
		}},
		{name: "later run supersedes the ended one", change: func(s *legacyTaskWorkflow) {
			later := s.Runs[0]
			later.Starts, later.Entry, later.Record.ID, later.State = 2, 2, olderID, "open"
			s.Phases[0].Entry = 1
			s.Runs = append(s.Runs, later)
		}},
		{name: "no handoff", change: func(s *legacyTaskWorkflow) { s.Phases = nil }},
		{name: "open run", change: func(s *legacyTaskWorkflow) { s.Runs[0].State = "open" }},
		{name: "gone run", change: func(s *legacyTaskWorkflow) { s.Runs[0].State = "gone" }},
		{name: "wrong task", change: func(s *legacyTaskWorkflow) { s.Phases[0].Task = "other" }},
		{name: "wrong place", change: func(s *legacyTaskWorkflow) { s.Phases[0].Place = 2 }},
		{name: "wrong role", change: func(s *legacyTaskWorkflow) { s.Phases[0].Role = "tester" }},
		{name: "wrong claim", change: func(s *legacyTaskWorkflow) { s.Phases[0].Claim = "another-planner" }},
		{name: "earlier plan version", change: func(s *legacyTaskWorkflow) { s.Runs[0].PlanVersion = new(1) }},
		{name: "stale completion", change: func(s *legacyTaskWorkflow) { s.Phases[0].CompletedAt = new(s.Runs[0].StartedAt.Add(-1)) }},
		{name: "invalid handoff identity", change: func(s *legacyTaskWorkflow) { s.Phases[0].Handoff = "missing" }},
		{name: "invalid handoff version", change: func(s *legacyTaskWorkflow) { s.Phases[0].Version = 0 }},
		{name: "missing handoff session", change: func(s *legacyTaskWorkflow) { s.Phases[0].Session = "" }},
		{name: "invalid handoff body", change: func(s *legacyTaskWorkflow) { s.Phases[0].Body = "not a handoff" }},
		{name: "another bound session", bound: "different-session"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"plan_versions":[
					{"generation":2,"source":"default","version":0,"given_at":"2025-12-31T23:59:59Z"},
					{"generation":2,"source":"owner","version":2,"given_at":"2026-01-01T00:00:00.500Z","artifact_id":"dc71e194-aeb3-45ee-991c-29a9859e8cc2"}],
				"runs":[{"task":"default","kind":"step","place":1,"role":"planner","starts":1,"entry":1,"generation":2,
					"run":"ended","claim":%q,"plan_version":2,"started_at":"2026-01-01T00:00:00Z","record":{"id":%q,"type":"planning"}}],
				"phases":[{"step_task":"default","step_place":1,"role":"planner","claim":%q,"entry":0,
					"handoff_record":%q,"handoff_version":1,"handoff_report":%q,"handoff_session":%q,
					"summary":"planned","completed_at":"2026-01-01T00:00:01Z"}]
			}`, worker, runID, worker, handoff, body, session)), &source); err != nil {
				t.Fatal(err)
			}
			if row.change != nil {
				row.change(&source)
			}
			var bindings []store.LegacyTaskBinding
			if row.bound != "" {
				bindings = []store.LegacyTaskBinding{{Run: runID, Number: 3, Claim: worker, Session: row.bound, ID: binding, Given: true}}
			}
			imported, err := convertTaskWorkflow(issue, stage, id, source, bindings)
			if err != nil {
				t.Fatal(err)
			}
			attempt := findImportAttempt(imported.Attempts, runID)
			if attempt == nil {
				t.Fatalf("the original planner attempt %s is missing", runID)
			}
			for _, other := range imported.Attempts {
				if (other.ID != runID || row.launch == 0) && (other.Report != nil || other.Decision != "") {
					t.Fatalf("an unproven attempt gained a result: %+v", other)
				}
			}
			if row.launch == 0 {
				return
			}
			r := attempt.Report
			if !attempt.Current || attempt.Task != "planning" || attempt.Decision != "pass" ||
				r == nil || !r.ForLaunch(issue, runID, row.launch, session) || r.Status != report.Applied ||
				r.HandoffID != handoff || r.HandoffVersion != 1 ||
				!r.Facts.SameAs(report.Facts{Summary: "planned", Body: body}) {
				t.Fatalf("the original planner did not retain its non-commit completion: attempt %+v, report %+v", attempt, r)
			}
			if len(attempt.Launches) != 1 || attempt.Launches[0].Number != row.launch || attempt.Launches[0].Session != session ||
				!attempt.Launches[0].Retired || row.bound != "" && attempt.Launches[0].BindingID != binding ||
				len(source.processes(issue, imported)) != 0 {
				t.Fatalf("the completed planner gained live launch authority or lost its launch identity: %+v", attempt.Launches)
			}
			if imported.Plan == nil || len(imported.Plan.Tasks) != 2 || !slices.Equal(imported.Plan.Tasks[1].Needs, []string{"planning"}) {
				t.Fatalf("the native implementer lost its dependency on the planner: %+v", imported.Plan)
			}
		})
	}
}

func TestTaskWorkflowImportKeepsOnlyTheRecordedOwnerAloneAssignment(t *testing.T) {
	t.Parallel()
	const id = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	stage := store.TaskWorkflowImportStage{
		ID: id, Generation: 2, Tasks: json.RawMessage(`[
			{"id":"implementer","role":"implementer","agent":"owner","generation":2,"legacy_task":"default","legacy_place":1},
			{"id":"acceptance","role":"acceptance","agent":"owner","generation":2,"legacy_task":"default","legacy_place":2}
		]`),
	}
	for _, tc := range []struct {
		name, assignments, group string
	}{
		{"recorded for this issue", `[{"plan":"owner-alone","unit":"issue","carried":false}]`, "owner-alone"},
		{"missing assignment", `[]`, ""},
		{"legacy row missing the unit", `[{"plan":"owner-alone"}]`, ""},
		{"blank carry marker", `[{"plan":"","unit":"issue","carried":true}]`, ""},
		{"carried assignment", `[{"plan":"owner-alone","unit":"issue","carried":true}]`, ""},
		{"tree assignment", `[{"plan":"owner-alone","unit":"tree","carried":false}]`, ""},
		{"ordinary fixed group", `[{"plan":"default","unit":"issue","carried":false}]`, "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(`{"experiments":`+tc.assignments+`}`), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow("LEGION-209", stage, id, source, nil)
			if err != nil || imported.Plan == nil || imported.Plan.Group != tc.group || len(imported.Plan.Tasks) != 2 {
				t.Fatalf("imported plan = %+v (%v), want fixed tasks with recorded group %q", imported.Plan, err, tc.group)
			}
		})
	}
}

func TestTaskWorkflowImportKeepsOnlyTheExactLiveEarlierLaunch(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-209"
		id       = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		runID    = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		binding  = "b9e7392a-2425-44a6-b64a-172f8e2ad45d"
		worker   = "legion-legion-legion-209-implementer"
		session  = "session-0123456789abcdef"
		branch   = "legion/LEGION-209-work"
		revision = "a4ba76b44b4d357cb77483639d9f411355408968"
	)
	for _, test := range []struct {
		name         string
		runState     string
		ended        uint64
		boundSession string
		stopped      bool
		wantLive     bool
	}{
		{"live", "open", 0, session, false, true},
		{"ended run", "closed", 0, session, false, false},
		{"ended process", "open", 3, session, false, false},
		{"superseded launch", "open", 0, "session-replaced", false, false},
		{"stopped task", "open", 0, session, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			stage := store.TaskWorkflowImportStage{
				ID: id, Generation: 2,
				Tasks: json.RawMessage(fmt.Sprintf(`[
					{"id":"work","block_id":"work-id","role":"implementer","generation":2,
					 "legacy_task":"work","legacy_place":1,"stopped":%t}
				]`, test.stopped)),
			}
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"work","generation":1,"block_id":"work-id","state":"running"}],
				"claims":[{"token":%q,"session":%q,"generation":3,"ended_generation":%d}],
				"deliveries":[{"claim_token":%q,"entry":7,"generation":1,"delivery_id":"queued-work"}],
				"runs":[{"task":"work","block_id":"work-id","kind":"step","place":1,"starts":1,"generation":1,"entry":7,
					"run":%q,"claim":%q,"role":"implementer","branch":%q,"start_commit":%q,
					"record":{"id":%q}}]
			}`, worker, session, test.ended, worker, test.runState, worker, branch, revision, runID)), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, id, source, []store.LegacyTaskBinding{
				{Run: runID, Number: 3, Claim: worker, Session: test.boundSession, ID: binding, Given: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			processes := source.processes(issue, imported)
			if !test.wantLive {
				if len(imported.Attempts) != 0 || len(processes) != 0 {
					t.Fatalf("terminal or superseded work regained custody: attempts %+v, processes %+v", imported.Attempts, processes)
				}
				if test.stopped && !slices.Equal(imported.Stopped, []string{"work"}) {
					t.Fatalf("stopped task was not retained as stopped: %v", imported.Stopped)
				}
				return
			}
			if len(imported.Attempts) != 1 || imported.Attempts[0].ID != runID || len(processes) != 1 {
				t.Fatalf("the earlier live run lost its original attempt or process: attempts %+v, processes %+v", imported.Attempts, processes)
			}
			launches := imported.Attempts[0].Launches
			process := processes[0]
			if len(launches) != 1 || launches[0].Placement == nil || launches[0].Placement.PlaceKey != branch ||
				launches[0].Placement.Revision != revision || process.BindingID != binding || process.Session != session ||
				process.Attempt != runID || process.Launch != 3 || process.DeliveryID != "queued-work" {
				t.Fatalf("the retained launch lost its workspace, checkout or delivery: launches %+v, process %+v", launches, process)
			}
		})
	}
}

func TestTaskWorkflowImportDistinguishesServedAndQueuedEarlierRuns(t *testing.T) {
	t.Parallel()
	const (
		issue  = "LEGION-209"
		team   = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		live   = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		queued = "b9e7392a-2425-44a6-b64a-172f8e2ad45d"
		worker = "legion-legion-legion-209-implementer"
	)
	stage := store.TaskWorkflowImportStage{ID: team, Generation: 2, Tasks: json.RawMessage(`[
		{"id":"renamed","block_id":"work-id","role":"implementer","generation":2,"legacy_task":"renamed","legacy_place":1},
		{"id":"next","block_id":"next-id","role":"reviewer","generation":2,"legacy_task":"next","legacy_place":2}
	]`)}
	var source legacyTaskWorkflow
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{
		"tasks":[{"task":"work","generation":1,"block_id":"work-id","state":"running"},
			{"task":"next","generation":1,"block_id":"next-id","state":"waiting"}],
		"claims":[{"token":%q,"role":"implementer","session":"original-session","generation":3,"serving_generation":1,"served_entry":7}],
		"deliveries":[{"claim_token":%q,"generation":1,"entry":11,"role":"reviewer","plan_task":"next",
			"delivery_id":"next-message","queued_at":"2026-01-01T00:00:00Z"}],
		"runs":[{"task":"work","block_id":"work-id","kind":"step","place":1,"starts":1,"generation":1,
			"entry":7,"claim":%q,"role":"implementer","run":"open","record":{"id":%q}},
			{"task":"next","block_id":"next-id","kind":"step","place":2,"starts":1,"generation":1,
			"entry":11,"claim":%q,"role":"reviewer","run":"open","record":{"id":%q}}]
	}`, worker, worker, worker, live, worker, queued)), &source); err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	serving, waiting := findImportAttempt(input.Attempts, live), findImportAttempt(input.Attempts, queued)
	if serving == nil || serving.Task != "renamed" || !serving.Current || len(serving.Launches) != 1 || serving.Launches[0].Session != "original-session" {
		t.Fatalf("the serving session lost its original attempt under the renamed task: %+v", serving)
	}
	if waiting == nil || !waiting.Current || len(waiting.Launches) != 0 || waiting.Report != nil {
		t.Fatalf("the queued attempt must have no report authority: %+v", waiting)
	}
	processes := source.processes(issue, input)
	if len(processes) != 1 || processes[0].Attempt != live || processes[0].DeliveryID != "" {
		t.Fatalf("the older process acquired the queued delivery: %+v", processes)
	}

	source.Claims[0].ServingGeneration = 0
	source.Claims[0].ServedEntry = 0
	if _, err := convertTaskWorkflow(issue, stage, team, source, nil); !errors.Is(err, store.ErrRetainedTaskInput) {
		t.Fatalf("an earlier live run without saved authority must fail closed: %v", err)
	}
}

// INFRA-3570 R20: one in-place upgrade preserves the wait deadlines of live sessions. The import of a wait that the
// serving session declared and that has not ended keeps its deadline, its session and what it waits on under the run's
// original attempt. INFRA-3570 R54: a wait that already ended cannot wake work, and R20 does not let migration readmit
// it, so the import carries none. A run whose start is only queued has no serving session, so the import does not
// carry even its open wait.
func TestTaskWorkflowImportKeepsTheDeadlineOfTheServingSessionsWait(t *testing.T) {
	t.Parallel()
	const (
		issue  = "LEGION-209"
		team   = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		live   = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		worker = "legion-legion-legion-209-implementer"
		waitID = "waiting-for-builder"
	)
	stage := store.TaskWorkflowImportStage{ID: team, Generation: 2, Tasks: json.RawMessage(`[
		{"id":"work","block_id":"work-id","role":"implementer","generation":2,"legacy_task":"work","legacy_place":1}
	]`)}
	var source legacyTaskWorkflow
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{
		"tasks":[{"task":"work","generation":1,"block_id":"work-id","state":"running"}],
		"claims":[{"token":%q,"role":"implementer","session":"original-session","generation":3,"serving_generation":1,"served_entry":7}],
		"runs":[{"task":"work","block_id":"work-id","kind":"step","place":1,"starts":1,"generation":1,
			"entry":7,"claim":%q,"role":"implementer","run":"open","record":{"id":%q},
			"declared_wait":{"id":%q,"waitingOn":"the builder","wakeAt":"2026-12-31T09:30:00Z",
				"declaredAt":"2026-12-30T09:30:00Z","session":"original-session","takenEntry":7}}]
	}`, worker, worker, live, waitID)), &source); err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if serving := findImportAttempt(input.Attempts, live); serving == nil || !serving.Current {
		t.Fatalf("the serving session lost its original attempt: %+v", input.Attempts)
	}
	wakeAt := time.Date(2026, time.December, 31, 9, 30, 0, 0, time.UTC)
	if len(input.Waits) != 1 || input.Waits[0].ID != waitID || input.Waits[0].Attempt != live ||
		input.Waits[0].Session != "original-session" || input.Waits[0].WaitingOn != "the builder" || !input.Waits[0].WakeAt.Equal(wakeAt) {
		t.Fatalf("the import's waits = %+v, want the open wait %s of attempt %s, session original-session, on the builder, waking at %s",
			input.Waits, waitID, live, wakeAt.Format(time.RFC3339))
	}

	ended := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	source.Runs[0].Wait.EndedAt = &ended
	input, err = convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if serving := findImportAttempt(input.Attempts, live); serving == nil || !serving.Current {
		t.Fatalf("the serving session lost its original attempt when its wait had ended: %+v", input.Attempts)
	}
	if len(input.Waits) != 0 {
		t.Fatalf("the import carried the waits %+v of a wait that ended at %s, want none", input.Waits, ended.Format(time.RFC3339))
	}

	source.Runs[0].Wait.EndedAt = nil
	source.Claims[0].ServingGeneration, source.Claims[0].ServedEntry = 0, 0
	queuedAt := time.Date(2026, time.December, 30, 10, 0, 0, 0, time.UTC)
	source.Deliveries = []store.LegacyTaskDelivery{{Claim: worker, ID: "work-message", Generation: 1, Entry: 7, Role: "implementer",
		PlanTask: "work", QueuedAt: &queuedAt}}
	input, err = convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if queued := findImportAttempt(input.Attempts, live); queued == nil || !queued.Current || len(queued.Launches) != 0 {
		t.Fatalf("the run whose start is only queued lost its original attempt or gained a launch: %+v", input.Attempts)
	}
	if len(input.Waits) != 0 {
		t.Fatalf("the import carried the waits %+v of a run whose start is only queued, want none", input.Waits)
	}
}

func importedWorkflowReadback(issue, project string, input dispatch.TaskWorkflowImport) dispatch.WorkflowSnapshot {
	plan := input.Plan.WorkflowPlan
	plan.Tasks = make([]dispatch.WorkflowTask, 0, len(input.Plan.Tasks))
	definitions := make(map[string]dispatch.WorkflowTask, len(input.Plan.Tasks))
	for _, task := range input.Plan.Tasks {
		definition := task.WorkflowTask
		definition.Text = task.Text
		definitions[task.ID] = definition
		plan.Tasks = append(plan.Tasks, definition)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: 1, Plan: &plan}
	for _, saved := range input.Attempts {
		attempt := dispatch.WorkflowAttempt{
			ID: saved.ID, Task: saved.Task, TeamRun: saved.TeamRun, PlanID: plan.ID,
			Definition: definitions[saved.Task], Current: saved.Current, Previous: saved.Previous, Inputs: saved.Inputs,
			PreparedPlacement: saved.PreparedPlacement, LegacyReviewID: saved.LegacyReviewID,
			Report: saved.Report, Decision: saved.Decision, CheckSerial: saved.CheckSerial,
		}
		for _, launch := range saved.Launches {
			attempt.Launches = append(attempt.Launches, launch.WorkflowLaunch)
		}
		snapshot.Attempts = append(snapshot.Attempts, attempt)
	}
	return snapshot
}

func TestTaskWorkflowImportReturnsTheExactUsedAttempt(t *testing.T) {
	t.Parallel()
	inputs := []dispatch.TaskImportAttempt{
		{ID: "new-id", Task: "new-implementation", LegacyTask: "change", LegacyPlace: 2},
		{ID: "old-id", Task: "original-implementation", LegacyTask: "change", LegacyPlace: 2},
		{ID: "unrelated-id", Task: "another-implementation", LegacyTask: "another", LegacyPlace: 2},
	}
	check := dispatch.TaskImportAttempt{ID: "check-id", Task: "review", LegacyTask: "change", LegacyPlace: 3,
		Inputs: []dispatch.WorkflowInput{{Attempt: "unrelated-id", Attests: true}, {Attempt: "old-id", Attests: true}}}
	original := report.Facts{Summary: "return implementation", Verdict: "fail", ReturnTo: new(2)}
	mapped, err := importedLegacyReportFacts(inputs, check, original)
	if err != nil || mapped.ReturnTo != nil || !slices.Equal(mapped.FailedTasks, []string{"original-implementation"}) {
		t.Fatalf("converted report = %+v, %v, want the earlier attempt that this review actually read", mapped, err)
	}
	check.Inputs[1].Attempt = "missing-id"
	if _, err := importedLegacyReportFacts(inputs, check, original); err == nil {
		t.Fatal("a different attempt at the same step replaced the missing source attempt")
	}
	check.Inputs[1].Attempt = "old-id"
	check.Inputs = append(check.Inputs, dispatch.WorkflowInput{Attempt: "new-id", Attests: true})
	if _, err := importedLegacyReportFacts(inputs, check, original); err == nil {
		t.Fatal("a return silently selected one of two matching source attempts")
	}
}

func TestTaskWorkflowImportRecoversAnExactPositionalReportReceipt(t *testing.T) {
	t.Parallel()
	original := report.Facts{Summary: "return implementation", Verdict: "fail", ReturnTo: new(2)}
	submitted := report.Facts{Summary: "return implementation", Verdict: "fail", FailedTasks: []string{"original-implementation"}}
	refusal := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	queued := store.StagedTaskWorkflowReport{Attempt: "original-run", Launch: 3, Session: "original-session", Facts: original}
	for _, row := range []struct {
		name    string
		facts   report.Facts
		session string
		accept  bool
	}{
		{"converted submission already committed", submitted, queued.Session, true},
		{"legacy submission already committed", original, queued.Session, true},
		{"different report on the same launch", report.Facts{Summary: "another report"}, queued.Session, false},
		{"different session submitted matching evidence", submitted, "another-session", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const issue, id = "LEGION-209", "original-receipt"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/LEGION-209/runs/original-run/report" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(report.Receipt{ID: id, Issue: issue, Run: queued.Attempt,
					Session: row.session, Launch: queued.Launch, Facts: row.facts, Status: report.Accepted})
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			kept, err := existingLegacyReport(t.Context(), client, issue, queued, submitted, refusal)
			if row.accept {
				if err != nil || kept.ID != id {
					t.Fatalf("receipt = %+v, error %v, want %s", kept, err, id)
				}
			} else if !errors.Is(err, refusal) {
				t.Fatalf("receipt = %+v, error %v, want the original conflict", kept, err)
			}
		})
	}
}

func TestTaskWorkflowImportRecapturesEarlierWritesOnceAfterRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_import_after_rollback"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, "_task_workflow_imports.up.sql") })
	if cut < 1 {
		t.Fatal("missing workflow import migration")
	}
	applyMigrationsByHand(t, st, all[:cut])
	const issue, other = "LEGION-208", "LEGION-209"
	const insert = `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Unstarted work', 'admitted', 1, 'todo', 'A', 1)`
	if _, err := st.Pool().Exec(ctx, insert, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(key string) store.TaskWorkflowImportStage {
		t.Helper()
		stage, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), key)
		if err != nil {
			t.Fatal(err)
		}
		return stage
	}
	initial := read(issue)
	if initial.ID == "" || initial.Payload != nil || string(initial.Tasks) != "[]" || read(other).ID != "" {
		t.Fatalf("want one unsealed issue without a plan, got %+v", initial)
	}
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, back); err != nil {
		t.Fatal(err)
	}
	const worker = "legion-legion-legion-208-implementer"
	const branch = "legion/LEGION-208"
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, insert, other); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue, Generation: 1, Task: "change", State: record.TaskRunning, Branch: branch,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, BlockText: "Change the parser."}
		step := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		return putLegacyStepRun(ctx, tx, version, branch, legacyStepRun{Step: step, Claim: worker, StartedAt: version.GivenAt, Starts: 1, Mark: record.RunOpen})
	}); err != nil {
		t.Fatal(err)
	}
	var run string
	if err := st.Pool().QueryRow(ctx, `select record->>'id' from step_starts where issue = $1 and place = 1`, issue).Scan(&run); err != nil || run == "" {
		t.Fatalf("read original run %q: %v", run, err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := read(issue); got.ID != initial.ID || got.Imported || bytes.Equal(got.Tasks, initial.Tasks) || read(other).ID == "" {
		t.Fatalf("missing new issue or stale plan after reapply: %+v", got)
	}
	var mu sync.Mutex
	var inputs []dispatch.TaskWorkflowImport
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input dispatch.TaskWorkflowImport
		if r.Method != http.MethodPut || r.URL.Path != "/api/v2/issues/"+issue+"/workflow/import" ||
			json.NewDecoder(r.Body).Decode(&input) != nil || input.Plan == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		inputs = append(inputs, input)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID})
	}))
	t.Cleanup(server.Close)
	boot := func() {
		t.Helper()
		w := workflowRuntime{pool: st.Pool(), engine: new(workflow.Engine), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil)}
		if err := w.prepareTaskWorkflow(ctx, issue); err != nil {
			t.Fatal(err)
		}
	}
	boot()
	acknowledged := read(issue)
	if !acknowledged.Imported || acknowledged.ID != initial.ID || len(acknowledged.Payload) == 0 {
		t.Fatalf("missing receipt for %s: %+v", initial.ID, acknowledged)
	}
	boot()
	mu.Lock()
	defer mu.Unlock()
	if len(inputs) != 1 || inputs[0].ID != initial.ID || len(inputs[0].Plan.Tasks) != 1 || inputs[0].Plan.Tasks[0].ID != "change" ||
		len(inputs[0].Attempts) != 1 || inputs[0].Attempts[0].ID != run || !inputs[0].Attempts[0].Current {
		t.Fatalf("want one import of the earlier writer's current run %s: %+v", run, inputs)
	}
}
