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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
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
		if err := st.PutClaim(ctx, r.claim(role, supervise.StateIdle)); err != nil {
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

// claim is role's claim of LEGION-208 in state, as the machine writes it; a suspended one carries
// the source a pause's stop suspends with.
func (r *pauseRig) claim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	c := supervise.Claim{Token: mustClaimToken(r.t, pauseIssue, role), Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: role, Generation: 1, ServingGeneration: 1, State: state, Session: "ses-" + string(role)}
	if state == supervise.StateSuspended {
		c.SuspendedBy = supervise.SuspendedByDaemon
	}
	return c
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
// (supervise.Deps.Paused), as the daemon's own read the pause service's: a `pause_stop` row's stop
// is decided against the pause that stands when the machine decides it.
func (r *pauseRig) supervisor() (*supervisor, *fake.Runtime) {
	r.t.Helper()
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Paused = r.pauses.service.Paused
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

// mustStop runs the stop transaction for c, as the machine's write of a pause's suspension does.
func (r *pauseRig) mustStop(c supervise.Claim, stop supervise.PauseStop) {
	r.t.Helper()
	if err := r.pauses.stopped(r.ctx, c, stop); err != nil {
		r.t.Fatalf("the stop transaction of %s for pause %d: %v", c.Token, stop.Pause, err)
	}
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

// The machine owes a stop whose commit's answer was lost and makes it again with its next claim
// write (supervise.Deps.PauseStopped), so the stop transaction made twice for one pause and claim
// writes its stop record once: the implementer's owed no launch, the tester's owed its launch. The
// first stop also makes the implementer's `pause_stop` row, waiting on its bounded retry, due at
// once.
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
	r.mustStop(implementer, supervise.PauseStop{Pause: held.ID})

	tester := r.claim(claim.RoleTester, supervise.StateSuspended)
	owed := supervise.PauseStop{Pause: held.ID, LaunchOwed: true}
	r.mustStop(tester, owed)
	r.mustStop(tester, owed)

	if got := r.stops(held.ID, claim.RoleImplementer); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped}) {
		t.Fatalf("the implementer's stops = %+v, want one stopped and owed no launch", got)
	}
	if got := r.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the tester's stops = %+v, want one stopped and owed its launch", got)
	}
}

// A stop still owed reaches the store with a later write of the claim, which can be a claim
// running again (supervise's putStops): the resume let its held launch out, say. The stop is
// recorded with the claim, and nothing a stopped role is given: no start row for the launch it was
// owed, which is running.
func TestAStopOwedToAClaimRunningAgainRecordsTheStopAlone(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer, claim.RoleTester)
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
	if got := len(r.starts(claim.RoleTester)) + len(r.starts(claim.RoleImplementer)); got != 0 {
		t.Fatalf("start rows = %d, want none", got)
	}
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

	if err := r.pauses.askBootStops(r.ctx, held); err != nil {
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

	if err := r.pauses.askBootStops(r.ctx, held); err != nil {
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
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatalf("run the stop of %s: %v", foreign, err)
	}
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon {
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
}

// waitingOnThePauseLock is whether a backend waits for issue's pause lock (store.LockIssueForPause),
// read by its two keys in pg_locks.
func waitingOnThePauseLock(t *testing.T, pool *store.Pool, issue string) bool {
	t.Helper()
	var waiting bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks
		where locktype = 'advisory' and not granted and objsubid = 2
		and database = (select oid from pg_database where datname = current_database())
		and classid = hashtext('legion.pause.issue')::oid and objid = hashtext($1)::oid)`, issue).Scan(&waiting); err != nil {
		t.Fatalf("read pg_locks: %v", err)
	}
	return waiting
}

// waitingOnARowLock is whether a backend of this database waits for a lock another transaction
// holds, as a resume does on the pause's row a stop transaction holds for share, read from
// pg_locks (lockwaittest.Waiting, whose package comment says why not from the wait event).
func waitingOnARowLock(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	var waiting bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+`)`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

// underWay runs op, a pause operation a case overlaps with a transaction of its own, under a
// context of its own, and answers op's result on a channel the case reads once. The case's end
// cancels that context and waits for op to return. The stop ends on that cancellation; Resume,
// under context.WithoutCancel, does not: the case's transaction, by its commit or deferred
// rollback, releases the lock Resume waits on. A wait that ends at the teardown's bound is a
// named failure, not a proof that no operation is left: the pool's close can still wait on one.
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
		bound, stop := testwait.TeardownContext(t)
		defer stop()
		select {
		case <-ended:
		case <-bound.Done():
			t.Errorf("%s had not returned by the teardown's bound after the case's end cancelled it", what)
		}
	})
	return done
}

// A resume waits for a stop transaction under way, on the pause's row the stop holds for share:
// the resume commits after the stop, so it reads the stop's records as committed. The
// implementer's stop ends its stop row stopped, owing its launch, and the resume cancels the
// tester's alone. Without the row lock the resume would cancel the implementer's stop too.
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
}

// A pause, its resume, and a second pause while a stop of the first is still running: the late
// stop writes the first pause's stop all the same, and finds the second pause open. The second
// pause's own stop of the role finds the role stopped and ends taken over.
func TestALateStopOfAPauseIsTakenOverByTheNextPausesStop(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleImplementer)
	earlier := r.pauseLegion()
	r.resume()
	later := r.pauseLegion()

	r.mustStop(r.claim(claim.RoleImplementer, supervise.StateSuspended), supervise.PauseStop{Pause: earlier.ID, LaunchOwed: true})
	if got := r.stops(earlier.ID, claim.RoleImplementer); len(got) != 1 || got[0] != (pauseStopRecord{end: store.PauseStopStopped, owed: true}) {
		t.Fatalf("the earlier pause's stops = %+v, want its cancelled stop recorded stopped with the launch owed", got)
	}
	sup, _ := r.supervisor()
	suspendedClaim(t, sup, claim.RoleImplementer)
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	if err := runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleImplementer, Generation: 1, Pause: later.ID, Reason: "project LEGION is paused"}, time.Now())); err != nil {
		t.Fatalf("run the later pause's stop of the implementer: %v", err)
	}
	if got := r.stops(later.ID, claim.RoleImplementer); len(got) != 1 || got[0].end != store.PauseStopTakenOver {
		t.Fatalf("the later pause's stops = %+v, want its stop ended: the earlier pause's late stop stopped the role", got)
	}
}

// An operator's spawn — a claim of an issue the daemon keeps no record of — whose stop owing its
// launch (supervise.PauseStop.LaunchOwed) commits after its pause has ended, with no later pause
// open, cannot be carried by a start row: the outbox's start reads the issue's record. So once the
// stop's transaction commits it is resumed by rule (supervise.RequestRuleResume), which the wake
// pacing paces as it paces every resume of the rule, and the claim runs again.
func TestAStopOfAnOperatorsSpawnAfterItsPauseEndedResumesItByRule(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	r.pauses.supervisor = sup
	const spawned = "LEGION-77"
	stopped := supervise.Claim{Token: mustClaimToken(t, spawned, claim.RoleArchitect), Project: "legion", Tree: spawned, Issue: spawned,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
		SuspendedBy: supervise.SuspendedByDaemon, Session: "ses-operator", SessionFile: t.TempDir() + "/session.jsonl"}
	machine, _, err := sup.Create(r.ctx, stopped, "")
	if err != nil {
		t.Fatalf("create the operator's spawn: %v", err)
	}
	held := r.pauseLegion()
	r.resume()

	r.mustStop(stopped, supervise.PauseStop{Pause: held.ID, LaunchOwed: true})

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

// The `pause_stop` executor ends the pause's stop row by what the claim answers: a row whose
// pause has ended finishes and asks nothing; a role with no machine ends `failed`; a queued claim,
// which runs nothing and launches nothing while the pause holds its start, ends `stopped` with no
// launch owed; a claim a park suspended ends `taken_over`; and a launch whose outcome is uncertain
// asks again after the bounded wait.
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
		if _, _, err := sup.Create(r.ctx, c, ""); err != nil {
			t.Fatalf("create the %s's machine: %v", role, err)
		}
	}
	now := time.Now()
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: func() time.Time { return now }}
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
	if err := r.st.PutClaim(r.ctx, keyed); err != nil {
		t.Fatalf("seed the keyed claim: %v", err)
	}
	held := r.pauseLegion()
	sup, _ := r.supervisor()
	if _, _, err := sup.Create(r.ctx, r.claim(claim.RoleTester, supervise.StateQueued), ""); err != nil {
		t.Fatalf("create the tester's own machine: %v", err)
	}
	keyed.State = supervise.StateQueued
	if _, _, err := sup.Create(r.ctx, keyed, ""); err != nil {
		t.Fatalf("create the keyed machine: %v", err)
	}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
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
// delete, the flag is cleared, and the resume's event reaches the machine first. The stop is then
// decided for a pause that has ended and stops nothing (supervise.ErrPauseEnded). A ready
// architect, which holds nothing a wake would bring back, is the sharpest case: stopped there, it
// would stay stopped after the resume until its next wake. No process is stopped, no stop
// transaction records it stopped, its stop row stays the one the resume cancelled, and the row
// finishes without acting, saying so as a row that reads its pause ended does.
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
		}}}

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
