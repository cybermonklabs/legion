package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func convertTaskWorkflow(issue string, stage store.TaskWorkflowImportStage, team string, source legacyTaskWorkflow, bindings []store.LegacyTaskBinding) (dispatch.TaskWorkflowImport, error) {
	return convertTaskWorkflowReadingSteps(issue, stage, team, source, bindings, nil, nil)
}

func TestTaskWorkflowImportKeepsOnlyTheSelectedPlanRole(t *testing.T) {
	t.Parallel()
	const (
		id  = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		art = "dc71e194-aeb3-45ee-991c-29a9859e8cc2"
	)
	stage := store.TaskWorkflowImportStage{
		ID: id, Generation: 2,
		Tasks: json.RawMessage(`[
			{"id":"change","role":"implementer","type":"implementation","generation":2,"legacy_task":"change","legacy_place":1},
			{"id":"probe","role":"prober","type":"testing","generation":2,"legacy_task":"change","legacy_place":2},
			{"id":"verify","role":"observer","type":"testing","generation":2,"legacy_task":"change","legacy_place":3},
			{"id":"missing","role":"missing","type":"testing","generation":2,"legacy_task":"change","legacy_place":4}
		]`),
		Legacy: json.RawMessage(`{
			"plan_versions":[{"generation":2,"version":3,"source":"owner","artifact_id":"dc71e194-aeb3-45ee-991c-29a9859e8cc2"}]
		}`),
	}
	source, err := decodeTaskImportSource("LEGION-209", stage)
	if err != nil {
		t.Fatal(err)
	}
	source.readPlanRoles = func(generation int64, artifact string) ([]legacyImportRole, error) {
		if generation != 2 || artifact != art {
			t.Fatalf("read roles of %s generation %d, want %s generation 2", artifact, generation, art)
		}
		return []legacyImportRole{
			{Generation: 2, Version: 3, Name: "prober", Type: "testing", Prompt: "Probe the original artifact.", Model: "listed-model"},
			{Generation: 2, Version: 3, Name: "observer", Type: "testing", Prompt: "Check the original artifact."},
			{Generation: 2, Version: 4, Name: "missing", Type: "testing", Prompt: "This edit has not been selected.", Model: "wrong-model"},
		}, nil
	}
	imported, err := convertTaskWorkflow("LEGION-209", stage, id, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if imported.Plan == nil || len(imported.Plan.Tasks) != 4 {
		t.Fatalf("unexpected converted plan: %+v", imported.Plan)
	}
	for i, want := range []struct{ role, prompt, model string }{
		{role: "implementer"},
		{role: "prober", prompt: "Probe the original artifact.", model: "listed-model"},
		{role: "observer", prompt: "Check the original artifact."},
		{role: "missing"},
	} {
		got := imported.Plan.Tasks[i]
		var prompt string
		if got.RolePrompt != nil {
			prompt = *got.RolePrompt
		}
		if got.Role != want.role || (got.RolePrompt == nil) != (want.prompt == "") || prompt != want.prompt || got.Model != want.model {
			t.Errorf("role %q: prompt = %q (set: %t), model = %q; want prompt %q and model %q",
				got.Role, prompt, got.RolePrompt != nil, got.Model, want.prompt, want.model)
		}
	}
}

func TestCommittedTaskImportRestoresOnlyItsRecordedRole(t *testing.T) {
	t.Parallel()
	const (
		issue     = "LEGION-209"
		id        = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		planID    = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcb"
		art       = "dc71e194-aeb3-45ee-991c-29a9859e8cc2"
		attemptID = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcc"
		team      = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcd"
		prompt    = "Measure the original build."
	)
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION', $1, 'Converted tester', 'testing', 2, 'testing', 'A', 1)`, issue); err != nil {
			return err
		}
		for _, generation := range []uint64{1, 2} {
			version := record.PlanVersion{Issue: issue, Generation: generation, Version: 3, Source: record.PlanSourceOwner, ArtifactID: art, GivenAt: time.Now().UTC()}
			if err := putLegacyPlan(ctx, tx, version, nil, nil); err != nil {
				return err
			}
			role := record.PlanRole{Issue: issue, Generation: generation, PlanVersion: 3, Role: "prober", Type: "testing", Prompt: prompt, Model: "listed-model"}
			if generation == 1 {
				role.Prompt, role.Model = "Probe the earlier build.", "earlier-model"
			}
			if err := record.NewStore().PutPlanRoles(ctx, tx, issue, generation, 3, []record.PlanRole{role}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
			values ($1, 'LEGION', $2::text::uuid, 2, '[{"id":"check","generation":2}]', '{}',
			jsonb_build_object('import_id', $2::text, 'plan', jsonb_build_object(
				'id', $3::text, 'generation', 2, 'source', 'owner', 'artifact_id', $4::text, 'version', 3,
				'tasks', '[{"id":"check","role":"prober","type":"testing","needs":[]}]'::jsonb),
				'attempts', jsonb_build_array(jsonb_build_object('id', $5::text, 'team_run', $6::text,
					'task', 'check', 'current', true, 'plan_version', 2, 'role', 'prober', 'type', 'testing'))),
			jsonb_build_object('import_id', $2::text, 'plan_id', $3::text), now())`, issue, id, planID, art, attemptID, team)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	task := dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing"}
	for _, tc := range []struct {
		name           string
		plan           string
		version        int
		textEditBase   *int
		attempt        string
		attemptVersion int
		recordedModel  string
		wantRole       bool
		wantModel      string
	}{
		{name: "original", plan: planID, version: 3, attempt: attemptID, attemptVersion: 3, recordedModel: "recorded-attempt-model", wantRole: true, wantModel: "recorded-attempt-model"},
		{name: "text-only edit", plan: planID, version: 4, textEditBase: new(3), attempt: attemptID, attemptVersion: 3, wantRole: true, wantModel: "listed-model"},
		{name: "older live attempt", plan: planID, version: 3, attempt: attemptID, attemptVersion: 2, wantRole: true, wantModel: "listed-model"},
		{name: "older live attempt already recorded its model", plan: planID, version: 3, attempt: attemptID, attemptVersion: 2, recordedModel: "recorded-attempt-model", wantRole: true, wantModel: "recorded-attempt-model"},
		{name: "unbound older attempt", plan: planID, version: 3, attempt: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fce", attemptVersion: 2, wantRole: true},
		{name: "rewritten plan", plan: planID, version: 4, attempt: attemptID, attemptVersion: 3},
		{name: "another plan", plan: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcf", version: 3, attempt: attemptID, attemptVersion: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Plan: &dispatch.WorkflowPlan{
				ID: tc.plan, Generation: 2, Source: "owner", ArtifactID: new(art), Version: &tc.version,
				TextEditBaseVersion: tc.textEditBase, Tasks: []dispatch.WorkflowTask{task},
			}, Attempts: []dispatch.WorkflowAttempt{{
				ID: tc.attempt, PlanID: planID, PlanVersion: tc.attemptVersion, Task: task.ID, TeamRun: team, Current: true, Definition: task,
			}}}
			snapshot.Attempts[0].Definition.Model = tc.recordedModel
			if err := restoreImportedWorkflowRoles(ctx, pool, &snapshot); err != nil {
				t.Fatal(err)
			}
			selected := snapshot.Plan.Tasks[0]
			if !tc.wantRole {
				if selected.RolePrompt != nil || selected.Model != "" || snapshot.Attempts[0].Definition.RolePrompt != nil {
					t.Fatalf("another selection gained the old role: %+v / %+v", selected, snapshot.Attempts[0].Definition)
				}
				return
			}
			attempt := snapshot.Attempts[0]
			if selected.RolePrompt == nil || *selected.RolePrompt != prompt || selected.Model != "listed-model" ||
				(tc.wantModel != "" && (attempt.Definition.RolePrompt == nil || *attempt.Definition.RolePrompt != prompt)) ||
				(tc.wantModel == "" && attempt.Definition.RolePrompt != nil) ||
				attempt.Definition.Model != tc.wantModel || attempt.ID != tc.attempt || attempt.PlanVersion != tc.attemptVersion || !attempt.Current {
				t.Fatalf("wrong role, model or attempt after recovery: %+v / %+v", selected, attempt)
			}
		})
	}
	after, err := store.ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil || !after.Imported || after.ID != stage.ID || !bytes.Equal(after.Payload, stage.Payload) {
		t.Fatalf("the saved import changed on read: %v", err)
	}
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

func continueEarlierTester(t *testing.T, verdict string) {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testpg.Clone(t, "legion_continued_tester"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const issue, worker = "LEGION-208", "legion-legion-legion-208-tester"
	const session = "session-0123456789abcdef"
	const earlier = "930e5ff0-d98a-40fe-9429-d34dc1ebc66b"
	const plan = "77410003-7534-4386-8a08-7db4791af53d"
	const imported = "d2cbb0d9-efa5-422c-97fc-efa925902197"
	const head = "0123456789012345678901234567890123456789"
	team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), issue)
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
	frozen := func() string {
		t.Helper()
		var value string
		if err := st.Pool().QueryRow(ctx, `select row(import_id,legacy,payload,receipt,imported_at)::text from task_workflow_imports where issue = $1`, issue).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := frozen()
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
			Branch: "legion/LEGION-208", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, BlockText: "Test the parser."}
		step := record.PlanStep{Issue: issue, Generation: 1, Task: task.Task, Position: 2, Role: "tester", Type: "testing", Agent: "tester"}
		if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		if err := putLegacyStepRun(ctx, tx, version, task.Branch, legacyStepRun{Step: step, Claim: worker, Entry: record.RunEntry{Entry: 7},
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
	var id string
	if err := st.Pool().QueryRow(ctx, `select record->>'id' from step_starts where issue = $1 and place = 2`, issue).Scan(&id); err != nil || id == "" {
		t.Fatalf("read earlier tester's ID: %q, %v", id, err)
	}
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
				w.WriteHeader(http.StatusServiceUnavailable)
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
		w := workflowRuntime{pool: st.Pool(), bootStore: st, engine: new(workflow.Engine), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil)}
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
}

const (
	review22658Plan   = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcb"
	review22658Import = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	review22658Doc    = "dc71e194-aeb3-45ee-991c-29a9859e8cc2"
	review22658Run    = "00000000-0000-4000-8000-000000000001"
	review22658Key    = "default/check"
	review22658Prompt = "Measure the original build, review 22658."
	review22658Listed = "test-provider/listed"
	review22658Older  = "test-provider/older"
)

type review22658Case struct {
	name      string
	role      *record.PlanRole
	source    string
	receipt   string
	noRestore bool
	change    func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowTaskSlot)
	spawnErr  bool
	replay    bool
	retry     bool
	version   int
	team      string
	ended     bool
	old       string
	builtin   bool
	resumeErr bool
}

func review22658Role(name, kind, model string) *record.PlanRole {
	return &record.PlanRole{Role: name, Type: stepplan.Type(kind), Model: model, Prompt: review22658Prompt}
}

func review22658Seed(t *testing.T, st *store.Store, team string, tc review22658Case) {
	t.Helper()
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: custodyTestIssue, Generation: 1, Version: 3, Source: record.PlanSourceOwner, ArtifactID: review22658Doc, GivenAt: time.Now().UTC()}
		if tc.source == "default" {
			version.Source = record.PlanSourceDefault
		}
		if err := putLegacyPlan(ctx, tx, version, nil, nil); err != nil {
			return err
		}
		if tc.role != nil {
			role := *tc.role
			role.Issue, role.Generation, role.PlanVersion = custodyTestIssue, 1, 3
			if err := record.NewStore().PutPlanRoles(ctx, tx, custodyTestIssue, 1, 3, []record.PlanRole{role}); err != nil {
				return err
			}
		}
		receipt := review22658Import
		if tc.receipt != "" {
			receipt = tc.receipt
		}
		_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
			values ($1, 'LEGION', $2::text::uuid, 1, '[{"id":"check","generation":1}]', '{}',
			jsonb_build_object('import_id', $2::text, 'plan', jsonb_build_object(
				'id', $3::text, 'generation', 1, 'source', 'owner', 'artifact_id', $4::text, 'version', 3,
				'tasks', '[{"id":"check","role":"prober","type":"testing","needs":[]}]'::jsonb),
				'attempts', jsonb_build_array(jsonb_build_object('id', $5::text, 'team_run', $6::text,
					'task', 'check', 'current', $8::bool, 'plan_version', $9::int, 'role', 'prober', 'type', 'testing'))),
			jsonb_build_object('import_id', $7::text, 'plan_id', $3::text), now())`, custodyTestIssue, review22658Import, review22658Plan, review22658Doc, review22658Run,
			cmp.Or(tc.team, team), receipt, !tc.ended, cmp.Or(tc.version, 3))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReview22658RestoredRoleLaunches(t *testing.T) {
	t.Parallel()
	good := review22658Role("prober", "testing", review22658Listed)

	for _, tc := range []review22658Case{
		{name: "01 recorded role", role: good},
		{name: "02 repair taken out", role: good, noRestore: true},
		{name: "03 no role recorded"},
		{name: "04 role recorded with another type", role: review22658Role("prober", "review", review22658Listed)},
		{name: "05 another role recorded", role: review22658Role("observer", "testing", review22658Listed)},
		{name: "06 recorded model not listed", role: review22658Role("prober", "testing", "test-provider/retired")},
		{name: "07 no recorded model", role: review22658Role("prober", "testing", "")},
		{name: "08 stored version is the default plan", role: good, source: "default"},
		{name: "09 receipt of another import", role: good, receipt: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706faa"},
		{name: "10 snapshot of a default plan", role: good, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { s.Plan.Source = "default" }},
		{name: "11 snapshot of another document", role: good, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) {
			s.Plan.ArtifactID = new("dc71e194-aeb3-45ee-991c-29a9859e8cff")
		}},
		{name: "12 snapshot of a later generation", role: good, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { s.Plan.Generation = 2 }},
		{name: "13 snapshot of another plan", role: good, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) {
			s.Plan.ID = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcf"
		}},
		{name: "14 version edited without a text base", role: good, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { s.Plan.Version = new(4) }},
		{name: "15 one text edit", role: good, change: review22658TextEdit(4, 3)},
		{name: "16 two text edits", role: good, change: review22658TextEdit(5, 4)},
		{name: "17 another team holds the slot and the attempt", role: good, change: func(s *dispatch.WorkflowSnapshot, slot *dispatch.WorkflowTaskSlot) {
			s.Attempts[0].TeamRun, slot.TeamRun = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fee", "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fee"
		}},
		{name: "18 another team holds the attempt alone", role: good, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) {
			s.Attempts[0].TeamRun = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fee"
		}},
		{name: "19 undefined before the repair, then repaired", role: good, noRestore: true, replay: true},
		{name: "20 undefined before the repair, then repaired and retried", role: good, noRestore: true, replay: true, retry: true},
		{name: "21 process start failed, then replayed and edited", role: good, spawnErr: true, replay: true},
		{name: "22 process start failed, then replayed and retried", role: good, spawnErr: true, replay: true, retry: true},
		{name: "23 model not listed, then replayed and edited", role: review22658Role("prober", "testing", "test-provider/retired"), replay: true},
	} {
		t.Run(tc.name, func(t *testing.T) { review22658Launch(t, tc) })
	}
}

func review22658TextEdit(version, base int) func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowTaskSlot) {
	return func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) {
		s.Plan.Version, s.Plan.TextEditBaseVersion = new(version), new(base)
	}
}

func review22658Launch(t *testing.T, tc review22658Case) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Limits.LaunchFailures = 1
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", prompts: composer, models: []string{review22658Listed, review22658Older},
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) { return nil, nil }}
	client := &roleLaunchDispatch{roleTypes: map[string][]string{}}
	w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, review22658Key, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, review22658Run); err != nil {
		t.Fatal(err)
	}
	review22658Seed(t, st, take.TeamRun, tc)
	var held []dispatch.WorkflowLaunch
	role := "prober"
	if tc.builtin {
		role = "tester"
	}
	var old claim.Token
	if tc.old != "" {
		old, held = review22658OldClaim(t, st, r, take, role, tc.old)
	}
	fresh := func() (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
		task := dispatch.WorkflowTask{ID: "check", Role: role, Type: "testing", Needs: []string{}}
		slot := dispatch.WorkflowTaskSlot{ID: "check", Key: review22658Key, Role: role, TeamRun: take.TeamRun, Attempt: review22658Run, LaunchReady: true, ReadinessRevision: 6}
		return dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
			Plan:     &dispatch.WorkflowPlan{ID: review22658Plan, Generation: 1, Source: "owner", ArtifactID: new(review22658Doc), Version: new(3), Tasks: []dispatch.WorkflowTask{task}},
			Attempts: []dispatch.WorkflowAttempt{{ID: review22658Run, PlanID: review22658Plan, PlanVersion: 3, Task: "check", TaskKey: review22658Key, TeamRun: take.TeamRun, Definition: task, Current: true, Launches: held}},
		}, slot
	}
	starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
	tell := func(step string, launchErr error) {
		launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, review22658Key, review22658Run)
		if err != nil || !found {
			t.Errorf("ROW|%s|%s|starts=%d|no launch reserved|err=%v|launchErr=%v", tc.name, step, starts(), err, launchErr)
			return
		}
		c, _, err := st.ReadClaim(ctx, launch.Claim)
		if err != nil {
			t.Fatal(err)
		}
		text := ""
		if calls := slices.Concat(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")); len(calls) != 0 {
			spec := calls[len(calls)-1].Spec
			composed, err := runtime.ComposePrompt(spec.Prompt)
			text = calls[len(calls)-1].Method + " in " + spec.ResumeSessionFile + " " + fmt.Sprintf("role=%s type=%s/%s model=%q prompt=%t(%v) task=%t", spec.Role, spec.RoleType, spec.Env[runtime.RoleTypeVariable], spec.Model, strings.Contains(composed, review22658Prompt), err,
				c.Pending != nil && strings.Contains(c.Pending.Task, review22658Prompt))
		}
		t.Errorf("ROW|%s|%s|starts=%d|claim=%s state=%s cause=%s budgets=%+v|launch=%d attempt=%s sameTeam=%t sent=%q|%s|failure=%s|launchErr=%v", tc.name, step, starts(), launch.Claim, c.State, c.FailureCause,
			c.Budgets, launch.Launch, launch.Attempt, launch.TeamRun == take.TeamRun, client.sent(review22658Run), text, c.Failure, launchErr)
	}
	tellOld := func(step string) {
		if old == "" {
			return
		}
		c, found, err := st.ReadClaim(ctx, old)
		t.Errorf("ROW|%s|%s|OLD claim=%s found=%t(%v) state=%s cause=%s session=%s budgets=%+v failure=%s", tc.name, step, old, found, err, c.State, c.FailureCause, c.Session, c.Budgets, c.Failure)
	}
	pass := func(step string, restore bool, change func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowTaskSlot)) {
		snapshot, slot := fresh()
		if change != nil {
			change(&snapshot, &slot)
		}
		was := snapshot.Attempts[0]
		if restore {
			if err := restoreImportedWorkflowRoles(ctx, st.Pool(), &snapshot); err != nil {
				t.Fatal(err)
			}
			now := snapshot.Attempts[0]
			now.Definition.RolePrompt, now.Definition.Model = was.Definition.RolePrompt, was.Definition.Model
			t.Errorf("ROW|%s|%s|attempt definition model %q -> %q prompt %t -> %t", tc.name, step, was.Definition.Model, snapshot.Attempts[0].Definition.Model,
				was.Definition.RolePrompt != nil, snapshot.Attempts[0].Definition.RolePrompt != nil)
			if !reflect.DeepEqual(now, was) {
				t.Errorf("ROW|%s|%s|IDENTITY CHANGED %+v", tc.name, step, snapshot.Attempts[0])
			}
		}
		tell(step, w.launchSelectedTask(ctx, snapshot, slot))
		tellOld(step)
	}
	tellOld("before")
	if tc.resumeErr {
		r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("resume the pane: not found")})
	}
	if tc.spawnErr {
		failed := fake.SpawnResult{Err: errors.New("pull the image: not found")}
		r.rt.ScriptSpawn(failed)
	}
	pass("first", !tc.noRestore, tc.change)
	if tc.replay {
		pass("replay", true, nil)
		pass("text edit", true, review22658TextEdit(4, 3))
		pass("replay after edit", true, review22658TextEdit(4, 3))
	}
	if tc.retry {
		launch, _, err := st.LatestTaskLaunch(ctx, custodyTestIssue, review22658Key, review22658Run)
		if err != nil {
			t.Fatal(err)
		}
		m, found := r.sup.Machine(launch.Claim)
		if !found {
			t.Fatal("the supervisor holds no machine of the claim")
		}
		c := m.View().Claim
		if err := m.PrepareTaskRetry(ctx, supervise.TaskRetry{Generation: c.Generation, StoppedRow: c.StoppedStartRow, Stopped: c.StopHolds(), By: supervise.AskedByOperator}); err != nil {
			t.Fatal(err)
		}
		pass("after a retry", true, review22658TextEdit(4, 3))
		pass("after a retry, again", true, review22658TextEdit(4, 3))
	}
}

func TestReview22658OlderAttemptKeepsItsModel(t *testing.T) {
	t.Parallel()
	role := review22658Role("prober", "testing", review22658Listed)
	older := func(model string, plan func(*dispatch.WorkflowSnapshot)) func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowTaskSlot) {
		return func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) {
			s.Attempts[0].PlanVersion, s.Attempts[0].Definition.Model = 2, model
			if plan != nil {
				plan(s)
			}
		}
	}
	edited := func(s *dispatch.WorkflowSnapshot) { s.Plan.Version, s.Plan.TextEditBaseVersion = new(4), new(3) }
	registered := func(s *dispatch.WorkflowSnapshot) {
		s.Plan.ID, s.Plan.Version = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fcf", new(4)
		s.Plan.Tasks = slices.Clone(s.Plan.Tasks)
		s.Plan.Tasks[0].RolePrompt, s.Plan.Tasks[0].Model = new(review22658Prompt), review22658Listed
	}
	for _, tc := range []review22658Case{
		{name: "41 older attempt with its own listed model", role: role, version: 2, change: older(review22658Older, nil)},
		{name: "42 older attempt with its own listed model, text edit after", role: role, version: 2, change: older(review22658Older, edited)},
		{name: "43 older attempt with no model of its own", role: role, version: 2, change: older("", edited)},
		{name: "44 older attempt with its own unlisted model", role: role, version: 2, change: older("test-provider/retired", edited)},
		{name: "45 older attempt without the repair", role: role, version: 2, noRestore: true, change: older(review22658Older, edited)},
		{name: "46 older attempt the import holds for another team", role: role, version: 2, team: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fee", change: older("", edited)},
		{name: "47 older attempt the import holds as not current", role: role, version: 2, ended: true, change: older("", edited)},
		{name: "48 older attempt, role of another type", role: review22658Role("prober", "review", review22658Listed), version: 2, change: older(review22658Older, edited)},
		{name: "49 older attempt, plan registered again with the role", role: role, version: 2, change: older("", registered)},
		{name: "50 older attempt with its own model, plan registered again with the role", role: role, version: 2, change: older(review22658Older, registered)},
		{name: "51 attempt of the imported version, plan registered again with the role", role: role, change: func(s *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowTaskSlot) { registered(s) }},
	} {
		t.Run(tc.name, func(t *testing.T) { review22658Launch(t, tc) })
	}
}

func review22658OldClaim(t *testing.T, st *store.Store, r *issueRig, take store.SavedTaskTake, role, kind string) (claim.Token, []dispatch.WorkflowLaunch) {
	t.Helper()
	ctx := t.Context()
	token, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(role))
	if err != nil {
		t.Fatal(err)
	}
	session := "ses_" + role
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.Role(role),
		State: supervise.StateFailed, Generation: 1, Session: session, SessionFile: "/sessions/" + session + ".jsonl",
		Budgets: supervise.Budgets{LaunchFailures: 1}, Failure: "launch failures ran out", FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now().UTC().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	starts := 1
	if kind == "held" {
		starts = 0
	}
	legacy := fmt.Sprintf(`{"tasks":[{"task":"check","generation":1,"state":"running","running_kind":"step","position":1}],
		"runs":[{"generation":1,"task":"check","kind":"step","place":1,"starts":%d,"entry":7,"claim":%q,"role":%q,"run":"open","record":{"id":%q}}],
		"claims":[{"token":%q,"session":%q,"generation":1,"state":"failed","failure_cause":"launch_refused","role":%q,"ended_generation":0}]}`,
		starts, token, role, review22658Run, token, session, role)
	launches := "[]"
	var held []dispatch.WorkflowLaunch
	if kind == "held" {
		saved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: review22658Key, Attempt: review22658Run, Launch: 1}, take.TeamRun, token)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskSession(ctx, saved, session); err != nil {
			t.Fatal(err)
		}
		held = []dispatch.WorkflowLaunch{{Number: 1, Session: session, BindingID: saved.BindingID, Agent: string(token), Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue}}}
		launches = fmt.Sprintf(`[{"number":1,"session":%q,"binding_id":%q,"agent_key":%q,"retired":false}]`, session, saved.BindingID, token)
	}
	if tag, err := st.Pool().Exec(ctx, `update task_workflow_imports set legacy = $2::jsonb, payload = jsonb_set(payload, '{attempts,0,launches}', $3::jsonb), imported_at = now() where issue = $1`,
		custodyTestIssue, legacy, launches); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the older release's claim: %v", err)
	}
	return token, held
}

func TestReview22658PredecessorFailedClaim(t *testing.T) {
	t.Parallel()
	role := review22658Role("prober", "testing", review22658Listed)
	for _, tc := range []review22658Case{
		{name: "61 held launch kept by the import, plan role", role: role, old: "held", replay: true},
		{name: "62 held launch kept by the import, plan role, its resume fails again", role: role, old: "held", resumeErr: true, spawnErr: true, replay: true},
		{name: "63 held launch kept by the import, plan role, read without the repair first", role: role, old: "held", noRestore: true, replay: true},
		{name: "64 attempts really spent, plan role", role: role, old: "spent", replay: true},
		{name: "65 attempts really spent, plan role, without the repair", role: role, old: "spent", noRestore: true},
		{name: "66 attempts really spent, built-in role", role: role, old: "spent", builtin: true},
		{name: "67 held launch kept by the import, built-in role", role: role, old: "held", builtin: true},
	} {
		t.Run(tc.name, func(t *testing.T) { review22658Launch(t, tc) })
	}
}

func TestReview22658DeliveredMessage(t *testing.T) {
	t.Parallel()
	const at = "2027-01-02T06:00:00Z"
	for _, role := range []string{"prober", "tester"} {
		for _, message := range []struct{ name, delivered, confirmed string }{
			{name: "queued"}, {name: "delivered", delivered: at}, {name: "confirmed", delivered: at, confirmed: at},
		} {
			for _, serving := range []int{0, 1} {
				for _, state := range []string{"launching", "working"} {
					name := fmt.Sprintf("%s, %s message, serving generation %d, %s claim", role, message.name, serving, state)
					t.Run(name, func(t *testing.T) {
						token := "legion-p-legion-209-" + role
						stage := store.TaskWorkflowImportStage{ID: review22658Import, Generation: 1,
							Tasks: json.RawMessage(fmt.Sprintf(`[{"id":"check","role":%q,"type":"testing","generation":1,"legacy_task":"a","legacy_place":2}]`, role))}
						delivery := fmt.Sprintf(`{"claim_token":%q,"delivery_id":"outbox:99","generation":1,"entry":2,"role":"","plan_task":"a","queued_at":%q`, token, at)
						if message.delivered != "" {
							delivery += fmt.Sprintf(`,"delivered_at":%q`, message.delivered)
						}
						if message.confirmed != "" {
							delivery += fmt.Sprintf(`,"confirmed_at":%q`, message.confirmed)
						}
						var source legacyTaskWorkflow
						if err := json.Unmarshal([]byte(fmt.Sprintf(`{"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2}],
							"runs":[{"task":"a","kind":"step","place":2,"starts":2,"generation":1,"run":"open","role":%q,"claim":%q,"entry":2,"started_at":%q,"record":{"id":%q}}],
							"claims":[{"token":%q,"session":"ses_kept","generation":2,"state":%q,"role":%q,"serving_generation":%d,"served_entry":1}],
							"deliveries":[%s}]}`, role, token, at, review22658Run, token, state, role, serving, delivery)), &source); err != nil {
							t.Fatal(err)
						}
						queued, queuedErr := source.QueuedTaskRuns(custodyTestIssue)
						_, waits := queued[review22658Run]
						imported, err := convertTaskWorkflow(custodyTestIssue, stage, stage.ID, source, nil)
						kept := "none"
						if attempt := findImportAttempt(imported.Attempts, review22658Run); attempt != nil {
							for _, launch := range attempt.Launches {
								kept = fmt.Sprintf("number %d of %s in %s retired=%t", launch.Number, launch.Agent, launch.Session, launch.Retired)
							}
						} else {
							kept = "NO ATTEMPT"
						}
						t.Errorf("ROW|%s|import's launch: %s|queued message kept=%t(%v)|claim lost=%t|err=%v", name, kept, waits, queuedErr, kept == "none" && !waits, err)
					})
				}
			}
		}
	}
}

func TestReview22658ImportReadsTheStoredRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		version    int
		document   string
		source     string
		role       *record.PlanRole
	}{
		{name: "31 recorded role", generation: 1, version: 3, document: review22658Doc, role: review22658Role("prober", "testing", review22658Listed)},
		{name: "32 no role recorded", generation: 1, version: 3, document: review22658Doc},
		{name: "33 role of an earlier version", generation: 1, version: 2, document: review22658Doc, role: review22658Role("prober", "testing", review22658Listed)},
		{name: "34 role of the never released generation", generation: 0, version: 3, document: review22658Doc, role: review22658Role("prober", "testing", review22658Listed)},
		{name: "35 role of another document", generation: 1, version: 3, document: "dc71e194-aeb3-45ee-991c-29a9859e8cff", role: review22658Role("prober", "testing", review22658Listed)},
		{name: "36 role of a default plan", generation: 1, version: 3, document: review22658Doc, source: "default", role: review22658Role("prober", "testing", review22658Listed)},
		{name: "37 role of another type", generation: 1, version: 3, document: review22658Doc, role: review22658Role("prober", "review", review22658Listed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: custodyTestIssue, Generation: tc.generation, Version: tc.version, Source: record.PlanSourceOwner, ArtifactID: tc.document, GivenAt: time.Now().UTC()}
				if tc.source != "" {
					version.Source = record.PlanSourceDefault
				}
				if err := putLegacyPlan(ctx, tx, version, nil, nil); err != nil {
					return err
				}
				if tc.role != nil {
					role := *tc.role
					role.Issue, role.Generation, role.PlanVersion = custodyTestIssue, tc.generation, tc.version
					if err := record.NewStore().PutPlanRoles(ctx, tx, custodyTestIssue, tc.generation, tc.version, []record.PlanRole{role}); err != nil {
						return err
					}
				}
				_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy) values ($1, 'LEGION', $2::text::uuid, 1,
					'[{"id":"change","role":"implementer","type":"implementation","generation":1,"block_id":"b1","legacy_task":"change","legacy_place":1,"needs":[],"body":"Build."},
					{"id":"converted-probe","role":"prober","type":"testing","generation":1,"legacy_task":"change","legacy_place":2,"needs":["change"],"attests":["change"],"body":"Build."}]',
					jsonb_build_object('plan_versions', jsonb_build_array(jsonb_build_object('generation', 1, 'version', 3, 'source', 'owner', 'artifact_id', $3::text)),
					'tasks', '[{"task":"change","generation":1,"state":"running","block_id":"b1"}]'::jsonb))`, custodyTestIssue, review22658Import, review22658Doc)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			tell := func(step string) string {
				staged, err := ReadStagedTaskImport(ctx, st.Pool(), custodyTestIssue)
				if err != nil || staged.Import.Plan == nil {
					t.Errorf("ROW|%s|%s|err=%v plan=%v", tc.name, step, err, staged.Import.Plan)
					return ""
				}
				bare := staged.Import
				plan := *bare.Plan
				plan.Tasks = slices.Clone(plan.Tasks)
				for i := range plan.Tasks {
					task := &plan.Tasks[i]
					prompt := "none"
					if task.RolePrompt != nil {
						prompt = *task.RolePrompt
					}
					t.Errorf("ROW|%s|%s|task=%s role=%s type=%s model=%q prompt=%q attempts=%d", tc.name, step, task.ID, task.Role, task.Type, task.Model, prompt, len(bare.Attempts))
					task.RolePrompt, task.Model = nil, ""
				}
				bare.Plan = &plan
				body, err := json.Marshal(bare)
				if err != nil {
					t.Fatal(err)
				}
				return string(body)
			}
			before := tell("with the stored roles")
			if _, err := st.Pool().Exec(ctx, `delete from plan_roles`); err != nil {
				t.Fatal(err)
			}
			after := tell("with the roles taken out")
			t.Errorf("ROW|%s|same import but for prompt and model=%t", tc.name, before == after && before != "")
		})
	}
}
