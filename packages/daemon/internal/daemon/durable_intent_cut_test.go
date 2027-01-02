package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// DURABLE_INTENT_CUT_CONTROL=drop-intent deletes or undoes the stored intent while the daemon is
// down, and each test must then fail.
const durableIntentControl = "DURABLE_INTENT_CUT_CONTROL"

var errIntentCut = errors.New("the test cut the daemon between its stored intent and the effect")

type intentCut struct {
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
	reach   sync.Once
	let     sync.Once
}

func newIntentCut(t *testing.T) *intentCut {
	c := &intentCut{reached: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(c.open)
	return c
}

func (c *intentCut) hold(ctx context.Context) error {
	if !c.armed.Load() {
		return nil
	}
	c.reach.Do(func() { close(c.reached) })
	select {
	case <-c.release:
	case <-ctx.Done():
	}
	return errIntentCut
}

func (c *intentCut) open() { c.let.Do(func() { close(c.release) }) }

func dropsIntent(t *testing.T) bool {
	t.Helper()
	switch control := os.Getenv(durableIntentControl); control {
	case "":
		return false
	case "drop-intent":
		return true
	default:
		t.Fatalf("unknown %s %q", durableIntentControl, control)
		return false
	}
}

func controlFailed(t *testing.T) {
	t.Helper()
	if dropsIntent(t) {
		t.Fatalf("%s=drop-intent removed the stored intent and the test still passed", durableIntentControl)
	}
}

func newCrashRig(t *testing.T, configure func(*tasksRig)) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	return newTypedPlanRig(t, func(r *tasksRig) {
		// The deposed daemon must outlive its deposal until the test stops it.
		r.tune = func(o *overrides) { o.exitProcess = func(int, string) {} }
		if configure != nil {
			configure(r)
		}
	})
}

// crashAt stands for a crash at the cut. Raising the leader epoch deposes the daemon, so nothing it
// writes after commits; the held effect then fails, the daemon stops, and a new daemon boots over
// the same database, Dispatch and pods. Under the control, drop removes the stored intent first.
func (r *tasksRig) crashAt(cut *intentCut, drop func(context.Context, *store.Pool)) {
	r.t.Helper()
	testwait.Receive(r.t, "the daemon at its cut", cut.reached)
	observer := observerPool(r.t, r.st.Pool())
	ctx := context.Background()
	if _, err := observer.Exec(ctx, `update leader set epoch = epoch + 1 where project = $1`, r.cfg.Project); err != nil {
		r.t.Fatalf("depose the daemon at its cut: %v", err)
	}
	if dropsIntent(r.t) {
		drop(ctx, observer)
	}
	cut.open()
	r.d.stopDeposed()
	cut.armed.Store(false)
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		c.reconnect()
	}
}

func (d *daemon) stopDeposed() {
	d.t.Helper()
	if d.stopped.Swap(true) {
		return
	}
	d.transport.CloseIdleConnections()
	d.cancel()
	select {
	case err := <-d.done:
		if err != nil {
			d.t.Logf("the deposed daemon's run ended with: %v", err)
		}
	case <-time.After(stopHangGuard(stopBudget)):
		d.t.Fatal("the deposed daemon's run did not return after its context was cancelled")
	}
}

type savedTaskLaunch struct {
	attempt, binding, claim string
	launch, generation      uint64
	ended                   bool
}

func taskLaunchRows(t *testing.T, pool *store.Pool, issue string) []savedTaskLaunch {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select attempt::text, binding_id::text, claim_token, launch, process_generation,
		ended_at is not null from task_agent_launches where issue = $1 order by attempt, launch`, issue)
	if err != nil {
		t.Fatalf("read the task launches of %s: %v", issue, err)
	}
	defer rows.Close()
	var saved []savedTaskLaunch
	for rows.Next() {
		var l savedTaskLaunch
		if err := rows.Scan(&l.attempt, &l.binding, &l.claim, &l.launch, &l.generation, &l.ended); err != nil {
			t.Fatal(err)
		}
		saved = append(saved, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return saved
}

func storedClaimRole(ctx context.Context, pool *store.Pool, token claim.Token) (claim.Role, error) {
	var role claim.Role
	err := pool.QueryRow(ctx, `select role from claims where token = $1`, token).Scan(&role)
	return role, err
}

func openImplementerLaunch(t *testing.T, pool *store.Pool, issue string) savedTaskLaunch {
	t.Helper()
	var open []savedTaskLaunch
	for _, l := range taskLaunchRows(t, pool, issue) {
		role, err := storedClaimRole(context.Background(), pool, claim.Token(l.claim))
		if err != nil {
			t.Fatalf("read the role of %s: %v", l.claim, err)
		}
		if !l.ended && role == claim.RoleImplementer {
			open = append(open, l)
		}
	}
	if len(open) != 1 {
		t.Fatalf("%s holds the open implementer launches %+v, want one", issue, open)
	}
	return open[0]
}

// giveLoneImplementerPlan replaces the default plan once its planner runs: a planner that the
// replacement catches between its process start and its registration is refused.
func giveLoneImplementerPlan(r *tasksRig) string {
	r.t.Helper()
	testwait.Eventually(r.t, "the default plan's planner", func() bool {
		r.attach()
		for _, worker := range r.claims {
			if worker.issue == r.key && worker.role == claim.RolePlanner {
				return true
			}
		}
		return false
	})
	artifact := r.document("plan.md", ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nImplement the change.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	return artifact
}

// oneLaunchOf fails unless Dispatch holds one attempt of task id with one launch, run and launch,
// that is not retired.
func oneLaunchOf(t *testing.T, client *dispatch.HTTPClient, issue, id string, run string, launch uint64) {
	t.Helper()
	view := readTypedPlan(t, client, issue)
	slot := typedPlanSlot(t, view, id)
	var attempts []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == slot.Key {
			attempts = append(attempts, attempt)
		}
	}
	if len(attempts) != 1 || attempts[0].ID != run || len(attempts[0].Launches) != 1 ||
		attempts[0].Launches[0].Number != launch || attempts[0].Launches[0].Retired {
		t.Fatalf("Dispatch holds the attempts %+v of task %s, want attempt %s with its one launch %d not retired", attempts, id, run, launch)
	}
}

type durableCutRuntime struct{ *tasksPod }

func (durableCutRuntime) TaskProcessMissProvesAbsence() bool { return true }

// TestADaemonCutBeforeATaskProcessStartStartsItOnceUnderItsStoredLaunch: the daemon stored the
// implementer's launch and bound it to the process generation it starts, then died before the
// runtime started the process. The next daemon starts that process once, under the same attempt,
// launch and binding, and the report of that launch is accepted.
func TestADaemonCutBeforeATaskProcessStartStartsItOnceUnderItsStoredLaunch(t *testing.T) {
	t.Parallel()
	cut := newIntentCut(t)
	r, client := newCrashRig(t, func(r *tasksRig) {
		tune := r.tune
		r.tune = func(o *overrides) {
			tune(o)
			o.runtime = fakeRuntime(durableCutRuntime{r.pod}, r.built).runtime
		}
	})
	pool := r.st.Pool()
	r.pod.holdEffects(func(ctx context.Context, method string, token claim.Token) error {
		if method == "Stop" || !cut.armed.Load() {
			return nil
		}
		if role, err := storedClaimRole(ctx, pool, token); err != nil || role != claim.RoleImplementer {
			return err
		}
		return cut.hold(ctx)
	})
	cut.armed.Store(true)
	giveLoneImplementerPlan(r)
	testwait.Receive(t, "the implementer's start at its cut", cut.reached)
	stored := openImplementerLaunch(t, r.st.Pool(), r.key)
	if stored.generation == 0 || stored.ended {
		t.Fatalf("the launch at the cut is %+v, want it bound to the generation it starts", stored)
	}

	r.crashAt(cut, func(ctx context.Context, pool *store.Pool) {
		if _, err := pool.Exec(ctx, `delete from task_agent_launches where issue = $1 and attempt = $2::uuid`, r.key, stored.attempt); err != nil {
			t.Fatal(err)
		}
	})

	agent, start := takeTypedPlanTask(r, "a")
	if string(agent.token) != stored.claim || start.Run != stored.attempt || start.Launch != stored.launch || start.BindingID != stored.binding {
		t.Fatalf("the restarted implementer %s works on run %s, launch %d, binding %s; want the stored %+v",
			agent.token, start.Run, start.Launch, start.BindingID, stored)
	}
	if starts := launchesOf(r.rt, agent.token); len(starts) != 1 {
		t.Fatalf("the runtime started %s %d times, want once", agent.token, len(starts))
	}
	oneLaunchOf(t, client, r.key, "a", start.Run, start.Launch)
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	submitTypedPlanReport(t, client, agent, start, report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`})
	if starts := launchesOf(r.rt, agent.token); len(starts) != 1 {
		t.Fatalf("the runtime started %s %d times by its report, want once", agent.token, len(starts))
	}
	controlFailed(t)
}

func launchOfAttempt(t *testing.T, pool *store.Pool, issue, attempt string) savedTaskLaunch {
	t.Helper()
	var of []savedTaskLaunch
	for _, l := range taskLaunchRows(t, pool, issue) {
		if l.attempt == attempt {
			of = append(of, l)
		}
	}
	if len(of) != 1 {
		t.Fatalf("attempt %s of %s holds the task launches %+v, want one", attempt, issue, of)
	}
	return of[0]
}

// TestADaemonCutBeforeTheStopOfARemovedTaskStopsItsProcessOnce: plan version 2 removes the running
// task a, so Dispatch cancels a's slot while the daemon still holds a's launch open on its process
// generation. The daemon died before the runtime stopped a's process. The next daemon stops that
// process once and ends the launch.
func TestADaemonCutBeforeTheStopOfARemovedTaskStopsItsProcessOnce(t *testing.T) {
	t.Parallel()
	cut := newIntentCut(t)
	r, client := newCrashRig(t, nil)
	artifact := giveLoneImplementerPlan(r)
	agent, start := takeTypedPlanTask(r, "a")
	r.pod.holdEffects(func(ctx context.Context, method string, token claim.Token) error {
		if method != "Stop" || token != agent.token {
			return nil
		}
		return cut.hold(ctx)
	})
	cut.armed.Store(true)
	updateTypedPlan(r, artifact, 2, ":::plan_task{#b role=\"implementer\" merges=\"false\"}\nImplement another change.\n:::\n", http.StatusOK)
	testwait.Receive(t, "the stop of a's process at its cut", cut.reached)
	if slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "a"); !slot.Cancelled || slot.Attempt != start.Run {
		t.Fatalf("a's slot at the cut is %+v, want attempt %s cancelled", slot, start.Run)
	}
	stored := launchOfAttempt(t, r.st.Pool(), r.key, start.Run)
	if stored.ended || stored.generation == 0 {
		t.Fatalf("a's launch at the cut is %+v, want it open on its process generation", stored)
	}

	r.crashAt(cut, func(ctx context.Context, pool *store.Pool) {
		if _, err := pool.Exec(ctx, `update task_agent_launches set process_generation = 0 where issue = $1 and attempt = $2::uuid`,
			r.key, start.Run); err != nil {
			t.Fatal(err)
		}
	})

	testwait.Eventually(t, "the end of a's launch", func() bool {
		return launchOfAttempt(t, r.st.Pool(), r.key, start.Run).ended
	})
	var stops []uint64
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == agent.token && call.Locator.Sandbox != nil {
			stops = append(stops, call.Locator.Sandbox.Generation)
		}
	}
	if len(stops) != 1 || stops[0] != stored.generation {
		t.Fatalf("the runtime stopped a's process at the generations %v, want one stop at %d", stops, stored.generation)
	}
	if ends := processEndsOf(r.rt, agent.token); ends != 1 {
		t.Fatalf("the runtime stopped or released %s %d times, want one stop", agent.token, ends)
	}
	controlFailed(t)
}

// TestADaemonRestartDuringABranchRunKeepsTheAgentOnItsLaunch: the implementer has committed on its
// branch when the daemon restarts, and its process lives through the restart. The new daemon starts
// no agent and makes no launch, the agent's stored launch reads as before, and its next commit and
// report are accepted under that launch.
func TestADaemonRestartDuringABranchRunKeepsTheAgentOnItsLaunch(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	giveLoneImplementerPlan(r)
	agent, start := takeTypedPlanTask(r, "a")
	branch := claim.IssueBranch(r.key)
	r.repo.Commit(t, branch, map[string]string{"a.txt": "the first half of a\n"}, "begin a")
	before := launchOfAttempt(t, r.st.Pool(), r.key, start.Run)
	starts, ends := len(launchesOf(r.rt, agent.token)), processEndsOf(r.rt, agent.token)

	r.restartAttestation()

	oneLaunchOf(t, client, r.key, "a", start.Run, start.Launch)
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "implemented a\n"}, "finish a")
	submitTypedPlanReport(t, client, agent, start, report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`})
	if after := launchOfAttempt(t, r.st.Pool(), r.key, start.Run); after != before {
		t.Fatalf("the agent's launch after the restart is %+v, want %+v", after, before)
	}
	if again := len(launchesOf(r.rt, agent.token)); again != starts {
		t.Fatalf("the runtime started %s %d times, %d before the restart; want no start after it", agent.token, again, starts)
	}
	// The test commits and reports for the agent, so only the runtime shows that its process lived on.
	if again := processEndsOf(r.rt, agent.token); again != ends {
		t.Fatalf("the runtime stopped or released %s %d times, %d before the restart; want its process to live on", agent.token, again, ends)
	}
	oneLaunchOf(t, client, r.key, "a", start.Run, start.Launch)
}

func processEndsOf(rt *fake.Runtime, token claim.Token) int {
	n := 0
	for _, call := range rt.Calls() {
		if call.Method == "Stop" && call.Locator.Claim == token || call.Method == "Release" && call.Released.Claim == token {
			n++
		}
	}
	return n
}

// TestADaemonCutBeforeTheAdmissionsStatusWriteWritesItOnceUnderItsKey: admission reserved a slot for
// a new issue at todo and stored the reservation and its own-write record, and the daemon died
// before its move of the issue to in_progress reached Dispatch. The next daemon sends that move
// under the stored Idempotency-Key, and Dispatch records one move to in_progress.
func TestADaemonCutBeforeTheAdmissionsStatusWriteWritesItOnceUnderItsKey(t *testing.T) {
	t.Parallel()
	cut := &admissionCut{cut: newIntentCut(t)}
	r, _ := newCrashRig(t, func(r *tasksRig) {
		crash := r.tune
		r.tune = func(o *overrides) {
			crash(o)
			o.beforeAdmissionMove = cut.move
		}
	})
	cut.cut.armed.Store(true)
	var issue createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "An issue the daemon admits",
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &issue)
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, &moved)
	r.relayIssueEvent(issue.Key, "todo", "issue.updated", moved)
	testwait.Receive(t, "the move of "+issue.Key+" to in_progress at its cut", cut.cut.reached)
	held := cut.heldKey()

	r.crashAt(cut.cut, func(ctx context.Context, pool *store.Pool) {
		for _, table := range []string{"admission_slot_reservations", "own_write_askers"} {
			if _, err := pool.Exec(ctx, `delete from `+table+` where issue = $1`, issue.Key); err != nil {
				t.Fatal(err)
			}
		}
	})

	testwait.Eventually(t, "the move of "+issue.Key+" to in_progress", func() bool {
		var shown struct {
			Status string `json:"status"`
		}
		return r.personRead("/api/v1/issues/"+issue.Key, &shown) == nil && shown.Status == "in_progress"
	})
	if sent := cut.sentKeys(); len(sent) == 0 || slices.ContainsFunc(sent, func(key string) bool { return key != held }) {
		t.Fatalf("the daemon sent the admission's move under the keys %v, want each %s, the key it held at the cut", sent, held)
	}
	if moves := statusMoves(t, r, issue.Key, "in_progress"); moves != 1 {
		t.Fatalf("Dispatch recorded %d moves of %s to in_progress, want one", moves, issue.Key)
	}
	controlFailed(t)
}

// admissionCut holds the admission's move of an issue to in_progress at cut, and keeps the
// Idempotency-Key of each move it lets through to Dispatch.
type admissionCut struct {
	cut  *intentCut
	mu   sync.Mutex
	held string
	sent []string
}

func (a *admissionCut) move(ctx context.Context, _, operation string) error {
	a.mu.Lock()
	switch {
	case !a.cut.armed.Load():
		a.sent = append(a.sent, operation)
	case a.held == "":
		a.held = operation
	}
	a.mu.Unlock()
	return a.cut.hold(ctx)
}

func (a *admissionCut) heldKey() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.held
}

func (a *admissionCut) sentKeys() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.sent)
}

func statusMoves(t *testing.T, r *tasksRig, key, status string) int {
	t.Helper()
	var feed []json.RawMessage
	if err := r.personRead("/api/v1/issues/"+key+"/events?after=0", &feed); err != nil {
		t.Fatalf("read the events of %s: %v", key, err)
	}
	moves := 0
	for _, raw := range feed {
		var event struct {
			Payload struct {
				Status  string   `json:"status"`
				Changed []string `json:"changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode an event of %s: %v", key, err)
		}
		if event.Payload.Status == status && slices.Contains(event.Payload.Changed, "status") {
			moves++
		}
	}
	return moves
}
