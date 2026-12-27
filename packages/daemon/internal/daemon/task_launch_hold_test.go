package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	return &workflowRuntime{pool: h.st.Pool(), bootStore: h.st, dispatch: h.client, dispatchProject: "LEGION", projectID: "legion",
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
			Msg        string `json:"msg"`
			HeldTask   string `json:"held_task"`
			Conversion string `json:"conversion"`
		}
		if line == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			h.t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry.Msg == personHoldRefusalLine && entry.HeldTask == held && entry.Conversion != "" {
			n++
		}
	}
	return n
}

func (h *heldLaunchRig) releaseByPersonsTodo() {
	h.t.Helper()
	events := &lifecycleEvents{}
	queue := lifecycleQueue(h.t, h.st, lifecycleServer(h.t, events))
	events.move(4, `{"kind":"user","id":"alice"}`, "todo")
	if err := queue.reconcile(h.t.Context(), intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: 4, Event: 4}); err != nil {
		h.t.Fatal(err)
	}
}

func TestAPersonHoldOfOneTaskRefusesItsLaunchesAndLetsItsSiblingLaunch(t *testing.T) {
	t.Parallel()
	const converted = "converted-0cc175b9c0f1b6a831c399e269772661"
	h := newHeldLaunchRig(t, "build", converted, "check")
	if _, err := h.st.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', '3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab', 1, $2::jsonb, '{}'::jsonb)`, custodyTestIssue,
		`[{"id":"build","role":"implementer","generation":1,"legacy_task":"build","legacy_place":1},
		  {"id":"`+converted+`","role":"tester","generation":1,"legacy_task":"build","legacy_place":2},
		  {"id":"check","role":"implementer","generation":1,"legacy_task":"check","legacy_place":1}]`); err != nil {
		t.Fatal(err)
	}
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "build", "escalated")

	w := h.runtime()
	for _, task := range []string{"build", converted, "check"} {
		h.launch(w, task)
	}
	h.wantSpawns("while task build is held for a person", map[string]int{"build": 0, converted: 0, "check": 1})
	if n := h.refusalsLogged("build"); n != 2 {
		t.Fatalf("refusals logged with task build's hold = %d, want one for each of its two steps", n)
	}

	restarted := h.runtime()
	h.launch(restarted, "build")
	h.launch(restarted, converted)
	h.wantSpawns("after a restart over the same store", map[string]int{"build": 0, converted: 0, "check": 1})

	h.releaseByPersonsTodo()
	h.launch(restarted, "build")
	h.launch(restarted, "check")
	h.wantSpawns("after a person's todo released the hold", map[string]int{"build": 1, converted: 0, "check": 1})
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

	restarted := h.runtime()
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

func TestTheGateFindsTheLegacyTaskOfAnImportedKey(t *testing.T) {
	t.Parallel()
	stage := store.TaskWorkflowImportStage{ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Tasks: json.RawMessage(`[
		{"id":"build","legacy_task":"build","legacy_place":1},
		{"id":"converted-0cc175b9c0f1b6a831c399e269772661","legacy_task":"build","legacy_place":2},
		{"id":"check","legacy_task":"check","legacy_place":1}]`)}
	holds := []store.PersonHold{{Task: "build"}}
	for key, want := range map[string]string{
		"build": "build",
		"converted-0cc175b9c0f1b6a831c399e269772661": "build",
		"check": "check",
		"converted-" + importUUID(stage.ID, "merge/build"): "build",
		"converted-" + importUUID(stage.ID, "retro/build"): "build",
		"native": "native",
	} {
		got, err := importedLegacyTask(stage, key, holds)
		if err != nil || got != want {
			t.Fatalf("legacy task of %s = %q (%v), want %q", key, got, err, want)
		}
	}
	if got, err := importedLegacyTask(store.TaskWorkflowImportStage{}, "converted-x", holds); err != nil || got != "converted-x" {
		t.Fatalf("legacy task of a key with no import = %q (%v), want the key itself", got, err)
	}
}
