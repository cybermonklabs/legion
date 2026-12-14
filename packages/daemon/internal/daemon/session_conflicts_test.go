package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// conflictRow is one claim an earlier boot left, for the session-conflict boot tests to seed.
type conflictRow struct {
	token                claim.Token
	issue, session, file string
	state                supervise.ClaimState
}

// seedConflicts migrates the database at dsn and records rows as an earlier boot left them, then
// holds holds as the claim_sessions table would (`insert ... values` rows of project, kind, name,
// claim).
func seedConflicts(t *testing.T, dsn, project string, rows []conflictRow, holds string, args ...any) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for i, row := range rows {
		c := earlierBootClaim(project, row.token, row.issue, row.session, row.state, i+1)
		c.SessionFile = row.file
		if row.state == supervise.StateQueued {
			c.Generation = 0 // This claim has not launched, rather than having been released for relaunch.
			c.Locator = nil
		}
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("record %s: %v", row.token, err)
		}
	}
	if holds != "" {
		if _, err := st.Pool().Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values `+holds, args...); err != nil {
			t.Fatalf("record the holds: %v", err)
		}
	}
}

// heldFor reads the claim the table holds a name of project for, and whether a row holds it.
func heldFor(t *testing.T, dsn, project string, kind supervise.HoldKind, name string) (claim.Token, bool) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var holder string
	err = st.Pool().QueryRow(ctx, `select claim from claim_sessions where project = $1 and kind = $2 and name = $3`,
		project, string(kind), name).Scan(&holder)
	if err != nil {
		return "", false
	}
	return claim.Token(holder), true
}

// projectTokens is the daemon's project token and a minter of its claims' tokens.
func projectTokens(t *testing.T, project string) func(issue string, role claim.Role) claim.Token {
	return func(issue string, role claim.Role) claim.Token {
		t.Helper()
		tok, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
}

// A session name two claims recorded before the daemon held sessions is held for neither (the
// claim_sessions migration), so each is refused its registration, its resume and its enrollment
// under it; relaunched, either would be refused again and again. So the boot fails each, once
// whatever number of names it shares, before anything relaunches them: a launch failure whose
// sentence names the name, its process stopped, and the boot names each name, its claims and the
// statement that settles it at Error. A claim in a turn fails too. A claim of the same boot
// holding its own session is left as it was, and no launch is made for any claim of the names. A
// queued claim recording one has no process to stop: it is left queued, and its launch is refused
// before anything starts, so it ends failed within its launch budget. A name is an agent's own
// text, so the statement carries it as an escape string literal, its backslashes and quotes
// doubled. Once the statement records a claim as the rightful holder, the operator's retry starts
// that claim again in its own session.
//
// The control: drop the boot step (start's call of failSessionConflicts); the claims are
// re-adopted live, each a relaunch away from the refusal, and the test fails naming them.
func TestAClaimWhoseIdIsHeldTwiceFailsAtBoot(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.LaunchFailureLimit = 1
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, project)
	first, second, busy := token("LEGION-901", claim.RoleImplementer), token("LEGION-902", claim.RoleImplementer), token("LEGION-903", claim.RoleImplementer)
	// queued is its own tree's architect, so the operator's spawn opens the tree it launches in.
	queued, own := token("LEGION-904", claim.RoleArchitect), token("LEGION-901", claim.RoleTester)
	// A name is an agent's own text; this one would end its literal and run a second statement,
	// scoped to a project that does not exist, should the statement fail to quote it.
	const twice = "ses_twice'; update claim_sessions set claim = 'x' where project = 'no-such-project'; --"

	seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
		// first and second share two names, the session id and the file's base name.
		{first, "LEGION-901", twice, "/sessions/a/shared.jsonl", supervise.StateIdle},
		{second, "LEGION-902", twice, "/sessions/b/shared.jsonl", supervise.StateIdle},
		{busy, "LEGION-903", twice, "/sessions/3.jsonl", supervise.StateWorking},
		{queued, "LEGION-904", twice, "/sessions/5.jsonl", supervise.StateQueued},
		{own, "LEGION-901", "ses_own", "/sessions/4.jsonl", supervise.StateIdle},
	}, // What the migration leaves of the names several claims record, and of the one recording its own.
		`($1, 'session', $2, ''), ($1, 'file-name', 'shared.jsonl', ''), ($1, 'session', 'ses_own', $3)`,
		project, twice, string(own))

	rt := fake.NewRuntime()
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), slog.New(slog.NewJSONHandler(logs, nil)))

	named := map[string]bool{"session name not its own: session " + twice: true, "session name not its own: file-name shared.jsonl": true}
	for _, tok := range []claim.Token{first, second, busy} {
		got := d.claim(tok)
		if got.State != string(supervise.StateFailed) || got.SuspendedBy != "" || got.Failure == nil || got.Failure.Cause != supervise.CauseLaunchRefused {
			t.Errorf("%s, whose session is held for no claim, is %s suspended by %q with the failure %+v after the boot; want it failed, launch_refused",
				tok, got.State, got.SuspendedBy, got.Failure)
			continue
		}
		if !named[got.Failure.Detail] {
			t.Errorf("%s failed saying %q, want the conflict that failed it, one of %v", tok, got.Failure.Detail, named)
		}
	}
	// The boot restores the queued claim, a launch at generation 1 with no process, as
	// launch_uncertain (supervisor.restore, supervise.Claim.ReleasedLaunch), and its relaunch pass
	// puts it back to queued on a goroutine of its own once the daemon serves (relaunchUnfinished),
	// so the read waits for that release rather than race it.
	released := testwait.Until(t, string(queued)+" released from launch_uncertain by the boot's relaunch pass", func() (string, bool) {
		state := d.claim(queued).State
		return state, state != string(supervise.StateLaunchUncertain)
	})
	if released != string(supervise.StateQueued) {
		t.Errorf("%s, queued with its session held for no claim, is %s after the boot; want it left queued, with no process to stop", queued, released)
	}
	if got := d.claim(own); got.State != string(supervise.StateIdle) {
		t.Errorf("%s, which holds its own session, is %s after the boot, want it idle as it was", own, got.State)
	}
	for _, call := range rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim != own {
			t.Errorf("the boot launched %s (%s), whose session is held for no claim", call.Spec.Claim, call.Method)
		}
	}
	stops := map[claim.Token]int{}
	for _, call := range rt.CallsOf("Suspend") {
		stops[call.Locator.Claim]++
	}
	if stops[first] != 1 || stops[second] != 1 || stops[busy] != 1 || stops[own] != 0 {
		t.Errorf("the boot stopped the processes %v, want %s's, %s's and %s's once each, though they share two names, and not %s's", stops, first, second, busy, own)
	}
	lines := loggedLines(t, logs.String(), "recorded by claims that do not hold it")
	if len(lines) != 2 {
		t.Fatalf("the boot logged %d lines naming a name held for none, want 2: %v", len(lines), lines)
	}
	byName := map[string]map[string]any{}
	for _, line := range lines {
		name, _ := line["name"].(string)
		byName[name] = line
	}
	line := byName[twice]
	claims, _ := line["claims"].([]any)
	// The literals are spelled out here rather than built by supervise.SQLLiteral, so a change of
	// its quoting fails this compare as well as the run below.
	settle := "update claim_sessions set claim = '<token>' where project = E'" + project +
		"' and kind = E'session' and name = E'" + strings.ReplaceAll(twice, "'", "''") + "' and claim = ''" +
		" and '<token>' in (E'" + string(first) + "', E'" + string(second) + "', E'" + string(busy) + "', E'" + string(queued) + "')"
	if line["level"] != "ERROR" || line["kind"] != "session" || line["holder"] != "none" || len(claims) != 4 ||
		claims[0] != string(first) || claims[1] != string(second) || claims[2] != string(busy) || claims[3] != string(queued) || line["settle"] != settle {
		t.Errorf("the boot logged %v, want an error naming the session %q held for none, %s, %s, %s and %s, and the statement that settles it, %q",
			line, twice, first, second, busy, queued, settle)
	}
	if line := byName["shared.jsonl"]; line["kind"] != "file-name" || len(line["claims"].([]any)) != 2 {
		t.Errorf("the boot logged %v for the shared file name, want the file-name kind and %s and %s", line, first, second)
	}

	// The queued claim's launch is refused before anything starts, and its one try is its budget.
	launches := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume"))
	status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{Tree: "LEGION-904", Issue: "LEGION-904", Role: claim.RoleArchitect}, true)
	if got := d.claim(queued); got.State != string(supervise.StateFailed) {
		t.Errorf("%s, launched with its session held for no claim, is %s (the spawn answered %d %s); want it failed at its launch budget", queued, got.State, status, body)
	}
	// Its failure names the refusal, so an operator reads why it cannot start (acceptance of #4220,
	// row 9).
	if got := d.claim(queued).LastStartFailure; !strings.Contains(got, "is recorded for another claim of this daemon") {
		t.Errorf("%s's last start failure is %q, want the hold's refusal", queued, got)
	}
	if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != launches {
		t.Errorf("the queued claim's launch reached the runtime %d times, want none: it was refused before anything started", got-launches)
	}

	// The statement the line gives, run as an operator runs it, records the rightful holder of a
	// name held for none, and moves nothing once the name names a claim: a second run with another
	// token answers UPDATE 0, so the first claim keeps the name its daemon was answered with.
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logged, _ := line["settle"].(string)
	for _, run := range []struct {
		token claim.Token
		moved int64
	}{{own, 0}, {first, 1}, {second, 0}} {
		tag, err := st.Pool().Exec(context.Background(), strings.ReplaceAll(logged, "<token>", string(run.token)))
		if err != nil || tag.RowsAffected() != run.moved {
			t.Errorf("the settle statement run for %s moved %d rows (%v), want %d", run.token, tag.RowsAffected(), err, run.moved)
		}
	}
	if holder, ok := heldFor(t, cfg.PostgresDSN, project, supervise.HoldSessionID, twice); !ok || holder != first {
		t.Errorf("after both runs of the settle statement %q is held for %q, want %s, the claim the first run recorded", twice, holder, first)
	}

	// first records the shared file name as well, which its own line settles the same way. Once
	// both of its names are its own, the operator's retry starts it again in its own session; a
	// retry admits the claim into its tree, so the tree an earlier boot left open is open here.
	fileSettle, _ := byName["shared.jsonl"]["settle"].(string)
	if tag, err := st.Pool().Exec(context.Background(), strings.ReplaceAll(fileSettle, "<token>", string(first))); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the file name's settle statement run for %s moved %d rows (%v), want 1", first, tag.RowsAffected(), err)
	}
	if _, err := st.OpenTreeLifecycle(context.Background(), project, "LEGION-901", treelifecycle.AuthorityOperator); err != nil {
		t.Fatalf("open the lifecycle of LEGION-901: %v", err)
	}
	resumes := len(rt.CallsOf("Resume"))
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(first)+"/retry", nil, true); status/100 != 2 {
		t.Fatalf("the operator's retry of %s answered %d %s, want it started", first, status, body)
	}
	retried := testwait.Until(t, string(first)+" resumed by the operator's retry", func() ([]fake.Call, bool) {
		calls := rt.CallsOf("Resume")[resumes:]
		return calls, len(calls) > 0
	})
	if retried[0].Spec.Claim != first || retried[0].Spec.ResumeSessionFile != "/sessions/a/shared.jsonl" {
		t.Errorf("the retry resumed %s from %q, want %s from its own session file", retried[0].Spec.Claim, retried[0].Spec.ResumeSessionFile, first)
	}
}

// A claim a daemon from before the hold recorded under a name no row can hold — a session id past
// claim.MaxSessionNameBytes, or a session file that is not a clean path — is named at boot and
// failed with the conflict as its cause, as a claim whose name is held for no claim is, but with no
// statement to settle it: no row can hold the name, so the claim is given a new session
// (store.SessionConflict.Unholdable, review round 11 of #4220). A claim of the same boot holding
// its own session is left as it was.
//
// The control (the pull request records the run): SessionConflicts without its unholdable names;
// both claims are re-adopted live, and the test fails naming them.
func TestABootFailsAClaimRecordingANameNoRowCanHold(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, project)
	longID, unclean, own := token("LEGION-921", claim.RoleImplementer), token("LEGION-922", claim.RoleImplementer), token("LEGION-923", claim.RoleImplementer)
	long := strings.Repeat("s", claim.MaxSessionNameBytes+45)
	const uncleanFile = "/sessions/2026-11-16T00-00-00-000Z_ses_922.jsonl/.."
	seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
		{longID, "LEGION-921", long, "/sessions/921.jsonl", supervise.StateIdle},
		{unclean, "LEGION-922", "ses_922", uncleanFile, supervise.StateIdle},
		{own, "LEGION-923", "ses_own", "/sessions/923.jsonl", supervise.StateIdle},
	}, "")

	rt := fake.NewRuntime()
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), slog.New(slog.NewJSONHandler(logs, nil)))

	for _, tok := range []claim.Token{longID, unclean} {
		if got := d.claim(tok); !failedForItsName(got) {
			t.Errorf("%s, which records a name no row can hold, is %s suspended by %q with the failure %+v after the boot; want it failed, launch_refused, naming its name",
				tok, got.State, got.SuspendedBy, got.Failure)
		}
	}
	if got := d.claim(own); got.State != string(supervise.StateIdle) {
		t.Errorf("%s, which holds its own session, is %s after the boot, want it idle as it was", own, got.State)
	}
	lines := loggedLines(t, logs.String(), "a session name this daemon cannot hold")
	named := map[string]bool{}
	for _, line := range lines {
		claims, _ := line["claims"].([]any)
		if line["level"] != "ERROR" || line["holder"] != "none" || line["settle"] != nil || len(claims) != 1 {
			t.Errorf("the boot logged %v, want an error naming one claim, held for none, with no statement to settle it", line)
			continue
		}
		named[claims[0].(string)+" "+line["kind"].(string)] = true
	}
	if !named[string(longID)+" session"] || !named[string(unclean)+" file-name"] || len(named) != 2 {
		t.Errorf("the boot named %v, want %s's session id and %s's session file", named, longID, unclean)
	}
}

// A stop that fails at boot for a reason no state explains — here a stop the runtime refuses
// for every claim — is logged at Error naming the claim, and the boot goes on: the claim's failure
// is written before its process is stopped, so the claim stands failed for its name, its hold
// refuses every relaunch of it, and the daemon serves, so the operator's steps, which need a
// serving daemon, can run (review round 11 of #4220). Nothing is launched for it.
//
// The control (the pull request records the run): the boot failing on that error, as before; the
// daemon never answers, and the test fails at its start.
func TestABootThatCannotStopAClaimStillServes(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, project)
	first, second := token("LEGION-931", claim.RoleImplementer), token("LEGION-932", claim.RoleImplementer)
	const twice = "ses_twice_931"
	seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
		{first, "LEGION-931", twice, "/sessions/931.jsonl", supervise.StateIdle},
		{second, "LEGION-932", twice, "/sessions/932.jsonl", supervise.StateIdle},
	}, `($1, 'session', $2, '')`, project, twice)

	rt := fake.NewRuntime()
	rt.FailSuspend(errors.New("the pod's container cannot be reached"))
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), slog.New(slog.NewJSONHandler(logs, nil)))

	refused := map[string]bool{}
	for _, line := range loggedLines(t, logs.String(), "the runtime refused the suspend or the release of a process whose claim's record is written; the record stands") {
		if line["level"] == "ERROR" {
			refused[line["claim"].(string)] = true
		}
	}
	for _, tok := range []claim.Token{first, second} {
		if !refused[string(tok)] {
			t.Errorf("the boot logged no Error naming %s, whose stop the runtime refused", tok)
		}
		if got := d.claim(tok); !failedForItsName(got) {
			t.Errorf("%s, whose stop the runtime refused, is %s with the failure %+v after the boot; want it failed, launch_refused, naming its name", tok, got.State, got.Failure)
		}
	}
	for _, call := range rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			t.Errorf("the boot launched %s (%s), whose session is held for no claim", call.Spec.Claim, call.Method)
		}
	}
}

// A restored machine arms its timers as restore builds it, and a timer decides on its own
// goroutine the moment it fires, so the boot holds every recorded name no row holds before
// restore builds the first machine (start, review round 9 of #4220). Two claims record one session
// no row holds, as a daemon rolled back to a release before the hold leaves them: one registered,
// whose restored registration deadline relaunches it, and one idle. A transaction of the test holds
// an uncommitted row of a third claim's name, the first the boot's backfill inserts (a file-id,
// the kind it takes first, store.HoldRecordedSessions), so the backfill waits before it has
// inserted any name of the other two. Once PostgreSQL shows a statement of the boot waiting on
// that row (pg_blocking_pids), the registered claim's deadline is fired if one is armed, its
// relaunch given time to reach the runtime, and then the row is let go. No machine exists to fire,
// the backfill holds the session for no claim, both claims are failed for the name they share,
// and nothing resumes the session. A boot that never waits on the row fails the test,
// since then it could not see the order it checks.
//
// The control: today's order, the hold after restore (start calling holdRecordedSessions after
// restore). The deadline fires while the backfill waits, the relaunch holds the session for the
// registered claim and resumes it, the backfill keeps that claim's row, and the test fails naming
// the resume and the holder (the pull request records the run).
func TestARestoredClaimTakesNoSessionBeforeTheBootHoldsIt(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, project)
	registered, idle, waiter := token("LEGION-911", claim.RoleImplementer), token("LEGION-912", claim.RoleImplementer), token("LEGION-913", claim.RoleImplementer)
	const shared = "ses_shared"
	seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
		{registered, "LEGION-911", shared, "/sessions/911.jsonl", supervise.StateRegistered},
		{idle, "LEGION-912", shared, "/sessions/912.jsonl", supervise.StateIdle},
		{waiter, "LEGION-913", "ses_waiter", "/sessions/2026-11-16T00-00-00-000Z_a-waiter.jsonl", supervise.StateIdle},
	}, "")

	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// The registered claim's tree is open, so its relaunch reaches its hold (treelifecycle.CheckWork).
	if _, err := st.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, 'LEGION-911', 1, 'workflow')`, project); err != nil {
		t.Fatalf("open the registered claim's tree: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set tree_epoch = 1 where token = $1`, string(registered)); err != nil {
		t.Fatalf("bind the registered claim to its tree's epoch: %v", err)
	}
	row, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Every path out of the test lets the row go, so a failure reports rather than leaving the
	// boot waiting on it until the package's timeout (a second rollback answers ErrTxClosed).
	defer func() { _ = row.Rollback(ctx) }()
	if _, err := row.Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values ($1, 'file-id', 'a-waiter', $2)`,
		project, string(waiter)); err != nil {
		t.Fatalf("hold the waiting claim's row uncommitted: %v", err)
	}
	var holderPID int
	if err := row.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatalf("read the holding transaction's backend: %v", err)
	}

	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	clock := &heldClock{}
	o.clock = clock
	deadline := cfg.WorkerBootTimeout * time.Duration(cfg.WorkerBootRegistrationDeadlineIntervals)
	type waited struct {
		blocked bool
		probe   error
		armed   int
		fired   int
	}
	result := make(chan waited, 1)
	go func() {
		// Wait for a statement of the boot to wait on the row: the backfill has reached its first
		// name. Then count every registration deadline armed so far, fire the registered claim's,
		// wait for what it launches to reach the runtime, and let the row go.
		var w waited
		for until := time.Now().Add(time.Minute); !w.blocked && time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			var waiting int
			w.probe = st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, holderPID).Scan(&waiting)
			w.blocked = w.probe == nil && waiting > 0
		}
		if w.blocked {
			_, w.armed = clock.armed(deadline)
			w.fired = clock.fire(deadline)
			for until := time.Now().Add(3 * time.Second); w.fired > 0 && len(rt.CallsOf("Resume")) == 0 && time.Now().Before(until); {
				time.Sleep(10 * time.Millisecond)
			}
		}
		_ = row.Rollback(ctx)
		result <- w
	}()
	d := startDaemon(t, cfg, o)
	w := <-result
	if !w.blocked {
		t.Fatalf("no statement of the boot waited on the held row within a minute (the last probe's error: %v), so the test could not see whether a restored timer runs before the backfill", w.probe)
	}
	whileWaiting := w.fired
	t.Logf("deadlines armed while the backfill waited: %d, of which fired: %d; the runtime was asked Suspend %d, Resume %d and Spawn %d times; %s is %s",
		w.armed, whileWaiting, len(rt.CallsOf("Suspend")), len(rt.CallsOf("Resume")), len(rt.CallsOf("Spawn")), registered, d.claim(registered).State)
	if w.armed != 0 {
		t.Errorf("%d registration deadlines were armed while the backfill waited on its first name, want none: no machine may exist before the recorded names are held", w.armed)
	}
	if _, total := clock.armed(deadline); total < 1 {
		t.Errorf("restore armed no registration deadline for %s, so the control that fires it could not reach the order this test checks", registered)
	}

	if resumes := rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Errorf("the boot resumed %d processes (a deadline fired %d times while the backfill waited), want none: %s's session is %s, which %s records too",
			len(resumes), whileWaiting, registered, shared, idle)
	}
	if holder, ok := heldFor(t, cfg.PostgresDSN, project, supervise.HoldSessionID, shared); !ok || holder != "" {
		t.Errorf("%s is held for %q (a row holds it: %t) after the boot, want it held for no claim: two claims record it", shared, holder, ok)
	}
	for _, tok := range []claim.Token{registered, idle} {
		if got := d.claim(tok); !failedForItsName(got) {
			t.Errorf("%s, whose session %s two claims record, is %s suspended by %q with the failure %+v after the boot; want it failed, launch_refused, naming its name",
				tok, shared, got.State, got.SuspendedBy, got.Failure)
		}
	}
}

// failedForItsName says whether c is a claim the boot failed for a session name it records but
// does not hold: failed, its cause a refused launch whose sentence names the name.
func failedForItsName(c api.OperatorClaim) bool {
	return c.State == string(supervise.StateFailed) && c.SuspendedBy == "" && c.Failure != nil &&
		c.Failure.Cause == supervise.CauseLaunchRefused && strings.HasPrefix(c.Failure.Detail, "session name not its own: ")
}

// A daemon rolled back to a release before the hold runs on the claim_sessions table without
// writing it, and the migration's backfill does not run again on the roll forward: so the boot
// holds every name a claim records that no row holds (store.HoldRecordedSessions), for the one claim
// recording it, and fails a claim whose current session records a name another claim holds,
// which the rolled-back daemon let it register (store.SessionConflicts). The claim it took the name
// from, and a claim whose name was merely left unheld, are left as they were. So is a claim that
// lost a conflict and was given a new session: the lost name is in its abandoned session now, which
// nothing resumes or enrolls, so the boot logs it at Warn and fails nothing (review R2-2). The
// line for a name held for another claim gives no settle statement, since that name stays its
// holder's (review N6).
//
// The controls (the pull request records each run): the boot without HoldRecordedSessions leaves
// the window's name unheld, so the next claim to register it takes it; the boot without the
// conflict read leaves the taker idle on the other claim's session; counting the abandoned
// session's names as the current session's fails the claim that lost the conflict again.
func TestABootHoldsWhatARolledBackDaemonRecorded(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, project)
	window, holder, taker := token("LEGION-905", claim.RoleImplementer), token("LEGION-906", claim.RoleImplementer), token("LEGION-907", claim.RoleImplementer)
	loser := token("LEGION-908", claim.RoleImplementer)

	seedConflicts(t, cfg.PostgresDSN, project, []conflictRow{
		// Registered while the rolled-back daemon ran: nothing holds ses_window.
		{window, "LEGION-905", "ses_window", "/sessions/6.jsonl", supervise.StateIdle},
		// holder recorded ses_taken under the hold; taker registered it while the rolled-back daemon
		// ran.
		{holder, "LEGION-906", "ses_taken", "/sessions/7.jsonl", supervise.StateIdle},
		{taker, "LEGION-907", "ses_taken", "/sessions/8.jsonl", supervise.StateIdle},
		// loser lost ses_lost to holder, and an operator gave it a new session.
		{loser, "LEGION-908", "ses_loser_fresh", "/sessions/9.jsonl", supervise.StateIdle},
	}, `($1, 'session', 'ses_taken', $2), ($1, 'session', 'ses_lost', $2)`, project, string(holder))
	abandonSession(t, cfg.PostgresDSN, loser, "ses_lost")

	rt := fake.NewRuntime()
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), slog.New(slog.NewJSONHandler(logs, nil)))

	if got, held := heldFor(t, cfg.PostgresDSN, project, supervise.HoldSessionID, "ses_window"); !held || got != window {
		t.Errorf("ses_window is held for %q (a row %t) after the boot; want it held for %s, the one claim recording it", got, held, window)
	}
	if got, held := heldFor(t, cfg.PostgresDSN, project, supervise.HoldFileName, "8.jsonl"); !held || got != taker {
		t.Errorf("taker's file is held for %q (a row %t) after the boot; want it held for %s", got, held, taker)
	}
	if got, _ := heldFor(t, cfg.PostgresDSN, project, supervise.HoldSessionID, "ses_taken"); got != holder {
		t.Errorf("ses_taken is held for %q after the boot; want it still %s's", got, holder)
	}
	if got := d.claim(taker); !failedForItsName(got) {
		t.Errorf("%s, which records %s's session, is %s suspended by %q with the failure %+v after the boot; want it failed, launch_refused, naming its name", taker, holder, got.State, got.SuspendedBy, got.Failure)
	}
	for _, tok := range []claim.Token{window, holder, loser} {
		if got := d.claim(tok); got.State != string(supervise.StateIdle) {
			t.Errorf("%s is %s after the boot, want it idle as it was", tok, got.State)
		}
	}
	lines := loggedLines(t, logs.String(), "recorded by claims that do not hold it")
	if len(lines) != 1 || lines[0]["name"] != "ses_taken" || lines[0]["holder"] != string(holder) {
		t.Errorf("the boot logged %v, want one error naming ses_taken, held by %s", lines, holder)
	} else if settle, ok := lines[0]["settle"]; ok {
		t.Errorf("the boot's line for ses_taken, held for %s, gives the statement %q; want none for a name held for another claim", holder, settle)
	}
	warned := loggedLines(t, logs.String(), "only an abandoned session records")
	if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["name"] != "ses_lost" {
		t.Errorf("the boot logged %v, want one warning naming ses_lost, which only %s's abandoned session records", warned, loser)
	} else if abandoned, _ := warned[0]["abandoned"].([]any); len(abandoned) != 1 || abandoned[0] != string(loser) {
		t.Errorf("the warning names %v, want %s", warned[0]["abandoned"], loser)
	}
	if held := loggedLines(t, logs.String(), "held session names claims recorded"); len(held) != 1 {
		t.Errorf("the boot logged %d lines of the names it held, want 1", len(held))
	}
}

// abandonSession records session as the one token's claim last abandoned, as forget-session leaves
// it.
func abandonSession(t *testing.T, dsn string, token claim.Token, session string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Pool().Exec(ctx, `update claims set abandoned_session = jsonb_build_object(
		'session', $2::text, 'why', 'an operator gave the claim a new session', 'at', '2026-11-16T00:00:00Z')
		where token = $1`, string(token), session); err != nil {
		t.Fatalf("record %s's abandoned session: %v", token, err)
	}
}

// earlierBootClaim is a claim an earlier boot left in state on issue, recording session, with the
// tmux process its locator names and this daemon's plugin contract: the boot re-adopts it rather
// than launching it.
func earlierBootClaim(project string, token claim.Token, issue, session string, state supervise.ClaimState, n int) supervise.Claim {
	slot, _ := token.Slot()
	role := claim.Role(slot)
	pane := strconv.Itoa(n)
	return supervise.Claim{
		Token: token, Project: project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		Session: session, SessionFile: "/sessions/" + strconv.Itoa(n) + ".jsonl",
		Locator: &runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "3100" + pane + ":90000" + pane,
			Tmux: &runtime.TmuxLocator{Window: "@" + pane, Pane: "%" + pane},
		},
		State:          state,
		BootTokenHash:  supervise.HashBootToken("boot-" + string(token)),
		CapabilityHash: []byte{byte(n)},
		PluginContract: api.DaemonAPIVersion(),
	}
}
