package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type stepsDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

type stepsDocumentRun struct {
	ID           string          `json:"id"`
	PlanID       string          `json:"plan_id"`
	PlanDocument json.RawMessage `json:"plan_document"`
}

type stepsDocumentTask struct {
	Task     string             `json:"task"`
	Document json.RawMessage    `json:"document"`
	Steps    []stepsDocumentRun `json:"steps"`
}

func requireStepsDocument(t *testing.T, label string, raw json.RawMessage, want *stepsDocument) {
	t.Helper()
	if len(raw) == 0 {
		t.Errorf("%s is absent, want %v", label, want)
		return
	}
	var got *stepsDocument
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Errorf("%s = %s: %v", label, raw, err)
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %s, want %+v", label, raw, want)
	}
}

// The first run must keep version 3 even after version 5 is written to the same plan node.
// Ignoring the run's start when choosing the plan makes this test fail on that run.
func TestIssueStepsNameEachRunsPlanDocument(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "LEG", "Plans of runs")
	artifact, firstPlan := uuid.NewString(), uuid.NewString()
	daemon := daemonSessionOf("LEG")
	plan := func(id string, generation, version int, taskIDs ...string) {
		t.Helper()
		tasks := make([]map[string]any, 0, len(taskIDs))
		for _, id := range taskIDs {
			tasks = append(tasks, map[string]any{"id": id, "steps": []string{"implementer"}})
		}
		putPlanRecordOK(t, handler, issue, id, map[string]any{"actor": daemon, "generation": generation,
			"source": "owner", "artifact_id": artifact, "version": version, "tasks": tasks})
	}
	beforePlan := databaseClock(t, database)
	awaitDatabasePast(t, database, beforePlan)
	plan(firstPlan, 1, 3, "t1")
	firstAt := databaseClock(t, database)
	first := startRun(t, handler, "LEG", issue, "t1", "implementer", 1, 1, firstAt)
	unplanned := startRun(t, handler, "LEG", issue, "removed", "implementer", 1, 1, firstAt)
	early := startRun(t, handler, "LEG", issue, "t1", "implementer", 1, 1, beforePlan)
	awaitDatabasePast(t, database, firstAt)
	plan(firstPlan, 1, 5, "t1")
	secondAt := databaseClock(t, database)
	second := startRun(t, handler, "LEG", issue, "t1", "implementer", 1, 1, secondAt)
	plan(uuid.NewString(), 2, 7, "t1", "t2")
	third := startRun(t, handler, "LEG", issue, "t1", "implementer", 1, 2, databaseClock(t, database))

	wantRuns := map[string]*stepsDocument{
		early: nil, first: {artifact, 3}, unplanned: {artifact, 3},
		second: {artifact, 5}, third: {artifact, 7},
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read steps: %d %s", response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Tasks []stepsDocumentTask `json:"tasks"`
	}](t, response)
	if len(read.Tasks) != 3 {
		t.Fatalf("tasks = %+v, want t1, t2 and removed", read.Tasks)
	}
	seen := map[string]bool{}
	seenTasks := map[string]bool{}
	for _, task := range read.Tasks {
		seenTasks[task.Task] = true
		switch task.Task {
		case "t1", "t2":
			requireStepsDocument(t, "task "+task.Task+" document", task.Document, &stepsDocument{artifact, 7})
		case "removed":
			requireStepsDocument(t, "removed task document", task.Document, nil)
		default:
			t.Errorf("unexpected task %q", task.Task)
		}
		for _, run := range task.Steps {
			document, ok := wantRuns[run.ID]
			if !ok {
				t.Errorf("unexpected run %q", run.ID)
				continue
			}
			seen[run.ID] = true
			requireStepsDocument(t, "run "+run.ID+" plan_document", run.PlanDocument, document)
			if run.ID == early && run.PlanID != "" {
				t.Errorf("run before the first plan has plan_id %q, want it omitted", run.PlanID)
			}
		}
	}
	if len(seenTasks) != 3 || !seenTasks["t1"] || !seenTasks["t2"] || !seenTasks["removed"] {
		t.Errorf("tasks seen = %v, want t1, t2 and removed", seenTasks)
	}
	if len(seen) != len(wantRuns) {
		t.Errorf("runs seen = %v, want %v", seen, wantRuns)
	}

	defaults := createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "Default plan"}, "alice").Key
	defaultPlanID := uuid.NewString()
	putPlanRecordOK(t, handler, defaults, defaultPlanID, defaultPlanBody(daemon, 1))
	defaultAt := databaseClock(t, database)
	defaultRun := startRun(t, handler, "LEG", defaults, "default", "planner", 1, 1, defaultAt)
	answer := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+defaults+"/steps", nil, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("read default steps: %d %s", answer.Code, answer.Body.String())
	}
	defaultTasks := decodeBody[struct {
		Tasks []stepsDocumentTask `json:"tasks"`
	}](t, answer).Tasks
	if len(defaultTasks) != 1 || len(defaultTasks[0].Steps) != 1 {
		t.Fatalf("default tasks = %+v", defaultTasks)
	}
	requireStepsDocument(t, "default task document", defaultTasks[0].Document, nil)
	requireStepsDocument(t, "default run plan_document", defaultTasks[0].Steps[0].PlanDocument, nil)
	if got := defaultTasks[0].Steps[0].PlanID; got != defaultPlanID {
		t.Errorf("default run plan_id = %q, want %q", got, defaultPlanID)
	}

	t.Run("default run after owner plan", func(t *testing.T) {
		awaitDatabasePast(t, database, defaultAt)
		putPlanRecordOK(t, handler, defaults, defaultPlanID, map[string]any{"actor": daemon, "generation": 1,
			"source": "owner", "artifact_id": artifact, "version": 1,
			"tasks": []map[string]any{{"id": "t1", "steps": []string{"implementer"}}}})
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+defaults+"/steps", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read steps after owner plan: %d %s", response.Code, response.Body.String())
		}
		page := decodeBody[struct {
			Items []stepsDocumentRun `json:"items"`
		}](t, response)
		if len(page.Items) != 1 || page.Items[0].ID != defaultRun {
			t.Fatalf("runs after owner plan = %+v, want run %s", page.Items, defaultRun)
		}
		requireStepsDocument(t, "default run plan_document after owner plan", page.Items[0].PlanDocument, nil)
		if got := page.Items[0].PlanID; got != defaultPlanID {
			t.Errorf("default run plan_id after owner plan = %q, want %q", got, defaultPlanID)
		}
	})

	// The v2 pages carry the same task and run values, not a second provenance read.
	for _, route := range []string{"step-tasks", "steps"} {
		response := dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/issues/%s/%s", issue, route), nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("read v2 %s: %d %s", route, response.Code, response.Body.String())
			continue
		}
		if route == "step-tasks" {
			page := decodeBody[struct {
				Items []stepsDocumentTask `json:"items"`
			}](t, response)
			if !reflect.DeepEqual(page.Items, read.Tasks) {
				t.Errorf("v2 tasks = %+v, want %+v", page.Items, read.Tasks)
			}
		} else {
			page := decodeBody[struct {
				Items []stepsDocumentRun `json:"items"`
			}](t, response)
			if len(page.Items) != len(wantRuns) {
				t.Errorf("v2 runs = %+v, want %d", page.Items, len(wantRuns))
			}
			for _, run := range page.Items {
				document, ok := wantRuns[run.ID]
				if !ok {
					t.Errorf("unexpected v2 run %q", run.ID)
					continue
				}
				requireStepsDocument(t, "v2 run "+run.ID+" plan_document", run.PlanDocument, document)
			}
		}
	}
}

// A run without a start uses the newest plan of its own generation, not the newest generation.
func TestIssueStepsRunWithoutStartTakesItsGenerationsNewestPlan(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "Run with no start")
	artifact, node := uuid.NewString(), uuid.NewString()
	daemon := daemonSessionOf("LEG")
	for _, version := range []int{3, 5} {
		putPlanRecordOK(t, handler, issue, node, map[string]any{"actor": daemon, "generation": 1, "source": "owner",
			"artifact_id": artifact, "version": version, "tasks": []map[string]any{{"id": "t1", "steps": []string{"implementer"}}}})
	}
	putPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{"actor": daemon, "generation": 2, "source": "owner",
		"artifact_id": artifact, "version": 7, "tasks": []map[string]any{{"id": "t1", "steps": []string{"implementer"}}}})
	id := uuid.NewString()
	putStepOK(t, handler, issue, id, map[string]any{"actor": daemon, "task": "t1", "step": 1, "kind": "step", "role": "implementer", "generation": 1})
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read steps: %d %s", response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Tasks []stepsDocumentTask `json:"tasks"`
	}](t, response)
	if len(read.Tasks) != 1 || len(read.Tasks[0].Steps) != 1 {
		t.Fatalf("tasks = %+v", read.Tasks)
	}
	requireStepsDocument(t, "run without start plan_document", read.Tasks[0].Steps[0].PlanDocument, &stepsDocument{artifact, 5})
}

func TestIssueStepsKeepThePlanRecordedBeforeItsPlanWrite(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "LEG", "Run received before its plan")
	daemon := daemonSessionOf("LEG")
	runID, planID, artifact := uuid.NewString(), uuid.NewString(), uuid.NewString()
	started := databaseClock(t, database)
	taken := model.StepPlanDocument{ArtifactID: artifact, Version: 3}
	putStepOK(t, handler, issue, runID, withFields(stepIdentity(daemon), map[string]any{
		"started_at": started, "plan_id": planID, "plan_document": taken,
	}))

	// Dispatch first receives the plan after the run started, at a version the run did not take.
	awaitDatabasePast(t, database, started)
	current := model.StepPlanDocument{ArtifactID: artifact, Version: 5}
	putPlanRecordOK(t, handler, issue, planID, map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": artifact, "version": 5,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer"}}},
	})
	route := "/api/v2/issues/" + issue + "/steps/" + runID
	ended := sessionRequest(t, handler, http.MethodPut, route, map[string]any{
		"actor": daemon, "ended_at": databaseClock(t, database), "result": "passed",
	})
	if ended.Code != http.StatusOK {
		t.Fatalf("end the run: %d %s", ended.Code, ended.Body.String())
	}
	changed := sessionRequest(t, handler, http.MethodPut, route, map[string]any{
		"actor": daemon, "plan_id": uuid.NewString(), "plan_document": current,
	})
	if changed.Code != http.StatusOK {
		t.Fatalf("repeat the write with other provenance: %d %s", changed.Code, changed.Body.String())
	}

	tasks := readSteps(t, handler, issue).Tasks
	if len(tasks) != 1 || tasks[0].Task != "default" || len(tasks[0].Steps) != 1 {
		t.Fatalf("read tasks with the run: %+v", tasks)
	}
	if got := tasks[0].Document; got == nil || *got != current {
		t.Errorf("task document = %+v, want %+v", got, current)
	}
	run := tasks[0].Steps[0]
	if run.ID != runID || run.Result != "passed" || run.PlanID != planID || run.PlanDocument == nil || *run.PlanDocument != taken {
		t.Errorf("run = %s, want %s passed with plan %s document %+v", asJSON(t, run), runID, planID, taken)
	}

	// A sparse body cannot reuse the stored plan_id to make an otherwise invalid write a no-op.
	missingID := sessionRequest(t, handler, http.MethodPut, route, map[string]any{
		"actor": daemon, "plan_document": taken,
	})
	if code, _ := refusalOf(t, missingID); missingID.Code != http.StatusBadRequest || code != apicode.StepInput.Name() {
		t.Errorf("write document without plan_id: %d %s, want 400 STEP_INPUT", missingID.Code, missingID.Body.String())
	}
}

func TestIssueStepsDoNotAttachADocumentToARecordedDefaultPlan(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "Run of a documentless plan")
	daemon := daemonSessionOf("LEG")
	runID, planID, artifact := uuid.NewString(), uuid.NewString(), uuid.NewString()
	putStepOK(t, handler, issue, runID, stepIdentity(daemon))
	route := "/api/v2/issues/" + issue + "/steps/" + runID
	recorded := sessionRequest(t, handler, http.MethodPut, route, map[string]any{"actor": daemon, "plan_id": planID})
	if recorded.Code != http.StatusOK {
		t.Fatalf("record the default plan: %d %s", recorded.Code, recorded.Body.String())
	}

	// Without a start, the fallback would select this owner's plan of the same generation.
	putPlanRecordOK(t, handler, issue, planID, map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": artifact, "version": 5,
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer"}}},
	})
	putStepOK(t, handler, issue, runID, map[string]any{
		"actor": daemon, "plan_id": planID, "plan_document": model.StepPlanDocument{ArtifactID: artifact, Version: 5},
	})
	answer := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps", nil, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("read the default run: %d %s", answer.Code, answer.Body.String())
	}
	runs := decodeBody[struct {
		Items []stepsDocumentRun `json:"items"`
	}](t, answer).Items
	if len(runs) != 1 || runs[0].ID != runID || runs[0].PlanID != planID {
		t.Fatalf("runs = %+v, want run %s of plan %s", runs, runID, planID)
	}
	requireStepsDocument(t, "recorded default run plan_document", runs[0].PlanDocument, nil)
}

func TestIssueStepWritesRefuseInvalidPlanProvenance(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "LEG", "A malformed plan reference")
	daemon := daemonSessionOf("LEG")
	plan, artifact := uuid.NewString(), uuid.NewString()
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"bad plan ID", map[string]any{"plan_id": "not-a-uuid"}},
		{"empty plan ID", map[string]any{"plan_id": ""}},
		{"document without plan ID", map[string]any{"plan_document": model.StepPlanDocument{ArtifactID: artifact, Version: 3}}},
		{"bad artifact ID", map[string]any{"plan_id": plan, "plan_document": model.StepPlanDocument{ArtifactID: "not-a-uuid", Version: 3}}},
		{"missing document version", map[string]any{"plan_id": plan, "plan_document": map[string]any{"artifact_id": artifact}}},
		{"negative document version", map[string]any{"plan_id": plan, "plan_document": model.StepPlanDocument{ArtifactID: artifact, Version: -1}}},
	} {
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix+"/"+tc.name, func(t *testing.T) {
				route := prefix + "/issues/" + issue + "/steps/" + uuid.NewString()
				refused := sessionRequest(t, handler, http.MethodPut, route, withFields(stepIdentity(daemon), tc.fields))
				if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.StepInput.Name() {
					t.Errorf("write invalid plan provenance: %d %s, want 400 STEP_INPUT", refused.Code, refused.Body.String())
				}
			})
		}
	}
	if got := readSteps(t, handler, issue).Tasks; len(got) != 0 {
		t.Errorf("refused writes made tasks: %+v", got)
	}
}
