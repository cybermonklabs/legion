package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestTaskWorkflowImportRecoversBothLostReplies(t *testing.T) {
	t.Run("fresh staged import", func(t *testing.T) { testTaskWorkflowImportRecoversBothLostReplies(t, false) })
	t.Run("staged by an older daemon", func(t *testing.T) { testTaskWorkflowImportRecoversBothLostReplies(t, true) })
}

func testTaskWorkflowImportRecoversBothLostReplies(t *testing.T, oldPayload bool) {
	t.Parallel()
	const (
		issue            = "LEGION-209"
		project          = "LEGION"
		attempt          = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		importID         = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		worker           = "legion-legion-legion-209-implementer"
		session          = "session-0123456789abcdef"
		commit           = "a4ba76b44b4d357cb77483639d9f411355408968"
		receipt          = "39aab19d-b71c-44cf-9066-44cf30e0538a"
		originalText     = "Read the pinned input.\n\nInclude the exact revision."
		originalArtifact = "dc71e194-aeb3-45ee-991c-29a9859e8cc2"
	)
	pool := isolatedOutboxPool(t)
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(project)
	if _, err := st.Pool().Exec(t.Context(), `
		insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION', 'LEGION-209', 'A live implementation', 'implementing', 2, 'in_progress', 'A', 1);
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ('LEGION-209', 'LEGION', '3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab', 2,
			'[{"id":"implementation","role":"implementer","type":"implementation","generation":2,"block_id":"same-block","legacy_task":"implementation","legacy_place":1,"needs":[],"merges":false,"body":"Read the pinned input.\n\nInclude the exact revision."}]',
			'{"plan_versions":[{"generation":2,"version":2,"source":"owner","artifact_id":"dc71e194-aeb3-45ee-991c-29a9859e8cc2"}],
			"claims":[{"token":"legion-legion-legion-209-implementer","role":"implementer","session":"session-0123456789abcdef","generation":3}],
			"tasks":[{"task":"implementation","generation":1,"state":"running","block_id":"same-block"}],
			"runs":[{"task":"implementation","kind":"step","place":1,"starts":7,"generation":1,"run":"open",
			"role":"implementer","branch":"legion/LEGION-209","claim":"legion-legion-legion-209-implementer",
			"record":{"id":"1816ef6e-6fec-404e-a875-0676e003dfb2"}},
			{"task":"unrelated","kind":"step","place":2,"starts":1,"generation":1,"run":"open",
			"role":"reviewer","claim":"legion-legion-legion-209-implementer",
			"record":{"id":"b9e7392a-2425-44a6-b64a-172f8e2ad45d"}}]}');
		insert into workflow_report_launches (issue, run, launch, claim, role, session, binding_id, given)
		values ('LEGION-209', '1816ef6e-6fec-404e-a875-0676e003dfb2', 3, 'legion-legion-legion-209-implementer',
			'implementer', 'session-0123456789abcdef', '651c1741-84e5-4161-bdd2-e1b40c4835ef', true);
		-- Staging holds the live claim of the reporting process, as the daemon's own claim row.
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, given_entry)
		values ('legion-legion-legion-209-implementer', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 3,
			'session-0123456789abcdef', '', 'working', 0, 0, 0, 0, 0, 0, 0);
	`); err != nil {
		t.Fatal(err)
	}
	committedTeam, err := store.ReserveImportedTaskTeam(t.Context(), st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	originalPlacement := report.Placement{Workspace: "issue", PlaceKey: "legion/LEGION-209"}
	facts := report.Facts{Summary: "The original process reported", Commit: commit, Body: "{}"}
	if matched, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, "another-session", 3, facts); err != nil || matched {
		t.Fatalf("a different session matched the original launch: matched %t, error %v", matched, err)
	}
	if matched, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, session, 3, facts); err != nil || !matched {
		t.Fatalf("save the live report before import: matched %t, error %v", matched, err)
	}
	changed := facts
	changed.Summary = "A different answer"
	if _, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, session, 3, changed); !errors.Is(err, store.ErrLegacyTaskReportChanged) {
		t.Fatalf("changed replay error = %v, want the first report retained", err)
	}
	var mu sync.Mutex
	var imports, reports [][]byte
	var held dispatch.WorkflowSnapshot
	var reportKey string
	var planID string
	var readbacks int
	var problem error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			problem = err
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "PUT /api/v2/issues/" + issue + "/workflow/import":
			var batch dispatch.TaskWorkflowImport
			if err := json.Unmarshal(body, &batch); err != nil || batch.ID != importID || batch.Plan == nil ||
				batch.Plan.ArtifactID == nil || *batch.Plan.ArtifactID != originalArtifact || batch.Plan.Version == nil || *batch.Plan.Version != 2 ||
				len(batch.Plan.Tasks) != 1 || batch.Plan.Tasks[0].ID != "implementation" || batch.Plan.Tasks[0].Text != originalText ||
				bytes.Contains(body, []byte(`"production_check_role"`)) != (oldPayload && len(imports) != 0) || len(batch.Attempts) != 1 ||
				batch.Attempts[0].ID != attempt || len(batch.Attempts[0].Launches) != 1 ||
				batch.Attempts[0].TeamRun != committedTeam ||
				batch.Attempts[0].Launches[0].Session != session || batch.Attempts[0].Launches[0].Number != 3 ||
				batch.Attempts[0].Launches[0].Placement == nil || *batch.Attempts[0].Launches[0].Placement != originalPlacement {
				problem = fmt.Errorf("unexpected import body %s, decode error %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			imports = append(imports, body)
			if len(imports) == 1 {
				held = importedWorkflowReadback(issue, project, batch)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			planID = batch.Plan.ID
			_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: importID, Plan: batch.Plan.ID})
		case "GET /api/v2/issues/" + issue + "/workflow":
			readbacks++
			if planID == "" {
				problem = errors.New("readback before Dispatch committed the import")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if held.Plan == nil {
				problem = errors.New("workflow readback preceded the import")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			for a := range held.Attempts {
				for l := range held.Attempts[a].Launches {
					if held.Attempts[a].Launches[l].Number == 3 {
						held.Attempts[a].Launches[l].ReportWriteRoute = report.DurableWriteRoute
					}
				}
			}
			_ = json.NewEncoder(w).Encode(held)
		case "PUT /api/v2/issues/" + issue + "/runs/" + attempt + "/reports":
			key := req.Header.Get(dispatch.IdempotencyKeyHeader)
			if key == "" || reportKey != "" && key != reportKey {
				problem = fmt.Errorf("unexpected report key %q after %q", key, reportKey)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			reportKey = key
			var submitted report.Submission
			if err := json.Unmarshal(body, &submitted); err != nil || readbacks != 1 || submitted.Launch != 3 || submitted.Session != session || !submitted.Facts.SameAs(facts) {
				problem = fmt.Errorf("unexpected report body %s, decode error %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			reports = append(reports, body)
			if len(reports) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
			_ = json.NewEncoder(w).Encode(report.Receipt{ID: receipt, Issue: issue, Run: attempt, Launch: 3,
				Session: session, Status: report.Accepted, Facts: facts})
		default:
			problem = fmt.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	boot := func(ctx context.Context) error {
		w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), engine: new(workflow.Engine)}
		return w.prepareTaskWorkflow(ctx, issue)
	}
	pending := func(want ...string) {
		t.Helper()
		got, err := st.PendingTaskWorkflowImports(t.Context(), project)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("recovery issues = %v with %v, want %v", got, err, want)
		}
	}
	requests := func(wantImports, wantReadbacks, wantReports int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if problem != nil {
			t.Fatal(problem)
		}
		if len(imports) != wantImports || readbacks != wantReadbacks || len(reports) != wantReports {
			t.Fatalf("got %d import writes, %d workflow reads and %d report writes, want %d, %d and %d",
				len(imports), readbacks, len(reports), wantImports, wantReadbacks, wantReports)
		}
	}
	pending(issue)
	if err := boot(t.Context()); err == nil {
		t.Fatal("a lost import reply allowed reconciliation")
	}
	requests(1, 0, 0)
	pending(issue)
	if oldPayload {
		tag, err := st.Pool().Exec(t.Context(), `update task_workflow_imports
			set payload = jsonb_set(payload, '{plan,production_check_role}', '"tester"'::jsonb)
			where issue = $1 and payload->'plan' is not null and imported_at is null`, issue)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("seed the pre-upgrade staged payload: %v, %v", tag, err)
		}
	}
	if err := boot(t.Context()); err == nil {
		t.Fatal("a lost report reply allowed reconciliation")
	}
	requests(2, 1, 1)
	pending(issue)
	if err := boot(t.Context()); err != nil {
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("reconcile after recovering both replies: %v (fixture: %v)", err, problem)
	}
	pending()
	if matched, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, session, 3, facts); err != nil || !matched {
		t.Fatalf("retry the original report after import: matched %t, error %v", matched, err)
	}
	pending()
	if err := boot(t.Context()); err != nil {
		t.Fatalf("reconcile again using durable receipts: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if problem != nil {
		t.Fatal(problem)
	}
	if readbacks != 1 {
		t.Fatalf("recovery read the imported workflow %d times, want one read", readbacks)
	}
	if len(imports) != 2 || len(reports) != 2 || !bytes.Equal(reports[0], reports[1]) {
		t.Fatalf("recovery resubmitted different reports or repeated settled work: %d imports and %d reports", len(imports), len(reports))
	}
	if oldPayload {
		var same bool
		err := st.Pool().QueryRow(t.Context(), `
			select jsonb_set($1::jsonb, '{plan,production_check_role}', '"tester"') = $2::jsonb
		`, string(imports[0]), string(imports[1])).Scan(&same)
		if err != nil || !same {
			t.Fatalf("the pre-upgrade replay changed the import evidence: %v\nbefore: %s\nafter: %s", err, imports[0], imports[1])
		}
	} else if !bytes.Equal(imports[0], imports[1]) {
		t.Fatalf("recovery changed the freshly staged import: %s != %s", imports[0], imports[1])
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

func TestTaskWorkflowContinuesEarlierTesterAfterReceipt(t *testing.T) {
	t.Parallel()
	t.Run("same live tester", func(t *testing.T) { continueEarlierTester(t, "") })
	t.Run("completed before upgrade", func(t *testing.T) { continueEarlierTester(t, "pass") })
	t.Run("failure still in the outbox", func(t *testing.T) { continueEarlierTester(t, "fail") })
}

// Dispatch refuses the continuation of the earlier tester once as stale, and takes the same kept
// request at the next try. The first refusal of a kept request only marks it, so the architect
// hears nothing of it.
func TestTaskWorkflowTellsNothingOfAContinuationDispatchRefusedOnceAsStale(t *testing.T) {
	t.Parallel()
	continueEarlierTesterAfter(t, "", http.StatusConflict, false)
}

// Dispatch refuses each continuation of the earlier tester as stale. A read of the issue that the
// queue makes for another reason than a retry it scheduled tells the architect nothing, as when the
// boot runs its task roster pass twice within the same second. So does a read that a launcher's
// state report asks for at once (taskwayRuns.AgentStateTold calls retryNow): it answers an event, it
// is not a retry the queue scheduled. The first retry the queue scheduled and made after the first
// refusal tells once, and later retries tell nothing more. A retry the queue owed before the first
// refusal, as it owes a read soon after a former agent, counts once its timer makes it after that
// refusal, and so does a retry that joins a read already waiting.
func TestTaskWorkflowTellsOfAStaleContinuationAtARetryTheQueueScheduled(t *testing.T) {
	t.Parallel()
	t.Run("two reads 100 ms apart", func(t *testing.T) {
		t.Parallel()
		r := newStaleContinuationQueue(t)
		r.refused(r.offer(true))
		r.passes(100 * time.Millisecond)
		r.refused(r.offer(true))
		r.heard(0, "after two reads 100 ms apart")
		r.retry()
		r.heard(1, "after the retry the queue scheduled")
		r.retry()
		r.heard(1, "after a second retry")
	})
	t.Run("two reads the queue holds at once", func(t *testing.T) {
		t.Parallel()
		r := newStaleContinuationQueue(t)
		first, release := r.offerHeld()
		second := r.offer(false)
		release()
		r.refused(first)
		r.refused(second)
		r.heard(0, "after two reads the queue held at once")
		r.retry()
		r.heard(1, "after the retry the queue scheduled")
	})
	t.Run("a retry that joins a waiting read", func(t *testing.T) {
		t.Parallel()
		r := newStaleContinuationQueue(t)
		first, release := r.offerHeld()
		waiting := r.offer(true)
		r.queue.deferRead(intake.IssueHint{Issue: staleQueueIssue})
		r.queue.retry(t.Context())
		release()
		r.refused(first)
		r.heard(0, "after the first refusal")
		r.refused(waiting)
		r.heard(1, "after the read the retry joined")
	})
	t.Run("a retry owed before the first refusal", func(t *testing.T) {
		t.Parallel()
		r := newStaleContinuationQueue(t)
		r.queue.readSoon(intake.IssueHint{Issue: staleQueueIssue, Reload: true})
		r.refused(r.offer(true))
		r.heard(0, "after the first refusal")
		r.refusedAgain(1, "the read owed soon after a former agent")
		r.heard(1, "after the read owed before the first refusal")
	})
	t.Run("a launcher's state report right after the first refusal", func(t *testing.T) {
		t.Parallel()
		r := newStaleContinuationQueue(t)
		r.refused(r.offer(true))
		r.queue.deferRead(intake.IssueHint{Issue: staleQueueIssue, Reload: true})
		asked := r.asked()
		r.queue.retryNow(staleQueueIssue)
		r.refusedAgain(asked, "the read a launcher's state report asked for")
		r.heard(0, "after the read a launcher's state report asked for")
		r.retry()
		r.heard(1, "after the retry the queue scheduled")
	})
}

// Dispatch refuses the kept continuation as stale while the tester's pass, an input of the run,
// waits for its checks. Dispatch itself tells the architect of a tester's report that still waits
// 10 minutes after Dispatch received it. A refusal before then marks nothing and tells nothing, so
// the notice comes at the second refusal after the input is decided. A report that has waited 10
// minutes, a report that Dispatch sends with no receipt time and a decided input hold nothing. Each
// try is a retry the queue scheduled.
func TestTaskWorkflowHoldsAStaleContinuationWhileItsInputWaitsForItsChecks(t *testing.T) {
	t.Parallel()
	type try struct {
		decision report.TaskDecision
		ago      time.Duration
		heard    int
	}
	const untimed = -1
	waiting, passed := report.TaskWaiting, report.TaskPass
	for _, tc := range []struct {
		name  string
		tries []try
	}{
		{name: "a report that waits less than 10 minutes, then its pass", tries: []try{{waiting, 9*time.Minute + 59*time.Second, 0},
			{waiting, 9*time.Minute + 59*time.Second, 0}, {waiting, 9*time.Minute + 59*time.Second, 0}, {passed, 10 * time.Minute, 0}, {passed, 10 * time.Minute, 1}}},
		{name: "a report that has waited 10 minutes", tries: []try{{waiting, 10 * time.Minute, 0}, {waiting, 10 * time.Minute, 1}}},
		{name: "a waiting report with no receipt time", tries: []try{{waiting, untimed, 0}, {waiting, untimed, 1}, {waiting, untimed, 1}}},
		{name: "a pass Dispatch received a minute before", tries: []try{{passed, time.Minute, 0}, {passed, time.Minute, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStaleContinuationQueue(t)
			stage, next := r.keptWithAnInput()
			refused := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT",
				Message: "the task's saved authority or readiness is no longer current"}
			for i, try := range tc.tries {
				input := staleInput{decision: try.decision}
				if try.ago != untimed {
					received := r.now().Add(-try.ago)
					input.received = &received
				}
				r.mu.Lock()
				r.input = &input
				r.mu.Unlock()
				if err := r.w.tellOfStaleContinuation(withScheduledRetry(t.Context()), staleQueueIssue, stage, next, refused); err != nil {
					t.Fatalf("refusal %d of the continuation %s of %s: %v", i+1, stage.PendingRun, staleQueueIssue, err)
				}
				when := fmt.Sprintf("after refusal %d, with the input %s decided %q", i+1, staleQueueInput, try.decision)
				if try.ago != untimed {
					when += fmt.Sprintf(" and received %s before", try.ago)
				}
				r.heard(try.heard, when)
			}
		})
	}
}

const staleQueueIssue = "LEGION-208"

const staleQueueInput = "5d0c1e2a-7b3f-4a8e-9c61-0f2d4b6a8e13"

type staleInput struct {
	decision report.TaskDecision
	received *time.Time
}

type staleContinuationQueue struct {
	t             *testing.T
	st            *store.Store
	w             *workflowRuntime
	queue         *taskIssueQueue
	mu            sync.Mutex
	at            time.Time
	continuations int
	unavailable   bool
	input         *staleInput
	hold, held    chan struct{}
}

func newStaleContinuationQueue(t *testing.T) *staleContinuationQueue {
	t.Helper()
	ctx := t.Context()
	const worker, session = "legion-legion-legion-208-tester", "session-0123456789abcdef"
	const head = "0123456789012345678901234567890123456789"
	st, _, _, _, _ := seedEarlierTester(t, staleQueueIssue, worker, session, "930e5ff0-d98a-40fe-9429-d34dc1ebc66b",
		"77410003-7534-4386-8a08-7db4791af53d", "d2cbb0d9-efa5-422c-97fc-efa925902197", head)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	facts := report.Facts{Summary: "Tested the parser.", Commit: head, Body: "{}", Verdict: "pass"}
	if ok, err := store.StageLegacyTaskWorkflowReport(ctx, st.Pool(), staleQueueIssue, worker, session, 3, facts); err != nil || !ok {
		t.Fatalf("stage tester report before adoption: %t, %v", ok, err)
	}
	r := &staleContinuationQueue{t: t, st: st, at: time.Date(2027, 1, 1, 10, 9, 42, 0, time.UTC)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		r.mu.Lock()
		unavailable, input := r.unavailable, r.input
		r.mu.Unlock()
		switch {
		case req.URL.Path == "/api/v2/issues/"+staleQueueIssue+"/workflow/import/continuation":
			r.mu.Lock()
			r.continuations++
			r.mu.Unlock()
			if unavailable {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "RUN_REPORT_CONFLICT",
				"error": "the task's saved authority or readiness is no longer current"})
		case req.URL.Path == "/api/v2/issues/"+staleQueueIssue+"/workflow" && input != nil:
			receipt := map[string]any{"id": "8e1f0a3b-2c4d-4e6f-8a0b-1c2d3e4f5a6b", "issue": staleQueueIssue, "run": staleQueueInput,
				"launch": 1, "session": "session-fedcba9876543210", "status": report.Accepted, "summary": "Tested the parser.",
				"verdict": "pass", "commit": head, "body": "{}"}
			if input.received != nil {
				receipt["received_at"] = input.received.Format(time.RFC3339Nano)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issue": staleQueueIssue, "project": "LEGION", "revision": 1,
				"attempts": []map[string]any{{"id": staleQueueInput, "task": "build", "current": true,
					"decision": string(input.decision), "report": receipt}}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "NOT_FOUND", "error": "this test's Dispatch answers only the continuation"})
		}
	}))
	t.Cleanup(server.Close)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), engine: new(workflow.Engine),
		dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), dispatchProject: "LEGION", log: quietLogger(),
		issueReconcileWake: make(chan struct{}, 1), now: r.now}
	queue, err := newTaskIssueQueue(w, issueReads{read: make(chan string, 16)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	queue.life = ctx
	queue.prepare = func(ctx context.Context, issue string) error {
		r.mu.Lock()
		hold, held := r.hold, r.held
		r.hold, r.held = nil, nil
		r.mu.Unlock()
		if hold != nil {
			close(held)
			<-hold
		}
		return w.prepareTaskWorkflow(ctx, issue)
	}
	w.taskIssues, r.queue, r.w = queue, queue, w
	return r
}

func (r *staleContinuationQueue) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.at
}

func (r *staleContinuationQueue) passes(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at = r.at.Add(d)
}

func (r *staleContinuationQueue) asked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.continuations
}

func (r *staleContinuationQueue) offer(reload bool) <-chan error {
	r.t.Helper()
	done := make(chan error, 1)
	if !r.queue.offer(r.t.Context(), intake.IssueHint{Issue: staleQueueIssue, Reload: reload}, func(err error) { done <- err }) {
		r.t.Fatalf("the queue took no read of %s", staleQueueIssue)
	}
	return done
}

func (r *staleContinuationQueue) offerHeld() (<-chan error, func()) {
	r.t.Helper()
	hold, held := make(chan struct{}), make(chan struct{})
	r.mu.Lock()
	r.hold, r.held = hold, held
	r.mu.Unlock()
	done := r.offer(true)
	testwait.Receive(r.t, "the first read of "+staleQueueIssue+" to wait", held)
	return done, func() { close(hold) }
}

func (r *staleContinuationQueue) refused(done <-chan error) {
	r.t.Helper()
	var refused *dispatch.Error
	if err := testwait.Receive(r.t, "the read of "+staleQueueIssue, done); !errors.As(err, &refused) || refused.Code != "RUN_REPORT_CONFLICT" {
		r.t.Fatalf("the read of %s ended with %v, want Dispatch's refusal RUN_REPORT_CONFLICT", staleQueueIssue, err)
	}
}

func (r *staleContinuationQueue) retry() {
	r.t.Helper()
	asked := r.asked()
	r.queue.deferRead(intake.IssueHint{Issue: staleQueueIssue})
	r.queue.retry(r.t.Context())
	r.refusedAgain(asked, "the retry the queue scheduled")
}

func (r *staleContinuationQueue) refusedAgain(asked int, what string) {
	r.t.Helper()
	if !testwait.Holds(4*formerAgentRetry, 20*time.Millisecond, func() bool { return r.asked() > asked && r.queue.owesRetry() }) {
		r.t.Fatalf("%s of %s was not refused and owed again within %s: Dispatch was asked %d times", what, staleQueueIssue,
			4*formerAgentRetry, r.asked())
	}
}

func (r *staleContinuationQueue) keptWithAnInput() (store.TaskWorkflowImportStage, dispatch.TaskImportContinuation) {
	r.t.Helper()
	ctx := r.t.Context()
	r.mu.Lock()
	r.unavailable = true
	r.mu.Unlock()
	if err := r.w.prepareTaskWorkflow(ctx, staleQueueIssue); err == nil {
		r.t.Fatalf("the first read of %s went on with no answer from Dispatch to the continuation", staleQueueIssue)
	}
	r.mu.Lock()
	r.unavailable = false
	r.mu.Unlock()
	stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), staleQueueIssue)
	if err != nil || stage.PendingRun == "" || stage.PendingRequest == nil {
		r.t.Fatalf("the first read of %s kept no continuation: run %q, request %s: %v", staleQueueIssue, stage.PendingRun, stage.PendingRequest, err)
	}
	var next dispatch.TaskImportContinuation
	if err := json.Unmarshal(stage.PendingRequest, &next); err != nil {
		r.t.Fatal(err)
	}
	next.Attempt.Inputs = append(next.Attempt.Inputs, dispatch.WorkflowInput{Attempt: staleQueueInput, Attests: true})
	r.heard(0, "after the first read, which Dispatch did not answer")
	return stage, next
}

func (r *staleContinuationQueue) heard(want int, when string) {
	r.t.Helper()
	var notices int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		staleQueueIssue, string(record.OutboxKindNotice), string(record.MessageRefusedNotice)).Scan(&notices); err != nil || notices != want {
		r.t.Fatalf("the architect of %s has %d notices of the stale continuation %s, want %d: %v", staleQueueIssue, notices, when, want, err)
	}
}

// The earlier tester's claim holds no process when this release boots, so the supervisor starts it
// again at a later generation before the first reconcile continues the run, as a boot does for a
// launch the daemon before it did not finish. The continuation still completes: the run's launch is
// kept in the tester's session with no process of its own, for the relaunched process to bind, as
// the import keeps a launch whose claim holds no process of that launch's generation.
func TestTaskWorkflowContinuesAnEarlierTesterTheBootRelaunched(t *testing.T) {
	t.Parallel()
	continueEarlierTesterAfter(t, "", http.StatusServiceUnavailable, true)
}

func continueEarlierTester(t *testing.T, verdict string) {
	t.Helper()
	continueEarlierTesterAfter(t, verdict, http.StatusServiceUnavailable, false)
}

func continueEarlierTesterAfter(t *testing.T, verdict string, first int, relaunched bool) {
	t.Helper()
	ctx := t.Context()
	const issue, worker = "LEGION-208", "legion-legion-legion-208-tester"
	const session = "session-0123456789abcdef"
	const earlier = "930e5ff0-d98a-40fe-9429-d34dc1ebc66b"
	const plan = "77410003-7534-4386-8a08-7db4791af53d"
	const imported = "d2cbb0d9-efa5-422c-97fc-efa925902197"
	const head = "0123456789012345678901234567890123456789"
	st, team, id, frozen, before := seedEarlierTester(t, issue, worker, session, earlier, plan, imported, head)
	const handoff = "16f985ae-c262-4d3e-9679-936571906083"
	if verdict != "" {
		if _, err := st.Pool().Exec(ctx, `insert into phases (issue, role, claim, entry, step_task, step_place, verdict, handoff_commit,
			handoff_record, handoff_version, handoff_report, handoff_session, summary, completed_at)
			values ($1,'tester',$2,7,'default',2,$3,$4,$5,1,'{}',$6,'Tested the parser.',now())`, issue, worker, verdict, head, handoff, session); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `update step_starts set run = 'ended', end_commit = $2 where issue = $1`, issue, head); err != nil {
			t.Fatal(err)
		}
		if verdict == "fail" {
			if _, err := st.Pool().Exec(ctx, `insert into outbox (issue,kind,payload,attempts,next_at,last_error)
				select issue,'step_record',record || jsonb_build_object('report',$2::text,'result','failed','session',$3::text,
				'ended_at',now(),'endCommit',$4::text,'returned_to',1),0,now(),'' from step_starts where issue = $1`, issue, handoff, session, head); err != nil {
				t.Fatal(err)
			}
		} else if _, err := st.Pool().Exec(ctx, `update step_starts set record = record || jsonb_build_object('report',$2::text,
			'result','passed','session',$3::text,'ended_at',now(),'endCommit',$4::text) where issue = $1`, issue, handoff, session, head); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `update claims set state = 'idle' where token = $1`, worker); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	facts := report.Facts{Summary: "Tested the parser.", Commit: head, Body: "{}", Verdict: "pass"}
	if verdict == "" {
		if ok, err := store.StageLegacyTaskWorkflowReport(ctx, st.Pool(), issue, worker, session, 3, facts); err != nil || !ok {
			t.Fatalf("stage tester report before adoption: %t, %v", ok, err)
		}
	}
	if relaunched {
		if _, err := st.Pool().Exec(ctx, `update claims set generation = 4, state = 'launching' where token = $1`, worker); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var bodies [][]byte
	var reports int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/issues/" + issue + "/workflow/import/continuation":
			body, err := io.ReadAll(r.Body)
			var input struct {
				Attempt dispatch.TaskImportAttempt `json:"attempt"`
			}
			if err != nil || json.Unmarshal(body, &input) != nil || input.Attempt.ID != id || input.Attempt.TeamRun != team ||
				len(input.Attempt.Launches) != 1 || input.Attempt.Launches[0].Number != 3 || input.Attempt.Launches[0].Session != session {
				t.Errorf("wrong continuation lookup: %s, %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if verdict != "" {
				got := input.Attempt.Report
				if got == nil || got.Launch != 3 || got.Session != session || got.Verdict != verdict || got.Commit != head ||
					got.HandoffID != handoff || got.Body != "{}" || verdict == "fail" && (got.ReturnTo == nil || *got.ReturnTo != 1) {
					t.Errorf("lost completed tester report: %+v", got)
				}
			}
			bodies = append(bodies, body)
			if len(bodies) == 1 {
				w.WriteHeader(first)
				if first == http.StatusConflict {
					_ = json.NewEncoder(w).Encode(map[string]string{"code": "RUN_REPORT_CONFLICT",
						"error": "the task's saved authority or readiness is no longer current"})
				}
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"import_id": imported, "plan_id": plan, "run": id})
		case "/api/v2/issues/" + issue + "/runs/" + id + "/reports":
			if r.Method != http.MethodPut || r.Header.Get(dispatch.IdempotencyKeyHeader) == "" {
				t.Errorf("expected a keyed report submission, got %s", r.Method)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var got report.Submission
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || len(bodies) != 2 || !got.Facts.SameAs(facts) || got.Session != session || got.Launch != 3 {
				t.Errorf("wrong original tester report: %+v, %v", got, err)
			}
			reports++
			w.Header().Set(dispatch.IdempotencyKeyHeader, r.Header.Get(dispatch.IdempotencyKeyHeader))
			_ = json.NewEncoder(w).Encode(report.Receipt{ID: "df8c2618-bb97-419a-a437-19a0e137701f", Issue: issue, Run: id, Session: session, Launch: 3, Facts: facts, Status: report.Accepted})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	boot := func() error {
		w := workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), engine: new(workflow.Engine),
			dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil)}
		return w.prepareTaskWorkflow(ctx, issue)
	}
	if err := boot(); err == nil {
		t.Fatal("lost continuation reply left the issue free to launch")
	}
	for range 2 {
		if err := boot(); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	wantReports := 1
	if verdict != "" {
		wantReports = 0
		var n int
		if err := st.Pool().QueryRow(ctx, `select count(*) from task_agent_launches where attempt = $1`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("a completed earlier tester was rebound to %d live launches: %v", n, err)
		}
	}
	if len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) || reports != wantReports || before != frozen() {
		t.Fatalf("lost immutable input or duplicated work: %d continuation calls, %d reports", len(bodies), reports)
	}
	if relaunched {
		var generation int64
		var located bool
		if err := st.Pool().QueryRow(ctx, `select process_generation, process_locator is not null from task_agent_launches
			where issue = $1 and attempt = $2::uuid and launch = 3 and session = $3 and ended_at is null`, issue, id, session).
			Scan(&generation, &located); err != nil || generation != 0 || located {
			t.Fatalf("the continued run %s keeps launch 3 at process generation %d (with a process: %t), want the launch in %s with no "+
				"process, for the tester relaunched at generation 4 to bind: %v", id, generation, located, session, err)
		}
	}
	var notices int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		issue, string(record.OutboxKindNotice), string(record.MessageRefusedNotice)).Scan(&notices); err != nil || notices != 0 {
		t.Fatalf("the architect of %s has %d notices after Dispatch answered the first continuation with %d, want none: %v", issue, notices, first, err)
	}
}

func seedEarlierTester(t *testing.T, issue, worker, session, earlier, plan, imported, head string) (st *store.Store, team, id string, frozen func() string, before string) {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testpg.Clone(t, "legion_continued_tester"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	team, err = store.ReserveImportedTaskTeam(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq)
		values ($1,$1,'LEGION','Test the parser','testing',1,'in_progress','A',1)`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue,project,import_id,generation,tasks,legacy,payload,receipt,imported_at)
		values ($1,'LEGION',$2,1,'[{"id":"default","legacy_task":"default","legacy_place":2,"generation":1,"type":"testing","role":"tester"}]',
		'{"runs":[]}',jsonb_build_object('import_id',$2::uuid,'plan',jsonb_build_object('id',$3::uuid,'generation',1,'source','default',
		'tasks','[{"id":"default","role":"tester","type":"testing"}]'::jsonb),'attempts',jsonb_build_array(jsonb_build_object('id',$4::uuid,'task','build','team_run',$5::uuid))),
		jsonb_build_object('import_id',$2::uuid,'plan_id',$3::uuid),now())`, issue, imported, plan, earlier, team); err != nil {
		t.Fatal(err)
	}
	frozen = func() string {
		t.Helper()
		var value string
		if err := st.Pool().QueryRow(ctx, `select row(import_id,legacy,payload,receipt,imported_at)::text from task_workflow_imports where issue = $1`, issue).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before = frozen()
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, back); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue, Generation: 1, Task: "default", State: record.TaskRunning,
			Branch: "legion/" + issue, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, BlockText: "Test the parser."}
		step := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 2, Role: "tester", Type: "testing", Agent: "tester"}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, task.Branch, legacyStepRun{Step: step, Claim: claim.Token(worker), Entry: record.RunEntry{Entry: 7},
			StartedAt: version.GivenAt, Starts: 1, Mark: record.RunOpen, StartCommit: head}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,generation,session,session_file,state,
			launch_failures,prompt_failures,prompt_retires,uncertain_streak,serving_generation,served_entry,given_entry)
			values ($1,'legion',$2,$2,'tester',3,$3,'','working',0,0,0,0,1,7,7)`, worker, issue, session)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `select record->>'id' from step_starts where issue = $1 and place = 2`, issue).Scan(&id); err != nil || id == "" {
		t.Fatalf("read earlier tester's ID: %q, %v", id, err)
	}
	return st, team, id, frozen, before
}
