package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPlanTaskAttestsMigrationKeepsTheOldImplementationInputs(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, planTaskAttestsVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the integration', 'testing', 1, 'in_progress', 'A', 1)`,
		`insert into run_retros (issue, generation, tree, started_at, task_attestations)
			values ('LEGION-208', 1, 'LEGION-208', now(), true)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
			('LEGION-208', 0, 1, 'owner', 'integration-plan', 'owner', now()),
			('LEGION-208', 1, 1, 'owner', 'integration-plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position) values
			('LEGION-208', 0, 'c', 1, 'Earlier test with no inputs.', '{}', 'done', '', 0),
			('LEGION-208', 0, 'unrelated', 1, 'Earlier implementation.', '{}', 'done', '', 0),
			('LEGION-208', 1, 'd', 1, 'Build D.', '{}', 'done', '', 0),
			('LEGION-208', 1, 'base', 1, 'Build the base of A.', '{}', 'done', '', 0),
			('LEGION-208', 1, 'b', 1, 'Build B.', '{}', 'done', '', 0),
			('LEGION-208', 1, 'a', 1, 'Build A.', '{base}', 'done', '', 0),
			('LEGION-208', 1, 'n', 1, 'Read D with B.', '{d,b}', 'done', '', 0),
			('LEGION-208', 1, 'c', 1, 'Test the combined work.', '{n,b,a,unrelated}', 'running', 'step', 1)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-208', 0, 'c', 1, 'tester', 'testing'),
			('LEGION-208', 0, 'unrelated', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'd', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'base', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'b', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'a', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'n', 1, 'analyst', 'planning'),
			('LEGION-208', 1, 'c', 1, 'tester', 'testing')`)
	if got := migrateThrough(t, st, planTaskAttestsVersion); got != 1 {
		t.Fatalf("the upgrade applied %d migrations, want one", got)
	}
	want := []string{
		"0/c={}:true", "0/unrelated=NULL:false",
		"1/a=NULL:false", "1/b=NULL:false", "1/base=NULL:false", "1/c={a,b,d}:true", "1/d=NULL:false", "1/n={b,d}:true",
	}
	if got := rowsAsText(t, st, `select generation || '/' || task || '=' || coalesce(attests::text, 'NULL')
		|| ':' || coalesce(to_jsonb(t)->>'attests_from_needs', 'NULL') from plan_tasks t order by generation, task`); !slices.Equal(got, want) {
		t.Fatalf("legacy selections and backfill flags = %q, want %q", got, want)
	}
	// The backfill above runs on the old schema. The current reader also needs these later
	// columns to read the migrated plan.
	applyVersion(t, st, carriedTaskAttestationsVersion)
	applyVersion(t, st, startFreshVersion)
	applyVersion(t, st, taskMergerDebtsVersion)
	applyVersion(t, st, planNeedsRecordedVersion)
	applyVersion(t, st, taskStartedBaseVersion)
	applyVersion(t, st, taskWasOnMainVersion)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		planned, err := record.NewStore().Plan(ctx, tx, "LEGION-208", 1)
		if err != nil {
			return err
		}
		if planned == nil || !planned.TaskAttestations {
			t.Fatal("record did not read the running plan in task attestation mode")
		}
		task, ok := planned.TaskOf("c")
		if !ok || !slices.Equal(task.Attests, []string{"a", "b", "d"}) {
			t.Fatalf("record read c's stored attestation targets as %v, want [a b d]", task.Attests)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := runWayBack(t, st, wayBackOf(t, planTaskAttestsVersion, "explicit attests")); err != nil {
		t.Fatalf("the way back refused the running plan with its legacy selection: %v", err)
	}
	if got := timesRecorded(t, st, planTaskAttestsVersion); got != 0 {
		t.Fatalf("version rows after the way back = %d, want none", got)
	}
}

func TestThePlanTaskAttestsWayBackWaitsForFrozenAttempts(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, planTaskAttestsVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the integration', 'testing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 1, 1, 'owner', 'integration-plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position) values
			('LEGION-208', 1, 'a', 1, 'Build A.', '{}', null, 'done', 'step', 1),
			('LEGION-208', 1, 'b', 1, 'Build B.', '{}', null, 'done', 'step', 1),
			('LEGION-208', 1, 'c', 1, 'Test A with B.', '{a,b}', '{a,b}', 'running', 'step', 1)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-208', 1, 'a', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'b', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'c', 1, 'tester', 'testing')`,
		`update plan_tasks set attempt_attests = '{a}' where task = 'c'`)

	back := wayBackOf(t, planTaskAttestsVersion, "explicit attests")
	var pgErr *pgconn.PgError
	if err := runWayBack(t, st, back); !errors.As(err, &pgErr) || pgErr.Code != "P0001" ||
		pgErr.Message != "finish or cancel attempts whose attestation targets change on rollback" {
		t.Fatalf("the way back returned %v while c still attests only a, want an attempt refusal", err)
	}
	execAll(t, st, `update plan_tasks set state = 'done' where task = 'c'`)
	if err := runWayBack(t, st, back); err != nil {
		t.Fatalf("the way back refused a finished attempt: %v", err)
	}
	const column = `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'attempt_attests'`
	if got := rowsAsText(t, st, column); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("frozen-target columns after the way back = %q, want none", got)
	}
}

func TestThePlanTaskAttestsWayBackWaitsForReplay(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, planTaskAttestsVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the replay', 'testing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 1, 1, 'owner', 'replay-plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position, attestation_replay_place)
			values ('LEGION-208', 1, 'c', 1, 'Test before implementing.', '{}', null, 'running', 'step', 1, 2)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-208', 1, 'c', 1, 'tester', 'testing'),
			('LEGION-208', 1, 'c', 2, 'implementer', 'implementation')`)
	back := wayBackOf(t, planTaskAttestsVersion, "explicit attests")
	var pgErr *pgconn.PgError
	if err := runWayBack(t, st, back); !errors.As(err, &pgErr) || pgErr.Code != "P0001" ||
		pgErr.Message != "finish or cancel active attestation replays before rollback" {
		t.Fatalf("the way back returned %v during the replay, want a replay refusal", err)
	}
	execAll(t, st, `update plan_tasks set state = 'passed', position = 2, attestation_replay_place = 0 where task = 'c'`)
	if err := runWayBack(t, st, back); err != nil {
		t.Fatalf("the way back refused after the replay returned to the completed step: %v", err)
	}
	const column = `select count(*)::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'attestation_replay_place'`
	if got := rowsAsText(t, st, column); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("replay columns after the way back = %q, want none", got)
	}
}

func TestThePlanTaskAttestsWayBackComparesEffectiveTargets(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, planTaskAttestsVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the integration', 'testing', 1, 'in_progress', 'A', 1)`,
		`insert into run_retros (issue, generation, tree, started_at, task_attestations)
			values ('LEGION-208', 1, 'LEGION-208', now(), true)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 1, 1, 'owner', 'integration-plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position) values
			('LEGION-208', 1, 'a', 1, 'Build A.', '{}', 'done', 'step', 1),
			('LEGION-208', 1, 'b', 1, 'Build B.', '{}', 'done', 'step', 1),
			('LEGION-208', 1, 'c', 1, 'Test A with B.', '{a,b}', 'running', 'step', 1)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-208', 1, 'a', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'b', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'b', 2, 'tester', 'testing'),
			('LEGION-208', 1, 'c', 1, 'tester', 'testing')`)
	if got := rowsAsText(t, st, `select coalesce(attests::text, 'NULL') from plan_tasks where task = 'c'`); !slices.Equal(got, []string{"NULL"}) {
		t.Fatalf("new plan's selection = %q, want NULL", got)
	}
	back := wayBackOf(t, planTaskAttestsVersion, "explicit attests")
	refuse := func(selection string) {
		t.Helper()
		var pgErr *pgconn.PgError
		if err := runWayBack(t, st, back); !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
			t.Fatalf("the way back returned %v for %s, want a refusal", err, selection)
		}
	}
	refuse("a null list")
	execAll(t, st, `update plan_tasks set attests = '{a}' where task = 'c'`)
	refuse("an explicit subset")
	execAll(t, st, `update plan_tasks set attests = '{b,missing,c,a}' where task = 'c'`)
	execAll(t, st, `update plan_tasks set attests = '{b,missing,c}' where task = 'b'`)
	if err := runWayBack(t, st, back); err != nil {
		t.Fatalf("the way back refused equal effective targets listed in a different order: %v", err)
	}
}

func TestThePlanTaskAttestsWayBackWaitsForAnImplementingAttester(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, planTaskAttestsVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-208', 'LEGION-208', 'LEGION', 'Test the integration', 'testing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-208', 1, 1, 'owner', 'integration-plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position) values
			('LEGION-208', 1, 'a', 1, 'Build A.', '{}', null, 'done', '', 0),
			('LEGION-208', 1, 'b', 1, 'Build B and test it with A.', '{a}', '{a}', 'running', 'step', 2)`,
		`insert into plan_steps (issue, generation, task, position, role, type) values
			('LEGION-208', 1, 'a', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'b', 1, 'implementer', 'implementation'),
			('LEGION-208', 1, 'b', 2, 'tester', 'testing')`)
	back := wayBackOf(t, planTaskAttestsVersion, "explicit attests")
	var pgErr *pgconn.PgError
	if err := runWayBack(t, st, back); !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("the way back returned %v while B can still attest A, want a refusal", err)
	}
	if got := rowsAsText(t, st, `select attests_from_needs::text from plan_tasks where task = 'b'`); !slices.Equal(got, []string{"false"}) {
		t.Fatalf("new task's backfill flag = %q, want false", got)
	}
	execAll(t, st, `update plan_tasks set state = 'done' where task = 'b'`)
	if err := runWayBack(t, st, back); err != nil {
		t.Fatalf("the way back refused the finished plan: %v", err)
	}
}

func TestThePlanTaskAttestsWayBackWaitsForThePlanToDrain(t *testing.T) {
	t.Parallel()
	type planRows struct {
		generation, version, givenSecondsLater int
		a, b, integration                      string
		changesTargets                         bool
	}
	const (
		applies = iota
		finish
		giveAtZero
		giveAtCurrent
		passOverEarlier
		leaveWithEarlier
	)
	waitingAtZero := planRows{0, 1, 0, "waiting", "waiting", "waiting", true}
	waitingCopy := planRows{1, 1, 0, "waiting", "waiting", "waiting", true}
	doneCopy := planRows{1, 1, 0, "done", "done", "done", true}
	for _, tc := range []struct {
		name, phase       string
		generation, drain int
		regive            bool
		plans             []planRows
	}{
		{"running integration", "testing", 1, finish, false, []planRows{{1, 1, 0, "done", "done", "running", true}}},
		{"done integration beside a waiting task", "testing", 1, finish, false, []planRows{{1, 1, 0, "done", "waiting", "done", true}}},
		{"plan registered before the issue", "", 0, giveAtZero, false, []planRows{waitingAtZero}},
		{"generation zero plan before the recorded issue takes its first step", "admitted", 1, giveAtCurrent, false, []planRows{waitingAtZero}},
		{"drained plan carried from generation zero", "testing", 1, applies, false, []planRows{waitingAtZero, doneCopy}},
		{"drained plan carried on orphan readmission", "testing", 2, applies, false, []planRows{
			{1, 1, 0, "done", "done", "running", true}, {2, 1, 0, "done", "done", "done", true},
		}},
		{"selected current plan supersedes generation zero", "testing", 1, applies, false, []planRows{
			waitingAtZero, {1, 2, 1, "done", "done", "done", false},
		}},
		{"newer plan at the issue generation still changes targets", "admitted", 1, finish, false, []planRows{
			waitingAtZero, {1, 2, 1, "waiting", "waiting", "waiting", true},
		}},
		{"first step passes over the earlier owner's current plan", "admitted", 1, passOverEarlier, false, []planRows{
			waitingAtZero, {1, 2, 1, "waiting", "waiting", "waiting", false},
		}},
		{"backlog ends the block before the first step", "admitted", 1, leaveWithEarlier, false, []planRows{
			waitingAtZero, {1, 2, 1, "waiting", "waiting", "waiting", false},
		}},
		{"drained copy given again", "testing", 1, applies, true, []planRows{waitingAtZero, doneCopy}},
		{"unfinished copy given again", "testing", 1, finish, true, []planRows{waitingAtZero, waitingCopy}},
		{"parked child's newer generation zero plan beside an older carry", "done", 1, giveAtZero, false, []planRows{
			{generation: 0, version: 1}, {0, 2, 1, "waiting", "waiting", "waiting", true}, doneCopy,
		}},
		{"first step can take a plan from a generation the issue left", "admitted", 2, giveAtCurrent, false, []planRows{doneCopy}},
		{"a current plan does not clear the block before the first step", "awaiting_person", 2, finish, false, []planRows{
			doneCopy, {2, 2, 1, "waiting", "waiting", "waiting", false},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := emptyStore(t)
			migrateThrough(t, st, planTaskAttestsVersion)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := st.Pool().Exec(t.Context(), sql, args...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			const issue = "LEGION-208"
			tree, status, giver := issue, "in_progress", "legion-legion-legion-208-architect"
			if tc.phase == "done" {
				tree, status, giver = "LEGION-207", "backlog", "legion-legion-legion-207-architect"
			}
			if tc.generation != 0 {
				exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, awaiting_ask)
					values ($1, $2, 'LEGION', 'Test the integration', $3, $4, $5, 'A', 1,
						case when $3 = 'awaiting_person' then 'test-ask' end)`,
					issue, tree, tc.phase, tc.generation, status)
			}
			var givenAt time.Time
			if err := st.Pool().QueryRow(t.Context(), `select now()`).Scan(&givenAt); err != nil {
				t.Fatal(err)
			}
			give := func(p planRows, giver string) {
				t.Helper()
				exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					values ($1, $2, $3, 'owner', 'integration-plan', $4, $5)`,
					issue, p.generation, p.version, giver,
					givenAt.Add(time.Duration(p.givenSecondsLater)*time.Second))
				if p.integration == "" {
					return
				}
				kind, position := "", 0
				if p.integration == "running" || p.integration == "done" {
					kind, position = "step", 1
				}
				exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, state, running_kind, position) values
					($1, $2, 'a', $3, 'Build A.', '{}', null, $4, '', 0),
					($1, $2, 'b', $3, 'Build B.', '{}', null, $5, '', 0),
					($1, $2, 'integration', $3, 'Test A with B.', '{a,b}', case when $6 then '{a}'::text[] else '{a,b}'::text[] end, $7, $8, $9)
					on conflict (issue, generation, task) do update set
						plan_version = excluded.plan_version, attests = excluded.attests`,
					issue, p.generation, p.version, p.a, p.b, p.changesTargets, p.integration, kind, position)
				exec(`insert into plan_steps (issue, generation, task, position, role, type) values
					($1, $2, 'a', 1, 'implementer', 'implementation'),
					($1, $2, 'b', 1, 'implementer', 'implementation'),
					($1, $2, 'b', 2, 'tester', 'testing'),
					($1, $2, 'integration', 1, 'tester', 'testing')
					on conflict (issue, generation, task, position) do nothing`, issue, p.generation)
			}
			var wantSelection, wantAfter []string
			for _, p := range tc.plans {
				planGiver := giver
				if (tc.drain == passOverEarlier || tc.drain == leaveWithEarlier) && p.generation == tc.generation {
					planGiver = "legion-legion-legion-207-architect"
				}
				give(p, planGiver)
				if p.integration != "" {
					selection := "{a,b}"
					if p.changesTargets {
						selection = "{a}"
					}
					wantSelection = append(wantSelection, selection)
					wantAfter = append(wantAfter, "{a,b}")
				}
			}
			if tc.regive {
				exec(`update issue_plans set earlier_givers = earlier_givers || given_by, given_by = $3, given_at = $4
					where issue = $1 and generation = $2 and version = 1`,
					issue, tc.generation, "legion-legion-legion-208-sub-owner", givenAt.Add(time.Second))
			}
			const cols = `select column_name from information_schema.columns where table_schema = current_schema()
				and table_name = 'plan_tasks' and column_name in ('attests', 'attests_from_needs') order by column_name`
			const selection = `select coalesce(attests::text, 'NULL') from plan_tasks where task = 'integration' order by generation`
			if got := rowsAsText(t, st, selection); !slices.Equal(got, wantSelection) {
				t.Fatalf("the integration tasks before rollback select %q, want %q", got, wantSelection)
			}
			back := wayBackOf(t, planTaskAttestsVersion, "the release that stores explicit attests")
			refuse := func() {
				t.Helper()
				const tasks = `select to_jsonb(t)::text from plan_tasks t order by generation, task`
				before := rowsAsText(t, st, tasks)
				const refusal = "ERROR: finish or cancel plans whose attestation targets change on rollback (SQLSTATE P0001)"
				if err := runWayBack(t, st, back); err == nil || err.Error() != refusal {
					t.Fatalf("the way back returned %v, want %q; attests columns after the attempt = %q, version rows = %d",
						err, refusal, rowsAsText(t, st, cols), timesRecorded(t, st, planTaskAttestsVersion))
				}
				if got := rowsAsText(t, st, tasks); !slices.Equal(got, before) {
					t.Fatalf("the refused way back changed plan tasks: got %q, want %q", got, before)
				}
				if got := timesRecorded(t, st, planTaskAttestsVersion); got != 1 {
					t.Fatalf("version rows after refusal = %d, want one", got)
				}
			}
			finishCurrent := func() {
				t.Helper()
				exec(`update plan_tasks set state = 'done' where issue = $1 and generation = $2`, issue, tc.generation)
				exec(`update issues set phase = 'done', awaiting_ask = null where key = $1`, issue)
			}
			if tc.drain != applies {
				refuse()
				switch tc.drain {
				case finish:
					finishCurrent()
				case giveAtZero:
					give(planRows{0, 3, 2, "waiting", "waiting", "waiting", false}, giver)
				case giveAtCurrent:
					give(planRows{tc.generation, 3, 2, "waiting", "waiting", "waiting", false}, giver)
					wantAfter = append(wantAfter, "{a,b}")
					refuse()
					finishCurrent()
				case passOverEarlier:
					exec(`delete from issue_plans where issue = $1 and generation = $2`, issue, tc.generation)
					give(planRows{tc.generation, 1, 0, "waiting", "waiting", "waiting", true}, giver)
					finishCurrent()
				case leaveWithEarlier:
					exec(`update plan_tasks set state = 'left' where issue = $1 and generation = $2`, issue, tc.generation)
					exec(`update issues set phase = 'done', status = 'backlog' where key = $1`, issue)
				}
			}
			if err := runWayBack(t, st, back); err != nil {
				t.Fatalf("the way back with no blocking plan: %v", err)
			}
			if got := rowsAsText(t, st, cols); len(got) != 0 {
				t.Fatalf("attests columns after the way back = %q, want none", got)
			}
			if got := timesRecorded(t, st, planTaskAttestsVersion); got != 0 {
				t.Fatalf("version rows after the way back = %d, want none", got)
			}
			if got := migrateThrough(t, st, planTaskAttestsVersion); got != 1 {
				t.Fatalf("the roll forward applied %d migrations, want this one again", got)
			}
			if got := rowsAsText(t, st, selection); !slices.Equal(got, wantAfter) {
				t.Fatalf("the integration tasks after rolling forward select %q, want %q", got, wantAfter)
			}
		})
	}
}
