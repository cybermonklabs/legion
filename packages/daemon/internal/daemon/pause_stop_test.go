package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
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

func TestTheBootOfAPausedProjectKeepsALiveClaimOfAnotherProjectsIssue(t *testing.T) {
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
	if live.Locator == nil {
		t.Fatalf("the foreign issue's worker has no original process: %+v", live)
	}

	if err := r.pauses.askBootStops(r.ctx, held, plan{}.claimCall); err != nil {
		t.Fatalf("the boot's pass with a live claim of another project's issue: %v", err)
	}
	if got := r.count(`select count(*) from outbox where payload->>'op' = 'pause_stop'`); got != 0 {
		t.Fatalf("the pause boot wrote %d new stop rows for an already running worker, want none", got)
	}
	if after := machine.Claim(); after.State != live.State || after.Session != live.Session ||
		after.Generation != live.Generation || after.Locator == nil || after.Locator.Incarnation != live.Locator.Incarnation {
		t.Fatalf("the pause boot changed the foreign issue's original worker: before %+v, after %+v", live, after)
	}
	if observed, err := rt.Probe(r.ctx, *live.Locator); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("the foreign issue's original process after boot is %+v, %v, want alive", observed, err)
	}
}

func TestEitherProjectPauseLeavesTheWorkingControllerActiveAfterItsTurn(t *testing.T) {
	t.Parallel()
	for _, by := range []store.PauseActor{
		pauseOperator,
		{Kind: store.PauseByController, Session: "ses-controller"},
	} {
		t.Run(string(by.Kind), func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t)
			sup, rt := r.supervisor()
			controller := claim.ControllerToken("legion")
			machine := launchedClaimAs(t, sup, "", "", claim.RoleController, "ses-controller", controller)
			if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: controller}); err != nil {
				t.Fatalf("the controller's turn starts: %v", err)
			}
			original := machine.Claim()
			if original.Locator == nil || original.State != supervise.StateWorking {
				t.Fatalf("the test did not start an active controller turn: %+v", original)
			}
			if _, err := r.st.PutClaim(r.ctx, original); err != nil {
				t.Fatalf("store the original controller: %v", err)
			}
			held, err := r.pauses.service.Pause(r.ctx, by, "the model provider is down")
			if err != nil {
				t.Fatal(err)
			}
			if id, open := r.pauses.service.Paused(); !open || id != held.ID {
				t.Fatalf("the project pause is %d, %t, want active pause %d", id, open, held.ID)
			}
			if got := r.count(`select count(*) from outbox where payload->>'op' = 'pause_stop'`); got != 0 {
				t.Fatalf("Pause wrote %d stop rows for a live controller, want none", got)
			}
			if now := machine.Claim(); now.State != supervise.StateWorking {
				t.Fatalf("Pause interrupted the controller's turn: %+v", now)
			}
			if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: controller}); err != nil {
				t.Fatalf("the controller's turn ends: %v", err)
			}
			if now := machine.Claim(); now.Locator == nil || now.Locator.Incarnation != original.Locator.Incarnation ||
				now.Generation != original.Generation || now.Session != original.Session || now.State == supervise.StateQueued {
				t.Fatalf("the controller's original process did not continue after its turn: before %+v, after %+v", original, now)
			}
			if observed, err := rt.Probe(r.ctx, *original.Locator); err != nil || observed.Kind != runtime.Alive {
				t.Fatalf("the controller's original process after its turn is %+v, %v, want alive", observed, err)
			}
		})
	}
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

func TestLegacyPauseStopsCancelWithoutChangingClaims(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleMerger}
	r := newPauseRig(t, roles...)
	held := r.pauseLegion()
	sup, rt := r.supervisor()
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

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if err := stopOf(held.ID, role); err != nil {
			t.Fatalf("the %s's stop: %v", role, err)
		}
		if got, want := r.stops(held.ID, role), store.PauseStopCancelled; len(got) != 1 || got[0] != (pauseStopRecord{end: want}) {
			t.Fatalf("the %s's stops = %+v, want one ended %s and owed no launch", role, got, want)
		}
	}
	if err := stopOf(held.ID, claim.RoleMerger); err != nil {
		t.Fatalf("the merger's stop: %v", err)
	}
	if got := r.stops(held.ID, claim.RoleMerger); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopCancelled}) {
		t.Fatalf("the merger's stops = %+v, want one cancelled and no launch owed", got)
	}
	m, _ := sup.Machine(mustClaimToken(t, pauseIssue, claim.RoleMerger))
	if c := m.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the merger after legacy stop replay is %s, want the original launch left in progress", c.State)
	}
	if stopped := len(rt.CallsOf("Stop")); stopped != 0 {
		t.Fatalf("legacy stop replay stopped %d processes, want none", stopped)
	}

	ended := r.resume()
	if err := stopOf(ended.ID, claim.RoleMerger); err != nil {
		t.Fatalf("the merger's stop once the pause ended: %v", err)
	}
	if got := r.stops(held.ID, claim.RoleMerger); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopCancelled}) {
		t.Fatalf("the merger's stops after the resume = %+v, want its one stop as it ended: a row of an ended pause asks nothing", got)
	}
}

func TestLegacyPauseStopDoesNotLoadAStoredClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		over bool
	}{
		{"a claim of an issue in the workflow", false},
		{"an over claim", true},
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
			if got := r.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0].end != store.PauseStopCancelled {
				t.Fatalf("the stored queued claim's stop = %+v, want cancelled", got)
			}
			if got := sup.count(); got != 0 {
				t.Fatalf("legacy stop replay created %d machines, want none", got)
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
	if evictedEnd != store.PauseStopCancelled || evictedWhy != "project pause holds new work while running roles continue" {
		t.Fatalf("over stop = %s %q, want the cancellation and its reason", evictedEnd, evictedWhy)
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
	if got := r.stopsOf(held.ID, checker); len(got) != 1 || got[0].end != store.PauseStopCancelled {
		t.Fatalf("the stop of %s = %+v, want the row's exact claim cancelled", checker, got)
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
	if got := strings.Count(logs.String(), `"msg":"outbox pause stop ended its stop row"`); got != 0 {
		t.Fatalf("legacy replay wrote %d more stop outcomes after Resume had already cancelled its row:\n%s", got, logs.String())
	}
}

func TestALegacyPauseStopLeavesTheOriginalLaunchInFlight(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	queued := r.claim(claim.RoleImplementer, supervise.StateQueued)
	if _, err := r.st.PutClaim(r.ctx, queued); err != nil {
		t.Fatalf("seed the implementer's claim: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, r.ctx, queued)
	if err != nil {
		t.Fatalf("create the implementer's machine: %v", err)
	}
	entered := make(chan context.Context, 1)
	finish := make(chan struct{})
	start := func(ctx context.Context) error {
		entered <- ctx
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-t.Context().Done():
			return t.Context().Err()
		}
	}
	rt.OnSpawn, rt.OnResume = start, start
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(r.ctx, supervise.RequestSpawn{Claim: queued.Token}) }()
	launch := testwait.Receive(t, "the original launch reaching the runtime", entered)
	before := machine.Published()

	held := r.pauseLegion()
	err = store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.OpenPauseStopTx(ctx, tx, held, pauseStopClaimOf(before), time.Now())
		return err
	})
	if err != nil {
		t.Fatalf("record the earlier daemon's stop: %v", err)
	}
	if rows := r.stops(held.ID, queued.Role); len(rows) != 1 || rows[0] != (pauseStopRecord{}) {
		t.Fatalf("the historical stop rows before delivery = %+v, want one pending stop", rows)
	}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	row := mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: queued.Role, Generation: before.Generation, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())
	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatalf("deliver the historical stop: %v", err)
	}
	if rows := r.stops(held.ID, queued.Role); len(rows) != 1 || rows[0] != (pauseStopRecord{end: store.PauseStopCancelled}) {
		t.Fatalf("the historical stop rows after delivery = %+v, want one cancelled stop with no launch owed", rows)
	}
	if err := launch.Err(); err != nil {
		t.Fatalf("the historical stop cancelled the original launch: %v", err)
	}
	r.resume()
	close(finish)
	if err := testwait.Receive(t, "the original launch finishing after Resume", launched); err != nil {
		t.Fatalf("the original launch failed: %v", err)
	}
	after := machine.Claim()
	if after.Generation != before.Generation || after.Locator == nil || len(rt.CallsOf("Stop")) != 0 ||
		len(rt.CallsOf("Spawn"))+len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("the historical stop changed the launch or process: before %+v, after %+v", before, after)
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
