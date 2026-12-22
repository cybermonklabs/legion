// A deployment can drop a future step's role without stopping an active task at boot: a step that
// already runs goes on in its own session, and only the start of a step that comes due is refused,
// at the workflow core's door (workflow's refuseLostStart), before any agent of the role launches.
package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sqlPool is the reads and writes these helpers make, which the daemon's store pool and a pgx pool
// both answer.
type sqlPool interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// countCoreObligationTold records every controller notice about a core obligation
// (record.CoreObligationControllerNotice) the daemon queues from now on, as a row of a table of the
// test's own written by a trigger on the outbox: the outbox publishes and deletes such a row as it
// comes due, so the outbox itself cannot be counted. It answers how many it has recorded for an
// issue.
func countCoreObligationTold(t *testing.T, pool sqlPool) func(issue string) int {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table if not exists core_obligation_told (issue text not null, reason text not null)`,
		`create or replace function core_obligation_told() returns trigger language plpgsql as $$
		begin
			if new.kind = 'controller_notice' and new.payload->>'kind' = '` + string(record.CoreObligationControllerNotice) + `' then
				insert into core_obligation_told (issue, reason) values (new.issue, coalesce(new.payload->>'reason', ''));
			end if;
			return new;
		end $$`,
		`drop trigger if exists core_obligation_told on outbox`,
		`create trigger core_obligation_told after insert on outbox for each row execute function core_obligation_told()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the core obligation notices to the controller: %v", err)
		}
	}
	return func(issue string) int {
		var told int
		if err := pool.QueryRow(ctx, `select count(*) from core_obligation_told where issue = $1`, issue).Scan(&told); err != nil {
			t.Fatal(err)
		}
		return told
	}
}

// startErrorsOfIssue is the last error of each start error the store holds against issue's owed
// starts (core_start_errors), in the order of their owed effects.
func startErrorsOfIssue(t *testing.T, pool sqlPool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select last_error from core_start_errors where issue = $1 order by owed_effect`, issue)
	if err != nil {
		t.Fatalf("read the start errors of %s: %v", issue, err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the start errors of %s: %v", issue, err)
	}
	return recorded
}

// neverLaunched says whether the claim token holds no launch: the store holds no claim of it, or a
// queued one that never failed.
func neverLaunched(t *testing.T, pool sqlPool, token claim.Token) bool {
	t.Helper()
	var state, failure string
	err := pool.QueryRow(context.Background(), `select state, failure from claims where token = $1`, string(token)).Scan(&state, &failure)
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	if err != nil {
		t.Fatalf("read the claim %s: %v", token, err)
	}
	return state == string(supervise.StateQueued) && failure == ""
}

// A daemon that restarts under a deployment without the checker leaves each step as it stands. The
// checker of `running`, which took its task before the restart, goes on in its own session, and the
// boot writes no start error and tells the controller nothing of it, since no start of it is due.
// `waiting` stands at its implementer's step: once the implementer finishes, its task moves to the
// checker's step, whose start the workflow core refuses at its door (refuseLostStart): no checker
// of `waiting` launches, the refusal is recorded against the step's owed start (core_start_errors),
// the controller is told exactly once, and nothing is held. `byDefault` walks Legion's own roles to
// its merge.
func TestARestartWithoutARoleRefusesOnlyTheDueStart(t *testing.T) {
	t.Parallel()
	roles := deploymentRoles(t)
	r := newDeploymentRolesRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), roles,
		[]string{"Running checker loses its role", "Implementer waits before dropped verifier", "Default walk finishes after restart"})
	running, waiting, byDefault := r.issues[0].key, r.issues[1].key, r.issues[2].key

	r.on(running)
	r.givePlan("implementer", "checker")
	if first := r.openGate(); first != phase.Implementing {
		t.Fatalf("%s, given `implementer checker`, opened its gate at %s, want implementing", running, first)
	}
	r.work(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Step)
	r.worker(deploymentChecker).take()

	r.on(waiting)
	r.givePlan("implementer", "checker")
	if first := r.openGate(); first != phase.Implementing {
		t.Fatalf("%s, given `implementer checker`, opened its gate at %s, want implementing", waiting, first)
	}
	r.worker(claim.RoleImplementer).take()

	r.on(byDefault)
	if first := r.openGate(); first != phase.Planning {
		t.Fatalf("%s, given no plan, opened its gate at %s, want planning", byDefault, first)
	}
	planner := r.worker(claim.RolePlanner)
	planner.take()

	told := countCoreObligationTold(t, r.st.Pool())
	withoutChecker := slices.DeleteFunc(slices.Clone(roles), func(role config.Role) bool { return role.Name == deploymentChecker })
	r.restartWith(withoutChecker, running, waiting, byDefault)

	for key, want := range map[string]phase.Phase{running: phase.Step, waiting: phase.Implementing} {
		if got := r.d.state().Issues[key]; got.Phase != want || got.HoldReason != "" {
			t.Fatalf("%s after restart = %s with hold %q, want %s with no task hold", key, got.Phase, got.HoldReason, want)
		}
	}
	// The checker took its task before the restart, so its step is no due start: the boot leaves it
	// at work in its own session, neither failed nor stopped, for as long as its turn runs, and
	// records and tells nothing of it.
	r.on(running)
	checker := r.worker(deploymentChecker)
	var held api.OperatorClaim
	working := func() bool {
		held = r.d.claim(checker.token)
		return claimHeldIn(held, supervise.StateWorking, nil) && held.Session == checker.session
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, working) {
		t.Fatalf("%s's checker after the restart = %s on %q, want working in its own session %s", running, held.State, held.Session, checker.session)
	}
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool { return !working() }) {
		t.Fatalf("%s's checker after the restart became %s on %q, want it still working in %s: the boot refuses only a due start",
			running, held.State, held.Session, checker.session)
	}
	for _, key := range []string{running, waiting, byDefault} {
		if recorded := startErrorsOfIssue(t, r.st.Pool(), key); len(recorded) != 0 {
			t.Fatalf("%s after the restart holds the start errors %q, want none: no start of the lost role is due", key, recorded)
		}
		if got := told(key); got != 0 {
			t.Fatalf("%s after the restart told the controller %d times, want none: no start of the lost role is due", key, got)
		}
	}

	r.on(waiting)
	implementer := r.worker(claim.RoleImplementer)
	implementer.ownTurn()
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Step)
	const refused = "step 2 names the role checker, which the deployment no longer defines"
	testwait.Eventually(t, "the now-due checker's start of "+waiting+" refused on record", func() bool {
		recorded := startErrorsOfIssue(t, r.st.Pool(), waiting)
		return len(recorded) == 1 && strings.HasPrefix(recorded[0], refused)
	})
	dueChecker := r.tokenOf(waiting, deploymentChecker)
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool { return !neverLaunched(t, r.st.Pool(), dueChecker) }) {
		t.Fatalf("%s's checker %s launched after its start was refused, want no launch of a lost role", waiting, dueChecker)
	}
	if got := told(waiting); got != 1 {
		t.Fatalf("%s told the controller of its refused start %d times, want exactly once", waiting, got)
	}
	if recorded := startErrorsOfIssue(t, r.st.Pool(), waiting); len(recorded) != 1 || !strings.HasPrefix(recorded[0], refused) {
		t.Fatalf("the start errors of %s = %q, want the one refusal %q", waiting, recorded, refused)
	}
	if got := r.d.state().Issues[waiting]; got.Phase != phase.Step || got.HoldReason != "" {
		t.Fatalf("%s after the checker's start was refused = %s with hold %q, want step without a hold", waiting, got.Phase, got.HoldReason)
	}

	r.on(byDefault)
	// A restarted daemon knows no model until the agent answers again (supervise.StreamAnswered).
	planner.ownTurn()
	r.finish(planner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.implement()
	r.test()
	r.review("APPROVED", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()
	waitDeploymentSteps(r.stepRecordsRig, "default", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "planner", typ: "planning", model: stepRecordsModel},
		{kind: "step", step: 2, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 3, role: "tester", typ: "testing", model: stepRecordsModel},
		{kind: "step", step: 4, role: "reviewer", typ: "review", model: stepRecordsModel},
		{kind: "step", step: 5, role: "acceptance", typ: "review", model: stepRecordsModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})
}

// skipLostLaunchLine is what the boot's relaunch logs of a claim whose step's role or model the
// deployment no longer defines, which it launches nothing for (skipLostLaunches).
const skipLostLaunchLine = "supervise: the boot relaunches nothing for a claim whose step's role or model the deployment no longer defines; its start is refused"

// The boot's relaunch of a launch the previous daemon left unfinished, of a claim whose step's role
// the deployment no longer defines, launches nothing, through the supervision the daemon's run
// builds (run's s.lostLaunch, workflowRuntime.handLostLaunch). `relaunched` stands at the checker's
// step of `implementer checker`, and the checker's launch was still unfinished, launching with no
// process recorded, when the daemon stopped. It restarts under a deployment without the checker:
// the boot's relaunch asks the workflow, which hands the step's start to the workflow core, whose
// door refuses it. The boot logs that it relaunches nothing for the claim, the runtime is asked to
// launch nothing of it, and the claim stands queued with no failure and no boot relaunch owed
// (supervise.Machine.ForgoBootRelaunch), so nothing passes it over to a relaunch that never comes.
// The refusal is recorded once, the controller is told once, and nothing is held.
//
// The fault it catches is the hook left unwired (run without s.lostLaunch,
// agents-b-red-handback-lost-launch-unwired.patch), which the supervision a test builds by hand
// cannot see (TestABootRelaunchesNothingForAClaimOfALostRoleOrModel stubs it), under which the
// boot relaunches the claim as before; and the relaunch owed left standing
// (agents-b-red-handback-relaunch-owed-kept.patch).
func TestABootRelaunchOfAnUnfinishedLaunchOfALostRoleLaunchesNothing(t *testing.T) {
	t.Parallel()
	roles := deploymentRoles(t)
	r := newDeploymentRolesRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), roles,
		[]string{"Unfinished checker launch is not relaunched"})
	relaunched := r.issues[0].key
	r.on(relaunched)
	r.givePlan("implementer", "checker")
	if first := r.openGate(); first != phase.Implementing {
		t.Fatalf("%s, given `implementer checker`, opened its gate at %s, want implementing", relaunched, first)
	}
	r.work(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Step)
	checker := r.tokenOf(relaunched, deploymentChecker)
	r.awaitLaunch(checker)

	told := countCoreObligationTold(t, r.st.Pool())
	withoutChecker := slices.DeleteFunc(slices.Clone(roles), func(role config.Role) bool { return role.Name == deploymentChecker })
	r.restartWithBetween(withoutChecker, func() {
		// The checker's launch is left unfinished: launching, with no process recorded, as a stop
		// between its Spawn and the write of the process it started leaves it.
		tag, err := r.st.Pool().Exec(context.Background(), `update claims set state = $2, locator = null where token = $1`,
			string(checker), string(supervise.StateLaunching))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("leave the checker's launch of %s unfinished = %d rows, %v; want its one row", relaunched, tag.RowsAffected(), err)
		}
	})

	testwait.Eventually(t, "the boot's relaunch to hand "+relaunched+"'s checker start to the workflow and launch nothing", func() bool {
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, skipLostLaunchLine) && strings.Contains(line, string(checker)) {
				return true
			}
		}
		return false
	})
	const refused = "step 2 names the role checker, which the deployment no longer defines"
	testwait.Eventually(t, "the checker's start of "+relaunched+" refused on record", func() bool {
		recorded := startErrorsOfIssue(t, r.st.Pool(), relaunched)
		return len(recorded) == 1 && strings.HasPrefix(recorded[0], refused)
	})
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool { return len(launchesOf(r.rt, checker)) != 0 }) {
		t.Fatalf("the boot launched %s's checker %s (%v), want no launch of a lost role", relaunched, checker, launchesOf(r.rt, checker))
	}
	var state, failure string
	var owed bool
	if err := r.st.Pool().QueryRow(context.Background(), `select state, failure, relaunch_owed_at is not null from claims where token = $1`,
		string(checker)).Scan(&state, &failure, &owed); err != nil {
		t.Fatalf("read the claim %s: %v", checker, err)
	}
	if state != string(supervise.StateQueued) || failure != "" || owed {
		t.Fatalf("the checker's claim %s is %s with failure %q and the boot's relaunch owed %t, want queued with no failure and no relaunch owed",
			checker, state, failure, owed)
	}
	if got := told(relaunched); got != 1 {
		t.Fatalf("%s told the controller of its refused start %d times, want exactly once", relaunched, got)
	}
	if got := r.d.state().Issues[relaunched]; got.Phase != phase.Step || got.HoldReason != "" {
		t.Fatalf("%s after the boot = %s with hold %q, want step without a hold", relaunched, got.Phase, got.HoldReason)
	}
}
