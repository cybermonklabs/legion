package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type heldTaskClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	mu            sync.Mutex
	takes         []string
	confirmations map[string]int
}

func (c *heldTaskClient) TakeTask(_ context.Context, _, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.takes = append(c.takes, task)
	return dispatch.TaskGrant{Task: task, TeamRun: take.TeamRun, Attempt: uuid.NewSHA1(uuid.NameSpaceOID, []byte(task)).String()}, nil
}

func (c *heldTaskClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.confirmations[attempt]++
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

func (c *heldTaskClient) taken() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.takes...)
}

type heldLaunchRig struct {
	t        *testing.T
	st       *store.Store
	issue    *issueRig
	client   *heldTaskClient
	logs     *bytes.Buffer
	team     string
	attempts map[string]string
}

func newHeldLaunchRig(t *testing.T, tasks ...string) *heldLaunchRig {
	t.Helper()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	h := &heldLaunchRig{t: t, st: st, issue: r, client: &heldTaskClient{confirmations: map[string]int{}}, logs: &bytes.Buffer{},
		attempts: map[string]string{}}
	for _, task := range tasks {
		take, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, task, 5)
		if err != nil {
			t.Fatal(err)
		}
		attempt := uuid.NewSHA1(uuid.NameSpaceOID, []byte(task)).String()
		if err := st.RecordTaskTake(t.Context(), take, attempt); err != nil {
			t.Fatal(err)
		}
		h.team, h.attempts[task] = take.TeamRun, attempt
	}
	return h
}

func (h *heldLaunchRig) runtime() *workflowRuntime {
	return h.runtimeOn(h.st)
}

func (h *heldLaunchRig) rebooted() *workflowRuntime {
	return h.runtimeOn(openOutboxStore(h.t, h.st.Pool()))
}

func (h *heldLaunchRig) runtimeOn(st *store.Store) *workflowRuntime {
	return &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: h.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: h.issue.sup}, log: slog.New(slog.NewJSONHandler(h.logs, nil))}
}

func (h *heldLaunchRig) snapshot() dispatch.WorkflowSnapshot {
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	for task, attempt := range h.attempts {
		snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: attempt, TaskKey: task, TeamRun: h.team,
			Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}, Current: true})
	}
	return snapshot
}

func (h *heldLaunchRig) launch(w *workflowRuntime, task string) {
	h.t.Helper()
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: h.team, Attempt: h.attempts[task], LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(h.t.Context(), h.snapshot(), slot); err != nil {
		h.t.Fatalf("launch task %s: %v", task, err)
	}
}

func (h *heldLaunchRig) offer(w *workflowRuntime, task string) {
	h.t.Helper()
	if err := w.launchSelectedTask(h.t.Context(), h.snapshot(), dispatch.WorkflowTaskSlot{Key: task, Ready: true, ReadinessRevision: 7}); err != nil {
		h.t.Fatalf("offer task %s: %v", task, err)
	}
}

func (h *heldLaunchRig) worker(task string) (claim.Token, bool) {
	h.t.Helper()
	launch, found, err := h.st.LatestTaskLaunch(h.t.Context(), custodyTestIssue, task, h.attempts[task])
	if err != nil {
		h.t.Fatal(err)
	}
	return launch.Claim, found
}

func (h *heldLaunchRig) spawns(task string) int {
	h.t.Helper()
	worker, found := h.worker(task)
	if !found {
		return 0
	}
	n := 0
	for _, call := range h.issue.rt.CallsOf("Spawn") {
		if call.Spec.Claim == worker {
			n++
		}
	}
	return n
}

func (h *heldLaunchRig) wantSpawns(when string, want map[string]int) {
	h.t.Helper()
	for task, n := range want {
		if got := h.spawns(task); got != n {
			h.t.Fatalf("%s: task %s spawned %d processes, want %d", when, task, got, n)
		}
	}
}

func (h *heldLaunchRig) refusalsLogged(held string) int {
	h.t.Helper()
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(h.logs.String()), "\n") {
		var entry struct {
			HeldTask   *string `json:"held_task"`
			Hold       int64   `json:"hold"`
			Conversion string  `json:"conversion"`
		}
		if line == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			h.t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry.HeldTask != nil && *entry.HeldTask == held && entry.Hold != 0 && entry.Conversion != "" {
			n++
		}
	}
	return n
}

func (h *heldLaunchRig) claimsOfTheIssue() []string {
	h.t.Helper()
	rows, err := h.st.Pool().Query(h.t.Context(), `select token from claims where issue = $1 order by token`, custodyTestIssue)
	if err != nil {
		h.t.Fatal(err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatal(err)
	}
	return tokens
}

func (h *heldLaunchRig) releaseByPersonsTodo() {
	h.t.Helper()
	events := &lifecycleEvents{}
	queue := lifecycleQueue(h.t, h.st, lifecycleServer(h.t, events))
	events.move(4, `{"kind":"user","id":"alice"}`, "todo", "")
	if err := queue.reconcile(h.t.Context(), intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: 4, Event: 4}); err != nil {
		h.t.Fatal(err)
	}
}

const heldImportID = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"

const heldImportStepTwo = "converted-0cc175b9c0f1b6a831c399e269772661"

var heldImportRuns = map[string]string{
	"1816ef6e-6fec-404e-a875-0676e003dfb2": "build",
	"b9e7392a-2425-44a6-b64a-172f8e2ad45d": "build",
	"295aa217-de4a-4dcc-b399-bbfec8774b3b": "check",
}

func convertedHeldImport(t *testing.T) (store.TaskWorkflowImportStage, map[string]string) {
	t.Helper()
	stage := store.TaskWorkflowImportStage{ID: heldImportID, Generation: 1, Tasks: json.RawMessage(`[
		{"id":"build","role":"implementer","generation":1,"legacy_task":"build","legacy_place":1},
		{"id":"` + heldImportStepTwo + `","role":"tester","generation":1,"legacy_task":"build","legacy_place":2},
		{"id":"check","role":"implementer","generation":1,"legacy_task":"check","legacy_place":1}]`)}
	var source legacyTaskWorkflow
	if err := json.Unmarshal([]byte(`{"runs":[
		{"task":"build","kind":"merge","place":3,"starts":1,"generation":1,"run":"closed","role":"merger",
			"record":{"id":"1816ef6e-6fec-404e-a875-0676e003dfb2"}},
		{"task":"build","kind":"retro","place":4,"starts":1,"generation":1,"run":"closed","role":"retro",
			"record":{"id":"b9e7392a-2425-44a6-b64a-172f8e2ad45d"}},
		{"task":"check","kind":"merge","place":2,"starts":1,"generation":1,"run":"closed","role":"merger",
			"record":{"id":"295aa217-de4a-4dcc-b399-bbfec8774b3b"}}]}`), &source); err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow(custodyTestIssue, stage, "6d0b3c1e-0f4e-4c55-9a3b-8f2f5b1d7a10", source, nil)
	if err != nil {
		t.Fatal(err)
	}
	created := map[string]string{}
	for _, attempt := range imported.Attempts {
		if legacy, found := heldImportRuns[attempt.ID]; found && !slices.Contains([]string{"build", heldImportStepTwo, "check"}, attempt.Task) {
			created[attempt.Task] = legacy
		}
	}
	if len(created) != len(heldImportRuns) {
		t.Fatalf("the import made tasks %v for the three merge and retro runs, want one new task for each", created)
	}
	if stage.Payload, err = json.Marshal(imported); err != nil {
		t.Fatal(err)
	}
	return stage, created
}

func TestAPersonHoldOfOneTaskRefusesItsLaunchesAndLetsItsSiblingLaunch(t *testing.T) {
	t.Parallel()
	stage, created := convertedHeldImport(t)
	var buildMerges, checkMerge []string
	for key, legacy := range created {
		if legacy == "build" {
			buildMerges = append(buildMerges, key)
		} else {
			checkMerge = append(checkMerge, key)
		}
	}
	held := append([]string{"build", heldImportStepTwo}, buildMerges...)
	free := append([]string{"check"}, checkMerge...)
	h := newHeldLaunchRig(t, append(slices.Clone(held), free...)...)
	if _, err := h.st.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
		values ($1, 'LEGION', $2, 1, $3::jsonb, '{}'::jsonb, $4::jsonb)`, custodyTestIssue, stage.ID, string(stage.Tasks), string(stage.Payload)); err != nil {
		t.Fatal(err)
	}
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "build", "escalated")
	spawns := func(n int, tasks []string, want map[string]int) map[string]int {
		for _, task := range tasks {
			want[task] = n
		}
		return want
	}

	w := h.runtime()
	for _, task := range append(slices.Clone(held), free...) {
		h.launch(w, task)
	}
	h.wantSpawns("while task build is held for a person", spawns(0, held, spawns(1, free, map[string]int{})))
	if n := h.refusalsLogged("build"); n != len(held) {
		t.Fatalf("refusals logged with task build's hold = %d, want one for each of its %d tasks", n, len(held))
	}
	var workers []string
	for _, task := range free {
		worker, _ := h.worker(task)
		workers = append(workers, string(worker))
	}
	slices.Sort(workers)
	if got := h.claimsOfTheIssue(); !slices.Equal(got, workers) {
		t.Fatalf("claims of %s = %q, want only the workers of the tasks no hold covers, %q: a held task has no claim", custodyTestIssue, got, workers)
	}

	rebooted := h.rebooted()
	for _, task := range held {
		h.launch(rebooted, task)
	}
	h.wantSpawns("after a reboot over the same store", spawns(0, held, spawns(1, free, map[string]int{})))

	h.releaseByPersonsTodo()
	h.launch(rebooted, "build")
	h.launch(rebooted, buildMerges[0])
	h.wantSpawns("after a person's todo released the hold", map[string]int{"build": 1, buildMerges[0]: 1, heldImportStepTwo: 0, "check": 1})
}

func TestAPersonHoldOfTheIssueRefusesEveryTaskAndEveryTake(t *testing.T) {
	t.Parallel()
	h := newHeldLaunchRig(t, "build", "check")
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "", "")
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 0, "earlier", "")

	w := h.runtime()
	h.launch(w, "build")
	h.launch(w, "check")
	h.offer(w, "plan")
	h.wantSpawns("while the issue is held for a person", map[string]int{"build": 0, "check": 0})
	if taken := h.client.taken(); len(taken) != 0 {
		t.Fatalf("Dispatch was asked to take %q while the issue is held, want nothing", taken)
	}
	if _, pending, err := h.st.PendingTaskTake(t.Context(), custodyTestIssue, "plan"); err != nil || pending {
		t.Fatalf("a take of task plan is pending=%t (%v), want none saved while the issue is held", pending, err)
	}

	restarted := h.rebooted()
	h.launch(restarted, "build")
	h.offer(restarted, "plan")
	h.wantSpawns("after a restart over the same store", map[string]int{"build": 0, "check": 0})

	h.releaseByPersonsTodo()
	h.launch(restarted, "build")
	h.launch(restarted, "check")
	h.offer(restarted, "plan")
	h.wantSpawns("after a person's todo released the hold", map[string]int{"build": 1, "check": 1})
	if taken := h.client.taken(); len(taken) != 1 || taken[0] != "plan" {
		t.Fatalf("Dispatch was asked to take %q after the release, want task plan once", taken)
	}
}

func TestAPersonHoldOfTheIssueRefusesATakeSavedBeforeItAndKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		slot dispatch.WorkflowTaskSlot
	}{
		{name: "the slot no longer offered", slot: dispatch.WorkflowTaskSlot{Key: "plan"}},
		{name: "the slot offered again", slot: dispatch.WorkflowTaskSlot{Key: "plan", Ready: true, ReadinessRevision: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldLaunchRig(t)
			if _, err := h.st.ReserveTaskTake(t.Context(), custodyTestIssue, "plan", 5); err != nil {
				t.Fatal(err)
			}
			seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "", "")
			send := func(w *workflowRuntime) {
				t.Helper()
				if err := w.launchSelectedTask(t.Context(), h.snapshot(), tc.slot); err != nil {
					t.Fatalf("send the saved take of task plan: %v", err)
				}
			}

			send(h.runtime())
			send(h.rebooted())

			if taken := h.client.taken(); len(taken) != 0 {
				t.Fatalf("Dispatch was asked to take %q while the issue is held for a person, want the saved take not sent", taken)
			}
			if saved, pending, err := h.st.PendingTaskTake(t.Context(), custodyTestIssue, "plan"); err != nil || !pending || saved.Attempt != "" {
				t.Fatalf("the saved take of task plan is pending=%t with attempt %q (%v), want it kept unsent", pending, saved.Attempt, err)
			}

			h.releaseByPersonsTodo()
			send(h.rebooted())

			if taken := h.client.taken(); len(taken) != 1 || taken[0] != "plan" {
				t.Fatalf("Dispatch was asked to take %q after the release, want the saved take of task plan sent once", taken)
			}
		})
	}
}

func TestAPersonHoldOfOneTaskLeavesItsRunningSiblingRunning(t *testing.T) {
	t.Parallel()
	h := newHeldLaunchRig(t, "build", "check")
	h.launch(h.runtime(), "check")
	h.wantSpawns("before the hold", map[string]int{"check": 1})
	worker, _ := h.worker("check")
	m, unpin, found, err := h.issue.sup.MachineOf(t.Context(), worker)
	if err != nil || !found {
		t.Fatalf("the machine of task check's worker: found=%t, %v", found, err)
	}
	defer unpin()
	running := m.View().Claim.Locator
	if running == nil {
		t.Fatal("task check's worker has no process before the hold")
	}
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "build", "escalated")

	w := h.rebooted()
	h.launch(w, "build")
	h.launch(w, "check")
	h.wantSpawns("while task build is held for a person", map[string]int{"build": 0, "check": 1})
	for _, method := range []string{"Stop", "Resume"} {
		for _, call := range h.issue.rt.CallsOf(method) {
			if call.Locator.Claim == worker || call.Spec.Claim == worker {
				t.Fatalf("the runtime was asked to %s task check's worker while task build is held: %+v", method, call)
			}
		}
	}
	if c := m.View().Claim; c.Locator == nil || c.Locator.Incarnation != running.Incarnation || !c.ProcessEndedAt().IsZero() {
		t.Fatalf("task check's worker after task build's hold = %+v, want its process %s still running", c.Locator, running.Incarnation)
	}
}

func outsideLaunchUnderHold(t *testing.T, hold func(st *store.Store)) (spawns, confirmations int32) {
	t.Helper()
	const sourceIssue, attemptID = "LEGION-210", "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	for _, statement := range []string{
		`insert into slots (issue, index, admitted_at) values ('LEGION-209', 0, now())`,
		`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-210', 'LEGION', 'LEGION-210', 'The source', 'implementing', 1, 'in_progress', 'B', 1)`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	hold(st)
	teamJSON := fmt.Sprintf(`{"issue":"LEGION-209","project":"LEGION","open":true,"labeled":true,"status":"in_progress",
		"plan_task":{"id":"@plan","key":"@plan","attempt":"plan-attempt","team_run":%[1]q},
		"attempts":[{"id":"plan-attempt","task":"@plan","task_key":"@plan","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true}]}`, team.TeamRun)
	sourceJSON := fmt.Sprintf(`{"issue":"LEGION-210","project":"LEGION","open":true,"status":"in_progress",
		"repository":"example/project","plan":{"tasks":[{"id":"build","role":"generator","type":"implementation","role_prompt":"Build the generated client."}]},
		"tasks":[{"id":"build","key":"build","role":"generator","attempt":%[2]q,"team_run":%[1]q,"readiness_revision":7,"launch_ready":true}],
		"attempts":[{"id":%[2]q,"task":"build","task_key":"build","team_project":"LEGION","team_issue":"LEGION-209","team_run":%[1]q,"current":true,"definition":{"id":"build","role":"generator","type":"implementation","role_prompt":"Build the generated client."}}]}`, team.TeamRun, attemptID)
	var source dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(sourceJSON), &source); err != nil {
		t.Fatal(err)
	}
	var confirmed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/LEGION-209/workflow":
			_, _ = fmt.Fprint(w, teamJSON)
		case "GET /api/v2/issues/LEGION-210/workflow":
			_, _ = fmt.Fprint(w, sourceJSON)
		case "PUT /api/v2/issues/LEGION-210/runs/" + attemptID + "/launches/1":
			confirmed.Add(1)
			_ = json.NewEncoder(w).Encode(report.Confirmation{Placement: &report.Placement{Repository: "example/project", Workspace: "issue", PlaceKey: sourceIssue}})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}
	for range 2 {
		if err := work.applyOutsideTasks(ctx, source, client); err != nil {
			t.Fatal(err)
		}
	}
	return int32(len(rig.rt.CallsOf("Spawn"))), confirmed.Load()
}

func TestAPersonHoldRefusesTheLaunchOfAnOutsideTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		hold   func(st *store.Store)
		spawns int32
	}{
		{name: "no hold", hold: func(*store.Store) {}, spawns: 1},
		{name: "a hold of the team issue", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "") }},
		{name: "a hold of the source task", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), "LEGION-210", 1, "build", "escalated") }},
		{name: "a hold of the source issue", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), "LEGION-210", 1, "", "") }},
		{name: "a hold of another task of the team issue", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "build", "") },
			spawns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spawns, confirmations := outsideLaunchUnderHold(t, tc.hold)
			if spawns != tc.spawns || (spawns == 0) != (confirmations == 0) {
				t.Fatalf("the outside task spawned %d processes after %d launch confirmations, want %d processes", spawns, confirmations, tc.spawns)
			}
		})
	}
}

func TestAPersonHoldRefusesTheArchitectsTake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		hold       func(st *store.Store)
		refusal    string
		freshness  int32
		sourceRead int32
	}{
		{name: "no hold", hold: func(*store.Store) {}, refusal: "is not ready for this team", freshness: 1, sourceRead: 1},
		{name: "a hold of the team issue", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "") },
			refusal: "LEGION-209 waits for a person"},
		{name: "a hold of the source task", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), "LEGION-210", 1, "build", "") },
			refusal: `LEGION-210 task "build" waits for a person`, freshness: 1, sourceRead: 1},
		{name: "a hold of another task of the team issue", hold: func(st *store.Store) { seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "build", "") },
			refusal: "is not ready for this team", freshness: 1, sourceRead: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			for _, statement := range []string{
				`insert into slots (issue, index, admitted_at) values ('LEGION-209', 0, now())`,
				`insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
					values ('LEGION-210', 'LEGION', 'LEGION-210', 'The source', 'implementing', 1, 'in_progress', 'B', 1)`,
			} {
				if _, err := st.Pool().Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			tc.hold(st)
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path != "GET /api/v2/issues/LEGION-210/workflow" {
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				reads.Add(1)
				writeOutsideTaskTestJSON(t, w, dispatch.WorkflowSnapshot{Issue: "LEGION-210", Project: "LEGION", Open: true,
					Plan: &dispatch.WorkflowPlan{ID: "source-plan", Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}}})
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", log: quietLogger()}
			queue := &taskIssueQueue{work: w, client: client}
			var fresh atomic.Int32
			s := supervision{log: quietLogger()}
			_, err := s.takeOriginalTask(ctx, queue, supervise.Claim{Project: "legion", Issue: custodyTestIssue, Session: "ses_architect",
				Role: claim.RoleArchitect}, "LEGION-210", "build", func() error { fresh.Add(1); return nil })
			if !errors.Is(err, api.ErrTaskTakeRefused) || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("the take = %v, want a refusal naming %q", err, tc.refusal)
			}
			if fresh.Load() != tc.freshness || reads.Load() != tc.sourceRead {
				t.Fatalf("the take checked the architect's freshness %d times and read the source %d times, want %d and %d",
					fresh.Load(), reads.Load(), tc.freshness, tc.sourceRead)
			}
		})
	}
}

func TestAWorkerWhoseClaimIsHeldDoesNotLaunchAndKeepsItsTake(t *testing.T) {
	t.Parallel()
	observed := newHeldLaunchRig(t, "build")
	observed.launch(observed.runtime(), "build")
	worker, found := observed.worker("build")
	if !found || observed.spawns("build") != 1 {
		t.Fatal("the control store did not launch task build, so its worker's claim is unknown")
	}

	h := newHeldLaunchRig(t, "build", "check")
	seedClaimHold(t, h.st.Pool(), worker, custodyTestIssue, claim.RoleImplementer)
	before, err := h.st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
	if err != nil || before.Attempt != h.attempts["build"] {
		t.Fatalf("task build's take = %+v (%v), want it recorded with its attempt", before, err)
	}
	for _, w := range []*workflowRuntime{h.runtime(), h.runtime()} {
		h.launch(w, "build")
		h.launch(w, "check")
	}
	h.wantSpawns("while the worker's claim is held", map[string]int{"build": 0, "check": 1})
	if _, found := h.worker("build"); found {
		t.Fatal("a launch of task build was reserved while its worker's claim is held")
	}
	after, err := h.st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
	if err != nil || after != before {
		t.Fatalf("task build's take after the refusals = %+v (%v), want it unchanged: %+v", after, err, before)
	}
	if n := h.client.confirmations[h.attempts["build"]]; n != 0 {
		t.Fatalf("Dispatch confirmed %d launches of the held worker's task, want none", n)
	}

	if _, err := h.st.Pool().Exec(t.Context(), `update claim_holds set consumed_at = now(), consumed_by = 'operator', consumed_by_session = '',
		consumption_id = 'resume-1' where token = $1`, string(worker)); err != nil {
		t.Fatal(err)
	}
	h.launch(h.runtime(), "build")
	h.wantSpawns("after the claim's hold was consumed", map[string]int{"build": 1, "check": 1})
}

func TestAPendingCallOnTheWorkersProcessRefusesTheTaskLaunchAndKeepsItsTake(t *testing.T) {
	t.Parallel()
	observed := newHeldLaunchRig(t, "build")
	observed.launch(observed.runtime(), "build")
	worker, found := observed.worker("build")
	if !found || observed.spawns("build") != 1 {
		t.Fatal("the control store did not launch task build, so its worker's claim is unknown")
	}
	for _, tc := range []struct {
		name      string
		operation string
		spawns    int
	}{
		{name: "a pending uncertain launch of the worker's claim", operation: "launch_uncertain"},
		{name: "a pending supervise start of the worker's claim", operation: "supervise_start"},
		{name: "no pending call", spawns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldLaunchRig(t, "build")
			if tc.operation != "" {
				if _, err := h.st.Pool().Exec(t.Context(), `insert into effect_reconciliations (conversion_id, operation, project, issue,
						claim_token, incarnation, locator, reason)
					select c.conversion_id, $3, 'legion', $2, $1, 'inc-1', '{"incarnation":"inc-1"}'::jsonb, 'the call may have reached the runtime'
					from upgrade_cutover c where c.state <> 'reversed'`, string(worker), custodyTestIssue, tc.operation); err != nil {
					t.Fatal(err)
				}
			}
			before, err := h.st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			h.launch(h.runtime(), "build")
			h.wantSpawns(tc.name, map[string]int{"build": tc.spawns})
			if tc.spawns != 0 {
				return
			}
			if _, found := h.worker("build"); found {
				t.Fatal("a launch of task build was reserved while a call on its worker's process may still run")
			}
			if after, err := h.st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5); err != nil || after != before {
				t.Fatalf("task build's take after the refusal = %+v (%v), want it unchanged: %+v", after, err, before)
			}
		})
	}
}

func TestTheGateFindsTheLegacyTaskOfEachTaskTheImportMade(t *testing.T) {
	t.Parallel()
	stage, created := convertedHeldImport(t)
	want := map[string]string{"build": "build", heldImportStepTwo: "build", "check": "check", "native": "native"}
	maps.Copy(want, created)
	for key, legacy := range want {
		got, err := importedLegacyTask(stage, key)
		if err != nil || got != legacy {
			t.Fatalf("legacy task of %s = %q (%v), want %q", key, got, err, legacy)
		}
	}
	if got, err := importedLegacyTask(store.TaskWorkflowImportStage{}, "build"); err != nil || got != "build" {
		t.Fatalf("legacy task of a key with no import = %q (%v), want the key itself", got, err)
	}
}

type heldIssueClient struct {
	*heldTaskClient
	snapshot func() dispatch.WorkflowSnapshot
}

func (c heldIssueClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot(), nil
}

func (heldIssueClient) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func TestAResumeOfAHeldWorkersClaimStartsItsTaskOnceWithNoOtherLaunchCall(t *testing.T) {
	t.Parallel()
	observed := newHeldLaunchRig(t, "build")
	observed.launch(observed.runtime(), "build")
	worker, found := observed.worker("build")
	if !found || observed.spawns("build") != 1 {
		t.Fatal("the control store did not launch task build, so its worker's claim is unknown")
	}
	for _, tc := range []struct {
		name   string
		held   bool
		wake   bool
		status int
		code   string
		starts int
	}{
		{name: "a held queued claim", held: true, status: http.StatusOK, starts: 1},
		{name: "a held queued claim whose hold held a wake start", held: true, wake: true, status: http.StatusOK, starts: 1},
		{name: "a claim with no hold", status: http.StatusConflict, code: "CLAIM_NOT_HELD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHeldLaunchRig(t, "build")
			w := h.runtime()
			w.life, w.now = t.Context(), time.Now
			queue, err := newTaskIssueQueue(w, heldIssueClient{heldTaskClient: h.client, snapshot: h.snapshot},
				func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
					return w.launchSelectedTask(ctx, snapshot, dispatch.WorkflowTaskSlot{Key: "build", TeamRun: h.team,
						Attempt: h.attempts["build"], LaunchReady: true, ReadinessRevision: 6})
				})
			if err != nil {
				t.Fatal(err)
			}
			queue.life, w.taskIssues = w.life, queue
			held := ""
			if tc.held {
				held = string(store.HoldByOperator)
			}
			if _, err := h.st.Pool().Exec(t.Context(), `insert into tree_lifecycles (project, tree, epoch, authority)
				values ('legion', $1, 1, 'workflow') on conflict do nothing`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, h.issue.sup, t.Context(), supervise.Claim{Token: worker, Project: "legion",
				Tree: custodyTestIssue, Issue: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 1,
				Session: "ses-held", Held: held})
			if err != nil {
				t.Fatal(err)
			}
			if tc.held {
				if _, err := h.st.Pool().Exec(t.Context(), `insert into claim_holds (conversion_id, token, class, project, tree, issue, role,
						tree_epoch, claim_generation, issue_generation, session, held_at)
					select c.conversion_id, cl.token, 'operator', 'legion', cl.tree, cl.issue, cl.role, cl.tree_epoch, cl.generation, 1,
						cl.session, now()
					from upgrade_cutover c, claims cl where c.state <> 'reversed' and cl.token = $1`, string(worker)); err != nil {
					t.Fatal(err)
				}
			}
			started := func() int {
				n := 0
				for _, call := range append(h.issue.rt.CallsOf("Spawn"), h.issue.rt.CallsOf("Resume")...) {
					if call.Spec.Claim == worker || call.Locator.Claim == worker {
						n++
					}
				}
				return n
			}
			confirmed := func() int {
				h.client.mu.Lock()
				defer h.client.mu.Unlock()
				return h.client.confirmations[h.attempts["build"]]
			}
			if tc.held {
				h.launch(w, "build")
				if tc.wake {
					if err := machine.Handle(t.Context(), supervise.RequestSpawn{Claim: worker}); err != nil {
						t.Fatalf("the wake start of the held worker: %v", err)
					}
					if got := machine.View().Generation; got != 1 {
						t.Fatalf("the held worker's wake start moved it to generation %d before its resume, want it parked at 1", got)
					}
				}
				if n := started(); n != 0 {
					t.Fatalf("the held worker started %d processes before its resume, want none", n)
				}
			}

			server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: h.issue.sup, Project: "legion", DispatchProject: "LEGION",
				OperatorToken: testOperatorToken, Pool: h.st.Pool(), Log: w.log, HoldConsumed: w.claimHoldConsumed})
			request := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims/"+string(worker)+"/resume", nil)
			request.Header.Set("Authorization", "Bearer "+testOperatorToken)
			answer := httptest.NewRecorder()
			server.Handler.ServeHTTP(answer, request)
			if answer.Code != tc.status || !strings.Contains(answer.Body.String(), tc.code) {
				t.Fatalf("the resume of %s answered %d %s, want %d %s", worker, answer.Code, answer.Body, tc.status, tc.code)
			}
			if tc.starts > 0 && !testwait.Holds(30*time.Second, testwait.Poll, func() bool { return started() >= tc.starts && confirmed() == 1 }) {
				_, launched := h.worker("build")
				t.Fatalf("after the resume of %s (%d %s): %d processes started, task launch recorded %t, %d Dispatch confirmations; want one process of task build's launch, confirmed once. The daemon logged:\n%s",
					worker, answer.Code, answer.Body, started(), launched, confirmed(), h.logs.String())
			}
			if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return started() > tc.starts || confirmed() > tc.starts }) {
				t.Fatalf("the resume of %s started %d processes and Dispatch confirmed %d launches, want %d each", worker, started(), confirmed(), tc.starts)
			}
		})
	}
}
