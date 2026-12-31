package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func newCrashRig(t *testing.T, tune func(*overrides)) (*tasksRig, *dispatch.HTTPClient) {
	t.Helper()
	return newTunedTypedPlanRig(t, func(o *overrides) {
		// The deposed daemon must outlive its deposal until the test stops it.
		o.exitProcess = func(int, string) {}
		if tune != nil {
			tune(o)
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

func openTaskLaunch(t *testing.T, pool *store.Pool, issue string) savedTaskLaunch {
	t.Helper()
	var open []savedTaskLaunch
	for _, l := range taskLaunchRows(t, pool, issue) {
		if !l.ended {
			open = append(open, l)
		}
	}
	if len(open) != 1 {
		t.Fatalf("%s holds the open task launches %+v, want one", issue, open)
	}
	return open[0]
}

func giveLoneImplementerPlan(r *tasksRig) string {
	r.t.Helper()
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

// TestADaemonCutBeforeATaskProcessStartStartsItOnceUnderItsStoredLaunch: the daemon stored the
// implementer's launch and bound it to the process generation it starts, then died before the
// runtime started the process. The next daemon starts that process once, under the same attempt,
// launch and binding, and the report of that launch is accepted.
func TestADaemonCutBeforeATaskProcessStartStartsItOnceUnderItsStoredLaunch(t *testing.T) {
	t.Parallel()
	cut := newIntentCut(t)
	r, client := newCrashRig(t, nil)
	architect := r.token(claim.RoleArchitect)
	r.pod.holdEffects(func(ctx context.Context, method string, token claim.Token) error {
		if method == "Stop" || token == architect {
			return nil
		}
		return cut.hold(ctx)
	})
	cut.armed.Store(true)
	giveLoneImplementerPlan(r)
	testwait.Receive(t, "the implementer's start at its cut", cut.reached)
	stored := openTaskLaunch(t, r.st.Pool(), r.key)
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
// task a. The daemon closed a's grant in Dispatch and still held a's launch open with its process
// generation, then died before the runtime stopped a's process. The next daemon stops that process
// once, keeps Dispatch's release as it was, and ends the launch.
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
	closed := typedPlanSlot(t, readTypedPlan(t, client, r.key), "a")
	if !closed.Cancelled || closed.ClosedAt == nil || closed.ReleaseID == "" {
		t.Fatalf("a's slot at the cut is %+v, want it cancelled and its release closed", closed)
	}
	if stored := launchOfAttempt(t, r.st.Pool(), r.key, start.Run); stored.ended || stored.generation == 0 {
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
	if stops, releases := processEnds(r.rt, agent.token); stops != 1 || releases != 0 {
		t.Fatalf("the runtime stopped a's process %d times and released it %d times, want one stop", stops, releases)
	}
	after := typedPlanSlot(t, readTypedPlan(t, client, r.key), "a")
	if after.ReleaseID != closed.ReleaseID || after.ClosedAt == nil || !after.ClosedAt.Equal(*closed.ClosedAt) {
		t.Fatalf("a's release after the restart is %s at %v, want %s at %v", after.ReleaseID, after.ClosedAt, closed.ReleaseID, closed.ClosedAt)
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
	starts := len(launchesOf(r.rt, agent.token))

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
	oneLaunchOf(t, client, r.key, "a", start.Run, start.Launch)
}

// TestADaemonCutBeforeAStatusWriteWritesItOnceFromItsRow: admission queued the move of a new issue
// from todo to in_progress, and the daemon died before it read or wrote Dispatch. The next daemon
// runs the same outbox row, and Dispatch records one move to in_progress.
func TestADaemonCutBeforeAStatusWriteWritesItOnceFromItsRow(t *testing.T) {
	t.Parallel()
	cut := newIntentCut(t)
	var root atomic.Pointer[string]
	var held atomic.Int64
	r, _ := newCrashRig(t, func(o *overrides) {
		o.beforeOutboxStatusWrite = func(ctx context.Context, row record.OutboxRow) error {
			if !cut.armed.Load() || row.Kind != record.OutboxKindDispatchStatus || row.Issue == *root.Load() {
				return nil
			}
			payload, err := record.DecodeOutboxPayload(row)
			if write, ok := payload.(record.StatusWrite); err != nil || !ok || write.Status != "in_progress" {
				return nil
			}
			held.CompareAndSwap(0, row.ID)
			return cut.hold(ctx)
		}
	})
	root.Store(&r.key)
	cut.armed.Store(true)
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "A child the daemon admits", "parent": r.key},
		http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo"}, http.StatusOK, nil)
	testwait.Receive(t, "the move of "+child.Key+" to in_progress at its cut", cut.reached)
	row := held.Load()

	r.crashAt(cut, func(ctx context.Context, pool *store.Pool) {
		if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, row); err != nil {
			t.Fatal(err)
		}
	})

	testwait.Eventually(t, "the move of "+child.Key+" to in_progress", func() bool {
		var shown struct {
			Status string `json:"status"`
		}
		return r.personRead("/api/v1/issues/"+child.Key, &shown) == nil && shown.Status == "in_progress"
	})
	testwait.Eventually(t, "the finish of outbox row "+fmt.Sprint(row), func() bool {
		var left int
		return r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where id = $1`, row).Scan(&left) == nil && left == 0
	})
	if moves := statusMoves(t, r, child.Key, "in_progress"); moves != 1 {
		t.Fatalf("Dispatch recorded %d moves of %s to in_progress, want one", moves, child.Key)
	}
	controlFailed(t)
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
