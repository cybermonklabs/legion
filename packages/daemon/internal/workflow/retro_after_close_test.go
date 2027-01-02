package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestARetroAfterACloseThatNobodyReportsEndsWhenItsAgentsClaimFails(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	startRetroFixtureRun(t, r, "LEGION-209")
	r.person(t, "LEGION-209", "done")
	agent := treeRoleToken(t, "LEGION-209", claim.RoleImplementer)

	r.at(72 * time.Hour)
	waited := lastOutboxID(t, r.pool)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
		t.Fatalf("the run_retros row three days after the close = %+v (found %t), want the retro still open: no bound ends it", row, found)
	}

	mark := lastOutboxID(t, r.pool)
	if mark != waited {
		t.Fatalf("the open retro wrote outbox rows up to %d past %d with nothing applied, want none", mark, waited)
	}
	r.apply("claim-failed:LEGION-209:implementer", intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleImplementer,
		Claim: claim.Token(agent), Reason: "the pod ended", Cause: supervise.CauseDied})
	_, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", mark)
	if len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || ends[0].Agent != agent || len(rated) != 0 {
		t.Fatalf("the retro's step row at its agent's failure: ends %+v, ratings %+v; want one end, stopped, by %s, and no rating", ends, rated, agent)
	}
	if closes := stopsOf(supervisesSince(t, r.pool, "LEGION-209", mark), claim.RoleImplementer); len(closes) != 1 || closes[0].Op != "issue_close" {
		t.Fatalf("stops of the retro's agent at its failure = %+v, want its claim closed", closes)
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindIssueSuspend), mark); len(got) != 1 {
		t.Fatalf("issue_suspend rows at the failure = %d, want the one that takes the pod", len(got))
	}
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.ended == nil || row.outcome != record.RetroOutcomeStopped ||
		row.endedBy != record.RetroEndAgentGone {
		t.Fatalf("the run_retros row at the failure = %+v (found %t), want it ended stopped by its agent's going", row, found)
	}

	late := lastOutboxID(t, r.pool)
	if result := r.report(t, "LEGION-209", 3); result.Refusal == nil {
		t.Fatalf("a report after the agent's failure was taken, want it refused")
	}
	if _, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", late); len(ends) != 0 || len(rated) != 0 {
		t.Fatalf("a refused report after the agent's failure wrote ends %+v and ratings %+v, want nothing", ends, rated)
	}
}

func TestARetroAfterACloseIsNotRunByTheWorkerOfARoleThatLeftTheImplementersPlace(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	seedTasks(t, r.pool, "LEGION-209", 3, planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskWaiting})
	left := seedRunAt(t, r.pool, "LEGION-209", 3, stepPlace(2).StepPlace("a"), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleTester)),
		record.RunEntry{Entry: 1}, stepClock, false)
	if left.Role != claim.RoleTester {
		t.Fatalf("the run at place 2 under version 1 is %+v, want the tester's", left)
	}
	seedStepsPlan(t, r.pool, "LEGION-209", 3, "planner", "implementer", "tester")
	firstStep(t, r.pool, r.engine, "LEGION-209")
	issueStandsIn(t, r.pool, "LEGION-209", phase.Planning)
	mark := lastOutboxID(t, r.pool)
	r.person(t, "LEGION-209", "done")
	assertRetroOwed(t, r.pool, "LEGION-209", 3, mark)
}

func TestNativeRetroExpiryWaitsForAnEarlierExitThatArrivesLate(t *testing.T) {
	t.Parallel()
	tx, root, firstExit := retainedRetroExpiryFixture(t)
	ctx, closedAt := t.Context(), *root.ClosedOnChecksAt
	due := firstExit.Add(time.Hour)
	if ended, err := NativeRetroExpiryStands(ctx, tx, root, due, closedAt); ended || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("at expiry while the other exact exit is unresolved: expired %t, error %v; want the expiry to remain owed", ended, err)
	}
	if _, err := tx.Exec(ctx, `update task_agent_launches set ended_at = $1, retro_exited_at = $2 where session = 'second'`, due, closedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ended, err := NativeRetroExpiryStands(ctx, tx, root, due, closedAt); err != nil || !ended {
		t.Fatalf("after learning an earlier exit at the same expiry: expired %t, error %v; want the architect to expire now", ended, err)
	}
}

func TestAPendingFindingCannotWakeTheArchitectAfterItsLegacyLaunchIsReplaced(t *testing.T) {
	t.Parallel()
	tx, root, firstExit := retainedRetroExpiryFixture(t)
	ctx, closedAt := t.Context(), *root.ClosedOnChecksAt
	now := firstExit.Add(time.Minute)
	binding := retainedRetroBinding(t, tx)
	if _, err := tx.Exec(ctx, `update task_agent_launches set retro_exited_at = $1 where session = 'second'`, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update task_agent_launches set retro_exited_at = null, retro_exit_observed_at = ended_at,
		retro_finding_until = $1, retro_finding_close_at = $2 where session = 'first'`, firstExit.Add(30*time.Minute), closedAt); err != nil {
		t.Fatal(err)
	}
	if why, err := RetroWakeStands(ctx, tx, root, now, &closedAt, binding, firstExit.Add(30*time.Minute)); why != "" || err != nil {
		t.Fatalf("the authorized finding must first be able to start the architect: %q, %v", why, err)
	}
	if _, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
		select issue, task_key, attempt, launch + 1, claim_token, team_run from task_agent_launches where session = 'first'`); err != nil {
		t.Fatal(err)
	}
	if why, err := RetroWakeStands(ctx, tx, root, now, &closedAt, binding, firstExit.Add(30*time.Minute)); why == "" || err != nil {
		t.Fatalf("the previous launch's authorized finding stood after replacement: %q, %v", why, err)
	}
}

func TestAPendingFindingCannotWakeTheArchitectAfterItsTimedLaunchIsReplaced(t *testing.T) {
	t.Parallel()
	tx, root, firstExit := retainedRetroExpiryFixture(t)
	ctx, closedAt := t.Context(), *root.ClosedOnChecksAt
	binding := retainedRetroBinding(t, tx)
	due := firstExit.Add(time.Hour)
	if _, err := tx.Exec(ctx, `update task_agent_launches set ended_at = $1, retro_exited_at = $1 where session = 'second'`, closedAt.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	justBefore := due.Add(-time.Microsecond)
	if why, err := RetroWakeStands(ctx, tx, root, justBefore, &closedAt, binding, time.Time{}); why != "" || err != nil {
		t.Fatalf("the timed launch's finding did not stand before expiry: %q, %v", why, err)
	}
	if why, err := RetroWakeStands(ctx, tx, root, due, &closedAt, binding, time.Time{}); why == "" || err != nil {
		t.Fatalf("the timed launch's finding stood at expiry: %q, %v", why, err)
	}
	if _, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
		select issue, task_key, attempt, launch + 1, claim_token, team_run from task_agent_launches where session = 'first'`); err != nil {
		t.Fatal(err)
	}
	if why, err := RetroWakeStands(ctx, tx, root, justBefore, &closedAt, binding, time.Time{}); why == "" || err != nil {
		t.Fatalf("the replaced launch's historical execution end still authorized its finding: %q, %v", why, err)
	}
	for _, at := range []time.Time{justBefore, due} {
		var holds bool
		if err := tx.QueryRow(ctx, `select `+pods.NativeRetroPodHoldsSQL("$1", "$2::timestamptz"), root.Key, at).Scan(&holds); err != nil || holds {
			t.Fatalf("superseded launch still held the root pod and delayed cleanup: %t, %v", holds, err)
		}
	}
}

func TestAReusedRetroSessionKeepsOnlyTheCurrentLaunchPublication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		sameAttempt bool
	}{{"another-attempt", false}, {"same-attempt", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tx, root, priorEnd := retainedRetroExpiryFixture(t)
			ctx, closedAt := t.Context(), *root.ClosedOnChecksAt
			publishedAt := priorEnd.Add(time.Minute)
			observedEnd := publishedAt.Add(time.Minute)
			deadline := publishedAt.Add(30 * time.Minute)

			var binding string
			if err := tx.QueryRow(ctx, `with resumed as (
				insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, team_run,
					process_generation, process_locator, ended_at, retro_exit_observed_at)
				select issue, task_key, case when $1 then attempt else gen_random_uuid() end, launch + 1,
					claim_token, session, team_run, process_generation + 1, '{"incarnation":"resumed"}', $2, $2
				from task_agent_launches where session = 'first' returning *
			), associated as (
				insert into native_retros_at_close (issue, closed_at, task_key, attempt, team_run, architect, session)
				select issue, $3, task_key, attempt, team_run, 'legion-legion-legion-208-architect', 'architect'
				from resumed on conflict do nothing
			)
			select binding_id::text from resumed`, tc.sameAttempt, observedEnd, closedAt).Scan(&binding); err != nil {
				t.Fatal(err)
			}
			staleAt := priorEnd.Add(-time.Millisecond)
			if kept, err := store.KeepNativeRetroPublication(ctx, tx, root.Key, "first", closedAt, staleAt, deadline); err != nil || kept {
				t.Fatalf("the previous launch's publication was kept for the resumed session: %t, %v", kept, err)
			}
			if kept, err := store.KeepNativeRetroPublication(ctx, tx, root.Key, "first", closedAt, publishedAt, deadline); err != nil || !kept {
				t.Fatalf("the resumed launch's own publication was refused: %t, %v", kept, err)
			}
			receipt := record.NativeRetroPublication{Session: "first", At: publishedAt, Retained: true}
			if chosen, pending, err := record.NativeRetroWakeStatus(ctx, tx, root.Key, observedEnd, closedAt, "", receipt); err != nil || chosen != binding || pending {
				t.Fatalf("the resumed launch's retained finding selected %q, pending %t, error %v; want %q", chosen, pending, err, binding)
			}
			stale := record.NativeRetroPublication{Session: "first", At: staleAt}
			if _, err := tx.Exec(ctx, `update task_agent_launches set retro_exited_at = ended_at where binding_id = $1`, binding); err != nil {
				t.Fatal(err)
			}
			if chosen, _, err := record.NativeRetroWakeStatus(ctx, tx, root.Key, observedEnd, closedAt, "", stale); err != nil || chosen == binding {
				t.Fatalf("the previous launch's publication selected the resumed launch's timed authority: %q, %v", chosen, err)
			}
			if why, err := RetroWakeStands(ctx, tx, root, deadline, &closedAt, binding, deadline); why == "" || err != nil {
				t.Fatalf("the resumed launch's timed end extended an expired kept copy: %q, %v", why, err)
			}
			if _, err := tx.Exec(ctx, `update task_agent_launches set retro_exited_at = null where binding_id = $1`, binding); err != nil {
				t.Fatal(err)
			}
			if why, err := RetroWakeStands(ctx, tx, root, deadline.Add(-time.Microsecond), &closedAt, binding, deadline); why != "" || err != nil {
				t.Fatalf("the resumed launch lost its wake before the original retention ended: %q, %v", why, err)
			}
			if why, err := RetroWakeStands(ctx, tx, root, deadline, &closedAt, binding, deadline); why == "" || err != nil {
				t.Fatalf("the resumed launch's wake stood at the original retention deadline: %q, %v", why, err)
			}
			laterAt, laterDeadline := publishedAt.Add(time.Second), deadline.Add(time.Second)
			if kept, err := store.KeepNativeRetroPublication(ctx, tx, root.Key, "first", closedAt, laterAt, laterDeadline); err != nil || !kept {
				t.Fatalf("a second live copy from the same launch did not stand: %t, %v", kept, err)
			}
			if why, err := RetroWakeStands(ctx, tx, root, deadline, &closedAt, binding, deadline); why != "" || err != nil {
				t.Fatalf("the expired first copy hid a second live copy from this launch: %q, %v", why, err)
			}
			if why, err := RetroWakeStands(ctx, tx, root, laterDeadline, &closedAt, binding, deadline); why == "" || err != nil {
				t.Fatalf("the wake stood after both copies expired: %q, %v", why, err)
			}
		})
	}
}

func TestAReusedRetroAttemptKeepsOnlyAReceiptForTheCurrentClose(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name  string
		exact bool
	}{{"untimed", false}, {"timed", true}} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			tx, root, ended := retainedRetroExpiryFixture(t)
			ctx, closeAt := t.Context(), *root.ClosedOnChecksAt
			oldClose := closeAt.Add(-10 * time.Minute)
			if _, err := tx.Exec(ctx, `insert into native_retros_at_close (issue, closed_at, task_key, attempt, team_run, architect, session)
				select issue, $1, task_key, attempt, team_run, architect, session from native_retros_at_close
				where attempt = (select attempt from task_agent_launches where session = 'first')`, oldClose); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `update task_agent_launches set retro_exit_observed_at = ended_at,
				retro_exited_at = case when $1 then ended_at end, retro_finding_close_at = $2,
				retro_finding_until = $2::timestamptz + interval '1 hour' where session = 'first'`, arm.exact, oldClose); err != nil {
				t.Fatal(err)
			}
			binding := retainedRetroBinding(t, tx)
			for _, receipt := range []struct {
				at   time.Time
				owns bool
			}{{closeAt.Add(-time.Minute), false}, {closeAt.Add(time.Minute), true}} {
				proven, err := store.KeepNativeRetroPublication(ctx, tx, root.Key, "first", closeAt, receipt.at, receipt.at.Add(time.Hour))
				if err != nil || proven != receipt.owns {
					t.Fatalf("publication %s from Close %s kept = %t, want %t: %v", receipt.at, closeAt, proven, receipt.owns, err)
				}
				chosen, pending, err := record.NativeRetroWakeStatus(ctx, tx, root.Key, ended, closeAt, "",
					record.NativeRetroPublication{Session: "first", At: receipt.at, Retained: proven})
				if err != nil || pending || (chosen == binding) != receipt.owns {
					t.Fatalf("publication %s from Close %s chose %q with pending %t and error %v; matching binding wanted %t",
						receipt.at, closeAt, chosen, pending, err, receipt.owns)
				}
			}
		})
	}
}

func retainedRetroBinding(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var binding string
	if err := tx.QueryRow(t.Context(), `select binding_id::text from task_agent_launches where session = 'first'`).Scan(&binding); err != nil {
		t.Fatal(err)
	}
	return binding
}

func retainedRetroExpiryFixture(t *testing.T) (pgx.Tx, record.Issue, time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := migratedPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	const key = "LEGION-208"
	if _, err := tx.Exec(ctx, `
		insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Delivered root', 'done', 1, 'done', 'done', 'U', 1);
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
			('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 1, 'architect', '', 'idle', 0, 0, 0, 0);
		insert into task_issue_custody (issue) values ('LEGION-208');
		insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, team_run, process_generation, process_locator)
			select issue, 'generated/retro/1/default/' || name, gen_random_uuid(), 1, 'retro-' || name, name, team_run, 2,
				jsonb_build_object('incarnation', name)
			from task_issue_custody cross join (values ('first'), ('second')) as retros(name);
		insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'native_retro_exit_check', issue, jsonb_build_object('bindingID', binding_id::text, 'generation', process_generation), 0, now(), ''
			from task_agent_launches where session = 'second';`); err != nil {
		t.Fatal(err)
	}
	closedAt := stepClock
	firstExit := closedAt.Add(2 * time.Minute)
	for _, stmt := range []struct {
		sql string
		at  time.Time
	}{
		{`update issues set closed_on_checks_at = $1 where key = 'LEGION-208'`, closedAt},
		{`insert into native_retros_at_close (issue, closed_at, task_key, attempt, team_run, architect, session)
			select issue, $1, task_key, attempt, team_run, 'legion-legion-legion-208-architect', 'architect' from task_agent_launches`, closedAt},
		{`update task_agent_launches set ended_at = $1, retro_exited_at = $1 where session = 'first'`, firstExit},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, stmt.at); err != nil {
			t.Fatal(err)
		}
	}
	return tx, record.Issue{Key: key, Tree: key, Status: record.DoneStatus, ClosedOnChecksAt: &closedAt}, firstExit
}
