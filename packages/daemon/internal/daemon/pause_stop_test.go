package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// pauseIssue is the one issue of the pause rigs: LEGION-208, its own tree's root, in implementing
// at generation 1, so its implementer is the open phase's worker and its tester is not.
const pauseIssue = "LEGION-208"

// pauseOperator is the operator, who pauses and resumes in these tests.
var pauseOperator = store.PauseActor{Kind: store.PauseByOperator}

// pauseRig is project LEGION on a database of its own as a pause's stop finds it: LEGION-208
// recorded in implementing, a claim of each role the test names live on it, and the daemon's half
// of the pause over that store (projectPause), on the wall clock, writing a JSON log the tests
// read. Its pause service has no Effects: these tests make the stops the machines would make by
// hand.
type pauseRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	st     *store.Store
	pauses *projectPause
	logs   *testlog.Buffer
}

func newPauseRig(t *testing.T, roles ...claim.Role) *pauseRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := outboxTreeStore(t, pool)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, podIssueRecord())
	r := &pauseRig{t: t, ctx: ctx, pool: pool, st: st, logs: &testlog.Buffer{}}
	for _, role := range roles {
		if _, err := st.PutClaim(ctx, r.claim(role, supervise.StateIdle)); err != nil {
			t.Fatalf("seed the %s's claim: %v", role, err)
		}
	}
	log := slog.New(slog.NewJSONHandler(r.logs, nil))
	r.pauses = &projectPause{store: st, project: "LEGION", now: time.Now, log: log, workflow: &workflowRuntime{pool: pool, log: log}}
	var err error
	if r.pauses.service, err = pause.New(pause.Options{Store: st, Records: records, Project: "LEGION", Log: log}); err != nil {
		t.Fatal(err)
	}
	return r
}

// claim is role's claim of LEGION-208 in state, as the machine writes it.
func (r *pauseRig) claim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(r.t, pauseIssue, role), Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: role, Generation: 1, ServingGeneration: 1, State: state, Session: "ses-" + string(role)}
}

// standAt moves the rig's issue to at, as the workflow's moves leave it there (putOutboxIssue):
// its task at the place of at, with the runs of its places before and the open run there.
func (r *pauseRig) standAt(at phase.Phase) {
	r.t.Helper()
	issue := podIssueRecord()
	issue.Phase = at
	putOutboxIssue(r.t, r.pool, record.NewStore(), issue)
}

// pauseLegion pauses LEGION through the store's own transaction with the pause service's stop
// rows, as the service's Pause does, sets the service's flag from it as the outbox's sweep does
// (pause.Service.Refresh), and answers the pause.
func (r *pauseRig) pauseLegion() store.Pause {
	r.t.Helper()
	held, _, err := r.st.Pause(r.ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		r.t.Fatalf("pause LEGION: %v", err)
	}
	if err := r.pauses.service.Refresh(r.ctx); err != nil {
		r.t.Fatalf("set the pause's flag: %v", err)
	}
	return held
}

// supervisor is an outbox's supervisor whose machines read the rig's pause flag
// (supervise.Deps.Paused, supervise.Deps.PausedController), as the daemon's own read the pause
// service's: a `pause_stop` row's stop is decided against the pause that stands when the machine
// decides it.
func (r *pauseRig) supervisor() (*supervisor, *fake.Runtime) {
	r.t.Helper()
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Paused, sup.deps.PausedController = r.pauses.service.Paused, r.pauses.service.ControllerPaused
	return sup, rt
}

// resume ends LEGION's pause through the pause service, which logs each row the pause held.
func (r *pauseRig) resume() store.Pause {
	r.t.Helper()
	ended, _, err := r.pauses.service.Resume(r.ctx, pauseOperator)
	if err != nil {
		r.t.Fatalf("resume LEGION: %v", err)
	}
	return ended
}

// count is the one number sql counts.
func (r *pauseRig) count(sql string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, sql, args...).Scan(&n); err != nil {
		r.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

// pauseStopRecord is one stop row of a pause.
type pauseStopRecord struct {
	end  store.PauseStopEnd
	owed bool
}

// stops is every stop row pause holds of role's claim, oldest first.
func (r *pauseRig) stops(pause int64, role claim.Role) []pauseStopRecord {
	r.t.Helper()
	return r.stopsOf(pause, mustClaimToken(r.t, pauseIssue, role))
}

// stopsOf is every stop row pause holds of the claim token, oldest first.
func (r *pauseRig) stopsOf(pause int64, token claim.Token) []pauseStopRecord {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select coalesce(ended_as, ''), launch_owed from project_pause_stops
		where pause_id = $1 and claim = $2 order by id`, pause, string(token))
	if err != nil {
		r.t.Fatalf("read the stops of pause %d: %v", pause, err)
	}
	defer rows.Close()
	var stops []pauseStopRecord
	for rows.Next() {
		var s pauseStopRecord
		var end string
		if err := rows.Scan(&end, &s.owed); err != nil {
			r.t.Fatal(err)
		}
		s.end = store.PauseStopEnd(end)
		stops = append(stops, s)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the stops of pause %d: %v", pause, err)
	}
	return stops
}

// heldStart is one start row of a role of LEGION-208, with the wake and the pause it names.
type heldStart struct {
	id    int64
	wake  string
	pause int64
	task  string
}

// starts is every start row of role, oldest first.
func (r *pauseRig) starts(role claim.Role) []heldStart {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, coalesce(payload->>'wakeKind', ''), coalesce((payload->>'pause')::bigint, 0),
		coalesce(payload->>'task', '') from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`, pauseIssue, string(role))
	if err != nil {
		r.t.Fatalf("read the starts of the %s: %v", role, err)
	}
	defer rows.Close()
	var starts []heldStart
	for rows.Next() {
		var s heldStart
		if err := rows.Scan(&s.id, &s.wake, &s.pause, &s.task); err != nil {
			r.t.Fatal(err)
		}
		starts = append(starts, s)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the starts of the %s: %v", role, err)
	}
	return starts
}

// releasedLines is every `pause: a held row released` line the rig's log holds, decoded.
func (r *pauseRig) releasedLines() []map[string]any {
	r.t.Helper()
	return r.lines(pause.HeldRowReleasedMessage)
}

// lines is every line of the rig's log whose message is msg, decoded.
func (r *pauseRig) lines(msg string) []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			lines = append(lines, entry)
		}
	}
	return lines
}

// The boot of a paused project asks again, at once, the stops the pause still waits on
// (projectPause.askBootStops): a stop its claim held for a turn waits on its row's bounded retry,
// and the hold itself was in the stopped daemon's memory, so the row is made due and its stop is
// asked of the restarted machine as soon as the outbox runs. Left waiting, a turn that ended
// inside the wait would leave the role idle and unstopped. A stop already asked is asked of no
// second row.
func TestTheBootOfAPausedProjectAsksItsWaitingStopsAgainAtOnce(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer)
	held := r.pauseLegion()
	if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() + interval '10 minutes'
		where payload->>'op' = 'pause_stop'`); err != nil {
		t.Fatal(err)
	}
	waiting := `select count(*) from outbox where payload->>'op' = 'pause_stop' and next_at > now()`
	if got := r.count(waiting); got != 1 {
		t.Fatalf("pause_stop rows waiting = %d, want the implementer's, held for its turn", got)
	}

	if err := r.pauses.askBootStops(r.ctx, held, plan{}.claimCall); err != nil {
		t.Fatalf("the boot's pass: %v", err)
	}

	if got := r.count(waiting); got != 0 {
		t.Fatalf("pause_stop rows still waiting after the boot's pass = %d, want none: each is asked again at once", got)
	}
	if got := r.count(`select count(*) from outbox where payload->>'op' = 'pause_stop'`); got != 1 {
		t.Fatalf("pause_stop rows = %d, want the one the pause queued: the boot asks no stop twice", got)
	}
}

// A live claim of another project's issue that the pause has not stopped — one an earlier daemon
// launched before the pause reached it, which the operator's spawn made under this project's
// token — is a session this daemon runs, so the boot of a paused project asks its stop as it asks
// every other live role's (askBootStops), and the catch-up after a pause would too (pausable): a
// stop row under the pause's project, and a `pause_stop` row keyed by the project, which this
// daemon's outbox runs, naming the claim's issue. The executor reads the claim from that issue and
// stops it, and the stop transaction records the stop under the pause's project.
func TestTheBootOfAPausedProjectStopsALiveClaimOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	r.pauses.supervisor = sup
	const other = "INFRA-5"
	foreign := launchedClaim(t, sup, other, other, claim.RoleImplementer)
	machine, _ := sup.Machine(foreign)
	held := r.pauseLegion()
	live := machine.Claim()
	if _, err := r.st.PutClaim(r.ctx, live); err != nil {
		t.Fatalf("store the live claim of %s: %v", other, err)
	}
	if !pausable(live, held) {
		t.Fatalf("the catch-up would ask no stop of %s, a live claim the daemon runs", foreign)
	}

	if err := r.pauses.askBootStops(r.ctx, held, plan{}.claimCall); err != nil {
		t.Fatalf("the boot's pass with a live claim of another project's issue: %v", err)
	}
	asked := r.lines("pause: the boot asked the stop of the live roles the project's pause has not stopped")
	if len(asked) != 1 {
		t.Fatalf("the boot's lines that it asked stops = %d, want one; log %s", len(asked), r.logs.String())
	}
	if got, ok := asked[0]["claims"].([]any); !ok || len(got) != 1 || got[0] != string(foreign) {
		t.Fatalf("the boot asked the stops of %v, want %s's", asked[0]["claims"], foreign)
	}
	if got := r.count(`select count(*) from outbox where issue = $1`, other); got != 0 {
		t.Fatalf("outbox rows keyed by %s = %d, want none: this daemon's outbox runs only LEGION's keys", other, got)
	}
	row := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := r.pool.QueryRow(r.ctx, `select id, issue, payload from outbox where kind = 'supervise' and issue = 'LEGION'
		and payload->>'op' = 'pause_stop' and payload->>'issue' = $1`, other).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		t.Fatalf("read the stop row of %s keyed by LEGION: %v", foreign, err)
	}

	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatalf("run the stop of %s: %v", foreign, err)
	}
	if c := machine.Claim(); c.State != supervise.StateQueued {
		t.Fatalf("%s is %s after its stop row ran, want it queued for the pause", foreign, c.State)
	}
	if got := len(rt.CallsOf("Stop")); got != 1 {
		t.Fatalf("the runtime was asked to stop %d processes, want the one of %s", got, foreign)
	}
	var project, end string
	if err := r.pool.QueryRow(r.ctx, `select project, coalesce(ended_as, '') from project_pause_stops where pause_id = $1 and claim = $2`,
		held.ID, string(foreign)).Scan(&project, &end); err != nil || project != "LEGION" || end != string(store.PauseStopStopped) {
		t.Fatalf("the stop of %s = project %q ended %q, %v; want LEGION's stop ended stopped", foreign, project, end, err)
	}
}

// A person stops the controller by pausing its project (design row 32): an operator's pause asks
// the controller's live claim to stop as it asks every other role's, keyed by the project, and a
// pause cuts no running turn, so the controller's stop row, run while the controller is in a turn,
// waits for that turn; once the turn has ended the row ends its session, kept, and the claim
// stands queued, the gate holding its start until the resume. The controller's own pause asks no
// stop of the controller, which runs on to resume the project.
func TestAnOperatorsPauseEndsTheControllersSessionAtItsTurnsEnd(t *testing.T) {
	t.Parallel()
	controller := claim.ControllerToken("legion")
	stopRow := func(r *pauseRig) (record.OutboxRow, bool) {
		row := record.OutboxRow{Kind: record.OutboxKindSupervise}
		err := r.pool.QueryRow(r.ctx, `select id, issue, payload from outbox where kind = 'supervise' and issue = 'LEGION'
			and payload->>'op' = 'pause_stop' and payload->>'role' = 'controller'`).Scan(&row.ID, &row.Issue, &row.Payload)
		return row, err == nil
	}
	launched := func(t *testing.T, r *pauseRig) (*supervisor, *fake.Runtime, *supervise.Machine) {
		sup, rt := r.supervisor()
		r.pauses.supervisor = sup
		machine := launchedClaimAs(t, sup, "", "", claim.RoleController, "ses-controller", controller)
		if _, err := r.st.PutClaim(r.ctx, machine.Claim()); err != nil {
			t.Fatalf("store the controller's claim: %v", err)
		}
		return sup, rt, machine
	}

	t.Run("the operator's pause", func(t *testing.T) {
		t.Parallel()
		r := newPauseRig(t)
		sup, rt, machine := launched(t, r)
		if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: controller}); err != nil {
			t.Fatalf("the controller's turn starts: %v", err)
		}
		held := r.pauseLegion()
		row, found := stopRow(r)
		if !found {
			t.Fatal("the operator's pause queued no stop row of the controller")
		}
		runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
			dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
		if err := runner.execute(r.ctx, row); err == nil || !strings.Contains(err.Error(), "waits for the claim's turn to end") {
			t.Fatalf("the controller's stop row in its turn = %v, want it to wait for the turn", err)
		}
		if c := machine.Claim(); c.State != supervise.StateWorking || len(rt.CallsOf("Stop")) != 0 {
			t.Fatalf("during its turn the controller is %s after %d stops, want working with none: a pause cuts no turn", c.State, len(rt.CallsOf("Stop")))
		}
		if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: controller}); err != nil {
			t.Fatalf("the controller's turn ends: %v", err)
		}
		if err := runner.execute(r.ctx, row); err != nil {
			t.Fatalf("the controller's stop row after its turn: %v", err)
		}
		if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != "ses-controller" || len(rt.CallsOf("Stop")) != 1 {
			t.Fatalf("after its turn the controller is %s on %q after %d stops, want queued, its session kept, stopped once", c.State, c.Session, len(rt.CallsOf("Stop")))
		}
		var end string
		if err := r.pool.QueryRow(r.ctx, `select coalesce(ended_as, '') from project_pause_stops where pause_id = $1 and claim = $2`,
			held.ID, string(controller)).Scan(&end); err != nil || end != string(store.PauseStopStopped) {
			t.Fatalf("the pause's stop of the controller ended %q (%v), want stopped", end, err)
		}
	})
	t.Run("the controller's own pause", func(t *testing.T) {
		t.Parallel()
		r := newPauseRig(t)
		launched(t, r)
		if _, _, err := r.st.Pause(r.ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByController, Session: "ses-controller"},
			Reason: "the model provider is down", At: time.Now(), StopRow: pause.StopRow}); err != nil {
			t.Fatalf("the controller pauses LEGION: %v", err)
		}
		if _, found := stopRow(r); found {
			t.Fatal("the controller's own pause queued a stop row of the controller")
		}
	})
}

// waitingOnARowLock is whether a backend of this database waits for a lock another transaction
// holds, read from pg_locks (lockwaittest.Waiting, whose package comment says why not from the
// wait event).
func waitingOnARowLock(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	var waiting bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+`)`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

// The `pause_stop` executor ends the pause's stop row by what the claim answers: a row whose
// pause has ended finishes and asks nothing; a role with no machine ends `failed`; a queued claim,
// which runs nothing and launches nothing while the pause holds its start, ends `stopped` with no
// launch owed; and a launch under way is ended at once, as the daemon's end ends every launch
// whose agent has not come ready (supervise's endSession), and ends `stopped` too. A launch the
// previous daemon left unfinished is restored launching (supervise.Claim.UnfinishedLaunch), a
// launch under way, and its stop row ends the same way.
func TestAPauseStopEndsItsStopRowByWhatTheClaimAnswers(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleMerger}
	r := newPauseRig(t, roles...)
	held := r.pauseLegion()
	sup, _ := r.supervisor()
	for role, state := range map[claim.Role]supervise.ClaimState{claim.RoleImplementer: supervise.StateQueued,
		claim.RoleMerger: supervise.StateLaunching} {
		c := r.claim(role, state)
		if _, _, err := createPinnedForTest(r.t, sup, r.ctx, c, ""); err != nil {
			t.Fatalf("create the %s's machine: %v", role, err)
		}
	}
	now := time.Now()
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	stopOf := func(pause int64, role claim.Role) error {
		return runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
			Role: role, Generation: 1, Pause: pause, Reason: "project LEGION is paused"}, now))
	}

	for role, want := range map[claim.Role]store.PauseStopEnd{claim.RoleImplementer: store.PauseStopStopped, claim.RoleTester: store.PauseStopFailed} {
		if err := stopOf(held.ID, role); err != nil {
			t.Fatalf("the %s's stop: %v", role, err)
		}
		if got := r.stops(held.ID, role); len(got) != 1 || got[0] != (pauseStopRecord{end: want}) {
			t.Fatalf("the %s's stops = %+v, want one ended %s and owed no launch", role, got, want)
		}
	}
	if err := stopOf(held.ID, claim.RoleMerger); err != nil {
		t.Fatalf("the merger's stop: %v", err)
	}
	if got := r.stops(held.ID, claim.RoleMerger); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped}) {
		t.Fatalf("the merger's stops = %+v, want one ended %s and owed no launch: the end of a launch under way lands at once", got, store.PauseStopStopped)
	}
	m, _ := sup.Machine(mustClaimToken(t, pauseIssue, claim.RoleMerger))
	if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the merger after its stop is %s with process %+v, want queued with no process", c.State, c.Locator)
	}

	ended := r.resume()
	if err := stopOf(ended.ID, claim.RoleMerger); err != nil {
		t.Fatalf("the merger's stop once the pause ended: %v", err)
	}
	if got := r.stops(held.ID, claim.RoleMerger); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped}) {
		t.Fatalf("the merger's stops after the resume = %+v, want its one stop as it ended: a row of an ended pause asks nothing", got)
	}
}

// A pause's stop of a claim the store holds and the supervisor holds no machine for reads that
// claim from the store (supervisor.MachineOf) and ends its stop row by what the claim answers: the
// tester, stored queued with its session kept after that session ended, runs nothing, so its stop
// ends `stopped`. What the supervisor keeps of the machine the read built is the claim's to say: a
// claim of an issue in the workflow keeps it, and an over claim, its issue done
// (supervise.ClaimOver), leaves the supervisor once the stop lets go of it, so the stop leaves no
// machine in memory. The control is a supervisor with no store, which finds no claim and ends the
// row `failed`, as TestAPauseStopEndsItsStopRowByWhatTheClaimAnswers reads of its tester.
func TestAPauseStopReadsAStoredClaimTheSupervisorHoldsNoMachineFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		over bool
	}{
		{"a claim of an issue in the workflow keeps its machine", false},
		{"an over claim leaves no machine", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t, claim.RoleTester)
			held := r.pauseLegion()
			ended := r.claim(claim.RoleTester, supervise.StateQueued)
			if tc.over {
				putOverClaim(t, r.st, r.pool, ended)
			} else if _, err := r.st.PutClaim(r.ctx, ended); err != nil {
				t.Fatal(err)
			}
			sup, _ := r.supervisor()
			sup.store, sup.deps.Store = r.st, r.st
			runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
				dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(r.logs, nil)), now: time.Now}
			row := mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
				Role: claim.RoleTester, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())
			if err := runner.execute(r.ctx, row); err != nil {
				t.Fatal(err)
			}
			if got := r.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0].end != store.PauseStopStopped {
				t.Fatalf("the stored queued claim's stop = %+v, want stopped", got)
			}
			if !strings.Contains(r.logs.String(), "the claim runs nothing and no launch is under way") {
				t.Fatalf("the stop did not read the stored queued claim: %s", r.logs.String())
			}
			if tc.over {
				awaitOverMachines(t, sup, false)
			} else if got := sup.count(); got != 1 {
				t.Fatalf("the queued claim of an issue in the workflow left %d machines in memory, want its own", got)
			}
		})
	}
}

// pauseStopOverOutcome runs a pause's stop of the tester's over claim (putOverClaim) on a supervisor
// that keeps the machine of an over claim where keep holds and evicts it otherwise, once a lookup
// has built that machine (loadOverMachine), and answers how the stop ended its stop row and why. It
// fails unless the supervisor holds the machine exactly where keep holds, before the stop and after.
func pauseStopOverOutcome(t *testing.T, keep bool) (store.PauseStopEnd, string) {
	t.Helper()
	r := newPauseRig(t, claim.RoleTester)
	held := r.pauseLegion()
	over := putOverClaim(t, r.st, r.pool, r.claim(claim.RoleTester, supervise.StateQueued))
	sup, _ := r.supervisor()
	onTheClaimsStore(sup, r.st, keep)
	loadOverMachine(t, sup, over.Token)
	awaitOverMachines(t, sup, keep)
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(r.logs, nil)), now: time.Now}
	row := mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleTester, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())
	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatal(err)
	}
	stops := r.stops(held.ID, claim.RoleTester)
	if len(stops) != 1 {
		t.Fatalf("keep=%t: stop rows = %+v, want one", keep, stops)
	}
	lines := loggedLines(t, r.logs.String(), "outbox pause stop ended its stop row")
	if len(lines) != 1 {
		t.Fatalf("keep=%t: stop log = %v, want one line", keep, lines)
	}
	awaitOverMachines(t, sup, keep)
	why, _ := lines[0]["why"].(string)
	return stops[0].end, why
}

// A pause's stop of an over claim ends its stop row the same way whether the supervisor kept the
// claim's machine or let it go and builds it again from its row for the stop: `stopped`, since an
// over claim is queued and runs nothing. Without eviction the evicted run fails, since the
// supervisor still holds the machine there (awaitOverMachines).
func TestPauseStopMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	keptEnd, keptWhy := pauseStopOverOutcome(t, true)
	evictedEnd, evictedWhy := pauseStopOverOutcome(t, false)
	if keptEnd != evictedEnd || keptWhy != evictedWhy {
		t.Fatalf("kept: %s %q; evicted: %s %q", keptEnd, keptWhy, evictedEnd, evictedWhy)
	}
	if evictedEnd != store.PauseStopStopped || evictedWhy != "the claim runs nothing and no launch is under way" {
		t.Fatalf("over stop = %s %q, want stopped and the queued reason", evictedEnd, evictedWhy)
	}
}

// A pause's stop of a claim whose token is not its role's own — here `…-checker` on the tester's
// step, beside the tester's own `…-tester` — runs through pauseStop on the row pause.StopRow wrote
// naming that claim (ClaimOf). Both claims are queued, so pauseStop ends each stop row through the
// queued refusal with no process to suspend (pause.go:733-735): the stop of the claim the row names
// (`…-checker`) ends stopped in project_pause_stops, and the role's own (`…-tester`) stays open. The
// control is pauseStop taking claim.NewToken of the role in place of ClaimOf, which ends the
// tester's own stop and leaves the checker's.
func TestAPauseStopEndsTheStopOfTheClaimItsRowNames(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleTester)
	const checker claim.Token = "legion-legion-legion-208-checker"
	keyed := r.claim(claim.RoleTester, supervise.StateIdle)
	keyed.Token, keyed.Session = checker, "ses-checker"
	if _, err := r.st.PutClaim(r.ctx, keyed); err != nil {
		t.Fatalf("seed the keyed claim: %v", err)
	}
	held := r.pauseLegion()
	sup, _ := r.supervisor()
	if _, _, err := createPinnedForTest(r.t, sup, r.ctx, r.claim(claim.RoleTester, supervise.StateQueued), ""); err != nil {
		t.Fatalf("create the tester's own machine: %v", err)
	}
	keyed.State = supervise.StateQueued
	if _, _, err := createPinnedForTest(r.t, sup, r.ctx, keyed, ""); err != nil {
		t.Fatalf("create the keyed machine: %v", err)
	}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	// The pause wrote the keyed claim's stop row through StopRow; run that row, not one built here.
	row := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := r.pool.QueryRow(r.ctx, `select id, issue, payload from outbox where kind = 'supervise'
		and payload->>'op' = 'pause_stop' and payload->>'claim' = $1`, string(checker)).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		t.Fatalf("read the stop row of %s the pause wrote: %v", checker, err)
	}
	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the pause_stop naming %s: %v", checker, err)
	}
	if got := r.stopsOf(held.ID, checker); len(got) != 1 || got[0].end != store.PauseStopStopped {
		t.Fatalf("the stop of %s = %+v, want one ended stopped: the stop reached the claim its row names", checker, got)
	}
	if got := r.stopsOf(held.ID, mustClaimToken(t, pauseIssue, claim.RoleTester)); len(got) != 1 || got[0].end != "" {
		t.Fatalf("the tester's own stop = %+v, want it open: the row named the checker, not the role's own", got)
	}
}

// pauseReadThenResumed is the store as the `pause_stop` executor meets it when the resume commits
// right after the executor has read its pause open (PauseByID): resumed runs there, before the
// executor asks the claim's machine to stop.
type pauseReadThenResumed struct {
	outboxTrees
	resumed func()
}

func (s pauseReadThenResumed) PauseByID(ctx context.Context, id int64) (store.Pause, error) {
	held, err := s.outboxTrees.PauseByID(ctx, id)
	s.resumed()
	return held, err
}

// The resume can commit between the `pause_stop` executor's read of its pause, which finds it
// open, and the machine's decision of the stop: a row under a live lease outlives the resume's
// delete, the flag is cleared, and the resume's event reaches the machine first. The end is then
// decided for a pause that has ended and ends nothing (supervise.ErrPauseEnded). A ready
// architect, which holds nothing a wake would bring back, is the sharpest case: ended there, it
// would stay queued after the resume until its next wake. No process is stopped, its stop row
// stays the one the resume cancelled, and the row finishes without acting, saying so as a row
// that reads its pause ended does.
func TestAPauseStopTheResumeOvertakesStopsNothing(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleArchitect)
	sup, rt := r.supervisor()
	architect := launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleArchitect)
	machine, _ := sup.Machine(architect)
	held := r.pauseLegion()
	logs := &testlog.Buffer{}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, project: "legion", dispatchProject: "LEGION",
		log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now,
		trees: pauseReadThenResumed{outboxTrees: r.st, resumed: func() {
			ended := r.resume()
			if err := machine.Handle(r.ctx, supervise.ResumePause{Claim: architect, Pause: ended.ID}); err != nil {
				t.Errorf("the resume's event: %v", err)
			}
		}}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleArchitect, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())); err != nil {
		t.Fatalf("the stop the resume overtook = %v, want it finished without acting", err)
	}

	if c := machine.Claim(); c.State != supervise.StateReady {
		t.Fatalf("the architect is %s after the stop the resume overtook, want it still ready", c.State)
	}
	if got := len(rt.CallsOf("Stop")); got != 0 {
		t.Fatalf("the runtime was asked to stop %d processes, want none", got)
	}
	if got := r.stops(held.ID, claim.RoleArchitect); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopCancelled}) {
		t.Fatalf("the architect's stops = %+v, want the one the resume cancelled, and none recorded stopped", got)
	}
	if got := strings.Count(logs.String(), `"msg":"outbox pause stop finished without acting: its pause has ended"`); got != 1 {
		t.Fatalf("the row's lines that it finished without acting = %d, want 1; log:\n%s", got, logs.String())
	}
}

// The holder prepareSandbox hands the Sandbox runtime as its pause flag (plan.pauseFlag,
// sandbox.Options.Paused), which the runtime's repository cache sweep reads, reads the store's
// pause once the boot has built the daemon's pause with it (newProjectPause, daemon.run) and
// loaded the pause's flag (supervision.start): the project running while the store holds no pause,
// and paused, with the pause's id, once it holds one. A holder the build left unbound reads the
// project running whatever the store holds, so the sweep would keep every cache of a paused
// project.
func TestTheRuntimesPauseFlagReadsTheStoresPauseOnceTheBootBuildsThePause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	flag := &pauseFlag{}
	pauses, err := newProjectPause(config.Config{Project: "LEGION"}, st, &workflowRuntime{}, stillClock{}, quietLogger(), flag)
	if err != nil {
		t.Fatalf("build the project's pause: %v", err)
	}
	if id, paused := flag.paused(); paused {
		t.Fatalf("the runtime's pause flag reads pause %d while the store holds none, want the project running", id)
	}
	held, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	if _, _, err := pauses.service.Load(ctx); err != nil {
		t.Fatalf("load the pause's flag as the boot does: %v", err)
	}
	if id, paused := flag.paused(); !paused || id != held.ID {
		t.Fatalf("the runtime's pause flag reads (%d, %t) once the store holds pause %d and the boot loaded it, want (%d, true)", id, paused, held.ID, held.ID)
	}
}
