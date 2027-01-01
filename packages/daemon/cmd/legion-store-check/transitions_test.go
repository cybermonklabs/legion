package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func migrationSQL(t *testing.T, name string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if migrationName(migration) == name {
			return migration.SQL + fmt.Sprintf("\ninsert into schema_version (version) values (%d);", migration.Version)
		}
	}
	t.Fatalf("the build has no migration %s", name)
	return ""
}

func TestAnOpenRetroOfATaskWhoseRunNeverOpenedOneIsRefused(t *testing.T) {
	t.Parallel()
	const timer = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('retro_bound', 'FIX-1', '{"generation":1,"task":"default"}', 0, now(), '');`
	const retro = `insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
		values ('FIX-1', 1, 'default', 'FIX-1', now(), now(), now() + interval '1 day', 'legion-fix-fix-1-implementer', 0, %ENDED%);`
	for name, c := range map[string]struct {
		ended string
		ok    bool
	}{
		"it is open":  {"null, '', ''", false},
		"it is ended": {"now(), 'passed', 'report'", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, "set role "+storeOwner+";"+migrationSQL(t, "task_retros")+strings.ReplaceAll(retro, "%ENDED%", c.ended)+timer)
			o := rehearse(t, store, options{}, "diff")
			if c.ok {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "kind=retro_bound", "1 row(s) (FIX-1), hold (outbox.retro_bound)")
		})
	}
}

const joining = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo)
	values ('FIX-6', 'FIX-6', 'FIX', 'joining', 'implementing', 1, 'in_progress', 'f', 16, 'admitted', 'acme/widgets', 'acme/widgets');
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values ('FIX-6', 1, 1, 'default', 'a-FIX-6', 'seed', now());
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch, passed_head) values ('FIX-6', 1, 'prior', 1, 'built', '%PRIOR%', 'legion/FIX-6-prior', repeat('3', 40));
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch, running_kind, position, needs, step_wait, step_wait_since, join_attempt)
	values ('FIX-6', 1, 'joiner', 1, 'waiting', 'running', 'legion/FIX-6-joiner', 'step', 1, '{prior}', 'join', now(), 1);
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) select 'FIX-6', 1, task, 1, '%ROLE%', '%TYPE%', '', '%ROLE%' from plan_tasks where issue = 'FIX-6';
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('task_branch', 'FIX-6',
	jsonb_build_object('generation', 1, 'task', 'joiner', 'attempt', %ATTEMPT%) || %HEADS%, 0, now(), '');`

func TestATaskThatWaitsForItsSavedInputsIsRefusedWhereTheyAreLost(t *testing.T) {
	t.Parallel()
	const heads = `jsonb_build_object('heads', jsonb_build_object('legion/FIX-6-prior', repeat('3', 40)))`
	fill := func(prior, role, kind, attempt, heads string) string {
		return strings.NewReplacer("%PRIOR%", prior, "%ROLE%", role, "%TYPE%", kind, "%ATTEMPT%", attempt, "%HEADS%", heads).Replace(joining)
	}
	const runs = `update plan_tasks set running_kind = 'step', position = 1, passed_head = '' where issue = 'FIX-6' and task = 'prior';`
	const started = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, locator)
		values ('legion-fix-fix-6-implementer', 'fix', 'FIX-6', 'FIX-6', 'implementer', 1, 'session-9', 'file-9', 'idle', 0, 0, 0, 0,
			'{"runtime":"tmux","claim":"legion-fix-fix-6-implementer","incarnation":"i-9","tmux":{"window":"@9","pane":"%9"}}');
	update claims set serving_generation = 1, served_entry = 1, given_entry = 1 where issue = 'FIX-6';
	insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task)
		values ('FIX-6', 'prior', 'step', 1, 1, 'legion-fix-fix-6-implementer', now(), 'open', 1, 1, 'legion/FIX-6-prior', 'implementer', 'build it');`
	const passed = `insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task, end_commit, record)
		values ('FIX-6', 'prior', 'step', 1, 1, 'legion-fix-fix-6-tester', now(), 'ended', 1, 1, 'legion/FIX-6-prior', 'tester', 'test it', repeat('3', 40),
			'{"id":"` + uuidA + `","session":"session-9","result":"passed"}');`
	waits := strings.Replace(fill("running", "implementer", "implementation", "1", "'{}'"), "insert into plan_steps", runs+" insert into plan_steps", 1)
	const done = `update issues set phase = 'done', status = 'done', issue_state = 'done' where key = 'FIX-6';`
	for name, c := range map[string]struct {
		sql           string
		held, refused bool
	}{
		"a producer's inputs, which one migration archives where the next does not look": {fill("passed", "implementer", "implementation", "1", heads), true, true},
		"a verifier's inputs, which stay with its task":                                  {fill("passed", "tester", "testing", "1", heads) + passed, false, false},
		"inputs that are not there yet":                                                  {waits + started, false, false},
		"inputs in an issue that is done, which no import takes over":                    {fill("passed", "tester", "testing", "1", heads) + passed + done, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "read")
			if !c.held {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "kind=task_branch", "FIX-6", "hold (outbox.task_branch)")
			if c.refused {
				requireRefused(t, o, "read", "the new build refuses the imported task workflow: a value that the build refuses (legacy_inputs_", "FIX-6")
			}
		})
	}
}

func TestATaskWithTwoInputsIsRefusedWhereOneOfThemIsLostOrAnother(t *testing.T) {
	t.Parallel()
	const both = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch, passed_head) values ('FIX-6', 1, 'second', 1, 'built', 'passed', 'legion/FIX-6-second', repeat('4', 40));
		insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values ('FIX-6', 1, 'second', 1, 'tester', 'testing', '', 'tester');
		update plan_tasks set needs = '{prior,second}' where issue = 'FIX-6' and task = 'joiner';`
	saved := strings.NewReplacer("%PRIOR%", "passed", "%ROLE%", "tester", "%TYPE%", "testing", "%ATTEMPT%", "1",
		"%HEADS%", `jsonb_build_object('heads', jsonb_build_object('legion/FIX-6-prior', repeat('3', 40), 'legion/FIX-6-second', repeat('4', 40)))`).Replace(joining) + both
	const joined = `update plan_tasks set joined_inputs = %INPUTS% where issue = 'FIX-6' and task = 'joiner';`
	for name, c := range map[string]struct{ now string }{
		"both stay":                 {""},
		"one is gone":               {`joined_inputs - 'second'`},
		"one is that of the other":  {`jsonb_build_object('prior', repeat('3', 40), 'second', repeat('3', 40))`},
		"the two have changed over": {`jsonb_build_object('prior', repeat('4', 40), 'second', repeat('3', 40))`},
		"a third one is there":      {`joined_inputs || jsonb_build_object('third', repeat('3', 40))`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, saved)
			if c.now == "" {
				requireOK(t, rehearse(t, store, options{}, "diff"))
				return
			}
			o := rehearse(t, store, losingAtTheEnd(t, strings.ReplaceAll(joined, "%INPUTS%", c.now)), "diff")
			requireRefused(t, o, "diff", "outbox deleted kind=task_branch", "FIX-6", "hold (outbox.task_branch)")
			requireRefused(t, o, "diff", "plan_tasks changed [joined_inputs", "FIX-6", "hold (plan_tasks.joined_inputs)")
		})
	}
}

func TestARunningStepThatWasNeverStartedIsRefused(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, "delete from step_starts where issue = 'FIX-5'; delete from phases where issue = 'FIX-5'")
	requireRefused(t, rehearse(t, store, options{}, "read"), "read", "the import gives a running step no attempt, so the new daemon does not carry it on", "FIX-5")
}

func TestAnEarlierGenerationsRunDoesNotStandForARunningStep(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `update issues set generation = 2 where key = 'FIX-5';
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) select issue, 2, version, source, artifact_id, given_by, given_at from issue_plans where issue = 'FIX-5';
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, steps_by_default)
			select issue, 2, task, plan_version, block_text, state, running_kind, position, steps_by_default from plan_tasks where issue = 'FIX-5';
		insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) select issue, 2, task, position, role, type, agent_key, agent from plan_steps where issue = 'FIX-5';
		delete from issue_plans where issue = 'FIX-5' and generation = 1;
		update step_starts set run = 'ended' where issue = 'FIX-5';
		delete from phases where issue = 'FIX-5'`)
	requireRefused(t, rehearse(t, store, options{}, "read"), "read", "the import gives a running step no attempt, so the new daemon does not carry it on", "FIX-5")
}

func TestARunOfAStoppedTaskIsRefused(t *testing.T) {
	t.Parallel()
	const sibling = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, block_id, needs, steps_by_default) values ('FIX-1', 1, 'other', 1, 'another task', 'stopped', 'block-2', '{default}', true);
		insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) select issue, generation, 'other', position, role, type, agent_key, agent from plan_steps where issue = 'FIX-1' and task = 'default';
		update plan_tasks set block_id = 'block-1' where issue = 'FIX-1' and task = 'default';
		update step_starts set block_id = '%RUN%' where issue = 'FIX-1' and run = 'open';`
	for name, c := range map[string]struct {
		run string
		ok  bool
	}{
		"the run is of the task that works":   {"block-1", true},
		"the run is of its stopped neighbour": {"block-2", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, strings.ReplaceAll(sibling, "%RUN%", c.run))
			o := rehearse(t, store, options{}, "read")
			if c.ok {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "read", "has no task that the new daemon works on, so nobody takes its report", "FIX-1")
		})
	}
}

func TestATimedWakeIsExcusedOnlyWhereItsAgentHasAnOpenRun(t *testing.T) {
	t.Parallel()
	const armed = `insert into pod_wake_backstops (project, issue, role, due_at, claim, fired) values ('fix', 'FIX-1', '%ROLE%', now(), '%CLAIM%', false);`
	const queued = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'FIX-1', '{"op":"start","tree":"FIX-1","role":"%ROLE%","generation":1,"wakeKind":"backstop"}', 0, now(), '');`
	for name, c := range map[string]struct{ sql, role, claim, held string }{
		"armed, and the agent works":                           {armed, "implementer", "legion-fix-fix-1-implementer", ""},
		"armed, and the agent has no run":                      {armed, "tester", "legion-fix-fix-1-tester", "hold (pod_wake_backstops.armed)"},
		"armed, names no agent, and its role's own works":      {armed, "implementer", "", ""},
		"armed, names no agent, and its role's own has no run": {armed, "tester", "", "hold (pod_wake_backstops.armed)"},
		"queued, and the agent works":                          {queued, "implementer", "", ""},
		"queued, and the agent has no run":                     {queued, "tester", "", "hold (outbox.backstop-start)"},
		"queued, for a role that has no agent":                 {queued, "merger", "", "hold (outbox.backstop-start)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, strings.NewReplacer("%ROLE%", c.role, "%CLAIM%", c.claim).Replace(c.sql))
			o := rehearse(t, store, options{}, "diff")
			if c.held == "" {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", c.held, "1 row(s) (FIX-1)")
		})
	}
}

func TestARunningStepWhoseReportFindsNoTaskIsRefused(t *testing.T) {
	t.Parallel()
	const blocks = `update plan_tasks set block_id = 'block-1' where issue = 'FIX-1'; update step_starts set block_id = '%RUN%' where issue = 'FIX-1' and run = 'open'`
	for name, c := range map[string]struct {
		run string
		ok  bool
	}{
		"its run is of its task's block":               {"block-1", true},
		"its run is of another block":                  {"block-9", false},
		"its run names no block, and the task has one": {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, strings.ReplaceAll(blocks, "%RUN%", c.run))
			o := rehearse(t, store, options{}, "read")
			if c.ok {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "read", "the imported task workflow", "the retained task input cannot be identified", "FIX-1")
		})
	}
}

func TestAValueThatNoReasonExplainsIsRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		sql  string
		says []string
	}{
		"a computed column gets another expression": {`alter table outbox alter column project set expression as (case when id = 1001 then 'OTHER' else split_part(issue, '-', 1) end);`,
			[]string{"outbox changed [project]", "no reviewed change explains the column(s) project"}},
		"a column goes whose rows all hold its default": {`alter table claims drop column launch_failures;`,
			[]string{"claims column dropped [launch_failures]", "no reviewed change explains the column(s) launch_failures"}},
		"every obligation goes": {`update core_obligation_tables set state = jsonb_set(state, '{Table,Entries}', '[]');`,
			[]string{"core_obligation_tables changed [state.Table]", "hold (core_obligation_tables.owed)"}},
		"an obligation gets another owner": {`update core_obligation_tables set state = jsonb_set(state, '{Table,Entries,0,Owner}', '"x"');`,
			[]string{"core_obligation_tables changed [state.Table]", "hold (core_obligation_tables.owed)"}},
		"an active issue is done": {`update issues set phase = 'done' where key = 'FIX-1';`,
			[]string{"issues changed [phase]", "phase=implementing->done", "FIX-1", "hold (issues.released)"}},
		"a released issue is done": {`update issues set phase = 'done' where key = 'FIX-4';`,
			[]string{"issues changed", "FIX-4", "hold (issues.released)"}},
		"an issue gets a phase that does not exist": {`alter table issues drop constraint if exists issues_phase_check; update issues set phase = 'zzphase' where key = 'FIX-1';`,
			[]string{"issues changed [phase]", "FIX-1", "hold (issues.released)"}},
		"a stopped agent goes on with another session": {`update claims set session = 'session-9' where token = 'legion-fix-fix-1-tester';`,
			[]string{"claims changed", "FIX-1", "no reviewed change explains"}},
		"the stop of a project release is forgotten": {`update claims set release_stopped = false where token = 'legion-fix-fix-1-tester';`,
			[]string{"claims changed", "FIX-1", "hold (claims.suspended)"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := rehearse(t, seededStore(t), losing(c.sql), "diff")
			requireRefused(t, o, "diff", c.says...)
			if strings.Contains(o.everything(), "zzphase") {
				t.Error("the check printed a phase that nobody listed")
			}
		})
	}
}

func TestAChangeInNoColumnThatCanBeToldNamesEveryColumn(t *testing.T) {
	t.Parallel()
	table := &comparedTable{columns: []column{{Name: "state"}, {Name: "locator"}}}
	same := detail{hashes: []int64{1, 2}, fields: []string{"", ""}}
	if got := table.changedColumns(same, same); !slices.Equal(got, []string{"locator", "state"}) {
		t.Errorf("a changed row whose columns all look the same names %q; want every column, or an entry for one column explains it", got)
	}
}
