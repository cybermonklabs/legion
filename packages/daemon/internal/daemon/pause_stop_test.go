package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const pauseIssue = "LEGION-208"

var pauseOperator = store.PauseActor{Kind: store.PauseByOperator}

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

func (r *pauseRig) claim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(r.t, pauseIssue, role), Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: role, Generation: 1, ServingGeneration: 1, State: state, Session: "ses-" + string(role)}
}

func (r *pauseRig) standAt(at phase.Phase) {
	r.t.Helper()
	issue := podIssueRecord()
	issue.Phase = at
	putOutboxIssue(r.t, r.pool, record.NewStore(), issue)
}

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

func (r *pauseRig) supervisor() (*supervisor, *fake.Runtime) {
	r.t.Helper()
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Paused, sup.deps.PausedController = r.pauses.service.Paused, r.pauses.service.ControllerPaused
	return sup, rt
}

func (r *pauseRig) resume() store.Pause {
	r.t.Helper()
	ended, _, err := r.pauses.service.Resume(r.ctx, pauseOperator)
	if err != nil {
		r.t.Fatalf("resume LEGION: %v", err)
	}
	return ended
}

func (r *pauseRig) count(sql string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, sql, args...).Scan(&n); err != nil {
		r.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

type pauseStopRecord struct {
	end  store.PauseStopEnd
	owed bool
}

func (r *pauseRig) stops(pause int64, role claim.Role) []pauseStopRecord {
	r.t.Helper()
	return r.stopsOf(pause, mustClaimToken(r.t, pauseIssue, role))
}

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

type heldStart struct {
	id    int64
	wake  string
	pause int64
	task  string
}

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

func (r *pauseRig) releasedLines() []map[string]any {
	r.t.Helper()
	return r.lines(pause.HeldRowReleasedMessage)
}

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

func waitingOnARowLock(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	var waiting bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+`)`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

func TestAPauseStopEndsItsStopRowByWhatTheClaimAnswers(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleMerger}
	r := newPauseRig(t, roles...)
	held := r.pauseLegion()
	sup, _ := r.supervisor()
	for role, state := range map[claim.Role]supervise.ClaimState{claim.RoleImplementer: supervise.StateQueued,
		claim.RoleMerger: supervise.StateLaunching} {
		c := r.claim(role, state)
		if _, _, err := createPinnedForTest(r.t, sup, r.ctx, c); err != nil {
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
	if _, _, err := createPinnedForTest(r.t, sup, r.ctx, r.claim(claim.RoleTester, supervise.StateQueued)); err != nil {
		t.Fatalf("create the tester's own machine: %v", err)
	}
	keyed.State = supervise.StateQueued
	if _, _, err := createPinnedForTest(r.t, sup, r.ctx, keyed); err != nil {
		t.Fatalf("create the keyed machine: %v", err)
	}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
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

type pauseReadThenResumed struct {
	outboxTrees
	resumed func()
}

func (s pauseReadThenResumed) PauseByID(ctx context.Context, id int64) (store.Pause, error) {
	held, err := s.outboxTrees.PauseByID(ctx, id)
	s.resumed()
	return held, err
}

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

func TestAPauseStopsEndOfAStartItCutShortRunsTheResumesStartPassAgainWhenTheResumeLandsMeanwhile(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	sup.deps.PauseStands, sup.deps.PauseLaunchOwed = r.pauses.pauseStands, r.pauses.launchOwed
	queued := r.claim(claim.RoleImplementer, supervise.StateQueued)
	if _, err := r.st.PutClaim(r.ctx, queued); err != nil {
		t.Fatalf("seed the implementer's claim: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, r.ctx, queued)
	if err != nil {
		t.Fatalf("create the implementer's machine: %v", err)
	}
	entered, cut, resumed := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	start := func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		cut <- struct{}{}
		<-resumed
		return ctx.Err()
	}
	rt.OnSpawn, rt.OnResume = start, start
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(r.ctx, supervise.RequestSpawn{Claim: queued.Token}) }()
	testwait.Receive(t, "the launch reaching the runtime", entered)
	held := r.pauseLegion()
	passes, logs := &factCollector{}, &testlog.Buffer{}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now, handlers: []intake.Handler{passes},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	stopped := make(chan error, 1)
	go func() {
		stopped <- runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
			Role: claim.RoleImplementer, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now()))
	}()
	testwait.Receive(t, "the stop cutting the start short", cut)
	ended := r.resume()
	close(resumed)
	launchErr := testwait.Receive(t, "the cut-short launch's answer", launched)
	stopErr := testwait.Receive(t, "the stop row's answer", stopped)

	if c := machine.Claim(); stopErr != nil || c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the stop that cut the start short (launch answered %v), with the resume landed meanwhile, answered %v and left the implementer %s with process %+v; want it ended and queued",
			launchErr, stopErr, c.State, c.Locator)
	}
	var again []int64
	for _, fact := range passes.facts {
		if resume, ok := fact.(intake.ProjectResumed); ok {
			again = append(again, resume.Pause)
		}
	}
	if len(again) != 1 || again[0] != ended.ID {
		t.Fatalf("the resume's start pass ran for pauses %v after the late end, want it once for pause %d; log:\n%s", again, ended.ID, logs.String())
	}
	if got := strings.Count(logs.String(), `"msg":"outbox pause stop's end landed after its pause's resume; the resume's start pass ran again for the claim"`); got != 1 {
		t.Fatalf("the row's lines that the late end ran the resume's start pass again = %d, want 1; log:\n%s", got, logs.String())
	}
}

// TestAStartThePacingMadeLaunchesAgainAfterAPauseStopCutsItShortAndTheResumeLandsMeanwhile: the wake pacing's turn
// starts a worker that has recorded no process yet. No outbox row stands behind that start, so nothing retries it
// the way the outbox retries a start row. The pause's stop cuts the start short, and the project is resumed before
// the stop's end is decided. The end leaves the worker queued; the worker must then launch a second time.
func TestAStartThePacingMadeLaunchesAgainAfterAPauseStopCutsItShortAndTheResumeLandsMeanwhile(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	var err error
	r.pauses.service, err = pause.New(pause.Options{Store: r.st, Records: record.NewStore(),
		Project: r.pauses.project, Effects: r.pauses, Log: r.pauses.log})
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	handlers := admit.Handlers(records, "LEGION", engine, admit.New(records, engine, 2, "LEGION", quietLogger()))
	r.pauses.workflow.handlers = handlers
	sup, rt := r.supervisor()
	onTheClaimsStore(sup, r.st, false)
	r.pauses.supervisor = sup
	sup.deps.PauseStands, sup.deps.PauseLaunchOwed = r.pauses.pauseStands, r.pauses.launchOwed
	clock := &heldClock{at: time.Now().UTC()}
	sup.deps.Clock, sup.deps.WakePace, sup.deps.Log = clock, parkedFor(clock, time.Hour), r.pauses.log
	rt.Now, rt.InPod = clock.Now, true
	openTree(t, r.pool, "legion", pauseIssue)
	worker, err := r.st.AdmitClaim(r.ctx, r.claim(claim.RoleImplementer, supervise.StateQueued))
	if err != nil {
		t.Fatalf("admit the implementer's claim: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, r.ctx, worker)
	if err != nil {
		t.Fatalf("create the implementer's machine: %v", err)
	}
	var calls atomic.Int32
	entered, cut, resumed := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	start := func(ctx context.Context) error {
		if calls.Add(1) > 1 {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		cut <- struct{}{}
		<-resumed
		return ctx.Err()
	}
	rt.OnSpawn, rt.OnResume = start, start
	launches := func() int {
		n := 0
		for _, method := range []string{"Spawn", "Resume"} {
			for _, call := range rt.CallsOf(method) {
				if call.Spec.Claim == worker.Token {
					n++
				}
			}
		}
		return n
	}

	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: worker.Token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("ask the implementer's launch: %v", err)
	}
	parked := machine.View()
	if parked.State != supervise.StateLaunching || parked.Locator != nil || parked.WakeWaiting == nil ||
		parked.WakeWaiting.Kind != supervise.WakeLaunch || launches() != 0 {
		t.Fatalf("the premise: the implementer is %s recording %+v with wake %+v after %d launches, want it launching with no process while the pacing holds its start",
			parked.State, parked.Locator, parked.WakeWaiting, launches())
	}
	turn := parked.WakeWaiting.At
	clock.advance(turn.Sub(clock.Now()))
	fired := make(chan int, 1)
	go func() { fired <- clock.fireAt(turn) }()
	testwait.Receive(t, "the pacing's start reaching the runtime", entered)
	if ev, ok := machine.Deciding().(supervise.Timer); !ok || ev.Kind != supervise.TimerWake {
		t.Fatalf("the start in flight came from %T (%v), want the wake pacing's turn", machine.Deciding(), machine.Deciding())
	}
	if rows := r.starts(claim.RoleImplementer); len(rows) != 0 {
		t.Fatalf("the premise: the outbox holds start rows %+v for the implementer, want none behind the pacing's start", rows)
	}

	held := r.pauseLegion()
	passes, logs := &factCollector{}, &testlog.Buffer{}
	stopRunner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now,
		handlers:      append([]intake.Handler{passes}, handlers...),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	stopped := make(chan error, 1)
	go func() {
		stopped <- stopRunner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
			Role: claim.RoleImplementer, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now()))
	}()
	testwait.Receive(t, "the stop cutting the pacing's start short", cut)
	ended := r.resume()
	close(resumed)
	if n := testwait.Receive(t, "the pacing's turn to end", fired); n != 1 {
		t.Fatalf("timers fired at the implementer's pacing turn = %d, want one", n)
	}
	stopErr := testwait.Receive(t, "the stop row's answer", stopped)
	if c := machine.Claim(); stopErr != nil || c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the stop that cut the pacing's start short, with the resume landed meanwhile, answered %v and left the implementer %s with process %+v; want it ended and queued",
			stopErr, c.State, c.Locator)
	}

	startRunner := &outbox{pool: r.pool, records: record.NewStore(), trees: r.st, supervisor: sup, project: "legion",
		dispatchProject: "LEGION", now: time.Now, clock: supervise.RealClock{}, log: r.pauses.log}
	relaunched := testwait.Holds(pauseWakeWait, testwait.Poll, func() bool {
		for _, row := range r.starts(claim.RoleImplementer) {
			if err := startRunner.runRow(r.ctx, record.OutboxRow{ID: row.id, Issue: pauseIssue, Kind: record.OutboxKindSupervise}); err != nil {
				t.Logf("run the implementer's start row %d: %v", row.id, err)
			}
		}
		if wake := machine.View().WakeWaiting; wake != nil && supervise.StartsProcess(wake.Kind) {
			if ahead := wake.At.Sub(clock.Now()); ahead > 0 {
				clock.advance(ahead)
			}
			clock.fireAt(wake.At)
		}
		return launches() >= 2
	})
	if !relaunched {
		var resumedFor []int64
		for _, fact := range passes.facts {
			if resume, ok := fact.(intake.ProjectResumed); ok {
				resumedFor = append(resumedFor, resume.Pause)
			}
		}
		view := machine.View()
		t.Fatalf("within %s (%s) of the stop's answer the implementer launched %d time(s), want a second launch after the start pause %d cut short; it is %s with process %+v, wake %+v and start rows %+v; the late resume's pass ran for pauses %v\nstop row log:\n%s\nlog:\n%s",
			pauseWakeWait, pauseWakeWaitWhy, launches(), ended.ID, view.State, view.Locator, view.WakeWaiting, r.starts(claim.RoleImplementer),
			resumedFor, logs.String(), r.logs.String())
	}
}

func TestTheRuntimesPauseFlagReadsTheStoresPauseOnceTheBootBuildsThePause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	flag := &pauseFlag{}
	pauses, err := newProjectPause(config.Config{Project: "LEGION"}, st, &workflowRuntime{}, stillClock{}, quietLogger(), flag)
	if err != nil {
		t.Fatalf("build the project's pause: %v", err)
	}
	if flag.paused() {
		t.Fatal("the runtime reads the project as paused while the store holds no pause")
	}
	_, _, err = st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil {
		t.Fatalf("pause LEGION: %v", err)
	}
	if _, _, err := pauses.service.Load(ctx); err != nil {
		t.Fatalf("load the pause's flag as the boot does: %v", err)
	}
	if !flag.paused() {
		t.Fatal("the runtime reads the project as running after the boot loaded the store's pause")
	}
}
