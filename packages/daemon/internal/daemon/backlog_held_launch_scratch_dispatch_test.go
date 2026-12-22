package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldLaunchProbe is the probe interval these proofs run the daemon at (config.ProbeInterval, the
// machines' Timeouts.Probe): the interval at which the machine tries again a launch that waited
// at its launch check (supervise's retryLaunchAtProbe, and launchTries for ErrLaunchWaits).
// testConfig's thirty seconds would stretch three of them to ninety.
const heldLaunchProbe = 2 * time.Second

// heldLaunchQuiet is how long each proof watches for a launch it must not see: three probe
// intervals and a second, so a retry armed at a refused launch has come due three times, and so
// has the start row's own backoff (fault.Backoff: one, two and four seconds).
const heldLaunchQuiet = 3*heldLaunchProbe + time.Second

// backlogWritersBound is the bound row 30 of the design gives a move to backlog to stop every
// writer of its issue and give its admission slot back.
const backlogWritersBound = 10 * time.Second

// heldLaunchReturnBound bounds the wait for the launch an authorized todo restores: the admission
// that returns the issue gives it a slot, which wakes the start row that waited for one.
const heldLaunchReturnBound = time.Minute

// A move to Dispatch backlog that lands while the first launch of an issue's implementer is under
// way starts nothing, keeps that start where it stands, and an authorized todo then delivers the
// same entry once, on the real scratch Dispatch with the whole daemon and the fake runtime. A
// labelled root is admitted, its architect is ready, and its architect's register_plan of an
// implementer step and the tester that attests it and the person's approval of its spec queue the
// implementer's start.
//
// "held at its provision" holds that start once the outbox has read the issue and passed its
// backlog fence, before it creates the claim (overrides.beforeStartProvision). The person moves the
// root to backlog; the test waits for the stop to end (the architect's process stopped,
// issues.backlog_stopped, the slot given back) and lets the start go on. "held in the runtime"
// holds the launch inside the runtime's Spawn or Resume (fake.Runtime.OnSpawn, OnResume), watching
// the launch's context, as a Sandbox launch waits for its pod; within ten seconds of the move the
// held launch must be cut off (or the process it started stopped) and the stop must end.
//
// Then, in both arms, for three probe intervals: no launch of the implementer's claim, no process
// on it, no slot, and its record unchanged — the phases row's entry, its run (step_starts) and the
// one start row it holds. A person's todo then launches the implementer exactly once and gives
// its claim the task of that same entry once, with no start of a higher entry and no change to
// its run.
//
// The assertions read behaviour, not the fence that gives it, so they hold wherever the launch
// gate sits (supervise's admitTry now).
func TestABacklogMoveOverAHeldLaunchStartsNothingAndTodoDeliversItsEntryOnce(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name        string
		atProvision bool
	}{
		{"held at its provision", true},
		{"held in the runtime", false},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			backlogOverAHeldLaunch(t, arm.atProvision)
		})
	}
}

func backlogOverAHeldLaunch(t *testing.T, atProvision bool) {
	r := newPersonHandoverRig(t, 2)
	r.cfg.ProbeInterval = heldLaunchProbe
	hold := newLaunchHold(atProvision)
	r.tune = func(o *overrides) { o.beforeStartProvision = hold.provision }
	r.tuneRuntime = func(rt *fake.Runtime) runtime.Runtime {
		rt.OnSpawn, rt.OnResume = hold.inRuntime(rt, "Spawn"), hold.inRuntime(rt, "Resume")
		return rt
	}
	r.boot()
	// Registered after the boot's own cleanup, so it runs first: a start still held when the test
	// ends goes on, and the daemon's stop does not wait on it.
	t.Cleanup(hold.let)

	root := r.create(asSession, "Restore the river terraces", map[string]any{"labels": []string{"legion"}})
	grant := r.admit(root.Key)
	r.ready(root.Key)
	architect, implementer := r.architectToken(root.Key), r.roleToken(root.Key, claim.RoleImplementer)
	hold.watch(root.Key, implementer)
	// The tester attests the implementer's work, as every task's line must (plan.Unattested); it
	// never starts here.
	plan := r.uploadDocument(root.Key, "plan.md", deploymentPlanOf("implementer", "tester"))
	if answer := r.givePlan(root.Key, plan, grant); answer.status != http.StatusOK {
		t.Fatalf("register_plan of %s = %+v, want 200", root.Key, answer)
	}
	r.registerGate(root.Key, root.PrimaryArtifactID, grant)
	r.approve(root.PrimaryArtifactID)
	testwait.Receive(t, "the first start of "+root.Key+"'s implementer to reach its hold", (<-chan struct{})(hold.reached))

	start, payload := hold.started()
	before := r.implementerRecord(root.Key)
	if start.ID == 0 || payload.Entry <= 0 || before.runEntry != payload.Entry || !slices.Equal(before.starts, []int64{start.ID}) {
		t.Fatalf("fixture: the held start is row %d of entry %d, and %s's implementer's run stands at entry %d with start rows %v; want the held row its one start, of the entry its run raised",
			start.ID, payload.Entry, root.Key, before.runEntry, before.starts)
	}
	launched := launchesSince(r.rt, implementer, 0)
	switch {
	case atProvision && (len(launched) != 0 || r.claimRows(implementer) != 0):
		t.Fatalf("fixture: held at its provision, %s's implementer has %d claim rows and %d launches; want neither", root.Key, r.claimRows(implementer), len(launched))
	case !atProvision && len(launched) != 1:
		t.Fatalf("fixture: held in the runtime, %s's implementer has %d launches; want the one held", root.Key, len(launched))
	}
	if !slotHeld(t, r.pool, root.Key) {
		t.Fatalf("fixture: %s holds no admission slot while its implementer starts", root.Key)
	}

	moved := time.Now()
	r.setStatus(root.Key, "backlog")
	var left []string
	if !testwait.Holds(backlogWritersBound-time.Since(moved), 20*time.Millisecond, func() bool {
		left = r.backlogStopLeft(root.Key, architect, implementer, hold)
		return len(left) == 0
	}) {
		t.Fatalf("within %s of the person's move of %s to backlog, the stop left %s", backlogWritersBound, root.Key, strings.Join(left, "; "))
	}
	t.Logf("%s's stop ended %s after the move; the held launch's context was cancelled: %t", root.Key, time.Since(moved).Round(time.Millisecond), hold.wasCancelled())
	quietFrom := len(r.rt.Calls())
	hold.let()
	if atProvision {
		// The held start goes on into the claim's machine, which stores the claim: the launch its
		// start then asks for is the one the backlog must refuse.
		testwait.WithinPolling(t, heldLaunchQuiet, 50*time.Millisecond, "the start of "+root.Key+"'s implementer to store its claim once let go", func() bool {
			return r.claimRows(implementer) == 1
		})
	}

	var stirred string
	if testwait.Holds(heldLaunchQuiet, 100*time.Millisecond, func() bool {
		if launched := launchesSince(r.rt, implementer, quietFrom); len(launched) != 0 {
			stirred = fmt.Sprintf("its implementer's claim launched %d time(s), first %s; want no launch", len(launched), launched[0].Method)
		} else if held := r.d.claim(implementer); held.Locator != nil {
			stirred = fmt.Sprintf("its implementer's claim ran process %+v in state %s; want none", *held.Locator, held.State)
		} else if slotHeld(t, r.pool, root.Key) {
			stirred = "it held an admission slot"
		} else if now := r.implementerRecord(root.Key); !now.equal(before) {
			stirred = fmt.Sprintf("its implementer's work moved: before %+v, now %+v; want its entry, its run and its one start row kept", before, now)
		}
		return stirred != ""
	}) {
		t.Fatalf("while %s stood in Dispatch backlog %s", root.Key, stirred)
	}

	todoFrom := len(r.rt.Calls())
	r.setStatus(root.Key, "todo")
	testwait.WithinPolling(t, heldLaunchReturnBound, 50*time.Millisecond, "the person's todo on "+root.Key+" to launch its implementer again", func() bool {
		return len(launchesSince(r.rt, implementer, todoFrom)) > 0
	})
	var given pendingTask
	testwait.WithinPolling(t, heldLaunchReturnBound, 50*time.Millisecond, "the implementer's claim of "+root.Key+" to hold a task once it launched again", func() bool {
		var held bool
		given, held = r.pendingTaskOf(implementer)
		return held
	})
	// pending_task_deliveries.role names a task's role only where it is not the claim's own, and is
	// '' for a task of the implementer claim's own role (supervise.Delivery.Role).
	if given.entry != payload.Entry || (given.role != "" && given.role != claim.RoleImplementer) || !strings.HasPrefix(given.id, outboxDeliveryPrefix) {
		t.Fatalf("after the todo the implementer's claim of %s holds task %+v; want a start row's task of the original entry %d", root.Key, given, payload.Entry)
	}
	t.Logf("after the todo %s's implementer holds task %s of entry %d; the held start row was %d", root.Key, given.id, given.entry, start.ID)
	var redelivered string
	if testwait.Holds(heldLaunchQuiet, 100*time.Millisecond, func() bool {
		if launched := launchesSince(r.rt, implementer, todoFrom); len(launched) != 1 {
			redelivered = fmt.Sprintf("its implementer's claim launched %d times; want once", len(launched))
		} else if now, held := r.pendingTaskOf(implementer); !held || !now.same(given) {
			redelivered = fmt.Sprintf("the implementer's claim was given %+v (held %t) after %+v; want the task of entry %d delivered once", now, held, given, payload.Entry)
		} else if now := r.implementerRecord(root.Key); now.phaseEntry != before.phaseEntry || now.runEntry != before.runEntry || !slices.Equal(now.runs, before.runs) ||
			slices.ContainsFunc(now.starts, func(id int64) bool { return id != start.ID }) {
			redelivered = fmt.Sprintf("its implementer's work moved: before %+v, now %+v; want the same entry and run, and no start row but the held one", before, now)
		}
		return redelivered != ""
	}) {
		t.Fatalf("after the person's todo on %s %s", root.Key, redelivered)
	}
}

// launchHold holds the first start of the proof's implementer: at its provision, before its
// claim exists (overrides.beforeStartProvision, atProvision), or in the runtime's launch
// (fake.Runtime.OnSpawn and OnResume), where it watches the launch's context. In both arms the
// provision seam records the start row that reached it, held or not.
type launchHold struct {
	atProvision bool
	reached     chan struct{}
	release     chan struct{}
	once        sync.Once

	mu        sync.Mutex
	issue     string
	token     claim.Token
	armed     bool
	row       record.OutboxRow
	payload   record.SuperviseRequest
	cancelled bool
}

func newLaunchHold(atProvision bool) *launchHold {
	return &launchHold{atProvision: atProvision, reached: make(chan struct{}), release: make(chan struct{})}
}

// watch arms the hold for the first start of issue's implementer, whose claim is token.
func (h *launchHold) watch(issue string, token claim.Token) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.issue, h.token, h.armed = issue, token, true
}

// let lets the held start go on; a second call does nothing.
func (h *launchHold) let() { h.once.Do(func() { close(h.release) }) }

// started is the first start row of the implementer that reached its provision, and its payload.
func (h *launchHold) started() (record.OutboxRow, record.SuperviseRequest) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.row, h.payload
}

// wasCancelled is whether the launch held in the runtime ended with its context.
func (h *launchHold) wasCancelled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cancelled
}

// take disarms the hold and tells the test it holds, where it is armed and atProvision is where
// it holds; the caller holds mu.
func (h *launchHold) take(atProvision bool) bool {
	if !h.armed || h.atProvision != atProvision {
		return false
	}
	h.armed = false
	close(h.reached)
	return true
}

// provision is the daemon's beforeStartProvision.
func (h *launchHold) provision(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) {
	h.mu.Lock()
	ours := h.issue != "" && row.Issue == h.issue && payload.Role == claim.RoleImplementer
	if ours && h.row.ID == 0 {
		h.row, h.payload = row, payload
	}
	holds := ours && h.take(true)
	h.mu.Unlock()
	if !holds {
		return
	}
	select {
	case <-h.release:
	case <-ctx.Done():
	}
}

// inRuntime is rt's hook of method: it holds the launch when it is the implementer's.
func (h *launchHold) inRuntime(rt *fake.Runtime, method string) func(context.Context) error {
	return func(ctx context.Context) error {
		calls := rt.CallsOf(method)
		h.mu.Lock()
		holds := len(calls) > 0 && h.token != "" && calls[len(calls)-1].Spec.Claim == h.token && h.take(false)
		h.mu.Unlock()
		if !holds {
			return nil
		}
		select {
		case <-ctx.Done():
			h.mu.Lock()
			h.cancelled = true
			h.mu.Unlock()
			return ctx.Err()
		case <-h.release:
			return nil
		}
	}
}

// backlogStopLeft is what the stop of a move of key to backlog has still to do: the
// implementer's held launch ended (in the runtime arm: its context cancelled, or the process it
// started stopped), the architect's process stopped, issues.backlog_stopped written and the slot
// given back. None left is the stop's end.
func (r *personHandoverRig) backlogStopLeft(key string, architect, implementer claim.Token, hold *launchHold) []string {
	r.t.Helper()
	var left []string
	if !hold.atProvision && !hold.wasCancelled() && !stoppedProcessOf(r.rt, implementer) {
		left = append(left, "the implementer's held launch running (its context not cancelled, no stop of its process)")
	}
	if !stoppedProcessOf(r.rt, architect) {
		left = append(left, "the architect's process running")
	}
	if !r.backlogStopped(key) {
		left = append(left, "issues.backlog_stopped unwritten")
	}
	if slotHeld(r.t, r.pool, key) {
		left = append(left, "the admission slot held")
	}
	return left
}

// stoppedProcessOf is whether rt was asked to stop or release a process of token's claim.
func stoppedProcessOf(rt *fake.Runtime, token claim.Token) bool {
	for _, call := range rt.Calls() {
		if call.Method == "Stop" && call.Locator.Claim == token || call.Method == "Release" && call.Released.Claim == token && call.Released.Locator != nil {
			return true
		}
	}
	return false
}

// claimRows counts the rows the daemon's store holds of token's claim.
func (r *personHandoverRig) claimRows(token claim.Token) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from claims where token = $1`, string(token)).Scan(&rows); err != nil {
		r.t.Fatalf("count the rows of claim %s: %v", token, err)
	}
	return rows
}

// implementerWork is what the daemon records of an issue's implementer: the entry its phases row
// names, which the outbox holds an architect's start to and which a step's start does not raise;
// the entry its run raised (step_starts.entry), which the outbox holds a step's start to (its
// startEntry, over record.Run.Entry); each of its runs (step_starts: run key, count of starts,
// entry, run state and claim); and the outbox's start rows of the role, by id.
type implementerWork struct {
	phaseEntry int64
	runEntry   int64
	runs       []string
	starts     []int64
}

func (w implementerWork) equal(other implementerWork) bool {
	return w.phaseEntry == other.phaseEntry && w.runEntry == other.runEntry && slices.Equal(w.runs, other.runs) &&
		slices.Equal(w.starts, other.starts)
}

func (r *personHandoverRig) implementerRecord(key string) implementerWork {
	t := r.t
	t.Helper()
	var work implementerWork
	if err := r.pool.QueryRow(t.Context(), `select coalesce((select max(entry) from phases where issue = $1 and role = $2), 0),
		coalesce((select max(entry) from step_starts where issue = $1 and role = $2), 0)`,
		key, string(claim.RoleImplementer)).Scan(&work.phaseEntry, &work.runEntry); err != nil {
		t.Fatalf("read the entries of %s's implementer: %v", key, err)
	}
	read := func(what, query string, args []any, scan func(pgx.Rows) error) {
		rows, err := r.pool.Query(t.Context(), query, args...)
		if err != nil {
			t.Fatalf("read %s of %s: %v", what, key, err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				t.Fatalf("read %s of %s: %v", what, key, err)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s of %s: %v", what, key, err)
		}
	}
	read("the implementer's runs", `select format('%s/%s/%s/%s starts=%s entry=%s run=%s claim=%s', generation, task, kind, place, starts, entry, run, claim)
		from step_starts where issue = $1 and role = $2 order by task, kind, place, generation`, []any{key, string(claim.RoleImplementer)}, func(rows pgx.Rows) error {
		var run string
		err := rows.Scan(&run)
		work.runs = append(work.runs, run)
		return err
	})
	read("the implementer's start rows", `select id from outbox where kind = $1 and issue = $2 and payload->>'op' = 'start' and payload->>'role' = $3 order by id`,
		[]any{string(record.OutboxKindSupervise), key, string(claim.RoleImplementer)}, func(rows pgx.Rows) error {
			var id int64
			err := rows.Scan(&id)
			work.starts = append(work.starts, id)
			return err
		})
	return work
}

// pendingTask is the task a claim holds (pending_task_deliveries): its delivery id, which names
// the start row that queued it, the entry and the role it is of, and when it was queued.
type pendingTask struct {
	id       string
	entry    int64
	role     claim.Role
	queuedAt time.Time
}

func (p pendingTask) String() string {
	return fmt.Sprintf("%s (entry %d of %s, queued %s)", p.id, p.entry, p.role, p.queuedAt.UTC().Format(time.RFC3339Nano))
}

// same is whether p and other are one delivery: a second delivery of the claim replaces the
// pending row, with its own id or its own queued time.
func (p pendingTask) same(other pendingTask) bool {
	return p.id == other.id && p.entry == other.entry && p.role == other.role && p.queuedAt.Equal(other.queuedAt)
}

// pendingTaskOf is the task token's claim holds, and false where it holds none.
func (r *personHandoverRig) pendingTaskOf(token claim.Token) (pendingTask, bool) {
	r.t.Helper()
	var task pendingTask
	var role string
	err := r.pool.QueryRow(r.t.Context(), `select delivery_id, entry, role, queued_at from pending_task_deliveries where claim_token = $1`,
		string(token)).Scan(&task.id, &task.entry, &role, &task.queuedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return pendingTask{}, false
	}
	if err != nil {
		r.t.Fatalf("read the task claim %s holds: %v", token, err)
	}
	task.role = claim.Role(role)
	return task, true
}
