package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
		if err := st.PutClaim(ctx, r.claim(role, supervise.StateIdle)); err != nil {
			t.Fatalf("seed the %s's claim: %v", role, err)
		}
	}
	log := slog.New(slog.NewJSONHandler(r.logs, nil))
	podRecords, err := st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	r.pauses = &projectPause{store: st, records: projectRecords{Store: records, project: "LEGION"}, pods: podRecords, project: "LEGION", token: "legion",
		backstop: time.Hour, now: time.Now, log: log, workflow: &workflowRuntime{}}
	if r.pauses.service, err = pause.New(pause.Options{Store: st, Records: records, Project: "LEGION", Config: config.Config{}, Log: log}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *pauseRig) claim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	c := supervise.Claim{Token: mustClaimToken(r.t, pauseIssue, role), Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: role, Generation: 1, ServingGeneration: 1, State: state, Session: "ses-" + string(role)}
	if state == supervise.StateSuspended {
		c.SuspendedBy = supervise.SuspendedByReleased
	}
	return c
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
	sup.deps.Paused = r.pauses.service.Paused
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

func (r *pauseRig) mustStop(c supervise.Claim, stop supervise.PauseStop) {
	r.t.Helper()
	if err := r.pauses.stopped(r.ctx, c, stop); err != nil {
		r.t.Fatalf("the stop transaction of %s for pause %d: %v", c.Token, stop.Pause, err)
	}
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

func (r *pauseRig) heldWakes(pause int64, role claim.Role) (all, open int) {
	r.t.Helper()
	all = r.count(`select count(*) from pod_resumes where issue = $1 and role = $2 and pause_id = $3`, pauseIssue, string(role), pause)
	open = r.count(`select count(*) from pod_resumes where issue = $1 and role = $2 and pause_id = $3
		and first_turn_at is null and closed_at is null`, pauseIssue, string(role), pause)
	return all, open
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

func (r *pauseRig) wantReleasedOnce(row, pause int64) {
	r.t.Helper()
	lines := r.releasedLines()
	if len(lines) != 1 || int64(lines[0]["row"].(float64)) != row || int64(lines[0]["pause"].(float64)) != pause {
		r.t.Fatalf("released held rows logged = %v, want start row %d once, by pause %d", lines, row, pause)
	}
}

func TestAPauseStopMadeAgainWritesItsRecordsOnce(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
	held := r.pauseLegion()
	if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() + interval '1 hour'
		where payload->>'op' = 'pause_stop' and payload->>'role' = 'implementer'`); err != nil {
		t.Fatal(err)
	}

	implementer := r.claim(claim.RoleImplementer, supervise.StateSuspended)
	r.mustStop(implementer, supervise.PauseStop{Pause: held.ID})
	if due := r.count(`select count(*) from outbox where payload->>'op' = 'pause_stop' and payload->>'role' = 'implementer'
		and next_at <= now()`); due != 1 {
		t.Fatalf("the implementer's pause_stop rows due = %d, want its waiting row made due by the stop", due)
	}
	if _, err := r.pool.Exec(r.ctx, `update pod_wake_backstops set fired = true where issue = $1`, pauseIssue); err != nil {
		t.Fatal(err)
	}
	r.mustStop(implementer, supervise.PauseStop{Pause: held.ID})

	tester := r.claim(claim.RoleTester, supervise.StateSuspended)
	owed := supervise.PauseStop{Pause: held.ID, LaunchOwed: true}
	r.mustStop(tester, owed)
	if _, err := r.st.EndPausePodHold(r.ctx, "LEGION", pauseIssue, store.PausePodHoldReady, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.mustStop(tester, owed)

	if got := r.stops(held.ID, claim.RoleImplementer); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped}) {
		t.Fatalf("the implementer's stops = %+v, want one stopped and owed no launch", got)
	}
	if got := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer'`, pauseIssue); got != 1 {
		t.Fatalf("the implementer's backstops = %d, want the one its first stop armed", got)
	}
	if got := r.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the tester's stops = %+v, want one stopped and owed its launch", got)
	}
	if all, open := r.heldWakes(held.ID, claim.RoleTester); all != 1 || open != 1 {
		t.Fatalf("the tester's held wakes = %d, %d open; want the one its first stop took, still open", all, open)
	}
	starts := r.starts(claim.RoleTester)
	if len(starts) != 1 || starts[0].wake != pods.WakePause || starts[0].pause != held.ID || starts[0].task != "" {
		t.Fatalf("the tester's starts = %+v, want one wake start of pause %d carrying no task", starts, held.ID)
	}
	if got := r.starts(claim.RoleImplementer); len(got) != 0 {
		t.Fatalf("the implementer's starts = %+v, want none: it was owed no launch", got)
	}
	if got := r.count(`select count(*) from project_pause_pod_holds where issue = $1`, pauseIssue); got != 1 {
		t.Fatalf("holds of %s's pod = %d, want the one the first stop opened", pauseIssue, got)
	}
	if _, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", pauseIssue); err != nil || found {
		t.Fatalf("a hold of %s's pod stands = %t, %v; want the ended one alone", pauseIssue, found, err)
	}
}

func TestAPauseStopOfANonWorkerClaimOfTheRoleArmsNoBackstop(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer)
	held := r.pauseLegion()
	numbered := secondAgentToken(t, pauseIssue, claim.RoleImplementer)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		open, err := records.OpenRuns(ctx, tx, []string{pauseIssue})
		if err != nil {
			return err
		}
		run, works := recordtest.RunOfRole(open, pauseIssue, claim.RoleImplementer)
		if !works {
			return errors.New("the implementer works no open run")
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		at, place := time.Now().UTC(), run.Ref.Place()
		_, err = records.StartRun(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: place.Kind, Position: place.Place}, record.RunStart{Claim: numbered, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: place.Task, Step: place.Place, Kind: place.Kind, Agent: string(numbered), Generation: 1, StartedAt: &at}
			}})
		return err
	}); err != nil {
		t.Fatalf("start the implementer's step on the numbered agent: %v", err)
	}
	r.mustStop(r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})
	if got := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer'`, pauseIssue); got != 0 {
		t.Fatalf("the own claim's stop armed %d implementer backstops, want none: the worker is the numbered agent", got)
	}
}

func TestAStopOwedToAClaimRunningAgainRecordsTheStopAlone(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
	if taken, err := r.st.TakePodWake(r.ctx, "legion", pauseIssue, mustClaimToken(t, pauseIssue, claim.RoleTester), claim.RoleTester,
		pods.WakeChecks, time.Now(), 0); err != nil || !taken {
		t.Fatalf("take the tester's wake = %t, %v", taken, err)
	}
	held := r.pauseLegion()

	r.mustStop(r.claim(claim.RoleImplementer, supervise.StateLaunching), supervise.PauseStop{Pause: held.ID})
	r.mustStop(r.claim(claim.RoleTester, supervise.StateLaunching), supervise.PauseStop{Pause: held.ID, LaunchOwed: true})

	if got := r.stops(held.ID, claim.RoleImplementer); len(got) != 1 || got[0].end != store.PauseStopStopped {
		t.Fatalf("the implementer's stops = %+v, want its stop recorded", got)
	}
	if got := r.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the tester's stops = %+v, want its stop recorded with the launch it was owed", got)
	}
	if got := r.count(`select count(*) from claims where issue = $1 and state = 'launching'`, pauseIssue); got != 2 {
		t.Fatalf("claims written launching = %d, want both claims written as they are", got)
	}
	if all, _ := r.heldWakes(held.ID, claim.RoleTester); all != 0 {
		t.Fatalf("the tester's held wakes = %d, want none: its launch runs", all)
	}
	if got := r.count(`select count(*) from pod_resumes where issue = $1 and role = 'tester' and first_turn_at is null and closed_at is null`, pauseIssue); got != 1 {
		t.Fatalf("the tester's open resumes = %d, want its wake's resume left open", got)
	}
	if got := len(r.starts(claim.RoleTester)) + len(r.starts(claim.RoleImplementer)); got != 0 {
		t.Fatalf("start rows = %d, want none", got)
	}
	if got := r.count(`select count(*) from pod_wake_backstops where issue = $1`, pauseIssue); got != 0 {
		t.Fatalf("backstops = %d, want none: the open phase's worker runs", got)
	}
	if got := r.count(`select count(*) from project_pause_pod_holds where issue = $1`, pauseIssue); got != 0 {
		t.Fatalf("holds of %s's pod = %d, want none: its roles run", pauseIssue, got)
	}
}

func TestAStopHoldsThePodWhileItsPauseStandsAndAfterTheResumeOnlyWithNoRoleLive(t *testing.T) {
	t.Parallel()
	t.Run("while the pause stands", func(t *testing.T) {
		r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
		held := r.pauseLegion()
		r.mustStop(r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})
		if hold, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", pauseIssue); err != nil || !found || hold.Pause != held.ID {
			t.Fatalf("%s's hold = %+v, %t, %v; want the implementer's stop to hold the pod for pause %d with the tester live",
				pauseIssue, hold, found, err, held.ID)
		}
	})
	t.Run("after the resume", func(t *testing.T) {
		r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
		held := r.pauseLegion()
		r.resume()
		r.mustStop(r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})
		if hold, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", pauseIssue); err != nil || found {
			t.Fatalf("%s's hold = %+v, %t, %v; want none: the stop ended after the resume, with the tester live", pauseIssue, hold, found, err)
		}
		r.mustStop(r.claim(claim.RoleTester, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})
		if hold, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", pauseIssue); err != nil || !found || hold.Pause != held.ID {
			t.Fatalf("%s's hold = %+v, %t, %v; want the tester's stop, the pod's last live role's, to hold it", pauseIssue, hold, found, err)
		}
	})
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
	sup.deps.PauseStopped = r.pauses.stopped
	r.pauses.supervisor = sup
	const other = "INFRA-5"
	foreign := launchedClaim(t, sup, other, other, claim.RoleImplementer)
	machine, _ := sup.Machine(foreign)
	held := r.pauseLegion()
	live := machine.Claim()
	if err := r.st.PutClaim(r.ctx, live); err != nil {
		t.Fatalf("store the live claim of %s: %v", other, err)
	}
	if !pausable(live) {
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
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByReleased {
		t.Fatalf("%s is %s by %s after its stop row ran, want it stopped for the pause", foreign, c.State, c.SuspendedBy)
	}
	if got := len(rt.CallsOf("Suspend")); got != 1 {
		t.Fatalf("the runtime was asked to stop %d processes, want the one of %s", got, foreign)
	}
	var project, end string
	if err := r.pool.QueryRow(r.ctx, `select project, coalesce(ended_as, '') from project_pause_stops where pause_id = $1 and claim = $2`,
		held.ID, string(foreign)).Scan(&project, &end); err != nil || project != "LEGION" || end != string(store.PauseStopStopped) {
		t.Fatalf("the stop of %s = project %q ended %q, %v; want LEGION's stop ended stopped", foreign, project, end, err)
	}
	if hold, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", other); err != nil || !found || hold.Pause != held.ID {
		t.Fatalf("the hold of %s's pod = %+v, %t, %v; want pause %d's", other, hold, found, err, held.ID)
	}
}

func pauseLockWaiters(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var waiting int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks
		where locktype = 'advisory' and not granted and objsubid = 2
		and database = (select oid from pg_database where datname = current_database())
		and classid = hashtext('legion.pause.issue')::oid and objid = hashtext($1)::oid`, issue).Scan(&waiting); err != nil {
		t.Fatalf("read pg_locks: %v", err)
	}
	return waiting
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

func underWay[T any](t *testing.T, ctx context.Context, what string, op func(context.Context) T) <-chan T {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan T, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done <- op(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, what+" to return once the case's end cancelled it", ended)
	})
	return done
}

func TestTheLaterOfTwoOverlappingStopsHoldsThePodTheEarlierLeftIt(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
	held := r.pauseLegion()
	r.resume()

	first, err := r.st.Pool().BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(r.ctx) }()
	if _, err := r.pauses.stopTx(r.ctx, first, r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID}, time.Now()); err != nil {
		t.Fatalf("the implementer's stop: %v", err)
	}
	done := underWay(t, r.ctx, "the tester's stop", func(ctx context.Context) error {
		return r.pauses.stopped(ctx, r.claim(claim.RoleTester, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID, LaunchOwed: true})
	})
	testwait.Eventually(t, "the tester's stop to wait on LEGION-208's pause lock", func() bool {
		return pauseLockWaiters(t, r.pool, pauseIssue) > 0
	})
	select {
	case err := <-done:
		t.Fatalf("the tester's stop finished (%v) while the implementer's held the issue's lock", err)
	default:
	}
	if err := first.Commit(r.ctx); err != nil {
		t.Fatalf("commit the implementer's stop: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the tester's stop: %v", err)
		}
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the tester's stop never finished after the implementer's committed")
	}

	hold, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", pauseIssue)
	if err != nil || !found || hold.Pause != held.ID {
		t.Fatalf("%s's hold = %+v, %t, %v; want the tester's stop to hold the pod for pause %d", pauseIssue, hold, found, err, held.ID)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if got := r.stops(held.ID, role); len(got) != 1 || got[0].end != store.PauseStopStopped {
			t.Fatalf("the %s's stops = %+v, want the cancelled stop recorded stopped", role, got)
		}
	}
	starts := r.starts(claim.RoleTester)
	if len(starts) != 1 {
		t.Fatalf("the tester's starts = %+v, want the one its owed launch queued", starts)
	}
	r.wantReleasedOnce(starts[0].id, held.ID)
}

func TestAResumeWaitsForAStopTransactionUnderWay(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
	held := r.pauseLegion()

	first, err := r.st.Pool().BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(r.ctx) }()
	if _, err := r.pauses.stopTx(r.ctx, first, r.claim(claim.RoleImplementer, supervise.StateSuspended),
		supervise.PauseStop{Pause: held.ID, LaunchOwed: true}, time.Now()); err != nil {
		t.Fatalf("the implementer's stop: %v", err)
	}
	type resumed struct {
		ended store.Pause
		held  []record.PauseHeldRow
		err   error
	}
	done := underWay(t, r.ctx, "the resume", func(ctx context.Context) resumed {
		ended, rows, err := r.pauses.service.Resume(ctx, pauseOperator)
		return resumed{ended, rows, err}
	})
	testwait.Eventually(t, "the resume to wait on the pause's row", func() bool { return waitingOnARowLock(t, r.pool) })
	select {
	case got := <-done:
		t.Fatalf("the resume finished (%v) while the implementer's stop held the pause's row", got.err)
	default:
	}
	if err := first.Commit(r.ctx); err != nil {
		t.Fatalf("commit the implementer's stop: %v", err)
	}
	var got resumed
	select {
	case got = <-done:
	case <-time.After(testwait.Remaining(t)):
		t.Fatal("the resume never finished after the stop committed")
	}
	if got.err != nil {
		t.Fatalf("resume: %v", got.err)
	}

	if stops := r.stops(held.ID, claim.RoleImplementer); len(stops) != 1 || stops[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the implementer's stops = %+v, want its stop recorded before the resume", stops)
	}
	if stops := r.stops(held.ID, claim.RoleTester); len(stops) != 1 || stops[0].end != store.PauseStopCancelled {
		t.Fatalf("the tester's stops = %+v, want the one the resume cancelled", stops)
	}
	starts := r.starts(claim.RoleImplementer)
	if len(starts) != 1 || len(got.held) != 1 || got.held[0].ID != starts[0].id {
		t.Fatalf("the implementer's starts = %+v and the resume read %+v as held, want its owed start among them", starts, got.held)
	}
	r.wantReleasedOnce(starts[0].id, held.ID)
	var clock time.Time
	if err := r.pool.QueryRow(r.ctx, `select clock_at from pod_resumes where issue = $1 and role = 'implementer' and pause_id = $2`,
		pauseIssue, held.ID).Scan(&clock); err != nil {
		t.Fatal(err)
	}
	if !clock.Equal(got.ended.EndedAt) {
		t.Fatalf("the held wake's stuck clock = %s, want the resume's moment %s", clock, got.ended.EndedAt)
	}
}

func TestALateStopOfAPauseIsHeldByTheNextPauseAndLoggedByItsResume(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer)
	earlier := r.pauseLegion()
	r.resume()
	later := r.pauseLegion()

	r.mustStop(r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: earlier.ID, LaunchOwed: true})
	if got := r.stops(earlier.ID, claim.RoleImplementer); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the earlier pause's stops = %+v, want its cancelled stop recorded stopped with the launch owed", got)
	}
	if hold, found, err := r.st.PausePodHoldOf(r.ctx, "LEGION", pauseIssue); err != nil || !found || hold.Pause != earlier.ID {
		t.Fatalf("%s's hold = %+v, %t, %v; want the earlier pause's", pauseIssue, hold, found, err)
	}
	if _, open := r.heldWakes(earlier.ID, claim.RoleImplementer); open != 1 {
		t.Fatalf("the earlier pause's open held wakes = %d, want its owed launch's", open)
	}
	starts := r.starts(claim.RoleImplementer)
	if len(starts) != 1 || starts[0].pause != earlier.ID {
		t.Fatalf("the implementer's starts = %+v, want the earlier pause's owed start", starts)
	}
	if lines := r.releasedLines(); len(lines) != 0 {
		t.Fatalf("released held rows logged = %v, want none while the later pause holds the start", lines)
	}
	var heldRows []record.PauseHeldRow
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		heldRows, err = record.NewStore().PauseHeldRows(r.ctx, tx, "LEGION", time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(heldRows) != 1 || heldRows[0].ID != starts[0].id {
		t.Fatalf("rows the later pause holds = %+v, want the earlier pause's start", heldRows)
	}

	sup, _ := r.supervisor()
	releasedClaim(t, sup, claim.RoleImplementer)
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleImplementer, Generation: 1, Pause: later.ID, Reason: "project LEGION is paused"}, time.Now())); err != nil {
		t.Fatalf("run the later pause's stop of the implementer: %v", err)
	}
	if got := r.stops(later.ID, claim.RoleImplementer); len(got) != 1 || got[0].end != store.PauseStopTakenOver {
		t.Fatalf("the later pause's stops = %+v, want its stop ended: the earlier pause's late stop stopped the role", got)
	}

	r.resume()
	r.wantReleasedOnce(starts[0].id, later.ID)
}

func TestAStopThatCommitsAfterItsPauseEndedOwesTheRoleALaunch(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleArchitect)
	held := r.pauseLegion()
	r.resume()

	r.mustStop(r.claim(claim.RoleArchitect, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})

	if got := r.stops(held.ID, claim.RoleArchitect); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the architect's stops = %+v, want its cancelled stop recorded stopped and owing a launch", got)
	}
	starts := r.starts(claim.RoleArchitect)
	if len(starts) != 1 || starts[0].wake != pods.WakePause || starts[0].pause != held.ID {
		t.Fatalf("the architect's starts = %+v, want one wake start of pause %d for the launch it is owed", starts, held.ID)
	}
	if all, open := r.heldWakes(held.ID, claim.RoleArchitect); all != 1 || open != 1 {
		t.Fatalf("the architect's held wakes = %d, %d open; want the one its stop took, open", all, open)
	}
	r.wantReleasedOnce(starts[0].id, held.ID)
}

func TestAStopOfAnOperatorsSpawnAfterItsPauseEndedResumesItByRule(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	r.pauses.supervisor = sup
	const spawned = "LEGION-77"
	stopped := supervise.Claim{Token: mustClaimToken(t, spawned, claim.RoleArchitect), Project: "legion", Tree: spawned, Issue: spawned,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByReleased, Session: "ses-operator", SessionFile: t.TempDir() + "/session.jsonl"}
	machine, _, err := createPinnedForTest(r.t, sup, r.ctx, stopped, "")
	if err != nil {
		t.Fatalf("create the operator's spawn: %v", err)
	}
	held := r.pauseLegion()
	r.resume()

	r.mustStop(stopped, supervise.PauseStop{Pause: held.ID})

	if !testwait.Holds(testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll, func() bool {
		return len(resumesOf(rt, stopped.Token)) == 1
	}) {
		c := machine.Claim()
		t.Fatalf("the operator's spawn is %s by %s after its stop committed once its pause had ended, resumed %d times; want it resumed by rule once",
			c.State, c.SuspendedBy, len(resumesOf(rt, stopped.Token)))
	}
	if got := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed`,
		held.ID, string(stopped.Token)); got != 1 {
		t.Fatalf("the spawn's stops recorded stopped owing a launch = %d, want 1", got)
	}
	if got := r.count(`select count(*) from outbox where issue = $1`, spawned); got != 0 {
		t.Fatalf("outbox rows of %s = %d, want none: no start row can carry the launch of an issue with no record", spawned, got)
	}
}

func TestAPauseStopEndsItsStopRowByWhatTheClaimAnswers(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger}
	r := newPauseRig(t, roles...)
	held := r.pauseLegion()
	sup, _ := r.supervisor()
	for role, state := range map[claim.Role]supervise.ClaimState{claim.RoleImplementer: supervise.StateQueued,
		claim.RoleReviewer: supervise.StateSuspended, claim.RoleMerger: supervise.StateLaunchUncertain} {
		c := r.claim(role, state)
		if state == supervise.StateSuspended {
			c.SuspendedBy = supervise.SuspendedByDaemon
		}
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

	for role, want := range map[claim.Role]store.PauseStopEnd{claim.RoleImplementer: store.PauseStopStopped, claim.RoleTester: store.PauseStopFailed,
		claim.RoleReviewer: store.PauseStopTakenOver} {
		if err := stopOf(held.ID, role); err != nil {
			t.Fatalf("the %s's stop: %v", role, err)
		}
		if got := r.stops(held.ID, role); len(got) != 1 || got[0] != (pauseStopRecord{end: want}) {
			t.Fatalf("the %s's stops = %+v, want one ended %s and owed no launch", role, got, want)
		}
	}
	err := stopOf(held.ID, claim.RoleMerger)
	if at, ok := wait.UntilAt(err); !errors.Is(err, wait.ErrWaiting) || !ok || !at.Equal(now.UTC().Add(pauseStopWait)) {
		t.Fatalf("the merger's stop = %v, want a wait until %s", err, now.UTC().Add(pauseStopWait))
	}
	if got := r.stops(held.ID, claim.RoleMerger); len(got) != 1 || got[0].end != "" {
		t.Fatalf("the merger's stops = %+v, want its stop still open", got)
	}

	ended := r.resume()
	if err := stopOf(ended.ID, claim.RoleMerger); err != nil {
		t.Fatalf("the merger's stop once the pause ended: %v", err)
	}
	if got := r.stops(held.ID, claim.RoleMerger); len(got) != 1 || got[0].end != store.PauseStopCancelled {
		t.Fatalf("the merger's stops after the resume = %+v, want the resume's cancel alone", got)
	}
	m, _ := sup.Machine(mustClaimToken(t, pauseIssue, claim.RoleMerger))
	if state := m.Claim().State; state != supervise.StateLaunchUncertain {
		t.Fatalf("the merger is %s after its ended pause's stop, want it untouched", state)
	}
}

func TestAPauseStopReadsAnEvictedRetiredClaim(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleTester)
	held := r.pauseLegion()
	retired := r.claim(claim.RoleTester, supervise.StateRetired)
	if err := r.st.PutClaim(r.ctx, retired); err != nil {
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
	if got := r.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0].end != store.PauseStopFailed {
		t.Fatalf("the retired claim's stop = %+v, want failed", got)
	}
	if !strings.Contains(r.logs.String(), "the claim has failed or retired") {
		t.Fatalf("the stop did not recognize the retired claim: %s", r.logs.String())
	}
	if got := sup.count(); got != 0 {
		t.Errorf("the retired claim left %d machines in memory", got)
	}
}

func pauseStopRetiredOutcome(t *testing.T, keep bool) (store.PauseStopEnd, string) {
	t.Helper()
	r := newPauseRig(t, claim.RoleTester)
	held := r.pauseLegion()
	retired := r.claim(claim.RoleTester, supervise.StateRetired)
	if err := r.st.PutClaim(r.ctx, retired); err != nil {
		t.Fatal(err)
	}
	sup, _ := r.supervisor()
	onTheClaimsStore(sup, r.st, keep)
	loadRetiredMachine(t, sup, retired.Token)
	requireRetiredMachines(t, sup, keep)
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
	why, _ := lines[0]["why"].(string)
	return stops[0].end, why
}

func TestPauseStopMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	retainedEnd, retainedWhy := pauseStopRetiredOutcome(t, true)
	evictedEnd, evictedWhy := pauseStopRetiredOutcome(t, false)
	if retainedEnd != evictedEnd || retainedWhy != evictedWhy {
		t.Fatalf("retained: %s %q; evicted: %s %q", retainedEnd, retainedWhy, evictedEnd, evictedWhy)
	}
	if evictedEnd != store.PauseStopFailed || evictedWhy != "the claim has failed or retired" {
		t.Fatalf("retired stop = %s %q, want failed and the retired reason", evictedEnd, evictedWhy)
	}
}

func TestAPauseStopEndsTheStopOfTheClaimItsRowNames(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleTester)
	const checker claim.Token = "legion-legion-legion-208-checker"
	keyed := r.claim(claim.RoleTester, supervise.StateIdle)
	keyed.Token, keyed.Session = checker, "ses-checker"
	if err := r.st.PutClaim(r.ctx, keyed); err != nil {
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
	sup.deps.PauseStopped = r.pauses.stopped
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
		t.Fatalf("the architect is %s by %s after the stop the resume overtook, want it still ready", c.State, c.SuspendedBy)
	}
	if got := len(rt.CallsOf("Suspend")); got != 0 {
		t.Fatalf("the runtime was asked to stop %d processes, want none", got)
	}
	if got := r.stops(held.ID, claim.RoleArchitect); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopCancelled}) {
		t.Fatalf("the architect's stops = %+v, want the one the resume cancelled, and none recorded stopped", got)
	}
	if got := strings.Count(logs.String(), `"msg":"outbox pause stop finished without acting: its pause has ended"`); got != 1 {
		t.Fatalf("the row's lines that it finished without acting = %d, want 1; log:\n%s", got, logs.String())
	}
}

func TestANoticeThatMeetsThePausesHeldWakeAtTheResumeWarnsOfNoStuckResume(t *testing.T) {
	t.Parallel()
	const stuck = `"msg":"wake: a released pod's resume stands open with no process behind it; this wake resumes it"`
	const heldWake = `"msg":"wake: a released role's open resume is its pause's held wake; this wake resumes the role through the wake pacing"`
	r := newPauseRig(t, claim.RoleArchitect)
	sup, rt := r.supervisor()
	machine := releasedClaim(t, sup, claim.RoleArchitect)
	architect := machine.Claim().Token
	held := r.pauseLegion()
	r.mustStop(r.claim(claim.RoleArchitect, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID, LaunchOwed: true})
	if _, open := r.heldWakes(held.ID, claim.RoleArchitect); open != 1 {
		t.Fatalf("the architect's open held wakes = %d, want the one its stop took for the launch it is owed", open)
	}
	if starts := r.starts(claim.RoleArchitect); len(starts) != 1 || starts[0].pause != held.ID {
		t.Fatalf("the architect's starts = %+v, want the held wake's start of pause %d", starts, held.ID)
	}
	ended := r.resume()
	if err := machine.Handle(r.ctx, supervise.ResumePause{Claim: architect, Pause: ended.ID}); err != nil {
		t.Fatalf("the resume's event: %v", err)
	}
	if got := machine.Claim(); !got.Released() {
		t.Fatalf("the architect is %s by %s after the resume's event, want it still released: its launch is the held wake's",
			got.State, got.SuspendedBy)
	}
	logs := &testlog.Buffer{}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", notices: &outboxPublisher{}, log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	notice := leasedOutboxRow(t, r.pool, runner.records, mustOutboxRow(t, pauseIssue,
		record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))
	if err := runner.execute(r.ctx, notice); !errors.Is(err, errNoticeWaits) {
		t.Fatalf("the notice that met the held wake = %v, want it waiting for the architect it woke", err)
	}

	if lines := loggedLines(t, logs.String(), stuck); len(lines) != 0 {
		t.Fatalf("the wake that met the pause's held wake logged %v, want no Warn of a resume no process came behind", lines)
	}
	lines := loggedLines(t, logs.String(), heldWake)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || int64(lines[0]["pause"].(float64)) != held.ID {
		t.Fatalf("the held wake's lines = %v, want one at INFO naming pause %d; log:\n%s", lines, held.ID, logs.String())
	}
	if got := machine.Claim(); got.Released() {
		t.Fatalf("the architect is %s by %s after the notice's wake, want it resumed", got.State, got.SuspendedBy)
	}
	if err := runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the held wake's start: %v", err)
	}
	if starts := r.starts(claim.RoleArchitect); len(starts) != 0 {
		t.Fatalf("the architect's starts left = %+v, want the held wake's start run", starts)
	}
	if got := len(resumesOf(rt, architect)); got != 1 {
		t.Fatalf("the architect was resumed %d times, want once: the notice's wake and the held wake's start are one launch", got)
	}
}

func TestAWakeStartOfARoleTheDaemonTookOverFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _ := hookRunner(t, &outboxPublisher{})
	parked := releasedClaim(t, sup, claim.RoleImplementer)
	if err := parked.Handle(ctx, supervise.RequestSuspend{Claim: parked.Claim().Token, By: supervise.SuspendedByDaemon,
		Reason: "the tree was parked"}); err != nil {
		t.Fatalf("park the implementer: %v", err)
	}
	released := releasedClaim(t, sup, claim.RoleTester)
	issue := record.Issue{Key: pauseIssue, Tree: pauseIssue, Generation: 1}
	wake := func(role claim.Role) record.OutboxRow {
		return mustOutboxRow(t, pauseIssue, workflow.PauseWakeRow(issue, role, 7), time.Now())
	}

	if err := runner.execute(ctx, wake(claim.RoleImplementer)); err != nil {
		t.Fatalf("the implementer's wake start: %v", err)
	}
	if got := parked.Claim(); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByDaemon {
		t.Fatalf("the parked implementer is %s by %s after its wake start, want it left suspended by the daemon", got.State, got.SuspendedBy)
	}
	if err := runner.execute(ctx, wake(claim.RoleTester)); err != nil {
		t.Fatalf("the tester's wake start: %v", err)
	}
	if got := released.Claim(); got.State == supervise.StateSuspended {
		t.Fatalf("the released tester is %s by %s after its wake start, want it resumed", got.State, got.SuspendedBy)
	}
}

func TestAPauseStopCarriesOnlyAStandingSignOffMarkOnTheLaunchItOwes(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name   string
		role   claim.Role
		mark   func(c *supervise.Claim)
		marked bool
	}{
		{"a merger whose mark stands", claim.RoleMerger, func(c *supervise.Claim) {
			c.LastStartRow, c.SignOffMarkRow, c.SignOffMarkAt = 41, 41, at
		}, true},
		{"a merger whose mark ended", claim.RoleMerger, func(c *supervise.Claim) {
			c.LastStartRow, c.SignOffMarkRow = 41, 41
		}, false},
		{"a merger a later start row ran against", claim.RoleMerger, func(c *supervise.Claim) {
			c.LastStartRow, c.SignOffMarkRow, c.SignOffMarkAt = 42, 41, at
		}, false},
		{"a merger ready since its mark", claim.RoleMerger, func(c *supervise.Claim) {
			c.LastStartRow, c.SignOffMarkRow, c.SignOffMarkAt, c.LastReady = 41, 41, at, at.Add(time.Second)
		}, false},
		{"a tester", claim.RoleTester, func(c *supervise.Claim) {
			c.LastStartRow, c.SignOffMarkRow, c.SignOffMarkAt = 41, 41, at
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t, tc.role)
			held := r.pauseLegion()
			c := r.claim(tc.role, supervise.StateSuspended)
			tc.mark(&c)
			r.mustStop(c, supervise.PauseStop{Pause: held.ID, LaunchOwed: true})
			starts := r.starts(tc.role)
			if len(starts) != 1 || starts[0].wake != pods.WakePause || starts[0].pause != held.ID {
				t.Fatalf("the %s's starts = %+v, want the one wake start of pause %d for the launch it is owed", tc.role, starts, held.ID)
			}
			marked := r.count(`select count(*) from outbox where id = $1 and coalesce((payload->>'afterSignOff')::boolean, false)`, starts[0].id) == 1
			if marked != tc.marked {
				t.Fatalf("the pause's start of the %s carries the sign-off's mark %t, want %t", tc.role, marked, tc.marked)
			}
		})
	}
}

func TestASuspendRowDropsOnlyTheBackstopOfTheRoleItStops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, pool := hookRunner(t, &outboxPublisher{})
	releasedClaim(t, sup, claim.RoleImplementer)
	releasedClaim(t, sup, claim.RoleArchitect)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		if _, err := pool.Exec(ctx, `insert into pod_wake_backstops (project, issue, claim, role, due_at)
			values ('legion', $1, $2, $3, now() + interval '1 hour')`, pauseIssue, string(mustClaimToken(t, pauseIssue, role)), string(role)); err != nil {
			t.Fatalf("arm the %s's backstop: %v", role, err)
		}
	}
	armed := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select role from pod_wake_backstops where issue = $1 and not fired order by role`, pauseIssue)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var roles []string
		for rows.Next() {
			var role string
			if err := rows.Scan(&role); err != nil {
				t.Fatal(err)
			}
			roles = append(roles, role)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return roles
	}

	if err := runner.execute(ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "suspend", Tree: pauseIssue,
		Role: claim.RoleArchitect, Generation: 1, Reason: "the tree was parked"}, time.Now())); err != nil {
		t.Fatalf("the architect's suspend: %v", err)
	}
	if got := armed(); len(got) != 1 || got[0] != string(claim.RoleImplementer) {
		t.Fatalf("backstops armed after the architect's suspend = %v, want the implementer's alone", got)
	}
	if err := runner.execute(ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "issue_close", Tree: pauseIssue,
		Role: claim.RoleImplementer, Generation: 1}, time.Now())); err != nil {
		t.Fatalf("the implementer's issue close: %v", err)
	}
	if got := armed(); len(got) != 0 {
		t.Fatalf("backstops armed after the issue's close = %v, want none", got)
	}
}

func TestIdleOfAClaimThatOwesNothingArmsNoBackstopWhenAPauseStopsIt(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name     string
		released bool
		stop     func(r *pauseRig, held store.Pause, worker supervise.Claim)
	}{
		{name: "the stop transaction", stop: func(r *pauseRig, held store.Pause, worker supervise.Claim) {
			r.mustStop(worker, supervise.PauseStop{Pause: held.ID})
		}},
		{name: "a cancel of its release while paused", released: true, stop: func(r *pauseRig, _ store.Pause, _ supervise.Claim) {
			r.cancelRelease()
		}},
		{name: "a decline of its release while paused", released: true, stop: func(r *pauseRig, _ store.Pause, worker supervise.Claim) {
			r.declineRelease(worker.Role)
		}},
	} {
		for _, c := range []struct {
			name                   string
			served, rowEntry, task int64
			completed              bool
			noEntryTask            bool
			news                   *supervise.Delivery
			role                   claim.Role
			at                     phase.Phase
			ask                    *record.MergeForward
			backstop               bool
			why                    string
		}{
			{name: "its role's completion is recorded", served: 1, rowEntry: 1, completed: true,
				why: "its completion stands, so it owes nothing a wake could bring back"},
			{name: "it is behind its entry and holds no task of it", served: 1, rowEntry: 2,
				why: "it owes nothing a wake could bring back, and the daemon sends it its entry's task itself"},
			{name: "the second control: it took entry 1 and holds the task of entry 2, whose send failed before any turn",
				served: 1, rowEntry: 2, task: 2, backstop: true,
				why: "its delivery waits for it to come back, and the backstop is the one wake that brings its pod back"},
			{name: "the third control: it took entry 1, its row stands on entry 3, and it holds the task of entry 2, which a relaunch kept",
				served: 1, rowEntry: 3, task: 2, backstop: true,
				why: "admission's owed-entry repair passes over a claim that holds a task it still works, so the backstop is the one wake that brings its pod back"},
			{name: "the fourth control: it took entry 1, its row stands on entry 3, and it holds a task of no entry of the issue's run and phase, a ready worker's resume task",
				served: 1, rowEntry: 3, noEntryTask: true, backstop: true,
				why: "admission's owed-entry repair passes over a claim that holds a task it still works, of whatever entry, so the backstop is the one wake that brings its pod back"},
			{name: "it holds the task of an earlier entry and its completion of its row's entry is recorded",
				served: 1, rowEntry: 3, task: 2, completed: true,
				why: "its completion of its row's entry stands, so it owes nothing a wake could bring back"},
			{name: "the fifth control: its completion of its row's entry is recorded and it holds an unconfirmed task of news alone of the issue's run and phase, whose send failed before any turn",
				served: 1, rowEntry: 1, completed: true, news: newsTask(phase.Implementing, 1, false), backstop: true,
				why: "nothing sends that news again, so the backstop is the one wake that delivers it"},
			{name: "its completion of its row's entry is recorded and it holds a task of news alone that a turn confirmed",
				served: 1, rowEntry: 1, completed: true, news: newsTask(phase.Implementing, 1, true),
				why: "a turn took that news, so nothing waits for it to come back"},
			{name: "its completion of its row's entry is recorded and it holds an unconfirmed task of news alone of another run",
				served: 1, rowEntry: 1, completed: true, news: newsTask(phase.Implementing, 2, false),
				why: "a task of news alone of another run gets none"},
			{name: "its completion of its row's entry is recorded and it holds an unconfirmed task of news alone of another phase",
				served: 1, rowEntry: 1, completed: true, news: newsTask(phase.Testing, 1, false),
				why: "a task of news alone of another phase gets none"},
			{name: "the control: its role owes its phase", served: 1, rowEntry: 1, backstop: true, why: "it owes its phase"},
			{name: "the seventh control: the merger the daemon asked to merge forward in merging, its merge not landed",
				role: claim.RoleMerger, at: phase.Merging, served: 1, rowEntry: 1, ask: mergeForwardAskOf(claim.RoleMerger, phase.Merging),
				backstop: true, why: "the merge forward is its own open work, so it owes the merge"},
			{name: "a merger held in merging by the implementer's ask made in reviewing, which has not landed",
				role: claim.RoleMerger, at: phase.Merging, served: 1, rowEntry: 1, ask: mergeForwardAskOf(claim.RoleImplementer, phase.Reviewing),
				why: "the ask holds it to wait for the landed message, which wakes its pod"},
		} {
			t.Run(writer.name+"/"+c.name, func(t *testing.T) {
				role, at := claim.RoleImplementer, phase.Implementing
				if c.role != "" {
					role, at = c.role, c.at
				}
				r := newPauseRig(t, role)
				r.standAt(at)
				worker := r.claim(role, supervise.StateSuspended)
				worker.ServedEntry = c.served
				switch {
				case c.task != 0:
					worker.GivenEntry, worker.Pending = c.task, undeliveredTask(at, c.task)
				case c.noEntryTask:
					worker.Pending = undeliveredTask(at, 0)
				case c.news != nil:
					task := *c.news
					worker.Pending = &task
				}
				r.putPhaseRow(role, c.rowEntry, c.completed)
				if c.ask != nil {
					r.putPullRequest(record.PullRequestOpen, c.ask)
				}
				if writer.released {
					r.markReleased(worker)
				}
				held := r.pauseLegion()
				writer.stop(r, held, worker)

				if got := r.stops(held.ID, role); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped}) {
					t.Fatalf("the %s's stops = %+v, want one stopped and owed no launch", role, got)
				}
				armed := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`, pauseIssue, string(role))
				want := 0
				if c.backstop {
					want = 1
				}
				if armed != want {
					t.Errorf("the pause's stop of %s's %s armed %d open backstops, want %d: %s", pauseIssue, role, armed, want, c.why)
				}
			})
		}
	}
}

func (r *pauseRig) putPhaseRow(role claim.Role, entry int64, completed bool) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, _, err := roleRowNowTx(r.ctx, tx, r.pauses.records, pauseIssue, role)
		if err != nil {
			return err
		}
		row.Issue, row.Role, row.Claim = pauseIssue, role, mustClaimToken(r.t, pauseIssue, role)
		if role == claim.RoleArchitect {
			row.Entry = entry
		}
		if completed {
			row.HandoffRecord, row.HandoffVersion = "implementer-completion", 1
		}
		if err := r.pauses.records.PutPhase(r.ctx, tx, row); err != nil {
			return err
		}
		if role != claim.RoleArchitect && entry > 0 {
			_, err = recordtest.SeedEntry(r.ctx, tx, r.pauses.records, pauseIssue, role, record.RunEntry{Entry: entry}, time.Time{})
		}
		return err
	}); err != nil {
		r.t.Fatalf("write the phases row of %s's %s: %v", pauseIssue, role, err)
	}
}

func (r *pauseRig) markReleased(c supervise.Claim) {
	r.t.Helper()
	r.putClaim(c)
	if _, err := r.pool.Exec(r.ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, 1, 18, 20, 22, 0, $2, $3, now())`, pauseIssue, string(c.Role), []string{string(c.Token)}); err != nil {
		r.t.Fatalf("mark the release of %s: %v", pauseIssue, err)
	}
}

func (r *pauseRig) putClaim(c supervise.Claim) {
	r.t.Helper()
	var err error
	if c.Pending != nil {
		err = r.st.PutClaimAndDelivery(r.ctx, c, *c.Pending)
	} else {
		err = r.st.PutClaim(r.ctx, c)
	}
	if err != nil {
		r.t.Fatalf("write the %s's claim: %v", c.Role, err)
	}
}

func undeliveredTask(at phase.Phase, entry int64) *supervise.Delivery {
	queued := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	return &supervise.Delivery{ID: "outbox:42", Task: "the phase's next step", Generation: 1, Entry: entry, Phase: at,
		QueuedAt: queued, Prompted: true, SendFailures: 1, LastSendFailureAt: queued.Add(time.Minute),
		LastSendError: "the connection to the agent closed before the prompt was read"}
}

func newsTask(at phase.Phase, generation uint64, confirmed bool) *supervise.Delivery {
	d := undeliveredTask(at, 0)
	d.Task, d.Generation, d.NewsOnly = "The approved design of LEGION-208 changed.", generation, true
	if confirmed {
		d.DeliveredAt = d.LastSendFailureAt.Add(time.Minute)
		d.ConfirmedAt = d.DeliveredAt
	}
	return d
}

func (r *pauseRig) cancelRelease() {
	r.t.Helper()
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion", backstop: r.pauses.backstop,
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	hold, why := releaseHold(store.ReleaseCausePaused)
	if err := runner.cancelRelease(r.ctx, pauseIssue, pauseIssue, hold, why); err != nil {
		r.t.Fatalf("cancel the release of %s while LEGION is paused: %v", pauseIssue, err)
	}
}

func (r *pauseRig) declineRelease(role claim.Role) {
	r.t.Helper()
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, supervisor: &supervisor{}, project: "legion",
		backstop: r.pauses.backstop, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	check := record.IssueWorkspaceCheck{Tree: pauseIssue, Role: role}
	if err := runner.declineRelease(r.ctx, pauseIssue, 0, check, true, runner.checkRead(pauseIssue, check, time.Now(), idleRigUnpushed, nil)); err != nil {
		r.t.Fatalf("decline the release of %s while LEGION is paused: %v", pauseIssue, err)
	}
	if n := r.count(`select count(*) from idle_release_declines where issue = $1`, pauseIssue); n != 1 {
		r.t.Fatalf("the declines recorded of %s's release = %d, want 1", pauseIssue, n)
	}
}

func TestTheRuntimesPauseFlagReadsTheStoresPauseOnceTheBootBuildsThePause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	flag := &pauseFlag{}
	pauses, err := newProjectPause(ctx, config.Config{Project: "LEGION"}, st, "legion", &workflowRuntime{}, stillClock{}, quietLogger(), flag)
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
