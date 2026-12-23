//go:build e2e

// role's registration, readiness, grants, completions and backward moves; the daemon's worker
// frames); and each role's take of a task, the card of the Envoy message the daemon published to
// the role, which the agent writes on its worker stream. Each check prints `== <name>`, what it
// observed and `ok <name>`; the first that fails ends the run non-zero, naming it.
// implementer takes and confirms the initial implementing task the ready repair publishes to its
// role, by the card it writes on the worker stream. It keeps that task's turn open. The
// test listener refuses the next tester and implementer publications so the stale-entry
// check can examine an untaken task whose publication never stood.
// lock. Entry 2's task reaches the same tester session, never with the obsolete delivery ID,
// workflowRuntime.tickEntrySweep) publishes the entry's own task to the implementer's live session.
// the handoff record each completion names and takes the reason each backward move posts. Envoy's
// listener is the package's noticeListener, which stores each task the daemon publishes to a role
// for the session that took the role's tasks and hands it to that session. The two Apps' tokens
// are workflowTokenRecorder's placeholders. No agent runs: every claim is launched by
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const convergeBase = "main"

const (
	convergeFirstHead  = "ce10000000000000000000000000000000000000"
	convergeSecondHead = "ce20000000000000000000000000000000000000"
)

const (
	convergeTesterReason   = "the tests show a fault in the code; back to implementing"
	convergeReviewerReason = "the review finds a fault in the code; back to implementing"
)

const (
	convergeWakeRate  = 6
	convergeWakeBurst = 1
)

const convergeEntrySweep = 2 * time.Second

const convergeOwedBound = 2 * time.Minute

type phaseEntryConvergeLive struct {
	liveIssueProof
	imp, test, rev *convergeClaimant
	queued         string
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestAPhaseEntryConvergesOnARunningDaemonLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newPhaseEntryConvergeLive(t)
	r.step("run1-the-testers-start-waits-for-the-launch-the-pace-holds", r.theStartWaitsForTheLaunch)
	r.step("run1-the-testers-backward-move-queues-the-implementing-entry", r.theBackwardMoveQueuesTheImplementingEntry)
	r.step("run1-the-held-entry-is-refused-and-dropped-unsent-before-entry-2-is-worked", r.theHeldEntryIsRefusedAndTheCurrentEntryIsWorked)
	r.step("run2-a-start-row-deleted-before-any-lane-ran-it-loses-no-work", r.aDeletedStartRowLosesNoWork)
	r.step("the-state-carries-the-phase-entry-and-the-entry-the-role-was-given", r.stateCarriesBothNumbers)
}

func newPhaseEntryConvergeLive(t *testing.T) *phaseEntryConvergeLive {
	t.Helper()
	r := &phaseEntryConvergeLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/phase-entry-converge.sh",
		convergeBase, "the issue whose phase entries converge")}
	r.serveGitHub(&liveGitHub{sha: convergeFirstHead})
	r.seed()
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = convergeWakeRate, convergeWakeBurst
	r.boot(func(o *overrides) {
		o.clock = nil
		o.entrySweep = convergeEntrySweep
	})
	return r
}

func (r *phaseEntryConvergeLive) seed() {
	r.t.Helper()
	r.seedImplementing(convergeFirstHead)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, its implementer mid-launch serving run 1",
		r.key, r.number, convergeFirstHead, convergeBase)
}

func (r *phaseEntryConvergeLive) waitingLaunch(token claim.Token) (api.WakeWaiting, bool) {
	r.t.Helper()
	for _, waiting := range r.d.state().WakesWaiting {
		if waiting.Claim == token && waiting.Kind == "launch" {
			return waiting, true
		}
	}
	return api.WakeWaiting{}, false
}

type convergeStart struct {
	id       int64
	role     claim.Role
	entry    int64
	attempts int
	lastErr  string
}

func (r *phaseEntryConvergeLive) startRows() []convergeStart {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(),
		`select id, coalesce(payload->>'role', ''), coalesce((payload->>'entry')::bigint, 0), attempts, coalesce(last_error, '')
			from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, r.key)
	if err != nil {
		r.t.Fatalf("list the start rows of %s: %v", r.key, err)
	}
	defer rows.Close()
	var starts []convergeStart
	for rows.Next() {
		var start convergeStart
		var role string
		if err := rows.Scan(&start.id, &role, &start.entry, &start.attempts, &start.lastErr); err != nil {
			r.t.Fatalf("read a start row of %s: %v", r.key, err)
		}
		start.role = claim.Role(role)
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("list the start rows of %s: %v", r.key, err)
	}
	return starts
}

func (r *phaseEntryConvergeLive) entries() (phaseEntry, givenEntry int64) {
	r.t.Helper()
	issue := r.issue(r.key)
	return issue.PhaseEntry, issue.GivenEntry
}

// (liveSession), whose registration made it the holder of its claim's role on the proof's Envoy
// stand-in for tasks (liveSession.tasks), and a reader that answers what the daemon asks of the
// shim. The agent takes each task's card as Envoy hands it, starting its turn as Oh My Pi does, and
// hands the task to the step (took).
type convergeClaimant struct {
	*liveSession
	mu   sync.Mutex
	turn bool
	took chan rigTask
}

// it waits for the launch, makes the session the holder of its role, dials the worker stream with
// the launch's boot token, registers the session (liveIssueProof.register), serves the connection,
// takes the role's tasks and reports the claim ready.
func (r *phaseEntryConvergeLive) servedClaimant(role claim.Role, session string) *convergeClaimant {
	r.t.Helper()
	c := &convergeClaimant{liveSession: r.register(role, session), took: make(chan rigTask, 8)}
	c.sh.serve(c.serve)
	c.listen()
	c.ready()
	return c
}

// while a turn runs). It runs for the claim's whole life, because a step that left the connection
// unread would have the daemon's own requests time out.
func (c *convergeClaimant) serve() {
	reader := c.sh.lines
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			c.mu.Lock()
			streaming := c.turn
			c.mu.Unlock()
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			c.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		}
	}
}

// listen takes each task Envoy stores for the session (liveSession.tasks) as it arrives (take),
// then hands it to the step, until the test ends the connection. It runs for the claim's whole
// life, as serve does, so a task the daemon publishes when no step waits for one is taken all the
// same and fails the step that next reads the claim's tasks.
func (c *convergeClaimant) listen() {
	queue := c.tasks
	c.sh.serving.Add(1)
	go func() {
		defer c.sh.serving.Done()
		for {
			select {
			case task, held := <-queue:
				if !held {
					return
				}
				c.take(task)
				select {
				case c.took <- task:
				case <-c.sh.stopping:
					return
				}
			case <-c.sh.stopping:
				return
			}
		}
	}()
}

// take is the agent taking task's card, which names the event id the publish was answered with
// (envoyCard). On a session in no turn the card starts one, as Oh My Pi runs a card handed to an
// idle session, so its agent_start follows; on a session in a turn the card is read at the turn's
// next step and starts nothing.
func (c *convergeClaimant) take(task rigTask) {
	c.mu.Lock()
	starts := !c.turn
	c.turn = true
	c.mu.Unlock()
	c.send(envoyCard(task.EventID))
	if starts {
		c.send(shimwire.AgentStart{})
	}
}

// send writes one frame to the daemon; the reader, the take and the step all write.
func (c *convergeClaimant) send(frame shimwire.Frame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.sh.writer.WriteFrame(frame); err != nil {
		c.p.t.Errorf("send %s for %s: %v", frame.FrameType(), c.token, err)
	}
}

// startOwnTurn is the agent beginning a turn of its own, on no task of the daemon's, as the tester
// does before its backward move. It returns once the daemon has recorded the claim working.
func (c *convergeClaimant) startOwnTurn() {
	t := c.p.t
	t.Helper()
	c.mu.Lock()
	c.turn = true
	c.mu.Unlock()
	c.send(shimwire.AgentStart{})
	testwait.Eventually(t, fmt.Sprintf("the %s's turn running", c.role), func() bool {
		return c.p.d.claim(c.token).State == string(supervise.StateWorking)
	})
}

// endTurn is the agent finishing its turn: the model's answer (workedAnswer), which a turn that
// took a task must hold for the daemon to count the task worked, and then the agent_end, the last
// of the turn, which settles the task the turn took. It returns once the daemon has recorded the
// claim out of its turn.
func (c *convergeClaimant) endTurn() {
	t := c.p.t
	t.Helper()
	c.send(workedAnswer())
	c.mu.Lock()
	c.turn = false
	c.mu.Unlock()
	c.send(shimwire.AgentEnd{})
	testwait.Eventually(t, fmt.Sprintf("the %s out of its turn", c.role), func() bool {
		return c.p.d.claim(c.token).State == string(supervise.StateIdle)
	})
}

// awaitTask waits for the next task the agent took, within bound, and returns it.
func (c *convergeClaimant) awaitTask(what string, bound time.Duration) rigTask {
	t := c.p.t
	t.Helper()
	select {
	case task := <-c.took:
		return task
	case <-time.After(bound):
		t.Fatalf("the %s was sent no task within %s: %s", c.role, bound, what)
		return rigTask{}
	}
}

// drainTasks takes every task the agent has already taken and the steps have not read, oldest
// first, and returns them. It never waits: a task still on its way is left for the next awaitTask,
// so a step drains only where no task of the claim can be on its way, as run two does while it
// holds the lane's lock (aDeletedStartRowLosesNoWork).
func (c *convergeClaimant) drainTasks() []rigTask {
	var drained []rigTask
	for {
		select {
		case task := <-c.took:
			drained = append(drained, task)
		default:
			return drained
		}
	}
}

// Check 1 of run one. The seeded implementer takes its initial implementing task from the card of
// the daemon's publish, which confirms it, completes in that task's turn, and keeps the turn open.
// The completion hands testing to the tester. The transition raises the tester's phases row to
// entry 1 and writes that entry's own task in its own transaction (workflow.Engine.enter), and
// the start it writes creates the tester's claim and queues it that task. The launch of that
// claim does not run: the boot's relaunch of the implementer spent the burst of the pace this
// daemon is held to, so the daemon's wake pacing has not let this one run yet and the start waits
// for it, which the state names (api.State.WakesWaiting).
func (r *phaseEntryConvergeLive) theStartWaitsForTheLaunch() {
	t := r.t
	tester := r.token(claim.RoleTester)
	r.imp = r.servedClaimant(claim.RoleImplementer, "ses_implementer")
	r.note("the implementer is registered and ready on the launch this boot made for the claim the fixture left mid-launch; that launch spent the burst of %d wake(s) a minute in bursts of %d",
		convergeWakeRate, convergeWakeBurst)
	first := r.imp.awaitTask("the initial implementing task the ready repair publishes", convergeOwedBound)
	testwait.Eventually(t, "the initial implementing delivery confirmed by the card's take", func() bool {
		working, found, err := r.st.ReadClaim(context.Background(), r.imp.token)
		if err != nil || !found {
			t.Fatalf("read the implementer's claim: found %t, error %v", found, err)
		}
		// The take of the card is what confirms the task (supervise's cardTaken), and the card
		// opens the task's turn on a claim out of one.
		return working.State == supervise.StateWorking && working.Pending != nil &&
			working.Pending.ID == first.DeliveryID && working.Pending.Phase == phase.Implementing &&
			!working.Pending.ConfirmedAt.IsZero()
	})
	r.note("read back: the initial implementing delivery %s reached the implementer's session, and the take of its card confirmed it and opened its turn", first.DeliveryID)
	if status, failure := r.imp.complete("implemented it", convergeFirstHead, "", r.imp.report("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.note("drove POST /legion/v1/handoff/complete for the implementer at %s from its initial task's turn, which it goes on in: 200", convergeFirstHead)
	got := r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
	r.note("read back: %s is in %s, status %s", r.key, got.Phase, got.Status)

	var queued *api.DeliveryView
	testwait.Eventually(t, "the tester's claim queued the task of its first entry", func() bool {
		for _, c := range r.d.claims() {
			if c.Token == tester {
				queued = c.Pending
				return queued != nil
			}
		}
		return false
	})
	waiting, held := r.waitingLaunch(tester)
	if !held {
		t.Fatalf("the daemon holds no launch for %s, want the one its pace has not let run: the proof turns on that wait", tester)
	}
	if r.launched(tester) {
		t.Fatalf("the fake runtime was asked to start a process for %s, want no launch while the pace holds it", tester)
	}
	phaseEntry, givenEntry := r.entries()
	if phaseEntry != 1 || givenEntry != 1 || queued.Phase != phase.Testing {
		t.Fatalf("the state reads phaseEntry %d, givenEntry %d with the tester holding %+v, want entry 1 queued as the testing phase's task",
			phaseEntry, givenEntry, queued)
	}
	if _, held = r.waitingLaunch(tester); !held || r.launched(tester) {
		t.Fatalf("the launch of %s has run while this check read the start, want it still held by the pace", tester)
	}
	r.queued = queued.ID
	r.note("read back: the tester's claim holds delivery %s, the %s phase's task, with phaseEntry %d and givenEntry %d; its launch is due at %s and no process has been started for it",
		queued.ID, queued.Phase, phaseEntry, givenEntry, waiting.DueAt.UTC().Format(time.RFC3339Nano))
}

// Check 2 of run one. The tester opens its own turn before it takes the entry-1 task.
// The listener refuses publication of that task and the implementing entry's task, so the
// issue-lane lock in check 3 can preserve both pending records without a take racing them.
func (r *phaseEntryConvergeLive) theBackwardMoveQueuesTheImplementingEntry() {
	t := r.t
	tester, implementer := r.token(claim.RoleTester), r.token(claim.RoleImplementer)
	r.awaitLaunch(tester)
	r.note("the pace let the tester's launch run: the fake runtime started its process")
	r.notices.blockTaskStores(true, tester, implementer)
	r.test = r.servedClaimant(claim.RoleTester, "ses_tester")
	r.test.startOwnTurn()
	testwait.Eventually(t, "the tester holding the unpublished entry-1 task in its own turn", func() bool {
		c := r.d.claim(tester)
		return c.State == string(supervise.StateWorking) && c.Pending != nil &&
			c.Pending.ID == r.queued && c.Pending.DeliveredAt == nil
	})
	r.note("the tester is working in its own turn; publication of delivery %s is refused by the listener", r.queued)

	if status, failure := r.test.moveBack(phase.Implementing, convergeTesterReason); status != http.StatusOK {
		t.Fatalf("the tester's backward move to implementing = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	back := r.waitFor("the issue back in implementing on its raised entry", func(got api.Issue) bool {
		return got.Phase == phase.Implementing && got.PhaseEntry > 0
	})
	var owed *supervise.Delivery
	testwait.Eventually(t, "the implementer's claim queued the task of the entry the move back raised", func() bool {
		stored, found, err := r.st.ReadClaim(context.Background(), implementer)
		if err != nil || !found {
			t.Fatalf("read the implementer's claim: found %t, error %v", found, err)
		}
		owed = stored.Pending
		return owed != nil && owed.Entry == back.PhaseEntry &&
			owed.Generation == back.Generation && owed.Phase == phase.Implementing
	})
	if !owed.DeliveredAt.IsZero() || !owed.ConfirmedAt.IsZero() || len(r.imp.drainTasks()) != 0 {
		t.Fatalf("the implementer was sent or confirmed its new entry's task %+v while it and the tester were in their turns, want it held", owed)
	}
	r.note("drove POST /legion/v1/phase/backward for the tester, to implementing, from a turn of its own: 200; %s is in implementing on entry %d, and the implementer's claim holds that entry's task %s unsent",
		r.key, back.PhaseEntry, owed.ID)
	testwait.Eventually(t, "the implementing entry's start row consumed before the lane is locked", func() bool {
		return len(r.startRows()) == 0
	})
	phaseEntry, givenEntry := r.entries()
	if phaseEntry != back.PhaseEntry || givenEntry != phaseEntry || !strings.Contains(owed.Task, "Reason: "+convergeTesterReason) {
		t.Fatalf("the implementing state reads phaseEntry %d, givenEntry %d with task %+v, want the move's own entry and task",
			phaseEntry, givenEntry, owed)
	}
	implementing, found, err := r.st.ReadClaim(context.Background(), implementer)
	if err != nil || !found {
		t.Fatalf("read the implementer's claim: found %t, error %v", found, err)
	}
	if pending := implementing.Pending; pending == nil || pending.ID != owed.ID || pending.Entry != phaseEntry ||
		pending.Generation != r.issue(r.key).Generation || pending.Phase != phase.Implementing ||
		!pending.ConfirmedAt.IsZero() || !pending.DeliveredAt.IsZero() {
		t.Fatalf("the implementer holds %+v, want its current implementing entry %d pending, unconfirmed and undelivered", pending, phaseEntry)
	}
	r.note("read back: the implementing entry's task is queued with phaseEntry %d and givenEntry %d, and no start row remains",
		phaseEntry, givenEntry)
}

// the lock is released. Entry 2's task then reaches the same session and its completion is
func (r *phaseEntryConvergeLive) theHeldEntryIsRefusedAndTheCurrentEntryIsWorked() {
	t := r.t
	ctx := context.Background()
	tester, implementer := r.token(claim.RoleTester), r.token(claim.RoleImplementer)

	lock, err := r.st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("take the lane's lock: %v", err)
	}
	locked := true
	defer func() {
		if locked {
			_ = lock.Rollback(ctx)
		}
	}()
	if _, err := lock.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || $1::text))", r.key); err != nil {
		t.Fatalf("take the lane's lock on %s: %v", r.key, err)
	}
	r.note("holding the issue-lane lock before the implementer's second push and completion")

	r.push(convergeFirstHead, convergeSecondHead, "fix the fault the tests showed")
	if status, failure := r.imp.complete("fixed the fault the tests showed", convergeSecondHead, "", r.imp.report("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's second completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.note("drove the implementer's push of %s and GitHub's synchronize of #%d to it, then its completion there, still in its first turn: 200", convergeSecondHead, r.number)
	r.waitFor("the issue in testing again", func(got api.Issue) bool { return got.Phase == phase.Testing })
	testwait.Eventually(t, "the tester's phases row raised to entry 2", func() bool {
		phaseEntry, _ := r.entries()
		return phaseEntry == 2
	})
	phaseEntry, givenEntry := r.entries()
	if now := r.d.claim(tester).Pending; now == nil || now.ID != r.queued || now.DeliveredAt != nil || now.ConfirmedAt != nil {
		t.Fatalf("the tester holds %+v, want the task of entry 1 (%s) still unconfirmed and undelivered", now, r.queued)
	}
	if phaseEntry != 2 || givenEntry != 1 {
		t.Fatalf("the state reads phaseEntry %d, givenEntry %d where the tester's claim holds entry 1's task, want 2 and 1", phaseEntry, givenEntry)
	}
	starts := r.startRows()
	if len(starts) != 1 || starts[0].role != claim.RoleTester || starts[0].entry != 2 {
		t.Fatalf("the start rows of %s = %+v, want the one the second testing entry wrote for the tester", r.key, starts)
	}
	r.note("read back: phaseEntry %d, givenEntry %d — the tester still holds entry 1's task (%s) unsent, and the start row of entry 2 (#%d, %d attempt(s)) waits: %s",
		phaseEntry, givenEntry, r.queued, starts[0].id, starts[0].attempts, starts[0].lastErr)

	held, found, err := r.st.ReadClaim(ctx, tester)
	if err != nil || !found {
		t.Fatalf("read the tester's claim: found %t, error %v", found, err)
	}
	if pending := held.Pending; held.State != supervise.StateWorking || held.ServingGeneration != 0 ||
		pending == nil || pending.ID != r.queued || pending.Entry != 1 || pending.Phase != phase.Testing ||
		pending.Generation != r.issue(r.key).Generation || !pending.ConfirmedAt.IsZero() || !pending.DeliveredAt.IsZero() {
		t.Fatalf("the tester is %s with ServingGeneration %d holding %+v, want its own turn with no retired run and entry 1's task unconfirmed, undelivered and of the current testing generation",
			held.State, held.ServingGeneration, pending)
	}
	r.note("read back under the lock: ServingGeneration=%d, and held task %s is entry %d of generation %d in phase %s, unconfirmed and undelivered",
		held.ServingGeneration, held.Pending.ID, held.Pending.Entry, held.Pending.Generation, held.Pending.Phase)

	status, failure := r.test.complete("tested the first head", convergeFirstHead, "pass", r.test.report("test"))
	if status != http.StatusConflict || failure.Code != "HANDOFF_STALE_ENTRY" {
		t.Fatalf("the old-head completion attributed to held entry 1 = %d %s %s, want 409 HANDOFF_STALE_ENTRY", status, failure.Code, failure.Error)
	}
	for _, identifier := range []struct {
		what    string
		pattern *regexp.Regexp
	}{
		{"served entry 1", regexp.MustCompile(`(?i)\bentry\s+1\b`)},
		{"current entry 2", regexp.MustCompile(`(?i)\bentry\s+2\b`)},
		{"old head " + convergeFirstHead, regexp.MustCompile(`\b` + regexp.QuoteMeta(convergeFirstHead) + `\b`)},
		{"current head " + convergeSecondHead, regexp.MustCompile(`\b` + regexp.QuoteMeta(convergeSecondHead) + `\b`)},
	} {
		if !identifier.pattern.MatchString(failure.Error) {
			t.Fatalf("the refusal = %q, want it to identify the %s", failure.Error, identifier.what)
		}
	}
	r.note("read back under the lock: the old-head completion attributed to held entry 1 = 409 %s — %s", failure.Code, failure.Error)
	if after := r.issue(r.key); after.Phase != phase.Testing || after.PhaseEntry != 2 {
		t.Fatalf("%s is in %s on entry %d after the refused completion, want testing on entry 2", r.key, after.Phase, after.PhaseEntry)
	}
	row := rolePhaseRow(t, r.st.Pool(), r.key, claim.RoleTester)
	if row.Verdict != "" || row.HandoffCommit != "" || row.HandoffRecord != "" || row.HandoffVersion != 0 {
		t.Fatalf("the tester's phases row holds verdict %q at commit %q with handoff %q version %d after the refusal, want none",
			row.Verdict, row.HandoffCommit, row.HandoffRecord, row.HandoffVersion)
	}
	r.note("read back: %s remains in testing on entry 2, with no tester verdict or handoff recorded", r.key)

	r.test.endTurn()
	r.note("the tester's own turn ended while the issue-lane lock remains held")
	r.imp.endTurn()
	r.note("the implementer's turn ended while the issue-lane lock remains held")
	// never empties: the wait checks the tester's tasks on each poll to fail at that delivery while
	// the lock is held, and the check after it covers a task that arrives as Pending empties.
	noTesterTask := func() {
		if sent := r.test.drainTasks(); len(sent) != 0 {
			t.Fatalf("the tester was sent %s while entry 2's start was locked, want entry 1 (%s) retired unsent", sent[0].DeliveryID, r.queued)
		}
	}
	testwait.Eventually(t, "the obsolete tester task retired unsent while entry 2's start stays locked", func() bool {
		noTesterTask()
		return r.d.claim(tester).Pending == nil
	})
	noTesterTask()
	testwait.Eventually(t, "the implementer's task of the implementing phase dropped unsent", func() bool {
		return r.d.claim(implementer).Pending == nil
	})
	if sent := r.imp.drainTasks(); len(sent) != 0 {
		t.Fatalf("the implementer was sent %s, want no task: the one its entry held was for implementing, which the issue has left", sent[0].DeliveryID)
	}
	r.note("read back under the lock: the obsolete tester task %s and the implementer's implementing task retired unsent", r.queued)
	r.notices.blockTaskStores(false, tester, implementer)
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("let the lane's lock go: %v", err)
	}
	locked = false

	second := r.test.awaitTask("the task of the entry the phase is on", convergeOwedBound)
	if second.DeliveryID == r.queued {
		t.Fatalf("the tester was sent obsolete delivery %s, want entry 2's own task to the same session", second.DeliveryID)
	}
	testwait.Eventually(t, "the tester given the entry the phase is on", func() bool {
		phaseEntry, givenEntry = r.entries()
		return phaseEntry == 2 && givenEntry == 2
	})
	r.note("read back: the tester was sent %s (%s), and the state reads phaseEntry %d, givenEntry %d",
		second.DeliveryID, firstLine(second.Message), phaseEntry, givenEntry)

	if status, failure := r.test.complete("tested the fix", convergeSecondHead, "pass", r.test.report("test")); status != http.StatusOK {
		t.Fatalf("the completion of entry 2's work = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.test.endTurn()
	moved := r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
	r.note("drove POST /legion/v1/handoff/complete in the turn entry 2's task started: 200, and %s is in %s", r.key, moved.Phase)
}

// The implementer's session may hold a task no step read. Run one leaves none there, since the
// task its move back raised was dropped unsent, but such a task, read as the sweep's delivery,
// would let this run pass on a daemon that re-sends nothing. The step therefore drains every task
// the session has taken before it lets the lock go, while no start of the issue can be on its way,
// and then holds that the task which arrives was minted from an outbox row written after the
// deleted one: an `outbox:<id>` delivery whose row id is above the deleted row's,
func (r *phaseEntryConvergeLive) aDeletedStartRowLosesNoWork() {
	t := r.t
	ctx := context.Background()
	implementer := r.token(claim.RoleImplementer)
	before := r.d.claim(implementer)
	if before.State != string(supervise.StateIdle) || before.Pending != nil {
		t.Fatalf("the implementer is %s holding %+v, want it idle with no task: the row this step deletes is the only work owed to it",
			before.State, before.Pending)
	}

	r.rev = r.servedClaimant(claim.RoleReviewer, "ses_reviewer")
	r.rev.awaitTask("the reviewer's task", convergeOwedBound)
	r.note("the reviewer came up on the start the move to reviewing wrote, and took its task, before the lock below")

	lock, err := r.st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("take the lane's lock: %v", err)
	}
	locked := true
	defer func() {
		if locked {
			_ = lock.Rollback(ctx)
		}
	}()
	if _, err := lock.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || $1::text))", r.key); err != nil {
		t.Fatalf("take the lane's lock on %s: %v", r.key, err)
	}
	r.note("holding the advisory lock a lane takes before it claims a lifecycle row of %s, so the start row the move writes cannot be run", r.key)

	if status, failure := r.rev.moveBack(phase.Implementing, convergeReviewerReason); status != http.StatusOK {
		t.Fatalf("the reviewer's backward move to implementing = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.rev.endTurn()
	r.waitFor("the issue back in implementing", func(got api.Issue) bool { return got.Phase == phase.Implementing })
	var starts []convergeStart
	testwait.Eventually(t, "the start row of the implementer's new entry", func() bool {
		starts = r.startRows()
		return len(starts) == 1 && starts[0].role == claim.RoleImplementer
	})
	deleted := starts[0]
	phaseEntry, givenEntry := r.entries()
	if _, err := r.st.Pool().Exec(ctx, "delete from outbox where id = $1", deleted.id); err != nil {
		t.Fatalf("delete the start row %d: %v", deleted.id, err)
	}
	// Every task run one left unread is drained here, under the lock: no lane can have run a
	for _, left := range r.imp.drainTasks() {
		r.note("drained a task the implementer's session took before the delete and no step read: %s (%s)",
			left.DeliveryID, firstLine(left.Message))
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("let the lane's lock go: %v", err)
	}
	locked = false
	r.note("drove POST /legion/v1/phase/backward for the reviewer, to implementing, from its review task's turn, and deleted the start row that move wrote (#%d, entry %d, %d attempt(s)) before any lane ran it; the state reads phaseEntry %d, givenEntry %d",
		deleted.id, deleted.entry, deleted.attempts, phaseEntry, givenEntry)
	if deleted.attempts != 0 || phaseEntry != deleted.entry || givenEntry >= phaseEntry {
		t.Fatalf("the deleted row %+v left the state at phaseEntry %d, givenEntry %d, want an untried row of the entry the phase is on with the claim behind it",
			deleted, phaseEntry, givenEntry)
	}
	if left := r.startRows(); len(left) != 0 {
		t.Fatalf("the outbox holds %+v after the delete, want no start row of %s at all", left, r.key)
	}

	// No fact of the project arrives from here on: what sends the entry's work is the daemon's
	// own sweep.
	task := r.imp.awaitTask(fmt.Sprintf("the work of entry %d, which the implementer's phases row names and whose start row %s%d this step deleted",
		deleted.entry, outboxDeliveryPrefix, deleted.id), convergeOwedBound)
	rest, minted := strings.CutPrefix(task.DeliveryID, outboxDeliveryPrefix)
	if !minted {
		t.Fatalf("the implementer was sent delivery %q, which names no outbox row, want %s<id> of a row the sweep wrote after the deleted row %s%d",
			task.DeliveryID, outboxDeliveryPrefix, outboxDeliveryPrefix, deleted.id)
	}
	row, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		t.Fatalf("the implementer was sent delivery %q, whose row id does not parse (%v), want %s<id> of a row the sweep wrote after the deleted row %s%d",
			task.DeliveryID, err, outboxDeliveryPrefix, outboxDeliveryPrefix, deleted.id)
	}
	if row <= deleted.id {
		t.Fatalf("the implementer was sent delivery %s, of row %d, at or below the deleted row %s%d, want a row the sweep wrote after the delete",
			task.DeliveryID, row, outboxDeliveryPrefix, deleted.id)
	}
	if !strings.Contains(task.Message, "Reason: "+convergeReviewerReason) {
		t.Fatalf("the implementer was sent %q, want the task entry %d names, which the reviewer's move back wrote", task.Message, deleted.entry)
	}
	testwait.Eventually(t, "the implementer given the entry its phases row names", func() bool {
		phaseEntry, givenEntry = r.entries()
		return phaseEntry == deleted.entry && givenEntry == deleted.entry
	})
	r.note("read back: with no fact of the project arriving, the sweep (period %s here, %s in the shipped binary) sent the implementer %s (%s) on its own session, row %d above the deleted row %s%d, and the state reads phaseEntry %d, givenEntry %d",
		convergeEntrySweep, entrySweepInterval, task.DeliveryID, firstLine(task.Message), row, outboxDeliveryPrefix, deleted.id, phaseEntry, givenEntry)
	r.imp.endTurn()
}

func (r *phaseEntryConvergeLive) stateCarriesBothNumbers() {
	t := r.t
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET /legion/v1/state = %d %s, want 200", status, body)
	}
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	issue, recorded := state.Issues[r.key]
	if !recorded {
		t.Fatalf("the state records no issue %s", r.key)
	}
	phaseEntry, carriesPhase := issue["phaseEntry"]
	givenEntry, carriesGiven := issue["givenEntry"]
	if !carriesPhase || !carriesGiven {
		t.Fatalf("the state's %s carries phaseEntry %t and givenEntry %t, want both keys", r.key, carriesPhase, carriesGiven)
	}
	r.note("read back from GET /legion/v1/state: %s carries phaseEntry %s and givenEntry %s", r.key, phaseEntry, givenEntry)
}
