package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// eventWaitRow drives one outbox row of runner, one run at a time, on clock, the outbox's clock
// (outbox.now): each run moves the clock to the moment the row is due and drains the outbox there.
// w is the workflow runtime whose hook the claims' machines tell each change of a claim
// (supervise.Deps.ClaimChanged, workflowRuntime.claimChanged), nil where no machine of the row's
// rig tells one; its release runs on the test's goroutine, as one pass of the daemon's loop
// (releaseChanged).
type eventWaitRow struct {
	t      *testing.T
	runner *outbox
	pool   *store.Pool
	clock  *heldClock
	w      *workflowRuntime
	id     int64
	logs   *syncBuffer
	// runs is every moment the row was run at, in order.
	runs []time.Time
}

// eventWaitState is the row as the store holds it: its attempts, when it is due, its wait's step
// and key, and whether the outbox still holds it.
type eventWaitState struct {
	attempts int
	due      time.Time
	step     int
	key      string
	queued   bool
}

func (d *eventWaitRow) state() eventWaitState {
	d.t.Helper()
	var s eventWaitState
	err := d.pool.QueryRow(context.Background(), "select attempts, next_at, wait_step, wait_for from outbox where id = $1", d.id).
		Scan(&s.attempts, &s.due, &s.step, &s.key)
	if errors.Is(err, pgx.ErrNoRows) {
		return eventWaitState{}
	}
	if err != nil {
		d.t.Fatalf("read row %d: %v", d.id, err)
	}
	s.queued = true
	return s
}

// drain runs every row of the outbox due at the clock's moment, once (outbox.RunOnce).
func (d *eventWaitRow) drain() {
	d.t.Helper()
	if err := d.runner.RunOnce(context.Background()); err != nil {
		d.t.Fatalf("drain the outbox: %v", err)
	}
}

// run moves the clock to the row's due moment, where that is ahead, and drains the outbox there,
// and fails the test unless the drain ran the row: it ended, or its attempts rose by one.
func (d *eventWaitRow) run() eventWaitState {
	d.t.Helper()
	before := d.state()
	if !before.queued {
		d.t.Fatalf("row %d is no longer in the outbox, want it waiting", d.id)
	}
	if now := d.clock.Now(); before.due.After(now) {
		d.clock.advance(before.due.Sub(now))
	}
	d.runs = append(d.runs, d.clock.Now())
	d.drain()
	after := d.state()
	if after.queued && after.attempts != before.attempts+1 {
		d.t.Fatalf("the drain at row %d's moment left it at %d attempts, want %d: the row did not run", d.id, after.attempts, before.attempts+1)
	}
	return after
}

// waitsOn runs the row n times and fails the test unless each run left it waiting for key on the
// capped backoff of a wait: its step one higher, and due
// record.RoleWaitBackoff of the step it ran at after that run. A row that reached the cap is due
// every RoleWaitBackoffMost, at most 12 runs an hour.
func (d *eventWaitRow) waitsOn(key string, n int) {
	d.t.Helper()
	step := d.state().step
	for range n {
		after := d.run()
		at := d.runs[len(d.runs)-1]
		if !after.queued {
			d.t.Fatalf("row %d left the outbox at its run at step %d, want it waiting for %s", d.id, step, key)
		}
		if after.key != key || after.step != step+1 || !after.due.Equal(at.Add(record.RoleWaitBackoff(step))) {
			d.t.Fatalf("after its run at step %d row %d waits for %q at step %d, due %s after the run; want %q at step %d, due %s after it",
				step, d.id, after.key, after.step, after.due.Sub(at), key, step+1, record.RoleWaitBackoff(step))
		}
		step++
	}
}

// waitsOnToTheCap runs the row, every run on waitsOn's terms, until two of its runs have each left
// it waiting the cap (record.RoleWaitBackoffMost), the most a wait waits, so at most 12 runs an
// hour.
func (d *eventWaitRow) waitsOnToTheCap(key string) {
	d.t.Helper()
	for capped := 0; capped < 2; {
		step := d.state().step
		d.waitsOn(key, 1)
		if record.RoleWaitBackoff(step) == record.RoleWaitBackoffMost {
			capped++
		}
	}
}

// forget takes, without releasing anything, every change of a claim the rig's hook recorded so
// far, so the release after an event is that event's alone.
func (d *eventWaitRow) forget() {
	if d.w != nil && d.w.changed.waiting() > 0 {
		_, _ = d.w.changed.take(context.Background())
	}
}

// release runs one pass of the daemon's release of the changes of claims its hook recorded
// (workflowRuntime.releaseChanged), on the test's goroutine.
func (d *eventWaitRow) release() {
	d.t.Helper()
	if d.w == nil || d.w.changed.waiting() == 0 {
		return
	}
	keys, _ := d.w.changed.take(context.Background())
	if err := d.w.outbox.releaseChanged(context.Background(), keys); err != nil {
		d.t.Fatalf("release the rows waiting for %v: %v", keys, err)
	}
}

// dueAtItsEvent raises event, which records the fact the row waits for, and fails the test unless
// that made the row due at once, its step back at 0 (record.Store.ExpediteWaits), and the first
// drain after it, at the same moment, ran the row. An
// event that a claim's machine tells reaches the outbox through the hook's release, which runs
// here once event returns. An event written on the wall clock, as the workflow's and admission's
// are, makes due only a row whose moment is after the wall clock (ExpediteWaits moves no row that
// is due already), so a rig whose event is one keeps its clock, and with it the row's moment,
// ahead of the wall clock (E12, reservedTreeRig.start), and such an event leaves the row due at
// the wall clock's moment, behind the rig's clock. A rig's clock still behind the wall clock is
// moved to it.
func (d *eventWaitRow) dueAtItsEvent(event func()) {
	d.t.Helper()
	wantListedWaitLogged(d.t, d.logs.String(), d.id)
	d.forget()
	event()
	d.release()
	if wall := time.Now().UTC(); wall.After(d.clock.Now()) {
		d.clock.advance(wall.Sub(d.clock.Now()))
	}
	got := d.state()
	if !got.queued {
		d.t.Fatalf("row %d left the outbox at its event, want it due", d.id)
	}
	if got.due.After(d.clock.Now()) || got.step != 0 {
		d.t.Fatalf("after its event row %d is due %s from now at step %d, want due at once at step 0", d.id, got.due.Sub(d.clock.Now()), got.step)
	}
	d.drain()
	if after := d.state(); after.queued && after.attempts != got.attempts+1 {
		d.t.Fatalf("the first drain after its event left row %d at %d attempts, want %d: it did not run at its event", d.id, after.attempts, got.attempts+1)
	}
	ends := loggedMessages(d.t, d.logs.String(), wantWaitEndedLine)
	count := 0
	for _, line := range ends {
		if line["row"] == float64(d.id) {
			count++
		}
	}
	want := 0
	if !d.state().queued {
		want = 1
	}
	if count != want {
		d.t.Errorf("row %d logged %d wait ends, want %d:\n%s", d.id, count, want, d.logs.String())
	}
}

// dueWhenItsEndBeatsTheRetry claims the row, due now and waiting for nothing, and runs it once
// (outbox.execute), and fails the test unless the run answers an event wait for key. It then
// raises end, which ends what the run waits for, and releases what the claim-change hook recorded
// of it as one pass of the daemon's loop does, while the row is still leased and holds no key, so
// that release cannot find it. It settles the run after that (outbox.settle), whose retry commits
// key as the row's wait, and fails the test unless the row is then due at once at step 0 on key
// (outbox.claimWaitEnded) and the first drain after it runs the row.
func (d *eventWaitRow) dueWhenItsEndBeatsTheRetry(key string, end func()) {
	d.t.Helper()
	ctx := context.Background()
	if got := d.state(); !got.queued || got.key != "" {
		d.t.Fatalf("before its first run row %d waits for %q (queued %t), want it queued waiting for nothing", d.id, got.key, got.queued)
	}
	var held record.OutboxRow
	if err := store.Transact(ctx, d.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		held, claimed, err = d.runner.records.ClaimRow(ctx, tx, d.id, d.clock.Now(), time.Hour)
		if err == nil && !claimed {
			err = errors.New("the row could not be claimed")
		}
		return err
	}); err != nil {
		d.t.Fatalf("claim row %d: %v", d.id, err)
	}
	cause := d.runner.execute(ctx, held)
	var waiting eventWaiting
	if !errors.As(cause, &waiting) || waiting.key != key {
		d.t.Fatalf("row %d's run answered %v, want an event wait for %q", d.id, cause, key)
	}
	d.forget()
	end()
	d.release()
	var woken bool
	var lease string
	if err := d.pool.QueryRow(ctx, "select wait_woken, lease_token from outbox where id = $1", d.id).Scan(&woken, &lease); err != nil {
		d.t.Fatalf("read row %d after the release of its wait's end: %v", d.id, err)
	}
	if woken || lease != held.LeaseToken {
		d.t.Fatalf("after the release of its wait's end row %d is woken %t under lease %q, want it not woken and still leased by %q", d.id, woken, lease, held.LeaseToken)
	}

	d.runner.settle(ctx, held, cause)
	retried := d.state()
	if !retried.queued || retried.key != key || retried.step != 0 || retried.due.After(d.clock.Now()) || retried.attempts != held.Attempts+1 {
		d.t.Fatalf("once its retry committed row %d is %+v, want it due now at step 0 waiting for %q after %d attempts: what it waited for ended before that commit",
			d.id, retried, key, held.Attempts+1)
	}
	d.drain()
	if after := d.state(); after.queued && after.attempts != retried.attempts+1 {
		d.t.Fatalf("the first drain after its retry left row %d at %d attempts, want %d: it did not run", d.id, after.attempts, retried.attempts+1)
	}
}

// keepsTheOutboxBackoff runs the row n times and fails the test unless each run left it on the
// outbox's own backoff (fault.Backoff, by its attempts), waiting for nothing an event of the
// daemon's makes due: a wait whose end the daemon does not record. A plain failure of the row would
// store the same backoff, so it also fails the test unless logs, the runner's JSON log, holds no
// `outbox row failed` line: each run was a wait.
func (d *eventWaitRow) keepsTheOutboxBackoff(n int, logs *syncBuffer) {
	d.t.Helper()
	for range n {
		attempts := d.state().attempts
		after := d.run()
		at := d.runs[len(d.runs)-1]
		if !after.queued {
			d.t.Fatalf("row %d left the outbox at its run after %d attempts, want it waiting", d.id, attempts)
		}
		if after.key != "" || after.step != 0 || !after.due.Equal(at.Add(fault.Backoff(attempts))) {
			d.t.Fatalf("after its run at %d attempts row %d waits for %q at step %d, due %s after the run; want the outbox's backoff, %s, waiting for nothing",
				attempts, d.id, after.key, after.step, after.due.Sub(at), fault.Backoff(attempts))
		}
	}
	if failed := loggedMessages(d.t, logs.String(), "outbox row failed"); len(failed) != 0 {
		d.t.Fatalf("row %d logged %d of its runs as failed (%v), want every run a wait", d.id, len(failed), failed)
	}
}

// waitsOnAtItsMoment runs the row n times and fails the test unless each run left it waiting for
// key, its step one higher, and due moment after that run: an event wait that names its moment
// (wait.Until), which runs then whatever step its capped backoff stands at (retry).
func (d *eventWaitRow) waitsOnAtItsMoment(key string, moment time.Duration, n int) {
	d.t.Helper()
	step := d.state().step
	for range n {
		after := d.run()
		at := d.runs[len(d.runs)-1]
		if !after.queued {
			d.t.Fatalf("row %d left the outbox at its run at step %d, want it waiting for %s", d.id, step, key)
		}
		if after.key != key || after.step != step+1 || !after.due.Equal(at.Add(moment)) {
			d.t.Fatalf("after its run at step %d row %d waits for %q at step %d, due %s after the run; want %q at step %d, due %s after it",
				step, d.id, after.key, after.step, after.due.Sub(at), key, step+1, moment)
		}
		step++
	}
}

// lastError is the error the row's last run left on it, "" where the outbox no longer holds the
// row.
func (d *eventWaitRow) lastError() string {
	d.t.Helper()
	var last string
	err := d.pool.QueryRow(context.Background(), "select coalesce(last_error, '') from outbox where id = $1", d.id).Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		d.t.Fatalf("read the last error of row %d: %v", d.id, err)
	}
	return last
}

// eventWaitHarness is one isolated database with the trees roots open, the daemon's own claim store
// (store.Store) under a supervisor on the fake runtime, the outbox on a held clock, and the
// workflow runtime whose hook every machine the supervisor makes tells of each change of its claim.
type eventWaitHarness struct {
	t       *testing.T
	ctx     context.Context
	clock   *heldClock
	pool    *store.Pool
	records record.Store
	trees   *store.Store
	sup     *supervisor
	rt      *fake.Runtime
	runner  *outbox
	w       *workflowRuntime
	logs    *syncBuffer
}

func newEventWaitHarness(t *testing.T, roots ...string) *eventWaitHarness {
	t.Helper()
	clock := microClock()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	trees := outboxTreeStore(t, pool, roots...)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	logs := &syncBuffer{}
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion",
		dispatchProject: "LEGION", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: clock.Now, log: debugLogTo(logs),
		acts: outboxActs{
			provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
			},
		},
	}
	w := &workflowRuntime{outbox: runner, log: quietLogger(), changed: newWakeSet[string]()}
	sup.deps.ClaimChanged = w.claimChanged
	return &eventWaitHarness{t: t, ctx: context.Background(), clock: clock, pool: pool, records: records, trees: trees, sup: sup,
		rt: rt, runner: runner, w: w, logs: logs}
}

// issue records key as the root of its own tree, at generation 1, standing in at with status.
func (h *eventWaitHarness) issue(key string, at phase.Phase, status string, tune func(*record.Issue)) record.Issue {
	h.t.Helper()
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: key, Title: key, Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
	if tune != nil {
		tune(&issue)
	}
	putOutboxIssue(h.t, h.pool, h.records, issue)
	return issue
}

// lingering records key as a root whose tree lingers after its close, at generation 1.
func (h *eventWaitHarness) lingering(key string) record.Issue {
	until := h.clock.Now().Add(time.Hour)
	return h.issue(key, phase.Done, "done", func(issue *record.Issue) { issue.LingerUntil = &until })
}

// queue writes payload's row for issue, due at, and answers the row's driver.
func (h *eventWaitHarness) queue(issue string, payload record.OutboxPayload, at time.Time) *eventWaitRow {
	h.t.Helper()
	id := queueRow(h.t, h.pool, h.records, mustOutboxRow(h.t, issue, payload, at))
	return &eventWaitRow{t: h.t, runner: h.runner, pool: h.pool, clock: h.clock, w: h.w, id: id, logs: h.logs}
}

// machine is the supervisor's machine of token.
func (h *eventWaitHarness) machine(token claim.Token) *supervise.Machine {
	h.t.Helper()
	machine, found := h.sup.Machine(token)
	if !found {
		h.t.Fatalf("no machine for %s", token)
	}
	return machine
}

// working is role's claim on issue, in tree, launched, ready and in a turn.
func (h *eventWaitHarness) working(tree, issue string, role claim.Role) (claim.Token, *supervise.Machine) {
	h.t.Helper()
	token := launchedClaim(h.t, h.sup, tree, issue, role)
	machine := h.machine(token)
	if err := machine.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		h.t.Fatalf("the turn of %s: %v", token, err)
	}
	if got := machine.Claim().State; got != supervise.StateWorking {
		h.t.Fatalf("%s after its turn started is %s, want working", token, got)
	}
	return token, machine
}

// suspended is role's claim on key, in key's own tree, suspended by by with its session kept.
func (h *eventWaitHarness) suspended(key string, role claim.Role, by supervise.SuspendSource) (claim.Token, *supervise.Machine) {
	h.t.Helper()
	token := mustClaimToken(h.t, key, role)
	machine, _, err := h.sup.Create(h.ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key, Role: role,
		Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended, SuspendedBy: by,
		Session: "ses-" + string(role), SessionFile: h.t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		h.t.Fatalf("create the suspended %s: %v", token, err)
	}
	return token, machine
}

// R6: each listed wait for an event of the daemon's own (E5 to E20, with E6 and E6b covering both
// waits of stopInLeftTree, and E19 to E19d covering a notice behind an earlier notice's finish,
// refused finish and delete; E21 and E22, reviewerAtRecordedHead; E24, a notice whose architect's
// start is queued; E25, a held message whose wake's launch of a released reviewer waits for what
// its spec reads; E26 and E27, the step preparation's waits; E28, a start whose resume's launch
// waits for what its spec reads, and E28b, the end of that wait at a probe that makes no try; E29
// and E30, an unconditional start of the merger and a hook prompt to a released merger behind the
// merger's marked start or its launch), makes its row wait
// for that event's key on the capped backoff, E29 and E30 at the moment their waits name instead,
// and the event makes the row due at once, at its first outbox run after it. Each wait whose end
// the daemon does not record (O1 to O9) keeps its backoff. O10 is the one end of E29's and E30's
// waits that changes no claim, the marked start finishing without acting: the row runs at its
// moment, which the wait keeps for that end.
// E1, a start behind its claim's pending delivery,
// which waits for that delivery's change alone (record.WaitForPendingDelivery) rather than for any
// change of the claim, and E2 to E4, the design gate's waits, are no rows here: each has tests of
// its own (the TestEventWaitPendingDelivery and TestEventWaitDesignGate tests).
type listedEventWait struct {
	name string
	test func(t *testing.T)
}

func listedEventWaits() []listedEventWait {
	return []listedEventWait{
		{"E5 a start waits for its issue's claim still running in another tree", eventWaitStopElsewhere},
		{"E6 a stop of a tree the issue left waits for the claim still running there", eventWaitStopInLeftTree},
		{"E6b a stop of a tree the issue left waits for the machine of a stored claim that may still run there", eventWaitStopInLeftTreeMachine},
		{"E7 a stop waits for the machine of its stored claim", eventWaitStopWithoutMachine},
		{"E8 a workspace removal waits for the tree's close to retire a claim", eventWaitWorkspaceRemoval},
		{"E9 a reserved tree cleanup waits for the tree's claims to retire", eventWaitTreeCleanup},
		{"E10 a close of an issue's pod waits for its role stops", eventWaitRoleStops},
		{"E11 a close of an issue's pod waits for a stored claim that may run", eventWaitStoredClaim},
		{"E12 a release's teardown waits for its workspace check", eventWaitWorkspaceCheck},
		{"E13 a child architect's first start waits for its tree to run again", eventWaitTreeRuns},
		{"E14 a child architect's first start waits for the child's branch", eventWaitBranch},
		{"E15 a start waits for its tree's next epoch", eventWaitEpoch},
		{"E15b a start after its tree's cleanup confirmed waits for the next epoch", eventWaitEpochAfterTheCleanup},
		{"E15c a suspended claim's resume that meets its tree's reserved cleanup waits for the next epoch", eventWaitEpochAtTheResume},
		{"E15d failed and retired claims retry after their tree's cleanup", eventWaitEpochAtTheRetry},
		{"E16 a retirement waits for the task on its way to the agent", eventWaitTaskSending},
		{"E16b a look retirement waits for the task on its way to the agent", eventWaitLookTaskSending},
		{"E17 a start waits for the operator's hold to lift", eventWaitRuleHold},
		{"E17b a start whose claim the operator holds by the time it records the start waits for the hold to lift", eventWaitRuleHoldAtTheStart},
		{"E17c a start waits for the controller's hold to lift", eventWaitControllerHold},
		{"E18 an update ask waits for its claim's machine lock", eventWaitMachineBusy},
		{"E19 a notice waits behind an earlier notice to its architect", eventWaitEarlierNotice},
		{"E19b three notices behind a held one drain in three runs once it ends", eventWaitEarlierNotices},
		{"E19c a notice behind an earlier notice the listener refuses for itself runs at that end", eventWaitEarlierNoticeRefused},
		{"E19d a notice behind an earlier notice to its architect runs when that earlier notice is deleted", eventWaitEarlierNoticeDeleted},
		{"E20 a suspend waits for the turn its suspension is held for", eventWaitSuspendHeld},
		{"E21 a held message to a reviewer waits for its relaunch at the record's head", eventWaitReviewerAtAnotherHead},
		{"E22 a held message to a reviewer waits for its machine's lock", eventWaitReviewerMachineBusy},
		{"E24 a notice waits for its architect whose start is queued", eventWaitArchitectComing},
		{"E25 a held message to a released reviewer whose launch waits for its spec's reads waits for the launch's retry", eventWaitReviewerLaunchWaits},
		{"E26 a start of a step's agent waits for its claim to end another agent's turn", eventWaitStepTurnEnds},
		{"E27 a start that names no agent waits for the start of its step's agent", eventWaitStepAgentStart},
		{"E27b a start waits until its issue moves past the suspended step", eventWaitStepMovesPast},
		{"E28 a start whose resume's launch waits for its spec's reads waits for the launch's retry", eventWaitStartLaunchWaits},
		{"E28b a start whose launch waited for its spec's reads is due when the probe's launch ends with no try", eventWaitStartLaunchCheckRefused},
		{"E29 an unconditional start of the merger waits for the launch its claim's sign-off mark is for", eventWaitMarkedMergerLaunch},
		{"E30 a hook prompt to a released merger waits for its queued marked start", eventWaitDeliveryMarkedMergerStart},
		{"O1 a write waits for a Dispatch that serves its route", eventWaitNoRoute},
		{"O2 a claim release waits for Dispatch to apply it", eventWaitClaimRelease},
		{"O3 a fresh session waits for the Envoy listener to free its role", eventWaitForgetsForRole},
		{"O4 a notice waits for the moment an earlier notice is due", eventWaitNamedMoment},
		{"O5 a row waits out another row's GitHub rate limit", eventWaitRateLimit},
		{"O6 a task's branch waits to join again the needs of a task a later version changed during its join", eventWaitTaskChangedInTheJoin},
		{"O7 a start of a role its issue's live pod was built before waits for that pod to go", eventWaitPodLacksTheRole},
		{"O8 a task-branch start waits for a pod that can adopt its branch", eventWaitPodLacksTaskBranch},
		{"O9 a next-change start waits for its last merged head", eventWaitNoMergedHead},
		{"O10 an unconditional start of the merger runs at its moment behind a marked start that finishes without acting", eventWaitMarkedStartFinishedUnacted},
	}
}

func TestEventWaitListedAndLogged(t *testing.T) {
	t.Parallel()
	for _, row := range listedEventWaits() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.test(t)
		})
	}
}

// E5: a start of an issue carried into a tree of its own waits while one of its claims still runs
// in its old tree (stopElsewhere), for that claim's change; the turn's end lands the suspension the
// start asked for, which makes the start due at once.
func eventWaitStopElsewhere(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208", "LEGION-209")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	h.issue("LEGION-209", phase.Implementing, "in_progress", func(issue *record.Issue) { issue.Generation, issue.HandedOver = 2, true })
	implementer, machine := h.working("LEGION-208", "LEGION-209", claim.RoleImplementer)
	start := h.queue("LEGION-209", record.SuperviseRequest{Op: "start", Tree: "LEGION-209", Role: claim.RoleArchitect, Generation: 2}, h.clock.Now())

	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	start.dueAtItsEvent(func() { endTurn(h.ctx, t, machine, implementer) })
}

// E6: a suspend of the tree the issue has left waits while its claim still runs there
// (stopInLeftTree), for the claim's change; the turn's end lands the suspension.
func eventWaitStopInLeftTree(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208", "LEGION-209")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	h.issue("LEGION-209", phase.Implementing, "in_progress", func(issue *record.Issue) { issue.Generation, issue.HandedOver = 2, true })
	implementer, machine := h.working("LEGION-208", "LEGION-209", claim.RoleImplementer)
	stop := h.queue("LEGION-209", record.SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Reason: "the tree of LEGION-208 lingers"}, h.clock.Now())

	stop.waitsOnToTheCap(record.WaitForClaim(implementer))
	stop.dueAtItsEvent(func() { endTurn(h.ctx, t, machine, implementer) })
}

// E6b: E6's other wait. A suspend of the tree the issue has left finds no machine for a stored
// claim that may still run in that tree (stopInLeftTree, StoredClaimMayRunIn), and waits for the
// claim's machine (record.WaitForClaim); the supervisor publishing it (supervisor.Create) makes
// the row due at once. It runs for the role's own claim and for a claim the row names (ClaimOf, an
// agent's slot).
func eventWaitStopInLeftTreeMachine(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent claim.Agent
	}{
		{name: "the role's own claim"},
		{name: "a claim the row names", agent: "implementer-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newEventWaitHarness(t, "LEGION-208", "LEGION-209")
			h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
			h.issue("LEGION-209", phase.Implementing, "in_progress", func(issue *record.Issue) { issue.Generation, issue.HandedOver = 2, true })
			token := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)
			var named claim.Token
			if tc.agent != "" {
				named = agentClaimToken(t, "LEGION-209", tc.agent)
				token = named
			}
			locator, err := h.rt.Spawn(h.ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleImplementer})
			if err != nil {
				t.Fatalf("mint a locator: %v", err)
			}
			stored := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", TreeEpoch: 1, Issue: "LEGION-209", Role: claim.RoleImplementer,
				Generation: 1, ServingGeneration: 1, State: supervise.StateWorking, Locator: &locator, Session: "ses-implementer", SessionFile: t.TempDir() + "/session.jsonl"}
			if err := h.trees.PutClaim(h.ctx, stored); err != nil {
				t.Fatalf("store the implementer's claim: %v", err)
			}
			stop := h.queue("LEGION-209", record.SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Claim: named, Generation: 1,
				Reason: "the tree of LEGION-208 lingers"}, h.clock.Now())

			stop.waitsOnToTheCap(record.WaitForClaim(token))
			stop.dueAtItsEvent(func() {
				if _, _, err := h.sup.Create(h.ctx, stored, ""); err != nil {
					t.Fatalf("supervise the stored implementer: %v", err)
				}
			})
		})
	}
}

// E7: a suspend that finds no machine for a stored claim that may still run waits for the claim's
// machine (stopWithoutMachine), as it does between a Create's write of the claim and the machine
// it publishes after; the supervisor publishing that machine (supervisor.Create) is a change of
// the claim its hook is told.
func eventWaitStopWithoutMachine(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Testing, "testing", nil)
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	locator, err := h.rt.Spawn(h.ctx, runtime.SpawnSpec{Claim: tester, Role: claim.RoleTester})
	if err != nil {
		t.Fatalf("mint a locator: %v", err)
	}
	stored := supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-208", TreeEpoch: 1, Issue: "LEGION-208", Role: claim.RoleTester,
		Generation: 1, ServingGeneration: 1, State: supervise.StateWorking, Locator: &locator, Session: "ses-tester", SessionFile: "/tmp/tester.jsonl"}
	if err := h.trees.PutClaim(h.ctx, stored); err != nil {
		t.Fatalf("store the tester's claim: %v", err)
	}
	stop := h.queue("LEGION-208", record.SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1,
		Reason: "the tester's step was stopped"}, h.clock.Now())

	stop.waitsOnToTheCap(record.WaitForClaim(tester))
	stop.dueAtItsEvent(func() {
		if _, _, err := h.sup.Create(h.ctx, stored, ""); err != nil {
			t.Fatalf("supervise the stored tester: %v", err)
		}
	})
}

// E8: a workspace removal at the linger's expiry waits while a claim of its issue is not retired
// (removeWorkspace), for that claim's change; the tree's close retires it.
func eventWaitWorkspaceRemoval(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.lingering("LEGION-208")
	architect, machine := h.suspended("LEGION-208", claim.RoleArchitect, supervise.SuspendedByDaemon)
	removal := h.queue("LEGION-208", record.WorkspaceRemove{Tree: "LEGION-208", Linger: 1}, h.clock.Now())

	removal.waitsOnToTheCap(record.WaitForClaim(architect))
	removal.dueAtItsEvent(func() {
		if err := machine.Handle(h.ctx, supervise.RequestTreeClose{Claim: architect}); err != nil {
			t.Fatalf("close the tree of %s: %v", architect, err)
		}
	})
}

// E9: a tree close that reserved its tree's cleanup waits while a claim of the tree is not retired
// (store.CleanupReservedTree), for a change of any claim of the tree; the close of that claim
// retires it.
func eventWaitTreeCleanup(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.lingering("LEGION-208")
	implementer, machine := h.suspended("LEGION-208", claim.RoleImplementer, supervise.SuspendedByDaemon)
	closing := h.queue("LEGION-208", record.SuperviseRequest{Op: "tree_close", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, Linger: 1},
		h.clock.Now())

	closing.waitsOnToTheCap(record.WaitForTreeClaims("LEGION-208"))
	closing.dueAtItsEvent(func() {
		if err := machine.Handle(h.ctx, supervise.RequestTreeClose{Claim: implementer}); err != nil {
			t.Fatalf("close the tree of %s: %v", implementer, err)
		}
	})
}

// closesIssues makes the harness's runtime one that closes an issue's pod under the store's
// authorization (closingRuntime), as a Kubernetes runtime does.
func (h *eventWaitHarness) closesIssues() {
	h.sup.deps.Runtime = &closingRuntime{Runtime: h.rt}
}

// E10: a close of an issue's pod waits while a role stop of the issue is still queued
// (store.ErrRoleStopsUnfinished), for the issue's role stops; the stop's finish makes it due.
func eventWaitRoleStops(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.closesIssues()
	h.lingering("LEGION-208")
	stopAt := h.clock.Now().Add(time.Hour)
	h.queue("LEGION-208", record.SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1,
		Reason: "the tree of LEGION-208 lingers"}, stopAt)
	closing := h.queue("LEGION-208", record.IssueSuspend{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1}, h.clock.Now())

	closing.waitsOnToTheCap(record.WaitForRoleStops("LEGION-208"))
	closing.dueAtItsEvent(func() {
		h.clock.advance(stopAt.Sub(h.clock.Now()))
		closing.drain()
	})
}

// E11: a close of an issue's pod waits while a stored claim of the issue may still hold a process
// (store.StoredClaimWait), for that claim's change; its suspension stops it.
func eventWaitStoredClaim(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.closesIssues()
	h.lingering("LEGION-208")
	tester := launchedClaim(t, h.sup, "LEGION-208", "LEGION-208", claim.RoleTester)
	machine := h.machine(tester)
	closing := h.queue("LEGION-208", record.IssueSuspend{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1}, h.clock.Now())

	closing.waitsOnToTheCap(record.WaitForClaim(tester))
	closing.dueAtItsEvent(func() {
		if err := machine.Handle(h.ctx, supervise.RequestSuspend{Claim: tester, By: supervise.SuspendedByDaemon, Reason: "the tree lingers"}); err != nil {
			t.Fatalf("suspend %s: %v", tester, err)
		}
		if got := machine.Claim().State; got != supervise.StateSuspended {
			t.Fatalf("%s after its suspend is %s, want suspended", tester, got)
		}
	})
}

// E12: a release's teardown waits while the release's own workspace check is still queued
// (store.ErrWorkspaceCheckUnfinished), for the check; the check's finish makes it due. The check's
// first authorization fails, so it is still queued when the teardown first runs, and its retry is
// put an hour out, where the event is raised.
func eventWaitWorkspaceCheck(t *testing.T) {
	ctx := context.Background()
	rig := newIdleRig(t)
	clock := &heldClock{at: time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)}
	logs := &syncBuffer{}
	rig.runner.log = debugLogTo(logs)
	rig.runner.now = clock.Now
	rig.runner.trees = &releaseCheckFaults{outboxTrees: rig.st, checkErr: errors.New("the check authorization transaction is unavailable")}
	rig.w.releaseIdlePods(ctx)
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the release once: %v", err)
	}
	checkAt := clock.Now().Add(time.Hour)
	var teardown int64
	if err := rig.pool.QueryRow(ctx, `with check_row as (update outbox set next_at = $2 where issue = $1 and kind = 'issue_bundle' returning id)
		select id from outbox where issue = $1 and kind = 'issue_release' and exists (select 1 from check_row)`, rig.issue.Key, checkAt).Scan(&teardown); err != nil {
		t.Fatalf("hold the check an hour out and read the waiting teardown: %v", err)
	}
	row := &eventWaitRow{t: t, runner: rig.runner, pool: rig.pool, clock: clock, id: teardown, logs: logs}
	if got := row.state(); got.key != record.WaitForWorkspaceCheck(rig.issue.Key) || got.step != 1 {
		t.Fatalf("the teardown after its first run waits for %q at step %d, want %q at step 1", got.key, got.step, record.WaitForWorkspaceCheck(rig.issue.Key))
	}

	row.waitsOnToTheCap(record.WaitForWorkspaceCheck(rig.issue.Key))
	row.dueAtItsEvent(func() {
		clock.advance(checkAt.Sub(clock.Now()))
		row.drain()
	})
}

// E13: the first start of a child's own architect waits while its tree lingers or its root waits
// in the line (startRoot), for the tree to run again; the root's re-admission and promotion make it
// due (admit's treeRunsAgain).
func eventWaitTreeRuns(t *testing.T) {
	rig := newChildArchitectRig(t)
	logs := &syncBuffer{}
	rig.runner.log = debugLogTo(logs)
	parkTheRootBeforeTheChildsRowsRun(rig)
	var id int64
	if err := rig.pool.QueryRow(rig.ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'architect'`, doorChild).Scan(&id); err != nil {
		t.Fatalf("read the waiting start of the child's architect: %v", err)
	}
	clock := microClock()
	rig.runner.now = clock.Now
	start := &eventWaitRow{t: t, runner: rig.runner, pool: rig.pool, clock: clock, id: id, logs: logs}

	start.waitsOnToTheCap(record.WaitForTreeRuns(doorRoot))
	start.dueAtItsEvent(func() { reopenTheRoot(rig) })
}

// E14: the first start of a child's own architect in a tree that runs waits while the child's
// branch row is still queued (startRoot), for that row; its finish makes the start due.
func eventWaitBranch(t *testing.T) {
	rig := newChildArchitectRig(t)
	clock := microClock()
	rig.runner.now = clock.Now
	logs := &syncBuffer{}
	rig.runner.log = debugLogTo(logs)
	rig.put(rig.member(doorChild, doorRoot, phase.Planning, "in_progress", "V"))
	id := queueRow(t, rig.pool, rig.records, mustOutboxRow(t, doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot,
		Role: claim.RoleArchitect, Generation: 1}, clock.Now()))
	branchAt := clock.Now().Add(time.Hour)
	queueRow(t, rig.pool, rig.records, mustOutboxRow(t, doorChild, record.IssueBranch{Generation: 1}, branchAt))
	start := &eventWaitRow{t: t, runner: rig.runner, pool: rig.pool, clock: clock, id: id, logs: logs}

	start.waitsOnToTheCap(record.WaitForBranch(doorChild))
	start.dueAtItsEvent(func() {
		clock.advance(branchAt.Sub(clock.Now()))
		start.drain()
	})
	if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); !found {
		t.Fatal("the start that ran once the child's branch was made created no architect claim")
	}
}

// reservedTreeRig is a root whose tree's cleanup its close reserved while it lingered at
// generation 1, then re-admitted at generation 2 by a person's todo, applied through the Dispatch
// mirror, the workflow engine and admission (apply): the re-admission's promotion waits for the
// cleanup, so the tree's next epoch is not open. apply also answers admission's delivery-rank reads
// through the shared fact helper. confirm confirms the cleanup, and promote applies a fact on which
// admission promotes again (Admission.Apply's release of a consumer position).
type reservedTreeRig struct {
	h       *eventWaitHarness
	root    record.Issue
	epoch   uint64
	apply   func(id string, fact intake.Fact)
	confirm func()
	promote func()
}

func newReservedTreeRig(t *testing.T) *reservedTreeRig { return reserveTree(t, nil) }

// reserveTree is newReservedTreeRig, with before, where set, run on the lingering root before its
// tree's cleanup is reserved: a claim it makes there was admitted before the reservation, so its
// next admission (supervise's revive, record.Store.AdmitClaim) is the one that meets it.
func reserveTree(t *testing.T, before func(h *eventWaitHarness, root record.Issue)) *reservedTreeRig {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	root := h.lingering("LEGION-208")
	if before != nil {
		before(h, root)
	}
	lifecycle, reserved, err := h.trees.ReserveWorkflowTreeCleanup(h.ctx, "legion", root.Key, root.Generation)
	if err != nil || !reserved {
		t.Fatalf("reserve the cleanup of the lingering tree = %t, %v; want it reserved", reserved, err)
	}
	engine := workflow.New(h.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger())
	admission := admit.New(h.records, engine, 1, "LEGION", quietLogger())
	handlers := []intake.Handler{blockers.NewMirror(h.records, "LEGION"), engine, admission}
	r := &reservedTreeRig{h: h, root: root, epoch: lifecycle.Epoch}
	r.apply = func(id string, fact intake.Fact) {
		t.Helper()
		applyFact(t, h.pool, "test", id, fact, handlers...)
	}
	r.confirm = func() {
		t.Helper()
		if err := h.trees.CleanupReservedTree(h.ctx, "legion", root.Key, lifecycle.Epoch, h.rt); err != nil {
			t.Fatalf("confirm the tree's cleanup: %v", err)
		}
	}
	r.promote = func() { r.apply("position", intake.DispatchConsumerPosition{}) }
	r.apply("root-todo", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		HandedOver: true, Title: root.Title, Rank: "U"})
	if readmitted := readIssue(t, h.pool, root.Key); readmitted.Generation != 2 || readmitted.Lingers() {
		t.Fatalf("the root after its todo = generation %d lingering %t, want generation 2 re-admitted", readmitted.Generation, readmitted.Lingers())
	}
	return r
}

// start queues the start of the re-admitted root's architect, at generation 2, on the rig's clock
// moved a minute ahead of the wall clock first: the promotion that makes the start due runs on
// the wall clock, and moves only a row due after it (dueAtItsEvent), so the start's every moment
// stays after the wall clock however long the rig took to set up.
func (r *reservedTreeRig) start() *eventWaitRow {
	if ahead := time.Now().UTC().Add(time.Minute); ahead.After(r.h.clock.Now()) {
		r.h.clock.advance(ahead.Sub(r.h.clock.Now()).Truncate(time.Microsecond))
	}
	return r.h.queue(r.root.Key, record.SuperviseRequest{Op: "start", Tree: r.root.Key, Role: claim.RoleArchitect, Generation: 2}, r.h.clock.Now())
}

// opened fails the test unless the promotion opened the tree's next epoch.
func (r *reservedTreeRig) opened(t *testing.T) {
	t.Helper()
	var epoch int64
	if err := r.h.pool.QueryRow(r.h.ctx, `select epoch from tree_lifecycles where project = 'legion' and tree = $1 and not cleanup_started`,
		r.root.Key).Scan(&epoch); err != nil || uint64(epoch) != r.epoch+1 {
		t.Fatalf("the tree's lifecycle after the promotion = epoch %d, %v; want its next epoch, %d, open", epoch, err, r.epoch+1)
	}
}

// E15: a start whose claim's admission meets its tree's reserved cleanup
// (treelifecycle.ErrCleanupReserved) waits for the tree's next epoch; once the cleanup confirms,
// the promotion of the re-admitted root opens that epoch, which makes the start due.
func eventWaitEpoch(t *testing.T) {
	r := newReservedTreeRig(t)
	start := r.start()

	start.waitsOnToTheCap(record.WaitForEpoch(r.root.Key))
	start.dueAtItsEvent(func() {
		r.confirm()
		r.promote()
	})
	r.opened(t)
}

// E15b: a start whose claim's admission meets its tree's cleanup confirmed and the tree's next
// epoch not opened yet (treelifecycle.ErrLifecycleClosed) waits for the same event as E15, the
// next epoch, which the promotion of the re-admitted root opens: the confirmation alone opens
// nothing (treelifecycle.ConfirmCleanup), so between it and that promotion the start is no failure
// but a wait for the epoch, and the promotion makes it due.
func eventWaitEpochAfterTheCleanup(t *testing.T) {
	r := newReservedTreeRig(t)
	r.confirm()
	start := r.start()

	start.waitsOnToTheCap(record.WaitForEpoch(r.root.Key))
	start.dueAtItsEvent(r.promote)
	r.opened(t)
}

// E15c: a start of a claim that was admitted before its tree's cleanup was reserved, and that the
// daemon suspended, resumes it (supervise.RequestRuleResume), whose admission meets the reserved
// cleanup (treelifecycle.ErrCleanupReserved). The start executor folds that refusal into its
// answer to the start (outbox's supervise, brought), and the answer is the same wait for the tree's
// next epoch (claimWait) as E15's, not the plain backoff: the tree's close retires the claim, which
// the cleanup's confirmation waits for, and the promotion of the re-admitted root makes it due.
func eventWaitEpochAtTheResume(t *testing.T) {
	var architect claim.Token
	var machine *supervise.Machine
	r := reserveTree(t, func(h *eventWaitHarness, root record.Issue) {
		architect, machine = h.suspended(root.Key, claim.RoleArchitect, supervise.SuspendedByDaemon)
	})
	start := r.start()

	start.waitsOnToTheCap(record.WaitForEpoch(r.root.Key))
	start.dueAtItsEvent(func() {
		if err := machine.Handle(r.h.ctx, supervise.RequestTreeClose{Claim: architect}); err != nil {
			t.Fatalf("the tree's close of %s: %v", architect, err)
		}
		r.confirm()
		r.promote()
	})
	r.opened(t)
}

// E15d: failed and retired claims wait for reserved cleanup. A retired claim can also meet
// confirmed cleanup; a failed claim must first retire before cleanup can be confirmed.
func eventWaitEpochAtTheRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		confirmed bool
	}{
		{"failed/reserved", supervise.StateFailed, false},
		{"retired/reserved", supervise.StateRetired, false},
		{"retired/confirmed", supervise.StateRetired, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var token claim.Token
			r := reserveTree(t, func(h *eventWaitHarness, root record.Issue) {
				token = mustClaimToken(t, root.Key, claim.RoleArchitect)
				if _, _, err := h.sup.Create(h.ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key,
					Issue: root.Key, Role: claim.RoleArchitect, Generation: 1, State: tc.state}, ""); err != nil {
					t.Fatalf("create the %s architect: %v", tc.state, err)
				}
			})
			if tc.confirmed {
				r.confirm()
			}
			start := r.start()
			start.waitsOnToTheCap(record.WaitForEpoch(r.root.Key))
			start.dueAtItsEvent(func() {
				if tc.state == supervise.StateFailed {
					if err := r.h.machine(token).Handle(r.h.ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
						t.Fatalf("retire the failed architect before cleanup: %v", err)
					}
				}
				if !tc.confirmed {
					r.confirm()
				}
				r.promote()
			})
			r.opened(t)
		})
	}
}

// E16: a retirement of a stopped phase's task waits while that task's prompt is on its way to the
// agent (supervise.ErrTaskSending), for the claim's change; the send settling ends it.
func eventWaitTaskSending(t *testing.T) {
	eventWaitRetirementSending(t, false)
}

func eventWaitLookTaskSending(t *testing.T) {
	eventWaitRetirementSending(t, true)
}

type eventWaitBlockedSend struct {
	h         *eventWaitHarness
	token     claim.Token
	machine   *supervise.Machine
	conn      *gatedPrompt
	look      supervise.CheckLook
	lookHolds atomic.Bool
}

func newEventWaitBlockedSend(t *testing.T, lookTask bool) *eventWaitBlockedSend {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.sup.deps.Timeouts.RPC = time.Minute
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	r := &eventWaitBlockedSend{h: h}
	r.lookHolds.Store(true)
	if lookTask {
		r.look = supervise.CheckLook{Look: 1, OpenedAt: h.clock.Now()}
		h.sup.deps.LookHolds = func(context.Context, string, supervise.CheckLook, string) (bool, error) {
			return r.lookHolds.Load(), nil
		}
	}
	r.token = mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	machine, _, err := h.sup.Create(h.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create %s: %v", r.token, err)
	}
	r.machine, r.conn = machine, newGatedPrompt()
	h.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := machine.Handle(h.ctx, supervise.RequestSpawn{Claim: r.token}); err != nil {
		t.Fatalf("spawn %s: %v", r.token, err)
	}
	readyClaimAs(t, h.sup, r.token, claim.RoleImplementer, "ses-implementer")
	delivery := supervise.RequestDeliver{Claim: r.token, Task: "Implement the plan.", ID: "outbox:1",
		Phase: phase.Implementing, Generation: 1, Entry: 1}
	if lookTask {
		delivery.Task, delivery.Phase, delivery.CheckLook, delivery.LookID = "Look at production.", "", r.look, "look-1"
	}
	if err := machine.Handle(h.ctx, delivery); err != nil {
		t.Fatalf("deliver the pending task: %v", err)
	}
	testwait.Receive(t, "the pending task's prompt to leave", r.conn.entered)
	return r
}

func eventWaitRetirementSending(t *testing.T, lookTask bool) {
	send := newEventWaitBlockedSend(t, lookTask)
	h, implementer, machine, conn := send.h, send.token, send.machine, send.conn
	retirement := record.SuperviseRequest{Op: "retire_task", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Entry: 1}
	if lookTask {
		send.lookHolds.Store(false)
		retirement.Op, retirement.Phase, retirement.CheckLook, retirement.CheckOpenedAt = "retire_look", "", send.look.Look, send.look.OpenedAt
	}
	retire := h.queue("LEGION-208", retirement, h.clock.Now())

	retire.waitsOnToTheCap(record.WaitForClaim(implementer))
	retire.dueAtItsEvent(func() {
		close(conn.release)
		testwait.Eventually(t, "the send's end to reach the claim's hook", func() bool { return !machine.View().SendInFlight && h.w.changed.waiting() > 0 })
	})
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("the retirement that ran once the send settled left %+v pending, want the task retired", pending)
	}
}

// E24: a notice does not publish or finish while a queued start can still create its architect.
// Creating the claim makes that notice due, before the queued start's original due moment.
func eventWaitArchitectComing(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	issue := h.issue("LEGION-208", phase.Admitted, "in_progress", nil)
	architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	h.queue(issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
		Generation: issue.GenerationOf("start", claim.RoleArchitect), Task: "Open the tree."}, h.clock.Now().Add(24*time.Hour))
	notice := h.queue(issue.Key, record.Notice{Kind: record.BranchRefusedNotice, Role: claim.RoleArchitect,
		Reason: "GitHub refused the branch create."}, h.clock.Now())
	publisher := h.runner.notices.(*outboxPublisher)

	notice.waitsOnToTheCap(record.WaitForClaim(architect))
	if published := len(publisher.publishes()); published != 0 {
		t.Fatalf("the notice published %d times before its architect existed, want none", published)
	}
	notice.dueAtItsEvent(func() { readyOutboxClaim(t, h.sup, issue.Key, claim.RoleArchitect) })
	if published := len(publisher.publishes()); notice.state().queued || published != 1 {
		t.Fatalf("after its architect became ready the notice is queued %t and published %d times, want finished after one publish",
			notice.state().queued, published)
	}
}

// E17 and E17c: a start of a claim the operator or controller suspended waits for that holder's
// resume (supervise.ErrHeldByOperator, supervise.ErrHeldByController), a change of the claim.
func eventWaitRuleHold(t *testing.T) {
	eventWaitHeldBy(t, supervise.SuspendedByOperator)
}

func eventWaitControllerHold(t *testing.T) {
	eventWaitHeldBy(t, supervise.SuspendedByController)
}

func eventWaitHeldBy(t *testing.T, by supervise.SuspendSource) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	implementer, machine := h.suspended("LEGION-208", claim.RoleImplementer, by)
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: "Implement the plan."}, h.clock.Now())

	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	start.dueAtItsEvent(func() {
		if err := machine.Handle(h.ctx, supervise.RequestResume{Claim: implementer, By: by}); err != nil {
			t.Fatalf("the %s's resume of %s: %v", by, implementer, err)
		}
	})
}

// E17b: a start that read no hold of its claim and meets the operator's hold when the claim
// records the start (supervise.Machine.StartedBy answers the hold's supervise.ErrHeldByOperator)
// waits for the operator's resume as E17's does, a change of the claim. The hold lands between the
// start's read and StartedBy: the start found no machine for its claim and provisions the claim's
// workspace, the operator's suspension of a claim made meanwhile lands then, and the start's create
// of the claim answers that claim as it is (supervisor.Create).
func eventWaitRuleHoldAtTheStart(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	var machine *supervise.Machine
	acts := h.runner.acts.(outboxActs)
	provision := acts.provision
	acts.provision = func(ctx context.Context, req workspace.Request) (workspace.Workspace, error) {
		if machine == nil {
			_, machine = h.suspended("LEGION-208", claim.RoleImplementer, supervise.SuspendedByOperator)
		}
		return provision(ctx, req)
	}
	h.runner.acts = acts
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: "Implement the plan."}, h.clock.Now())

	start.waitsOn(record.WaitForClaim(implementer), 1)
	if machine == nil {
		t.Fatal("the start's first run provisioned no workspace, so no hold landed before it recorded the start")
	}
	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	start.dueAtItsEvent(func() {
		if err := machine.Handle(h.ctx, supervise.RequestResume{Claim: implementer, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatalf("the operator's resume of %s: %v", implementer, err)
		}
	})
}

// heldDecision is a decision of a claim's machine that holds the machine's lock while rows run: a
// turn's tool step whose write the store holds (heldStepStore), which changes nothing of the
// claim's view. A caller refused the lock meanwhile is marked (supervise's busyRefused), and the
// decision's end, the next section to end in unlock, tells the claim-change hook of that refusal
// alone, so the two views it hands match. told is every change the hook was told, each forwarded
// to the workflow runtime's hook (workflowRuntime.claimChanged), and since is how many it had been
// told when the decision took the lock.
type heldDecision struct {
	t       *testing.T
	store   *heldStepStore
	stepped chan error
	mu      sync.Mutex
	told    [][2]supervise.ClaimView
	since   int
}

// holdsDecisions gives h a claim store whose writes of a claim's step are held (heldStepStore) and
// a claim-change hook that records each change it is told (heldDecision). It runs before the
// claim's machine is made, since a machine takes its deps then.
func (h *eventWaitHarness) holdsDecisions() *heldDecision {
	d := &heldDecision{t: h.t, store: newHeldStepStore(h.sup.deps.Store), stepped: make(chan error, 1)}
	h.sup.deps.Store = d.store
	h.t.Cleanup(d.store.open)
	h.sup.deps.ClaimChanged = func(before, after supervise.ClaimView) {
		d.mu.Lock()
		d.told = append(d.told, [2]supervise.ClaimView{before, after})
		d.mu.Unlock()
		h.w.claimChanged(before, after)
	}
	return d
}

// hold starts a tool step of token's claim on machine, on a goroutine of its own, and returns once
// its write reached the store: the step's decision holds the machine's lock.
func (d *heldDecision) hold(ctx context.Context, machine *supervise.Machine, token claim.Token) {
	d.t.Helper()
	go func() {
		d.stepped <- machine.Handle(ctx, supervise.StreamToolStep{Claim: token, Tool: "bash", CallID: "toolu_1"})
	}()
	testwait.Receive(d.t, "the tool step's write to reach the store", d.store.entered)
	d.mu.Lock()
	d.since = len(d.told)
	d.mu.Unlock()
}

// end lets the held write go on and fails the test unless the decision's end told the hook of one
// change whose two views match in state, launch, readies and turn start: the refused lock alone.
// The decision's Handle returns only once its end told the hook (unlock, tellChanged), so the
// change is read as soon as the step's decision has ended.
func (d *heldDecision) end() {
	d.t.Helper()
	d.store.open()
	if err := testwait.Receive(d.t, "the tool step's decision to end", d.stepped); err != nil {
		d.t.Fatalf("the tool step: %v", err)
	}
	d.mu.Lock()
	told := d.told[d.since:]
	d.mu.Unlock()
	if len(told) != 1 {
		d.t.Fatalf("the end of the tool step told the hook %d changes (%+v), want one: the refused lock", len(told), told)
	}
	if before, after := told[0][0], told[0][1]; before.State != after.State || before.Generation != after.Generation ||
		before.Readies != after.Readies || !before.LastTurnStart.Equal(after.LastTurnStart) {
		d.t.Fatalf("the end of the tool step told the hook of %s at launch %d (readies %d) becoming %s at launch %d (readies %d), want views that match: the refusal alone told",
			before.State, before.Generation, before.Readies, after.State, after.Generation, after.Readies)
	}
}

// E18: an update ask that finds its claim's machine lock held by a decision waits for that
// claim's change (supervise.ErrMachineBusy, machineBusyWait): the end of the decision tells the
// hook of the refusal (supervise.Deps.ClaimChanged) even where the decision changed nothing of the
// claim (heldDecision).
func eventWaitMachineBusy(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	decision := h.holdsDecisions()
	implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	ready := h.clock.Now().Add(-time.Minute)
	machine := roleWaitClaim(t, h.sup, supervise.Claim{Token: implementer, Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateWorking, Session: "ses-implementer",
		SessionFile: t.TempDir() + "/session.jsonl", LastReady: ready, LastTurnStart: ready.Add(30 * time.Second), UpdateRound: "pod:uid-1"})
	decision.hold(h.ctx, machine, implementer)
	ask := h.queue("LEGION-208", record.UpdateAsk{Role: claim.RoleImplementer, Round: "pod:uid-1", Pod: "pod-1", Text: "Finish your turn for the pod update."},
		h.clock.Now())

	ask.waitsOnToTheCap(record.WaitForClaim(implementer))
	ask.dueAtItsEvent(decision.end)
}

// heldEarlierNotice is a ready architect of LEGION-208 and a notice to it that another lane holds,
// as a lane that claimed it and is publishing it does: the harness, the notice's driver, and the
// row as that lane holds it, whose settle ends it.
func heldEarlierNotice(t *testing.T) (*eventWaitHarness, *eventWaitRow, record.OutboxRow) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	readyOutboxClaim(t, h.sup, "LEGION-208", claim.RoleArchitect)
	earlier := h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, h.clock.Now())
	var held record.OutboxRow
	if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		if held, claimed, err = h.records.ClaimRow(ctx, tx, earlier.id, h.clock.Now(), time.Hour); err == nil && !claimed {
			err = errors.New("the earlier notice could not be claimed")
		}
		return err
	}); err != nil {
		t.Fatalf("claim the earlier notice: %v", err)
	}
	return h, earlier, held
}

// E19: a notice to an architect waits behind an earlier notice to the same architect that another
// lane holds (errNoticeWaits), for that row's end; its finish makes the notice due.
func eventWaitEarlierNotice(t *testing.T) {
	h, earlier, held := heldEarlierNotice(t)
	later := h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "max_fix_attempts"}, h.clock.Now())

	later.waitsOnToTheCap(record.WaitForRow(earlier.id))
	later.dueAtItsEvent(func() { h.runner.settle(h.ctx, held, nil) })
}

// E19b: notices queued to one architect behind one another lane holds each wait for the end of the
// newest notice ahead of it (earlierNoticeFor's latest), not of the oldest: once the held one ends,
// the end of each makes due the one right behind it and no other, so the three drain in three runs,
// one each and in order, each publishing its notice, rather than every waiting notice running
// again at each end.
func eventWaitEarlierNotices(t *testing.T) {
	h, first, held := heldEarlierNotice(t)
	var behind []*eventWaitRow
	for _, reason := range []string{"max_fix_attempts", "checks_failing", "merge_conflict"} {
		behind = append(behind, h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: reason}, h.clock.Now()))
	}
	// The three are due at the same moments, so each drain that runs the first runs them all.
	behind[0].waitsOnToTheCap(record.WaitForRow(first.id))
	waited := behind[0].state()
	for i, row := range behind[1:] {
		if got := row.state(); got.key != record.WaitForRow(behind[i].id) || got.step != waited.step || got.attempts != waited.attempts {
			t.Fatalf("notice row %d waits for %q at step %d after %d attempts, want the end of the notice right ahead of it, %q, at step %d after %d",
				row.id, got.key, got.step, got.attempts, record.WaitForRow(behind[i].id), waited.step, waited.attempts)
		}
	}

	publisher := h.runner.notices.(*outboxPublisher)
	for i, row := range behind {
		if i == 0 {
			row.dueAtItsEvent(func() { h.runner.settle(h.ctx, held, nil) })
		} else {
			if got := row.state(); !got.queued || got.due.After(h.clock.Now()) || got.step != 0 || got.attempts != waited.attempts {
				t.Fatalf("after the end of the notice ahead of it, notice row %d is due %s from now at step %d after %d attempts, want due at once at step 0 after its %d waiting runs",
					row.id, got.due.Sub(h.clock.Now()), got.step, got.attempts, waited.attempts)
			}
			row.drain()
		}
		if got := row.state(); got.queued {
			t.Fatalf("notice row %d still waits for %q after its run, want it published and ended", row.id, got.key)
		}
		if keys := publisher.keys(); len(keys) != i+1 || keys[i] != record.OutboxKey(row.id) {
			t.Fatalf("after the run of notice row %d the listener was handed %v, want the three published one at a run, in order", row.id, keys)
		}
		for j, later := range behind[i+1:] {
			got := later.state()
			if got.attempts != waited.attempts {
				t.Fatalf("notice row %d ran again at the end of row %d, want it run only at the end of the notice right ahead of it", later.id, row.id)
			}
			if j > 0 && !got.due.After(h.clock.Now()) {
				t.Fatalf("the end of notice row %d made row %d due too, want only the notice right behind it due", row.id, later.id)
			}
		}
	}
}

// E19c: a notice waits behind an earlier notice to its architect that another lane holds, as in
// E19, and the listener refuses that notice's publish for the message itself (a 400 with its own
// error, notify.ErrMessageRefused). That refusal ends the earlier row undelivered at its run
// (messageRefused, finishRefused), and the end makes the waiting notice due at once, as the earlier
// row's delivered finish does: a refused end is an end of the row it waits for (finishedWaits).
func eventWaitEarlierNoticeRefused(t *testing.T) {
	h, earlier, held := heldEarlierNotice(t)
	later := h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "max_fix_attempts"}, h.clock.Now())
	publisher := h.runner.notices.(*outboxPublisher)

	later.waitsOnToTheCap(record.WaitForRow(earlier.id))
	later.dueAtItsEvent(func() {
		// The lane that holds the earlier notice runs it and settles what it came to, as runRow
		// does, against a listener that refuses the message itself, then takes publishes again.
		publisher.refuseWith(messageRefusal(t, http.StatusBadRequest))
		h.runner.settle(h.ctx, held, h.runner.execute(h.ctx, held))
		publisher.refuseWith(nil)
		if got := earlier.state(); got.queued {
			t.Fatalf("the earlier notice row %d the listener refused for itself still waits for %q at step %d, want it ended at that run",
				earlier.id, got.key, got.step)
		}
	})
	if got := later.state(); got.queued {
		t.Fatalf("notice row %d still waits for %q after its run, want it published and ended", later.id, got.key)
	}
	if keys := publisher.keys(); len(keys) != 2 || keys[0] != record.OutboxKey(earlier.id) || keys[1] != record.OutboxKey(later.id) {
		t.Fatalf("the listener was handed %v, want the earlier notice's refused publish, then the later notice's", keys)
	}
}

// E19d: E19's wait, a notice behind an earlier notice to its architect, ends also when another
// transaction deletes that earlier notice (projectRecords.droppedNotices): DropOutboxRows deletes
// it, or DropCatchUps deletes the earlier catch-up. The delete makes the waiting notice due at
// once, at step 0, and its next outbox run publishes it.
func eventWaitEarlierNoticeDeleted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		earlier func(h *eventWaitHarness) *eventWaitRow
		drop    func(ctx context.Context, tx pgx.Tx, records projectRecords, id int64, h *eventWaitHarness) error
	}{
		{name: "DropOutboxRows deletes the earlier notice",
			earlier: func(h *eventWaitHarness) *eventWaitRow {
				return h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, h.clock.Now())
			},
			drop: func(ctx context.Context, tx pgx.Tx, records projectRecords, id int64, h *eventWaitHarness) error {
				_, err := records.DropOutboxRows(ctx, tx, []int64{id}, h.clock.Now())
				return err
			}},
		{name: "DropCatchUps deletes the earlier catch-up",
			earlier: func(h *eventWaitHarness) *eventWaitRow {
				id := pacedCatchUp(h.t, h.pool, h.records, "LEGION-208", 1, h.clock.Now(), h.clock.Now())
				return &eventWaitRow{t: h.t, runner: h.runner, pool: h.pool, clock: h.clock, w: h.w, id: id}
			},
			drop: func(ctx context.Context, tx pgx.Tx, records projectRecords, _ int64, h *eventWaitHarness) error {
				_, err := records.DropCatchUps(ctx, tx, "LEGION-208", h.clock.Now())
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newEventWaitHarness(t, "LEGION-208")
			h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
			readyOutboxClaim(t, h.sup, "LEGION-208", claim.RoleArchitect)
			earlier := tc.earlier(h)
			if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, claimed, err := h.records.ClaimRow(ctx, tx, earlier.id, h.clock.Now(), time.Hour)
				if err == nil && !claimed {
					t.Fatal("the earlier notice could not be claimed")
				}
				return err
			}); err != nil {
				t.Fatalf("claim the earlier notice: %v", err)
			}
			later := h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "max_fix_attempts"}, h.clock.Now())
			later.waitsOnToTheCap(record.WaitForRow(earlier.id))
			deleter := projectRecords{Store: h.records, project: "LEGION", log: h.runner.log}
			later.dueAtItsEvent(func() {
				if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
					return tc.drop(ctx, tx, deleter, earlier.id, h)
				}); err != nil {
					t.Fatalf("delete the earlier notice: %v", err)
				}
				if got := earlier.state(); got.queued {
					t.Fatalf("the earlier notice row %d is still queued after its delete", earlier.id)
				}
			})
			if got := later.state(); got.queued {
				t.Fatalf("notice row %d still waits for %q after its run at its event, want it published", later.id, got.key)
			}
			publisher := h.runner.notices.(*outboxPublisher)
			if keys := publisher.keys(); len(keys) != 1 || keys[0] != record.OutboxKey(later.id) {
				t.Fatalf("the listener was handed %v, want only the waiting notice %s", keys, record.OutboxKey(later.id))
			}
		})
	}
}

// E20: a suspend of a claim in a turn waits while the suspension is held for that turn
// (supervise.ErrSuspendHeld), for the claim's change; the turn's end lands it.
func eventWaitSuspendHeld(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	implementer, machine := h.working("LEGION-208", "LEGION-208", claim.RoleImplementer)
	stop := h.queue("LEGION-208", record.SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Reason: "the issue was parked"}, h.clock.Now())

	stop.waitsOnToTheCap(record.WaitForClaim(implementer))
	stop.dueAtItsEvent(func() { endTurn(h.ctx, t, machine, implementer) })
	if got := machine.Claim().State; got != supervise.StateSuspended {
		t.Fatalf("%s after the suspend ran again is %s, want suspended", implementer, got)
	}
}

// landedForTheReviewer records LEGION-208's pull request #86, whose merge forward of sha-1 onto
// main landed at sha-2 while the issue is in reviewing, and queues the landed message of that
// merge forward to the issue's reviewer: the message and its row's driver.
func (h *eventWaitHarness) landedForTheReviewer() (record.MergeForwardMessage, *eventWaitRow) {
	h.t.Helper()
	if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
		return h.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-2", HeadUpdatedAt: h.clock.Now(), Failing: []string{},
			CheckRuns: []record.AttemptRun{}, Base: "main", MergeForward: &record.MergeForward{Head: "sha-1", Base: "main",
				Phase: phase.Reviewing, Why: record.ConflictCheckNotGreen, AskedAt: h.clock.Now(), Landed: "sha-2"}})
	}); err != nil {
		h.t.Fatalf("record the pull request: %v", err)
	}
	landed := record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
		Base: "main", Phase: phase.Reviewing, PullRequest: 86}
	return landed, h.queue("LEGION-208", landed, h.clock.Now())
}

// toldTheReviewer fails the test unless told, the row of landed (landedForTheReviewer), has left
// the outbox, and the listener was handed landed once, to reviewer's topic under the row's key.
func (h *eventWaitHarness) toldTheReviewer(reviewer claim.Token, landed record.MergeForwardMessage, told *eventWaitRow) {
	h.t.Helper()
	if got := told.state(); got.queued {
		h.t.Fatalf("the row still waits for %q at step %d once its reviewer can take it, want it published and ended", got.key, got.step)
	}
	published := h.runner.notices.(*outboxPublisher).publishes()
	if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+string(reviewer) ||
		published[0].message != landed.Message("LEGION-208", record.PullRequest{Repo: "acme/widgets"}) || published[0].key != record.OutboxKey(told.id) {
		h.t.Fatalf("the row published %+v, want the landed once to the reviewer's topic under its row's key", published)
	}
}

// E21: a merge forward's message held for a reviewer whose process was launched at another head
// than the one its record holds now waits while the reviewer is started again at the record's
// head (reviewerAtRecordedHead, supervise's ReviewHeadHolds), for the reviewer's claim's change.
// The reviewer is in a turn, which its relaunch is left to, so the row waits on the head alone
// until the turn's end makes it due; that run raises the relaunch at the record's head, and the
// ready of the process it starts makes the row due again, whose run publishes the message.
func eventWaitReviewerAtAnotherHead(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Reviewing, "in_progress", nil)
	recorded := &pullRequestHead{head: "sha-1"}
	h.sup.deps.ReviewHead = recorded.read
	h.sup.deps.Specs = headSpecs{recorded: recorded}
	reviewer, machine := h.working("LEGION-208", "LEGION-208", claim.RoleReviewer)
	// The merge forward of sha-1 lands at sha-2 while the reviewer's clone stands at sha-1.
	recorded.set("sha-2")
	landed, told := h.landedForTheReviewer()
	publisher := h.runner.notices.(*outboxPublisher)

	told.waitsOnToTheCap(record.WaitForClaim(reviewer))
	if published, resumes := publisher.publishes(), resumesOf(h.rt, reviewer); len(published) != 0 || len(resumes) != 0 {
		t.Fatalf("while the reviewer's turn ran at sha-1 the row published %+v and the reviewer was resumed %+v, want neither", published, resumes)
	}
	told.dueAtItsEvent(func() { endTurn(h.ctx, t, machine, reviewer) })
	machine.Wait()
	if resumes := resumesOf(h.rt, reviewer); len(resumes) != 1 || resumes[0].Spec.ReviewHead != "sha-2" {
		t.Fatalf("the reviewer was resumed %+v once its turn ended, want once, at sha-2", resumes)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("the row published %+v before the relaunched reviewer came up, want nothing", published)
	}
	told.dueAtItsEvent(func() { comesUp(t, machine, true) })
	h.toldTheReviewer(reviewer, landed, told)
}

// E22: a merge forward's message held for a reviewer whose machine's lock a decision holds waits
// for the reviewer's claim's change (reviewerAtRecordedHead, machineBusyWait): the read of the
// head the reviewer works at (supervise's ReviewHeadHolds) does not wait for the lock, answers
// supervise.ErrMachineBusy and marks the refusal, and the decision's end tells the hook of it even
// where the decision changed nothing of the claim (heldDecision). The daemon reads no head
// (supervise.Deps.ReviewHead unset), so the head holds once the lock is free, and the row's run at
// the decision's end publishes the message.
func eventWaitReviewerMachineBusy(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Reviewing, "in_progress", nil)
	decision := h.holdsDecisions()
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	ready := h.clock.Now().Add(-time.Minute)
	machine := roleWaitClaim(t, h.sup, supervise.Claim{Token: reviewer, Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleReviewer, Generation: 1, ServingGeneration: 1, State: supervise.StateWorking, Session: "ses-reviewer",
		SessionFile: t.TempDir() + "/session.jsonl", LastReady: ready, LastTurnStart: ready.Add(30 * time.Second)})
	decision.hold(h.ctx, machine, reviewer)
	landed, told := h.landedForTheReviewer()
	publisher := h.runner.notices.(*outboxPublisher)

	told.waitsOnToTheCap(record.WaitForClaim(reviewer))
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("while a decision held the reviewer's machine the row published %+v, want nothing", published)
	}
	told.dueAtItsEvent(decision.end)
	h.toldTheReviewer(reviewer, landed, told)
}

// E25: a merge forward's message held for a reviewer that an idle release released wakes it
// (wakeForDelivery), and the resume's launch waits for what its spec reads
// (supervise.ErrLaunchWaits), as a reviewer's launch does while GitHub does not answer for its pull
// request: nothing starts, nothing is charged, and the machine tries the launch again at its probe
// interval. The row waits for the reviewer's claim's change from that run on (deliveryWake's
// launchWait), not on a backoff that no event cuts short. Once the read answers, the probe's retry
// launches the reviewer, a change of the claim that makes the row due; that run waits for the
// launch to register its session (roleWaitGate), and the ready makes the row due again, whose run
// publishes the message.
func eventWaitReviewerLaunchWaits(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	// The machine's retry of a launch whose spec waits is a timer, which this clock fires when the
	// test says so.
	h.sup.deps.Clock = h.clock
	h.issue("LEGION-208", phase.Reviewing, "in_progress", nil)
	specs := &launchWaitsSpecs{}
	specs.waits.Store(true)
	h.sup.deps.Specs = specs
	machine := releasedClaim(t, h.sup, claim.RoleReviewer)
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	landed, told := h.landedForTheReviewer()
	publisher := h.runner.notices.(*outboxPublisher)

	told.waitsOnToTheCap(record.WaitForClaim(reviewer))
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("while the reviewer's spec waited the row published %+v, want nothing", published)
	}
	if launched := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); launched != 0 {
		t.Fatalf("while the reviewer's spec waited the runtime was asked for %d processes, want none", launched)
	}
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the woken reviewer whose spec waits is %s with process %+v, want it launching with none", c.State, c.Locator)
	}
	told.dueAtItsEvent(func() {
		specs.waits.Store(false)
		if fired := h.clock.fire(h.sup.deps.Timeouts.Probe); fired == 0 {
			t.Fatal("no retry of the reviewer's waiting launch was armed")
		}
		machine.Wait()
	})
	if got := told.state(); !got.queued || got.key != record.WaitForClaim(reviewer) {
		t.Fatalf("after its run at the launch the row waits for %q (queued %t), want it waiting for %q", got.key, got.queued, record.WaitForClaim(reviewer))
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("the row published %+v before the launched reviewer came up, want nothing", published)
	}
	told.dueAtItsEvent(func() { comesUp(t, machine, true) })
	h.toldTheReviewer(reviewer, landed, told)
}

// launchWaitsSpecs builds every launch as outboxSpecs does, but while waits holds its read has not
// caught up (supervise.ErrLaunchWaits), as a reviewer's read of its pull request has not while
// GitHub does not answer.
type launchWaitsSpecs struct {
	waits atomic.Bool
	hold  atomic.Pointer[heldSpecRead]
}

type heldSpecRead struct {
	entered chan struct{}
	release <-chan struct{}
}

func (s *launchWaitsSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if held := s.hold.Swap(nil); held != nil {
		close(held.entered)
		select {
		case <-ctx.Done():
			return runtime.SpawnSpec{}, ctx.Err()
		case <-held.release:
		}
	}
	if s.waits.Load() {
		return runtime.SpawnSpec{}, errors.Join(errors.New("read pull request #86: GitHub did not answer"), supervise.ErrLaunchWaits)
	}
	return outboxSpecs{}.SpawnSpec(ctx, c)
}

// claimOfEarlierAgent is LEGION-208's implementer's claim spawned for earlierAgent, which it records
// as the agent of its session (supervise.Claim.SessionAgent), and ready in ses-earlier: the claim a
// step of another agent finds holding that session (prepareClaimForStep).
func (h *eventWaitHarness) claimOfEarlierAgent() (claim.Token, *supervise.Machine) {
	h.t.Helper()
	token := mustClaimToken(h.t, "LEGION-208", claim.RoleImplementer)
	machine, _, err := h.sup.Create(h.ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		h.t.Fatalf("create %s: %v", token, err)
	}
	h.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(h.ctx, supervise.RequestSpawn{Claim: token, Start: supervise.StartWork{Agent: earlierAgent}}); err != nil {
		h.t.Fatalf("spawn %s for %s: %v", token, earlierAgent, err)
	}
	readyClaimAs(h.t, h.sup, token, claim.RoleImplementer, "ses-earlier")
	if got := machine.Claim(); got.State != supervise.StateReady || got.SessionAgent != earlierAgent {
		h.t.Fatalf("%s is %s in a session of agent %q, want it ready in %s's", token, got.State, got.SessionAgent, earlierAgent)
	}
	return token, machine
}

// stepTurnRig is the rig of E26: LEGION-208 in implementing, its implementer's claim in a turn of
// earlierAgent's session (claimOfEarlierAgent), and the start of the implementer's step for
// laterAgent, due now.
func stepTurnRig(t *testing.T) (*eventWaitHarness, *eventWaitRow, claim.Token, *supervise.Machine) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	implementer, machine := h.claimOfEarlierAgent()
	if err := machine.Handle(h.ctx, supervise.StreamTurnStart{Claim: implementer}); err != nil {
		t.Fatalf("the turn of %s: %v", implementer, err)
	}
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: "Build the manual.", Agent: laterAgent}, h.clock.Now())
	return h, start, implementer, machine
}

// E26: a start of a step's agent whose claim is in a turn of another agent's session waits while
// the step preparation's suspension is held for that turn (prepareClaimForStep, errStepClaimRuns),
// for the claim's change; the turn's end lands the suspension, which makes the start due at once,
// and its run brings the claim back for its own agent.
func eventWaitStepTurnEnds(t *testing.T) {
	h, start, implementer, machine := stepTurnRig(t)

	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	if got := machine.Claim(); got.State != supervise.StateWorking || got.SessionAgent != earlierAgent {
		t.Fatalf("while the start waited the claim is %s in a session of agent %q, want it in %s's turn still", got.State, got.SessionAgent, earlierAgent)
	}
	start.dueAtItsEvent(func() { endTurn(h.ctx, t, machine, implementer) })
	if got := machine.Claim(); got.SessionAgent != laterAgent || got.StepSuspended {
		t.Fatalf("after the start ran at the turn's end the claim records session %q of agent %q (step-suspended %t), want %s's and the mark cleared",
			got.Session, got.SessionAgent, got.StepSuspended, laterAgent)
	}
}

// stepSuspendedRig is the rig of E27: LEGION-208 standing at its implementer's step of the plan
// putTwoStepPlan writes, whose agent is step:1:p, its implementer's claim suspended for that step
// with earlierAgent's session kept (supervise.Claim.StepSuspended), and an owner step's start of the
// implementer, which names no agent, due now, as the rows of
// TestANoAgentStartThatMustActWaitsOnItsRolesStepAndActsWhenTheIssueHasMovedPast build them.
func stepSuspendedRig(t *testing.T) (*eventWaitHarness, *eventWaitRow, claim.Token, *supervise.Machine) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	issue := h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	implementer, machine := h.claimOfEarlierAgent()
	putPhaseRow(t, h.pool, h.records, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: implementer, StepTask: "p", StepPlace: 1, Entry: 2})
	putTwoStepPlan(t, &agentStartRig{t: t, ctx: h.ctx, issue: issue, token: implementer, machine: machine, rt: h.rt, runner: h.runner})
	if err := machine.Handle(h.ctx, supervise.RequestSuspend{Claim: implementer, By: supervise.SuspendedByDaemon,
		Reason: "its claim's next work on LEGION-208 is another agent's", StepSuspend: true}); err != nil {
		t.Fatalf("suspend %s for its step's agent: %v", implementer, err)
	}
	if got := machine.Claim(); got.State != supervise.StateSuspended || !got.StepSuspended {
		t.Fatalf("%s is %+v, want it step-suspended", implementer, got)
	}
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Entry: 3, Task: "Build the manual."}, h.clock.Now())
	return h, start, implementer, machine
}

// startStepAgent brings machine's step-suspended claim back for step:1:p, the agent of the step its
// issue stands at, as that agent's start does (the start executor's rule resume of a suspended
// claim, supervise's revive), and fails the test unless the claim no longer reads step-suspended.
func startStepAgent(ctx context.Context, t *testing.T, machine *supervise.Machine, token claim.Token) {
	t.Helper()
	if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: "the start of step:1:p",
		Start: supervise.StartWork{Phase: phase.Implementing, Generation: 1, Agent: "step:1:p"}}); err != nil {
		t.Fatalf("the start of step:1:p on %s: %v", token, err)
	}
	if got := machine.Claim(); got.StepSuspends() {
		t.Fatalf("after the start of its step's agent %s is %+v, want it brought back with the step mark cleared", token, got)
	}
}

// E27: a start that names no agent and must act on a claim the step preparation suspended for the
// step its issue stands at waits while that step's agent is still to start (startOnStepSuspension,
// errStepSuspensionResolves), for the claim's change; that agent's start brings the claim back,
// which makes the start due at once.
func eventWaitStepAgentStart(t *testing.T) {
	h, start, implementer, machine := stepSuspendedRig(t)

	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	if got := machine.Claim(); got.State != supervise.StateSuspended || !got.StepSuspended {
		t.Fatalf("while the start waited the claim is %+v, want it still step-suspended", got)
	}
	start.dueAtItsEvent(func() { startStepAgent(h.ctx, t, machine, implementer) })
}

// E27b: moving the issue past the step also ends E27's wait, without changing its claim. Apply
// the implementer's completion through the workflow, so the task's move and the expedite commit
// together, and keep a different role's claim-key wait as a control for the key's scope.
func eventWaitStepMovesPast(t *testing.T) {
	h, start, implementer, machine := stepSuspendedRig(t)
	if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := h.records.MoveTask(ctx, tx, "LEGION-208", 1, "p",
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		return h.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208",
			Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the running step and its pull request: %v", err)
	}
	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	other := h.queue("LEGION-208", record.UpdateAsk{Role: claim.RoleReviewer, Round: "pod:uid-1", Pod: "pod-1", Text: "Finish the turn."},
		h.clock.Now().Add(time.Hour))
	otherKey := record.WaitForClaim(mustClaimToken(t, "LEGION-208", claim.RoleReviewer))
	if _, err := h.pool.Exec(h.ctx, "update outbox set wait_for = $2, wait_step = 9 where id = $1", other.id, otherKey); err != nil {
		t.Fatalf("record the other role's claim-key wait: %v", err)
	}
	otherBefore := other.state()
	engine := workflow.New(h.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	start.dueAtItsEvent(func() {
		applyFact(t, h.pool, "api", "implement-complete", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
			Role: claim.RoleImplementer, Claim: implementer, Summary: "implemented", Commit: "head",
			HandoffRecord: "implement", HandoffVersion: 1}, engine)
		if got := machine.Claim(); got.State != supervise.StateSuspended || !got.StepSuspended {
			t.Fatalf("the issue's move changed the claim to %+v, want it still step-suspended: the move alone makes its row due", got)
		}
		if got := other.state(); got != otherBefore {
			t.Fatalf("the issue's move changed the other role's wait from %+v to %+v, want it untouched", otherBefore, got)
		}
	})
	if got := readIssue(t, h.pool, "LEGION-208"); got.Phase != phase.Reviewing {
		t.Fatalf("after the implementer's completion the issue is in %s, want reviewing", got.Phase)
	}
}

// startLaunchWaitsTask is the task of E28's start.
const startLaunchWaitsTask = "Review the pull request."

// launchCheckRefusals is the trees' store whose lifecycle check of a launch fails as a store that
// did not answer once refusing is set: the probe's launch then ends with no try, its claim still
// launching at the same generation, and an ordinary retry armed (supervise's relaunchRefused).
type launchCheckRefusals struct {
	*store.Store
	refusing atomic.Bool
}

func (s *launchCheckRefusals) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.refusing.Load() {
		return errors.New("the store did not answer the launch's lifecycle check")
	}
	return s.Store.CheckLaunch(ctx, c)
}

// startLaunchWaitsRig is the rig of E28: LEGION-208 in reviewing, its reviewer's claim as an idle
// release left it (releasedClaim), every launch's spec waiting for its read (launchWaitsSpecs), the
// machine's retry of such a launch a timer of the rig's clock, the claims' store one whose
// lifecycle check can be made to fail (launchCheckRefusals), and a start of the reviewer, due now.
func startLaunchWaitsRig(t *testing.T) (*eventWaitHarness, *eventWaitRow, claim.Token, *supervise.Machine, *launchWaitsSpecs, *launchCheckRefusals) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.sup.deps.Clock = h.clock
	h.issue("LEGION-208", phase.Reviewing, "in_progress", nil)
	specs := &launchWaitsSpecs{}
	specs.waits.Store(true)
	h.sup.deps.Specs = specs
	checks := &launchCheckRefusals{Store: h.trees}
	h.sup.deps.Store = checks
	machine := releasedClaim(t, h.sup, claim.RoleReviewer)
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 1,
		Phase: phase.Reviewing, Task: startLaunchWaitsTask}, h.clock.Now())
	return h, start, reviewer, machine, specs, checks
}

// launchAnswers lets specs' read answer and fires the machine's retry of the launch that waited
// for it, which launches the claim at its next generation, and fails the test unless a retry was
// armed.
func launchAnswers(t *testing.T, h *eventWaitHarness, machine *supervise.Machine, specs *launchWaitsSpecs) {
	t.Helper()
	specs.waits.Store(false)
	if fired := h.clock.fire(h.sup.deps.Timeouts.Probe); fired == 0 {
		t.Fatal("no retry of the waiting launch was armed")
	}
	machine.Wait()
}

// launchHeldAnswers lets specs' read answer while the runtime refuses each launch of the claim
// until its launch failures run out, then retries the failed claim, which holds its launch for
// those failures (supervise's waitOutLaunchFailures): the claim stays launching with no process
// and no spec-read wait, a launch the start's gate lets run. Each step changes the claim.
func launchHeldAnswers(t *testing.T, h *eventWaitHarness, machine *supervise.Machine, specs *launchWaitsSpecs, token claim.Token) {
	t.Helper()
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.rt.ScriptResume(refused, refused)
	h.rt.ScriptSpawn(refused, refused)
	launchAnswers(t, h, machine, specs)
	if got := machine.Claim(); got.State != supervise.StateFailed {
		t.Fatalf("after the runtime refused its launches the claim is %s, want failed", got.State)
	}
	_ = machine.Handle(h.ctx, supervise.RequestRetry{Claim: token})
	held := machine.Claim()
	if held.State != supervise.StateLaunching || held.Locator != nil || held.LaunchWaitsForReads {
		t.Fatalf("after its retry the claim is %+v, want a launch with no process and no spec-read wait", held)
	}
	if wake := machine.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("the retried launch's wake is %+v, want it held for its failed launches", wake)
	}
}

// E28: a start of a reviewer an idle release released resumes its claim (the start executor's rule
// resume), and the resume's launch waits for what its spec reads (supervise.ErrLaunchWaits), as
// E25's wake of such a reviewer does: nothing starts, and the machine tries the launch again at
// its probe interval, each try at the claim's next generation. The start waits for the claim's
// change from that run on (claimWait, claimKeyWaits), not on the outbox's backoff. Once the read
// answers, the probe's retry launches the reviewer, a change of the claim that makes the start due
// at once, and its run gives its task to the launched claim.
func eventWaitStartLaunchWaits(t *testing.T) {
	h, start, reviewer, machine, specs, _ := startLaunchWaitsRig(t)

	start.waitsOn(record.WaitForClaim(reviewer), 3)
	if launched := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); launched != 0 {
		t.Fatalf("while the reviewer's spec waited the runtime was asked for %d processes, want none", launched)
	}
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the resumed reviewer whose spec waits is %s with process %+v, want it launching with none", c.State, c.Locator)
	}
	start.dueAtItsEvent(func() { launchAnswers(t, h, machine, specs) })
	if got := start.state(); got.queued {
		t.Fatalf("the start still waits at step %d for %q once the reviewer launched, want it run and finished", got.step, got.key)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.Task != startLaunchWaitsTask {
		t.Fatalf("the launched reviewer holds %+v pending, want the start's task", pending)
	}
}

// E28b: the probe that retries E28's waiting launch can end it with no try: here the store does
// not answer the launch's lifecycle check (supervise's relaunchRefused), which arms an ordinary
// retry over the claim, still launching at the same generation with no process. That launch no
// longer waits for its spec's reads, so the start's gate lets the start run, and the end of that
// wait alone makes the start due at once rather than at the end of its backoff.
func eventWaitStartLaunchCheckRefused(t *testing.T) {
	h, start, reviewer, machine, _, checks := startLaunchWaitsRig(t)

	start.waitsOn(record.WaitForClaim(reviewer), 3)
	waited := machine.Claim()
	if waited.State != supervise.StateLaunching || waited.Locator != nil || !waited.LaunchWaitsForReads {
		t.Fatalf("while the start waited the claim is %+v, want a launch waiting for its spec's reads", waited)
	}
	start.dueAtItsEvent(func() {
		checks.refusing.Store(true)
		if fired := h.clock.fire(h.sup.deps.Timeouts.Probe); fired == 0 {
			t.Fatal("no retry of the waiting launch was armed")
		}
		machine.Wait()
		got := machine.Claim()
		if got.State != supervise.StateLaunching || got.Locator != nil || got.Generation != waited.Generation || got.LaunchWaitsForReads {
			t.Fatalf("after the probe's refused check the claim is %+v, want it launching at generation %d with no process and no spec-read wait",
				got, waited.Generation)
		}
		checks.refusing.Store(false)
	})
	if got := start.state(); got.queued {
		t.Fatalf("the start still waits at step %d for %q once the spec-read wait ended, want it run and finished", got.step, got.key)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.Task != startLaunchWaitsTask {
		t.Fatalf("the launching reviewer holds %+v pending, want the start's task", pending)
	}
}

// An ordinary retry of a failed claim, held for its failed launches, has no process yet but will
// start one at its turn: the start finishes with the kept task pending once. The failure text
// matches the spec-read wait, so a guard that read LastStartFailure would wrongly keep waiting.
func TestEventWaitStartFinishesWhileAnOrdinaryRetryWaits(t *testing.T) {
	t.Parallel()
	h := newEventWaitHarness(t, "LEGION-208")
	h.sup.deps.Clock = h.clock
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	machine, _, err := h.sup.Create(h.ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the implementer: %v", err)
	}
	if err := machine.Handle(h.ctx, supervise.RequestDeliver{Claim: token, ID: "outbox:40", Task: "Implement it.",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		t.Fatalf("queue the kept task: %v", err)
	}
	// A launcher's words may name the spec wait without being that wait.
	failure := errors.New(supervise.ErrLaunchWaits.Error())
	h.rt.ScriptSpawn(fake.SpawnResult{Err: failure}, fake.SpawnResult{Err: failure})
	_ = machine.Handle(h.ctx, supervise.RequestSpawn{Claim: token})
	if got := machine.Claim(); got.State != supervise.StateFailed || got.LastStartFailure == "" {
		t.Fatalf("after the runtime's refusals the claim is %+v, want it failed with the last refusal recorded", got)
	}
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Task: "Carry on implementing.", ResumeTask: true}, h.clock.Now())

	start.run()
	if got := start.state(); got.queued {
		t.Fatalf("the start still waits for %q at step %d, want it finished with the kept task pending", got.key, got.step)
	}
	held := machine.Claim()
	if held.State != supervise.StateLaunching || held.Locator != nil || held.LaunchWaitsForReads ||
		held.Pending == nil || held.Pending.ID != "outbox:40" || held.Pending.Task != "Implement it." {
		t.Fatalf("after its retry the claim is %+v, want an ordinary launch holding outbox:40 alone", held)
	}
	if wake := machine.View().WakeWaiting; wake == nil || wake.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("the ordinary retry's wake is %+v, want the launch held for its failed launches", wake)
	}
}

// R6 (E28): a start must see a spec-read wait recorded in the run it waits on. machine.Claim
// waits for a probe retry in flight, so a probe that waits again keeps the row on its claim key.
func TestEventWaitStartSeesTheLaunchWaitRecordedInItsRun(t *testing.T) {
	t.Parallel()
	h, start, reviewer, machine, specs, _ := startLaunchWaitsRig(t)
	key := record.WaitForClaim(reviewer)

	start.waitsOn(key, 1)
	if !machine.Claim().LaunchWaitsForReads || !machine.View().LaunchWaitsForReads {
		t.Fatal("the start's first run returned before the machine recorded and published its spec-read wait")
	}
	release := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open)
	read := &heldSpecRead{entered: make(chan struct{}), release: release}
	specs.hold.Store(read)
	fired := make(chan int, 1)
	go func() { fired <- h.clock.fire(h.sup.deps.Timeouts.Probe) }()
	testwait.Receive(t, "the probe retry's spec read to begin", read.entered)
	// writeTry publishes before the spec answers. The start must wait out the decision,
	// rather than treating that snapshot as a settled launch with no spec-read wait.
	if view := machine.Published(); view.LaunchWaitsForReads || view.Locator != nil {
		t.Fatalf("the held probe publishes %+v, want its process and spec's answer still pending", view)
	}
	h.clock.advance(start.state().due.Sub(h.clock.Now()))
	ran := make(chan error, 1)
	go func() { ran <- h.runner.RunOnce(h.ctx) }()
	testwait.Eventually(t, "the start to lease its row during the probe", func() bool {
		if len(ran) > 0 {
			return true
		}
		var leased bool
		if err := h.pool.QueryRow(h.ctx, "select coalesce(lease_token, '') <> '' from outbox where id = $1", start.id).Scan(&leased); err != nil {
			t.Fatalf("read the start's lease: %v", err)
		}
		return leased
	})
	open()
	if got := testwait.Receive(t, "the probe retry to end", fired); got == 0 {
		t.Fatal("no probe retry of the waiting launch was armed")
	}
	if err := testwait.Receive(t, "the start waiting on the probe to end", ran); err != nil {
		t.Fatalf("drain the start during the probe: %v", err)
	}
	if got := start.state(); !got.queued || got.key != key || got.step != 2 || got.attempts != 2 {
		t.Fatalf("the start after the probe is %+v, want its second run waiting on the claim key at step 2", got)
	}
	if !machine.Claim().LaunchWaitsForReads {
		t.Fatal("the probe's spec-read wait was not recorded before the start finished its run")
	}

	start.forget()
	launchAnswers(t, h, machine, specs)
	start.release()
	if got := start.state(); !got.queued || got.key != key || got.step != 0 || got.due.After(h.clock.Now()) {
		t.Fatalf("after the launch the start is %+v, want it due at once on the claim key at step 0", got)
	}
	if held := machine.Claim(); held.LaunchWaitsForReads || held.Locator == nil || held.LastStartFailure == "" {
		t.Fatalf("the successful retry left %+v, want a process and no wait despite its retained failure text", held)
	}
	start.drain()
	if got := start.state(); got.queued {
		t.Fatalf("the start still waits for %q after its launch, want it finished", got.key)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.Task != startLaunchWaitsTask {
		t.Fatalf("the launched reviewer holds %+v, want the waiting start's task", pending)
	}
}

// markedLaunchRow is the start row a marked merger start of E29's merger was: the claim's last
// start row and the row its sign-off mark is of (supervise.Claim.SignOffMarked), run and finished
// before the rig begins, so the outbox holds no row of it.
const markedLaunchRow = 7

// markedMergerStart is the merger's start after the owner's sign-off of LEGION-208's merging entry
// 1 (record.SuperviseRequest.AfterSignOff), as the move into merging queues it.
func markedMergerStart() record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleMerger, Phase: phase.Merging, Generation: 1,
		Entry: 1, Task: "Merge the signed-off head.", AfterSignOff: true}
}

// unconditionalMergerStart is a start of LEGION-208's merger that names no phase, as a wake's
// does, which waits for a marked merger start and its launch (waitForMarkedMergerStart).
func unconditionalMergerStart() record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleMerger, Generation: 1}
}

// markedLaunchRig is the rig of E29: LEGION-208 in merging, its merger's claim launched with no
// session registered yet under the sign-off mark of a marked merger start that has run
// (markedLaunchRow), so the launch that mark is for is still owed
// (supervise.Machine.SignOffLaunchOwed), and an unconditional start of the merger, due now.
func markedLaunchRig(t *testing.T) (*eventWaitHarness, *eventWaitRow, claim.Token, *supervise.Machine) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Merging, "in_progress", nil)
	merger := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	machine, _, err := h.sup.Create(h.ctx, supervise.Claim{Token: merger, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleMerger, State: supervise.StateQueued, LastStartRow: markedLaunchRow, SignOffMarkRow: markedLaunchRow,
		SignOffMarkAt: time.Now().UTC().Add(-time.Minute), SignOffMarkEntry: 1}, "")
	if err != nil {
		t.Fatalf("create the merger's marked claim: %v", err)
	}
	h.sup.deps.Conns.(*fake.Conns).Register(merger, fake.NewConn())
	if err := machine.Handle(h.ctx, supervise.RequestSpawn{Claim: merger}); err != nil {
		t.Fatalf("launch the merger's marked claim: %v", err)
	}
	if !machine.SignOffLaunchOwed() {
		t.Fatalf("the merger's claim is %+v, want the launch its sign-off mark is for still owed", machine.Claim())
	}
	return h, h.queue("LEGION-208", unconditionalMergerStart(), h.clock.Now()), merger, machine
}

// E29: an unconditional start of the merger while the launch its claim's sign-off mark is for is
// still owed (waitForMarkedMergerStart, supervise.Machine.SignOffLaunchOwed) waits for any change of
// the claim (launchWait), each run due at the wait's moment, deliveryWakeInRelease on, and touches
// nothing of the claim; the launch's ready, which ends the mark, makes it due at once, and its run
// goes past the wait.
func eventWaitMarkedMergerLaunch(t *testing.T) {
	h, start, merger, machine := markedLaunchRig(t)

	start.waitsOnAtItsMoment(record.WaitForClaim(merger), deliveryWakeInRelease, 3)
	if got := machine.Claim(); !got.SignOffMarked() || got.LastStartRow != markedLaunchRow {
		t.Fatalf("while the start waited the merger's claim is %+v, want the marked launch of row %d as it was", got, markedLaunchRow)
	}
	start.dueAtItsEvent(func() { readyClaimAs(t, h.sup, merger, claim.RoleMerger, "ses-merger") })
	if last := start.lastError(); strings.Contains(last, "waits for the marked merger start") {
		t.Fatalf("the start's run at the marked launch's ready answered %q, want it past the marked start's wait", last)
	}
}

// E30: a hook prompt to a released merger whose marked merger start is queued
// (store.SignOffStartQueued) takes no wake and waits for any change of the merger's claim
// (deliveryWake's launchWait), each run due at the wait's moment, deliveryWakeInRelease on: that
// start must mark the claim before its first launch. The marked start's run, its row's end and the
// rule resume that brings the released claim back, changes the claim, which makes the message due
// at once.
func eventWaitDeliveryMarkedMergerStart(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Merging, "in_progress", nil)
	merger := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	machine := releasedMergerOf(t, h.sup, h.trees, "LEGION-208")
	marked := h.queue("LEGION-208", markedMergerStart(), h.clock.Now().Add(24*time.Hour))
	prompt := h.queue("LEGION-208", record.HookPrompt{Hook: "merge-check", Role: claim.RoleMerger, Claim: merger, From: phase.Merging,
		To: phase.Retro, Count: 1, Counts: map[string]int{}, Prompt: "Read the merge finding."}, h.clock.Now())

	prompt.waitsOnAtItsMoment(record.WaitForClaim(merger), deliveryWakeInRelease, 3)
	if resumed := len(h.rt.CallsOf("Resume")); !machine.Claim().Released() || resumed != 0 {
		t.Fatalf("while the message waited the merger is %+v and was resumed %d times, want it released and never resumed",
			machine.Claim(), resumed)
	}
	prompt.dueAtItsEvent(func() {
		if _, err := h.pool.Exec(h.ctx, "delete from outbox where id = $1", marked.id); err != nil {
			t.Fatalf("end the marked start row %d: %v", marked.id, err)
		}
		if err := machine.Handle(h.ctx, supervise.RequestRuleResume{Claim: merger, Reason: "the marked merger start"}); err != nil {
			t.Fatalf("the marked start's resume of %s: %v", merger, err)
		}
	})
}

// R6 (E26 to E28): what a wait on its claim's key waits for can end between the run that refuses
// the row and the retry that commits that key as the row's wait, where the claim-change hook's
// release finds the row on no key. The retry's recheck of the refusal's condition (claimWaitEnded,
// claimKeyWaits) makes the row due at once all the same, at step 0, rather than one step up its
// backoff: the step suspension the turn's end lands (E26), the start of the step's agent (E27),
// and the retry that launches a claim whose launch waited for its spec's reads (E28), or that
// leaves that launch held for its failed launches, which no longer waits for the reads.
func TestEventWaitClaimKeyEndedBeforeTheRetryCommitsIsDueAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) (row *eventWaitRow, key string, end func())
	}{
		{name: "E26 the turn's end lands the step suspension", rig: func(t *testing.T) (*eventWaitRow, string, func()) {
			h, start, implementer, machine := stepTurnRig(t)
			return start, record.WaitForClaim(implementer), func() { endTurn(h.ctx, t, machine, implementer) }
		}},
		{name: "E27 the step's agent starts", rig: func(t *testing.T) (*eventWaitRow, string, func()) {
			h, start, implementer, machine := stepSuspendedRig(t)
			return start, record.WaitForClaim(implementer), func() { startStepAgent(h.ctx, t, machine, implementer) }
		}},
		{name: "E28 the launch's retry starts the reviewer", rig: func(t *testing.T) (*eventWaitRow, string, func()) {
			h, start, reviewer, machine, specs, _ := startLaunchWaitsRig(t)
			return start, record.WaitForClaim(reviewer), func() { launchAnswers(t, h, machine, specs) }
		}},
		{name: "E28 the launch's retry is held for its failed launches", rig: func(t *testing.T) (*eventWaitRow, string, func()) {
			h, start, reviewer, machine, specs, _ := startLaunchWaitsRig(t)
			return start, record.WaitForClaim(reviewer), func() { launchHeldAnswers(t, h, machine, specs, reviewer) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row, key, end := tc.rig(t)
			row.dueWhenItsEndBeatsTheRetry(key, end)
		})
	}
}

// eventWaitBackoffRuns is how many runs an out-of-scope row is held to the outbox's backoff for:
// past the run whose wait the capped backoff would make longer (fault.BackoffMost, 64 s, against
// 128 s), so a row on the wrong one fails.
const eventWaitBackoffRuns = 9

// O1: a write of the record lane meeting a Dispatch with no route for it waits for a Dispatch
// that serves it, a deploy rather than a fact of the daemon's, on the outbox's backoff.
func eventWaitNoRoute(t *testing.T) {
	notFound := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for PUT /api/v1/issues/LEGION-1/…"}
	answers := make([]error, eventWaitBackoffRuns)
	for i := range answers {
		answers[i] = notFound
	}
	rig := newStepRecordRigOf(t, planRecordOf(), answersInTurn(answers...))
	row := &eventWaitRow{t: t, runner: rig.runner, pool: rig.pool, clock: rig.clock, id: onlyRowOf(t, rig.pool, stepIssue)}
	row.keepsTheOutboxBackoff(eventWaitBackoffRuns, rig.logs)
}

// O2: a claim release Dispatch answers contended waits for Dispatch to apply it, Dispatch's state
// rather than the daemon's, on the outbox's backoff.
func eventWaitClaimRelease(t *testing.T) {
	rig := newClaimReleaseRig(t, dispatch.Issue{Status: "backlog", Claim: sessionClaim(claimTreeSession)}, false,
		func(int) error { return claimConflict(dispatch.ClaimContended) })
	rig.records(parkedIssue())
	rig.due(0)
	row := &eventWaitRow{t: t, runner: rig.runner, pool: rig.pool, clock: rig.clock, id: rig.row}
	row.keepsTheOutboxBackoff(eventWaitBackoffRuns, rig.logs)
}

// O3: a start that asks for a fresh session while the Envoy listener names the recorded session
// its role's holder waits for the listener to free the role (supervise.ErrForgetWaitsForRole), the
// listener's state rather than the daemon's, on the outbox's backoff.
func eventWaitForgetsForRole(t *testing.T) {
	const taken = "ses-taken"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, err := sup.deps.Store.(*outboxClaimStore).HoldSessions(context.Background(), "legion",
		mustClaimToken(t, "LEGION-943", claim.RoleImplementer), supervise.RecordedHolds(taken, "")); err != nil {
		t.Fatalf("hold %s for the claim that recorded it first: %v", taken, err)
	}
	sup.deps.RoleHolder = func(context.Context, string) (string, string, error) { return taken, "live", nil }
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed, Session: taken, SessionFile: "/tmp/tester.jsonl"}, ""); err != nil {
		t.Fatalf("create the failed tester: %v", err)
	}
	clock := microClock()
	logs := &syncBuffer{}
	runner := &outbox{log: debugLogTo(logs), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: clock.Now}
	id := queueRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Test it.", FreshSession: true}, clock.Now()))
	row := &eventWaitRow{t: t, runner: runner, pool: pool, clock: clock, id: id}
	row.keepsTheOutboxBackoff(eventWaitBackoffRuns, logs)
}

// O4: a notice behind an earlier notice to its architect that is due at a moment still ahead runs
// at that moment (wait.Until), once, rather than on any backoff.
func eventWaitNamedMoment(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	readyOutboxClaim(t, h.sup, "LEGION-208", claim.RoleArchitect)
	moment := h.clock.Now().Add(10 * time.Minute)
	h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}, moment)
	later := h.queue("LEGION-208", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "max_fix_attempts"}, h.clock.Now())

	got := later.run()
	if !got.queued || got.key != "" || !got.due.Equal(moment) {
		t.Fatalf("the notice behind one due in 10 minutes waits for %q, due %s from its run; want it due at that moment, %s, waiting for nothing",
			got.key, got.due.Sub(later.runs[0]), moment.Sub(later.runs[0]))
	}
}

// O5: a row of a kind that spends a GitHub budget another row met the rate limit of is deferred to
// the moment that limit ends, GitHub's rather than the daemon's.
func eventWaitRateLimit(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	until := h.clock.Now().Add(10 * time.Minute)
	h.runner.limits = map[githubrest.Budget]rateLimit{githubrest.BudgetCore: {row: 1, err: errors.New("GitHub's rate limit"), until: until}}
	branch := h.queue("LEGION-208", record.IssueBranch{Generation: 1}, h.clock.Now())

	got := branch.run()
	if !got.queued || got.key != "" || got.step != 0 || !got.due.Equal(until) {
		t.Fatalf("the branch row deferred behind a rate limit waits for %q at step %d, due %s from its run; want it due when the limit ends, %s, waiting for nothing",
			got.key, got.step, got.due.Sub(branch.runs[0]), until.Sub(branch.runs[0]))
	}
}

// O6: a task_branch row of task d, which needs tasks a and c, whose join meets a later version of
// the plan at every run: while it merges c's branch into d's on GitHub, outside any transaction of
// its own, the owner stops d and gives a version that keeps d's needs (stopAndGive), so the join's
// write finds the task changed (writeJoinConflicts) and the row waits to join again. That wait's
// end is the next run's read of the plan, which no event of the daemon's makes due: it keeps the
// outbox's backoff at each run.
func eventWaitTaskChangedInTheJoin(t *testing.T) {
	rig := newTaskBranchRig(t, twoNeeds...)
	c := rig.branch(t, "c")
	version := 1
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/merges" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the merge request: %v", err)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var merge struct {
				Head string `json:"head"`
			}
			if err := json.Unmarshal(body, &merge); err != nil {
				t.Errorf("decode the merge request: %v", err)
			}
			if merge.Head == c {
				version++
				asAFact(t, rig, "give a later version that keeps d's needs", func(ctx context.Context, tx pgx.Tx) error {
					return stopAndGive(ctx, rig, tx, version)
				})
			}
		}
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	conflictingNeeds(t, rig)
	clock := microClock()
	logs := &syncBuffer{}
	rig.runner.now, rig.runner.log = clock.Now, slog.New(slog.NewJSONHandler(logs, nil))
	id := queueRow(t, rig.pool, rig.records, mustOutboxRow(t, taskBranchIssue.Key,
		record.TaskBranch{Generation: taskBranchIssue.Generation, Task: "d"}, clock.Now()))
	row := &eventWaitRow{t: t, runner: rig.runner, pool: rig.pool, clock: clock, id: id}
	row.keepsTheOutboxBackoff(eventWaitBackoffRuns, logs)
}

// O7: a start of a role that its issue's live pod was built before waits on its row until that pod
// is gone, released or replaced by its update round (roleWaitsForItsPod). Its end is the pod's
// absence from the pods the runtime watches in the cluster (runtime.IssuePodRoles), a fact of the
// cluster's rather than one the daemon records, so the row keeps the outbox's backoff at each run.
// The issue's implementer records its process in that pod, so the walk owns the pod and its update
// round ends the wait, and the fence tells the controller nothing (podlessWaitNotice): the row's
// runs are the wait alone.
func eventWaitPodLacksTheRole(t *testing.T) {
	runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	implementer := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if err := sup.store.PutClaim(context.Background(), supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree,
		Issue: issue.Key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle,
		Locator: podUpdateLocator(implementer, issue.Key, "pod-1")}); err != nil {
		t.Fatalf("store the implementer's claim in pod-1: %v", err)
	}
	clock := microClock()
	logs := &syncBuffer{}
	runner.now, runner.log = clock.Now, debugLogTo(logs)
	id := queueRow(t, runner.pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: "checker", Task: "Check it.", Generation: issue.Generation}, clock.Now()))
	row := &eventWaitRow{t: t, runner: runner, pool: runner.pool, clock: clock, id: id}
	row.keepsTheOutboxBackoff(eventWaitBackoffRuns, logs)
	if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 0 {
		t.Fatalf("the start's waits queued %d pod-wait-held notices, want none: the walk owns the pod", len(notices))
	}
}

// O8: task-branch adoption waits for pod replacement, which the cluster reports, as O7 does.
func eventWaitPodLacksTaskBranch(t *testing.T) {
	runner, sup, rt, issue := podWaitRunner(t, nil)
	sup.deps.Runtime = podFacts{lacksTaskBranch: "pod-1"}.over(rt)
	clock := microClock()
	logs := &syncBuffer{}
	runner.now, runner.log = clock.Now, debugLogTo(logs)
	id := queueRow(t, runner.pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Task: "Implement it.",
		Generation: issue.Generation, Phase: phase.Implementing, Branch: "legion/LEGION-208.b"}, clock.Now()))
	row := &eventWaitRow{t: t, runner: runner, pool: runner.pool, clock: clock, id: id}
	row.keepsTheOutboxBackoff(eventWaitBackoffRuns, logs)
	if len(sup.supervised()) != 0 {
		t.Fatal("the waiting task-branch start created a claim before its pod could adopt the branch")
	}
}

// O9: the missing merged head may come from GitHub, so no daemon-owned event alone ends the wait.
func eventWaitNoMergedHead(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	issue := h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	start := h.queue(issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: claim.RoleImplementer, Generation: issue.Generation, Phase: phase.Implementing,
		Task: "Implement the next change.", StartAt: &record.StartAt{Bookmark: "legion/LEGION-208", Base: "main"}}, h.clock.Now())
	start.keepsTheOutboxBackoff(eventWaitBackoffRuns, h.logs)
	if len(h.sup.supervised()) != 0 {
		t.Fatal("the next-change start created a claim without a merged head")
	}
}

// O10: an unconditional start of the merger behind a marked merger start still queued
// (waitForMarkedMergerStart, store.SignOffStartQueued) waits for any change of the claim at its
// moment, deliveryWakeInRelease on, as E29's start does. The marked start's run changes the claim
// where it acts, but where it finishes without acting, once the issue left the entry its sign-off
// was for, its row leaves the outbox and no claim changes: its finish makes no row due
// (finishedWaits). The marked row finishes through the runner's real finish path here. Nothing
// makes the start due then; it runs at its moment and goes past the wait. That end is why the
// wait keeps its moment, and deliveryWake's wait for the same start (E30) keeps it for the same end.
func eventWaitMarkedStartFinishedUnacted(t *testing.T) {
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Merging, "in_progress", nil)
	merger := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	releasedMergerOf(t, h.sup, h.trees, "LEGION-208")
	marked := h.queue("LEGION-208", markedMergerStart(), h.clock.Now().Add(24*time.Hour))
	start := h.queue("LEGION-208", unconditionalMergerStart(), h.clock.Now())

	start.waitsOnAtItsMoment(record.WaitForClaim(merger), deliveryWakeInRelease, 2)
	waiting := start.state()
	start.forget()
	var markedRow record.OutboxRow
	if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, claimed, err := h.records.ClaimRow(ctx, tx, marked.id, h.clock.Now().Add(24*time.Hour), time.Hour)
		if err != nil {
			return err
		}
		if !claimed {
			return errors.New("the marked start could not be claimed")
		}
		// Its executor has finished without acting, as an obsolete phase or entry does.
		// Finish outside this transaction below, using the lease a lane would hold.
		markedRow = held
		return nil
	}); err != nil {
		t.Fatalf("claim the marked start row %d: %v", marked.id, err)
	}
	if kept, err := h.runner.finish(h.ctx, markedRow); err != nil || kept {
		t.Fatalf("finish the marked start row %d without acting = kept %t, %v; want it finished", marked.id, kept, err)
	}
	if marked.state().queued {
		t.Fatal("the marked start is still queued after its finish")
	}
	start.release()
	start.drain()
	if got := start.state(); !got.queued || got.attempts != waiting.attempts || got.key != waiting.key || got.step != waiting.step ||
		!got.due.Equal(waiting.due) {
		t.Fatalf("once the marked start left the outbox the start is %+v, want it as it was, %+v, not run before its moment: that finish changes no claim",
			got, waiting)
	}
	start.run()
	if last := start.lastError(); strings.Contains(last, "waits for the marked merger start") {
		t.Fatalf("the start's run at its moment answered %q, want it past the marked start's wait", last)
	}
}

// stopAndGive is the store writes of the owner's stop of task d and of version of the plan, which
// gives the rig's tasks as they stand (laterVersionDropsC's writes, with d's needs kept).
func stopAndGive(ctx context.Context, rig *taskBranchRig, tx pgx.Tx, version int) error {
	issue := taskBranchIssue
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: version, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows, steps := plannedRows(version, twoNeeds)
	if err := rig.records.StopTask(ctx, tx, issue.Key, issue.Generation, "d", "task d of LEGION-208 was stopped by its owner"); err != nil {
		return err
	}
	if err := rig.records.PutPlan(ctx, tx, v, rows, steps); err != nil {
		return err
	}
	return rig.records.MoveTask(ctx, tx, issue.Key, issue.Generation, "d", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
}

// onlyRowOf is the id of the one row the outbox holds for issue.
func onlyRowOf(t *testing.T, pool *store.Pool, issue string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where issue = $1", issue).Scan(&id); err != nil {
		t.Fatalf("read the row of %s: %v", issue, err)
	}
	return id
}

// pendingDeliveryRig is a claim of LEGION-208's role, ready, holding pending, a task no turn has
// confirmed, and a start row of payload whose task the claim's machine refuses behind it
// (supervise.ErrDeliveryPending). Where inTurn is set, the claim is in a turn that started before
// the task came, so the task is held unsent behind that turn; otherwise it is sent.
func pendingDeliveryRig(t *testing.T, role claim.Role, inTurn bool, pending supervise.RequestDeliver, payload record.SuperviseRequest) (*eventWaitHarness, *supervise.Machine, *eventWaitRow) {
	t.Helper()
	h := newEventWaitHarness(t, "LEGION-208")
	h.issue("LEGION-208", phase.Implementing, "in_progress", nil)
	token := launchedClaim(t, h.sup, "LEGION-208", "LEGION-208", role)
	machine := h.machine(token)
	if inTurn {
		if err := machine.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("the turn of %s: %v", token, err)
		}
	}
	pending.Claim = token
	if err := machine.Handle(h.ctx, pending); err != nil {
		t.Fatalf("deliver the pending task: %v", err)
	}
	machine.Wait()
	if held := machine.Claim().Pending; held == nil || held.ID != pending.ID || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v pending, want %s and not confirmed", held, pending.ID)
	}
	return h, machine, h.queue("LEGION-208", payload, h.clock.Now())
}

// takenByTheTurn starts the turn that confirms machine's pending task, a change of that delivery
// (supervise.PendingChanged), which makes the start row due at once (dueAtItsEvent), and fails the
// test unless the start's run at that moment finished it, task queued in the confirmed one's place.
func (d *eventWaitRow) takenByTheTurn(machine *supervise.Machine, task string) {
	d.t.Helper()
	token := machine.Claim().Token
	d.dueAtItsEvent(func() {
		if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token}); err != nil {
			d.t.Fatalf("the turn that takes the pending task: %v", err)
		}
	})
	if got := d.state(); got.queued {
		d.t.Fatalf("the start still waits at step %d for %q after the turn took the pending task, want it run and finished", got.step, got.key)
	}
	if held := machine.Claim().Pending; held == nil || held.Task != task {
		d.t.Fatalf("the claim holds %+v pending, want the start's task in the confirmed one's place", held)
	}
}

// waitsOut makes change, a change of machine's claim that its machine tells the daemon's hook
// (supervise.Deps.ClaimChanged, workflowRuntime.claimChanged), and releases what the hook recorded
// of it as one pass of the daemon's loop does (outbox.releaseChanged, record.Store.ExpediteWaits).
// It fails the test unless the change left the claim's pending delivery as it was
// (supervise.PendingChanged), the hook recorded each key of told and not key, and the row, which
// waits for key, kept what its backoff gave it: due when it was, at its step and its attempts.
func (d *eventWaitRow) waitsOut(machine *supervise.Machine, key, change string, act func(), told ...string) {
	d.t.Helper()
	was := d.state()
	pending := machine.Claim().Pending
	if pending == nil {
		d.t.Fatalf("before %s the claim holds no pending delivery, want the one the start waits behind", change)
	}
	held := *pending
	d.forget()
	act()
	if after := machine.Claim().Pending; supervise.PendingChanged(&held, after) {
		d.t.Fatalf("%s changed the claim's pending delivery from %+v to %+v, want it as it was", change, held, after)
	}
	if d.w.changed.waiting() == 0 {
		d.t.Fatalf("%s told the claim-change hook nothing, want it told as a change of the claim", change)
	}
	keys, _ := d.w.changed.take(context.Background())
	for _, want := range told {
		if !slices.Contains(keys, want) {
			d.t.Fatalf("%s made the hook record %v, want %q among them", change, keys, want)
		}
	}
	if slices.Contains(keys, key) {
		d.t.Fatalf("%s made the hook record %v, want no %q: the pending delivery did not change", change, keys, key)
	}
	if err := d.w.outbox.releaseChanged(context.Background(), keys); err != nil {
		d.t.Fatalf("release the rows waiting for %v: %v", keys, err)
	}
	if got := d.state(); !got.queued || got.attempts != was.attempts || !got.due.Equal(was.due) || got.step != was.step || got.key != was.key {
		d.t.Fatalf("after %s the start is %+v, want it still %+v: only a change of its pending delivery makes it due", change, got, was)
	}
}

// readySentAgain is the ready that machine's session sends again for the launch it runs, as the
// plugin sends it at each regain of its Envoy role (supervise's reready): a ready of the claim,
// which moves its count (supervise.ClaimView.Readies) and leaves its launch and its pending task as
// they were.
func readySentAgain(t *testing.T, machine *supervise.Machine) {
	t.Helper()
	c := machine.Claim()
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: c.Session}); err != nil {
		t.Fatalf("the ready %s's session sends again for launch %d: %v", c.Token, c.Generation, err)
	}
	machine.Wait()
}

// R6 (E1): a start whose task the claim's machine refuses behind the claim's pending task, which
// no turn has confirmed (refuseBehindPending, supervise.ErrDeliveryPending), waits for that
// delivery's change (record.WaitForPendingDelivery) on the capped backoff, at most 12 runs an hour
// once at the cap; the turn that confirms the pending task makes the start due at once, and the
// start's run then queues its task in the confirmed one's place.
func TestEventWaitPendingDeliveryRunsWhenTheTurnTakesIt(t *testing.T) {
	t.Parallel()
	const task = "Take the review into account."
	_, machine, start := pendingDeliveryRig(t, claim.RoleImplementer, false,
		supervise.RequestDeliver{Task: "Implement the plan.", ID: "outbox:900", Phase: phase.Implementing, Generation: 1, Entry: 1},
		record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Task: task})

	start.waitsOnToTheCap(record.WaitForPendingDelivery(machine.Claim().Token))
	start.takenByTheTurn(machine, task)
}

// R6 (E1): a start refused behind the claim's pending task waits for that delivery's change
// (record.WaitForPendingDelivery), and the end of that task's hold — its retirement
// (supervise.Machine.RetireStoppedTask), or its drop for a newer task that supersedes it
// (supervise's dropPending) — makes the start due at once.
func TestEventWaitPendingDeliveryRunsWhenItIsRetiredOrDropped(t *testing.T) {
	t.Parallel()
	t.Run("retired", func(t *testing.T) {
		t.Parallel()
		h, machine, start := pendingDeliveryRig(t, claim.RoleImplementer, false,
			supervise.RequestDeliver{Task: "Implement the plan.", ID: "outbox:900", Phase: phase.Implementing, Generation: 1, Entry: 1},
			record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
				Task: "Take the review into account."})
		token := machine.Claim().Token

		start.waitsOnToTheCap(record.WaitForPendingDelivery(token))
		start.dueAtItsEvent(func() {
			if retired, err := machine.RetireStoppedTask(h.ctx, phase.Implementing, 1, 1); err != nil || !retired {
				t.Fatalf("retire the pending task = %t, %v; want it retired", retired, err)
			}
		})
		if got := start.state(); got.queued {
			t.Fatalf("the start still waits at step %d for %q after the pending task was retired, want it run and finished", got.step, got.key)
		}
	})
	t.Run("dropped", func(t *testing.T) {
		t.Parallel()
		// A root architect's task of an entry that no turn has taken and that is not on its way,
		// held unsent behind the turn the architect is in, is dropped for the task of a later
		// entry of the same run (supervise's supersedes). The start that waits behind it carries
		// no entry, so it supersedes nothing and is refused.
		h, machine, start := pendingDeliveryRig(t, claim.RoleArchitect, true,
			supervise.RequestDeliver{Task: "Plan the tree.", ID: "outbox:900", Generation: 1, Entry: 1},
			record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, Task: "Read the board."})
		token := machine.Claim().Token

		start.waitsOnToTheCap(record.WaitForPendingDelivery(token))
		start.dueAtItsEvent(func() {
			if err := machine.Handle(h.ctx, supervise.RequestDeliver{Claim: token, Task: "Plan the next entry.", ID: "outbox:901",
				Generation: 1, Entry: 2}); err != nil {
				t.Fatalf("deliver the later entry's task: %v", err)
			}
			if held := machine.Claim().Pending; held == nil || held.ID != "outbox:901" {
				t.Fatalf("the claim holds %+v pending, want the later entry's task in the dropped one's place", held)
			}
		})
	})
}

// R6 (E1): a start refused behind its claim's pending task waits for that delivery alone
// (record.WaitForPendingDelivery). Once its backoff
// has reached the cap, each other change of the claim leaves it where its backoff put it, due no
// earlier and its step not back at 0:
//   - the death of the claim's process, which charges one death against the claim, and the
//     relaunch that death raises at launch 2;
//   - that relaunch's registration and ready;
//   - a ready its session sends again;
//   - a second death of its process, which spends the claim's budget of deaths (supervise's
//     chargeDeath, bounded by Limits.LaunchFailures, 2 here) and fails the claim at launch 2;
//   - the operator's retry of the failed claim, its launch at launch 3 and that launch's ready.
//
// Each is a change the claim's machine tells the daemon's hook (workflowRuntime.claimChanged),
// which records the claim's key and, at a ready, the ready's, and whose release makes due in the
// store every row waiting for them (outbox.releaseChanged, record.Store.ExpediteWaits); none of
// them changes the pending task (supervise.PendingChanged), so none records the start's key. The
// turn that confirms the pending task then makes the start due at once, and the start's run queues
// its task in the confirmed one's place.
//
// A row whose earlier wait was for any change of its claim (record.WaitForClaim, the key of a hold
// or of a task on its way) takes the pending delivery's key at its first run behind the pending
// task, so a ready its session sends again no longer makes it due either.
func TestEventWaitPendingDeliveryWaitsOutEveryOtherChangeOfItsClaim(t *testing.T) {
	t.Parallel()
	const task = "Take the review into account."
	rig := func(t *testing.T) (*eventWaitHarness, *supervise.Machine, *eventWaitRow, claim.Token) {
		t.Helper()
		h, machine, start := pendingDeliveryRig(t, claim.RoleImplementer, false,
			supervise.RequestDeliver{Task: "Implement the plan.", ID: "outbox:900", Phase: phase.Implementing, Generation: 1, Entry: 1},
			record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Task: task})
		return h, machine, start, machine.Claim().Token
	}
	t.Run("the pending delivery's key", func(t *testing.T) {
		t.Parallel()
		h, machine, start, token := rig(t)
		key, claimKey, readyKey := record.WaitForPendingDelivery(token), record.WaitForClaim(token), record.WaitForReady(token)
		// dies is the runtime's report that the claim's process is gone, and the machine's answer
		// to it once the decision and every goroutine it started are done.
		dies := func() error {
			err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: h.clock.Now(),
			}})
			machine.Wait()
			return err
		}

		start.waitsOnToTheCap(key)
		start.waitsOut(machine, key, "the death of the claim's process and the relaunch it raises", func() {
			if err := dies(); err != nil {
				t.Fatalf("the death of %s's process: %v", token, err)
			}
			if got := machine.Claim(); got.Generation != 2 || !supervise.Unregistered(got.State) || got.Budgets.Deaths != 1 {
				t.Fatalf("after its process died the claim is %s at launch %d with %d deaths charged, want the death charged and its relaunch at launch 2 coming up",
					got.State, got.Generation, got.Budgets.Deaths)
			}
		}, claimKey)
		start.waitsOut(machine, key, "the relaunch's registration and ready", func() { comesUp(t, machine, true) }, claimKey, readyKey)
		start.waitsOut(machine, key, "a ready the session sends again", func() { readySentAgain(t, machine) }, claimKey, readyKey)
		start.waitsOut(machine, key, "a second death of its process, which fails the claim", func() {
			// The death may answer the failure it ended in; what the claim records is the check.
			err := dies()
			if got := machine.Claim(); got.State != supervise.StateFailed || got.Generation != 2 || got.Budgets.Deaths != 2 {
				t.Fatalf("after its relaunched process died the claim is %s at launch %d with %d deaths charged (the death answered %v), want it failed at launch 2 with its second death charged",
					got.State, got.Generation, got.Budgets.Deaths, err)
			}
		}, claimKey)
		start.waitsOut(machine, key, "the operator's retry of the failed claim and its launch's ready", func() {
			if err := relaunched(machine); err != nil {
				t.Fatal(err)
			}
			if got := machine.Claim(); got.Generation != 3 || !supervise.SaidReady(got.State) {
				t.Fatalf("after the operator's retry the claim is %s at launch %d, want it ready at launch 3", got.State, got.Generation)
			}
		}, claimKey, readyKey)
		start.takenByTheTurn(machine, task)
	})
	t.Run("a row that waited for its claim's key", func(t *testing.T) {
		t.Parallel()
		h, machine, start, token := rig(t)
		key, claimKey, readyKey := record.WaitForPendingDelivery(token), record.WaitForClaim(token), record.WaitForReady(token)
		if _, err := h.pool.Exec(h.ctx, "update outbox set wait_for = $2 where id = $1", start.id, claimKey); err != nil {
			t.Fatalf("make the start wait for its claim's key, as an earlier wait of its row for the claim left it: %v", err)
		}

		if got := start.run(); !got.queued || got.key != key {
			t.Fatalf("after its run behind the pending task the start waits for %q (queued %t), want it waiting for %q", got.key, got.queued, key)
		}
		start.waitsOn(key, 2)
		start.waitsOut(machine, key, "a ready the session sends again", func() { readySentAgain(t, machine) }, claimKey, readyKey)
		start.takenByTheTurn(machine, task)
	})
}

// R6 (E1): a start refused behind its claim's pending task, the task of a production check's look
// that ended while that task's prompt is on its way to the agent, waits for the send's end rather
// than for a change of the pending delivery: the machine would retire the ended look's task and
// queue the start's in its place, but finds that task on its way (supervise.ErrTaskSending, which
// the refusal carries beside supervise.ErrDeliveryPending), so the start waits for any change of
// the claim (record.WaitForClaim, claimWait) on the capped backoff, at most 12 runs an hour once
// at the cap. The send's end is such a change, and none of the pending delivery's: it makes the
// start due at once, and the start's run then retires the ended look's task and queues its own in
// that task's place. The send is held at the connection (gatedPrompt), and the look's end is the
// answer of the daemon's read of it (supervise.Deps.LookHolds), as E16's look retirement holds
// them.
func TestEventWaitPendingDeliveryBehindAnEndedLookRunsWhenItsSendEnds(t *testing.T) {
	t.Parallel()
	const task = "Take the review into account."
	send := newEventWaitBlockedSend(t, true)
	h, implementer, machine, conn := send.h, send.token, send.machine, send.conn
	// The look ends while its task's prompt is still on its way to the agent.
	send.lookHolds.Store(false)
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Task: task}, h.clock.Now())

	start.waitsOnToTheCap(record.WaitForClaim(implementer))
	if held := machine.Claim().Pending; held == nil || held.ID != "outbox:1" || !machine.View().SendInFlight {
		t.Fatalf("while the look's task was on its way the claim holds %+v pending (send in flight %t), want the look's task kept and its send in flight",
			held, machine.View().SendInFlight)
	}
	start.dueAtItsEvent(func() {
		close(conn.release)
		machine.Wait()
		if machine.View().SendInFlight {
			t.Fatal("the look's task's send is still in flight once its prompt was let through, want it ended")
		}
	})
	if got := start.state(); got.queued {
		t.Fatalf("the start still waits at step %d for %q after the look's task's send ended, want it run and finished", got.step, got.key)
	}
	if held := machine.Claim().Pending; held == nil || held.Task != task {
		t.Fatalf("the claim holds %+v pending, want the start's task in the ended look's task's place", held)
	}
}

// A send's release can drain after the start is refused but before its retry replaces the pending
// delivery's key with the claim's. Registering that new key must find the send ended without another
// event, even when the row had reached the cap on its old key.
func TestEventWaitPendingDeliveryRegistersTheClaimWaitAfterItsSendEnds(t *testing.T) {
	t.Parallel()
	const task = "Take the review into account."
	send := newEventWaitBlockedSend(t, true)
	h, machine := send.h, send.machine
	pendingKey, claimKey := record.WaitForPendingDelivery(send.token), record.WaitForClaim(send.token)
	start := h.queue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Task: task}, h.clock.Now())
	start.waitsOnToTheCap(pendingKey)
	before := start.state()
	if record.RoleWaitBackoff(before.step) != record.RoleWaitBackoffMost {
		t.Fatalf("the start's wait at step %d has not reached the cap", before.step)
	}

	send.lookHolds.Store(false)
	h.clock.advance(before.due.Sub(h.clock.Now()))
	var held record.OutboxRow
	if err := store.Transact(h.ctx, h.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		held, claimed, err = h.records.ClaimRow(ctx, tx, start.id, h.clock.Now(), time.Hour)
		if err == nil && !claimed {
			err = errors.New("the start could not be claimed")
		}
		return err
	}); err != nil {
		t.Fatalf("claim the start on its old pending-delivery key: %v", err)
	}
	cause := h.runner.execute(h.ctx, held)
	if !errors.Is(cause, supervise.ErrTaskSending) || !errors.Is(cause, supervise.ErrDeliveryPending) {
		t.Fatalf("the start behind the ended look's send answered %v, want both task-sending and pending-delivery refusals", cause)
	}
	var waiting eventWaiting
	if !errors.As(cause, &waiting) || waiting.key != claimKey {
		t.Fatalf("the start's refusal is %v with key %q, want its claim's key %q", cause, waiting.key, claimKey)
	}

	start.waitsOut(machine, pendingKey, "the look task's send ending before retry", func() {
		close(send.conn.release)
		machine.Wait()
		if machine.View().SendInFlight {
			t.Fatal("the look task's send is still in flight after its prompt was let through")
		}
	}, claimKey)
	var key, lease string
	var woken bool
	if err := h.pool.QueryRow(h.ctx, "select wait_for, wait_woken, lease_token from outbox where id = $1", start.id).
		Scan(&key, &woken, &lease); err != nil {
		t.Fatalf("read the start after the send-end release: %v", err)
	}
	if key != pendingKey || woken || lease != held.LeaseToken {
		t.Fatalf("after the send-end release the start has key %q, woken %t and lease %q, want its old key %q, not woken and still leased by %q",
			key, woken, lease, pendingKey, held.LeaseToken)
	}

	h.runner.settle(h.ctx, held, cause)
	retried := start.state()
	if !retried.queued || retried.key != claimKey || retried.step != 0 || retried.due.After(h.clock.Now()) || retried.attempts != held.Attempts+1 {
		t.Fatalf("immediately after retry the start is %+v, want due now at step zero on %q after %d attempts",
			retried, claimKey, held.Attempts+1)
	}
	start.drain()
	if got := start.state(); got.queued {
		t.Fatalf("the next drain left the start waiting for %q at step %d, want it run and finished", got.key, got.step)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.Task != task {
		t.Fatalf("the claim holds %+v pending, want the start's task in the ended look task's place", pending)
	}
}

// designGateOpening records gate, closed, as the design gate of its issue, gated on the spec step
// (config.DesignGateRootIssues), and answers the opening that approves its latest version: the
// approval as Dispatch reports it, applied through the workflow engine as the daemon applies every
// Dispatch event (workflow's putGateTold, tellGateMoved).
func designGateOpening(t *testing.T, pool *store.Pool, records record.Store, gate record.DesignGate) func() {
	t.Helper()
	putOutboxGate(t, pool, records, gate)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	return func() {
		t.Helper()
		applyFact(t, pool, "dispatch", "approved-"+gate.ArtifactID, intake.DispatchArtifact{Key: gate.Issue, ArtifactID: gate.ArtifactID,
			Kind: intake.DispatchArtifactApproved, Version: gate.LatestVersion, Actor: dispatch.Actor{Kind: "user", ID: "alice"},
			Mark: record.EventMark{Seq: 90}}, engine)
	}
}

// R6 (E2, E3) and R4: a merger's start that its tree's closed design gate holds
// (mergerWaitsForTheDesignGate) waits for the gate to open on the capped backoff, at most 12 runs
// an hour once at the cap, and the gate's opening makes it due at once (putGateTold). The
// opening approves a version the merger has not read, so the start then waits for what changed to
// be recorded, and the reconcile's record of it makes the start due at once (designChanges), which
// then starts the merger. While the gate is closed, the start logs only its wait's start.
func TestEventWaitDesignGateRunsTheMergerStartWhenItOpens(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	clock := microClock()
	r.runner.now = clock.Now
	logs := &syncBuffer{}
	r.runner.log = debugLogTo(logs)
	r.member(reconcileRoot, "", phase.Merging)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.holder(reconcileRoot, claim.RoleMerger, supervise.StateQueued, "", 0)
	open := designGateOpening(t, r.pool, r.records, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc,
		LatestVersion: 6, ApprovedVersion: new(5), ApprovedMark: record.EventMark{Seq: 30}, EverOpened: true})
	id := queueRow(t, r.pool, r.records, mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot,
		Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Entry: 1, Task: "Merge it."}, clock.Now()))
	start := &eventWaitRow{t: t, runner: r.runner, pool: r.pool, clock: clock, id: id, logs: logs}

	start.waitsOnToTheCap(record.WaitForGate(reconcileRoot))
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the runtime spawned %d sessions while the gate was closed, want none", spawns)
	}
	reconcileAt := clock.Now().Add(time.Hour)
	start.dueAtItsEvent(func() {
		open()
		// The reconcile the opening queued runs an hour out, so the start's run at the opening
		// meets the news not recorded yet.
		if _, err := r.pool.Exec(r.ctx, "update outbox set next_at = $2 where kind = 'design_changes' and issue = $1", reconcileRoot, reconcileAt); err != nil {
			t.Fatalf("hold the reconcile an hour out: %v", err)
		}
	})
	if got := start.state(); !got.queued || got.key != record.WaitForNews(reconcileRoot) {
		t.Fatalf("the start after its run at the gate's opening waits for %q (queued %t), want it waiting for the news, %q",
			got.key, got.queued, record.WaitForNews(reconcileRoot))
	}

	start.waitsOn(record.WaitForNews(reconcileRoot), 3)
	// dueAtItsEvent reads every line of the row's wait, the gate's and the news's, so the news
	// wait's own attempts must be among them.
	newsLines := 0
	for _, line := range rowLines(t, logs.String(), start.id) {
		if line["event"] == record.WaitForNews(reconcileRoot) {
			newsLines++
		}
	}
	if newsLines < 3 {
		t.Fatalf("row %d logged %d attempts of its news wait, want at least three:\n%s", start.id, newsLines, logs.String())
	}
	start.dueAtItsEvent(func() {
		clock.advance(reconcileAt.Sub(clock.Now()))
		start.drain()
	})
	if got := start.state(); got.queued {
		t.Fatalf("the merger's start still waits for %q once the gate opened and the news was recorded, want it run", got.key)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 1 {
		t.Fatalf("the runtime spawned %d sessions once the gate opened and the news was recorded, want the merger's one", spawns)
	}
}

// R6 (E2, E4) and R4: a held message (deliverHeld) to a released role while its tree's design gate is
// closed waits for the gate to open on the capped backoff, at most 12 runs an hour once at the
// cap, and the gate's opening makes it due at once: to a released merger, by the rule that holds
// the merger's start (mergerWaitsForTheDesignGate), and to a released role of another kind, by the
// gate alone (designGateClosed). The wait logs only its start and its end.
func TestEventWaitDesignGateRunsAHeldMessageWhenItOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		status  string
		role    claim.Role
		payload record.OutboxPayload
	}{
		{"a merge-queue removal to a released merger", phase.Merging, "retro", claim.RoleMerger, record.MergeQueueRemoval{Number: 86, Head: "sha-1"}},
		{"a merge forward's ask to a released implementer", phase.Implementing, "in_progress", claim.RoleImplementer,
			record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
				Phase: phase.Implementing, PullRequest: 86, Why: record.ConflictMergeNext}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := microClock()
			logs := &syncBuffer{}
			runner, sup, pool := runnerIn(t, tc.at, tc.status, &outboxPublisher{}, debugLogTo(logs))
			// Dispatch shows the approval standing, so the read before a merger's wake
			// (designGateStandsInDispatch) lets the opening through, and answers the reconcile
			// the opening queues: version 1 was approved before version 2.
			news := &changeSetDispatch{before: func(string, int) (int, error) { return 1, nil }}
			runner.now, runner.gatedSteps, runner.dispatch = clock.Now, config.DesignGateRootIssues.Steps(), news
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return runner.records.PutPullRequest(ctx, tx, record.PullRequest{
					State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets", Number: 86,
					Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: clock.Now(),
					Failing: []string{}, CheckRuns: []record.AttemptRun{}, Base: "main",
					MergeForward: &record.MergeForward{Head: "sha-1", Base: "main", Role: tc.role,
						Phase: tc.at, Why: record.ConflictMergeNext, AskedAt: clock.Now()},
				})
			}); err != nil {
				t.Fatalf("seed LEGION-208's pull request: %v", err)
			}
			releasedClaim(t, sup, tc.role)
			open := designGateOpening(t, pool, runner.records, record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepSpec,
				ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(1)})
			id := queueRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.payload, clock.Now()))
			held := &eventWaitRow{t: t, runner: runner, pool: pool, clock: clock, id: id, logs: logs}

			held.waitsOnToTheCap(record.WaitForGate("LEGION-208"))
			held.dueAtItsEvent(open)
		})
	}
}

// R4 (R6): a row that waits for an event of the daemon's own logs its wait once at Info when it
// starts, once at WARN when it has waited 30 minutes, naming the event it waits for, and once at
// Info when it ends, and every other run at Debug alone, over more than 20 runs on the capped
// backoff. The row is a close of an issue's pod behind
// a role stop that runs an hour out (E10).
func TestEventWaitLoggedOnceAtWarn(t *testing.T) {
	t.Parallel()
	h := newEventWaitHarness(t, "LEGION-208")
	h.closesIssues()
	h.lingering("LEGION-208")
	stopAt := h.clock.Now().Add(time.Hour)
	h.queue("LEGION-208", record.SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1,
		Reason: "the tree of LEGION-208 lingers"}, stopAt)
	closing := h.queue("LEGION-208", record.IssueSuspend{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1}, h.clock.Now())
	key := record.WaitForRoleStops("LEGION-208")

	closing.waitsOn(key, roleWaitRuns)
	if last := closing.runs[len(closing.runs)-1]; !last.Before(stopAt) {
		t.Fatalf("the close's %d runs reached %s past its start, want them all before the role stop an hour out", roleWaitRuns, last.Sub(closing.runs[0]))
	}
	closing.dueAtItsEvent(func() {
		h.clock.advance(stopAt.Sub(h.clock.Now()))
		closing.drain()
	})
	if got := closing.state(); got.queued {
		t.Fatalf("the close still waits for %q once its role stop finished, want it ended", got.key)
	}
	wantWaitLogged(t, h.logs.String(), closing.id, "LEGION-208", record.OutboxKindIssueSuspend, roleWaitRuns+1,
		waitLog{level: slog.LevelWarn, attempts: roleWaitLongAttempts, waitsFor: []any{"event", key}, end: "run"})
}
