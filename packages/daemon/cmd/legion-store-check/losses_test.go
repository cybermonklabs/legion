package main

import (
	"strings"
	"testing"
)

func TestAnObligationThatTheDaemonCannotLoadIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("its task is kept nowhere", func(t *testing.T) {
		t.Parallel()
		store := seededStore(t)
		alter(t, store, "delete from core_effects; delete from core_live_obligations; delete from core_subjects")
		requireRefused(t, checkStore(t, store, options{}), "read", "the workflow of the issue", "FIX-1")
	})
	for name, c := range map[string]struct{ sql, says string }{
		"its task is kept under another place": {`update core_effects set effect = jsonb_set(effect, '{Workflow,Owe,Place}', '3')`, "the workflow of the issue"},
		"it has a field that the build does not know": {`update core_obligation_tables set state = jsonb_set(state, '{Table,Entries,0,Later}', '1')`,
			"the workflow of the issue"},
		"it stands in the table of its project alone": {"delete from core_live_obligations", "in the table of their project and not beside it"},
		"it stands beside the table alone":            {`update core_live_obligations set episode = 2`, "2 open obligation(s)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			requireRefused(t, rehearse(t, store, options{}, "read"), "read", c.says, "FIX-1")
		})
	}
}

func TestARunThatTheConverterRefusesIsRefused(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"its identity is no identity": `update step_starts set record = '{"id":"not-a-uuid"}' where issue = 'FIX-1' and run = 'open'`,
		"two agents work on the same step": `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, block_id, needs, steps_by_default)
				values ('FIX-1', 1, 'other', 1, 'another task', 'stopped', 'block-2', '{default}', true);
			update plan_tasks set block_id = 'block-1' where issue = 'FIX-1' and task = 'default';
			update step_starts set block_id = 'block-1' where issue = 'FIX-1' and run = 'open';
			insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak,
					locator, serving_generation, served_entry, given_entry)
				select 'legion-fix-fix-1-implementer-other', project, tree, issue, role, generation, 'session-21', 'file-21', state, 0, 0, 0, 0,
					'{"runtime":"tmux","claim":"legion-fix-fix-1-implementer-other","incarnation":"i-21","tmux":{"window":"@21","pane":"%21"}}', 1, 1, 1
				from claims where token = 'legion-fix-fix-1-implementer';
			insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task, block_id)
				select issue, 'other', kind, place, starts, 'legion-fix-fix-1-implementer-other', started_at, run, generation, entry, branch, role, entry_task, block_id
				from step_starts where issue = 'FIX-1' and run = 'open'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, sql)
			requireRefused(t, rehearse(t, store, options{}, "read"), "read", "the imported task workflow", "FIX-1")
		})
	}
}

func TestAStartFailureIsHeldInEachRowThatNamesIt(t *testing.T) {
	t.Parallel()
	const failed = " Its start failed: the pod did not answer."
	store := seededStore(t)
	alter(t, store, queueRow, "core_outage", `{"project":"FIX","action":"join","item":8,"effect":4,"obligation":{"kind":"step","subject":"FIX-1/default/2/implementer/1","episode":13},"lastError":"the pod did not answer"}`)
	alter(t, store, queueRow, "core_outage", `{"project":"FIX","action":"end","item":8,"effect":5}`)
	alter(t, store, queueRow, "controller_notice", `{"kind":"core-obligation-alert","reason":"`+alertText+failed+`"}`)
	alter(t, store, queueRow, "dispatch_message", `{"body":"`+alertText+failed+`"}`)
	alter(t, store, `insert into core_start_errors (project, issue, generation, owed_effect, last_error) values ('FIX', 'FIX-1', 2, 1, 'the pod did not answer.')`)
	o := rehearse(t, store, options{}, "diff")
	for _, held := range []string{"hold (outbox.core_outage)", "hold (outbox.core-obligation-alert)", "hold (outbox.obligation-message)"} {
		requireRefused(t, o, "diff", "FIX-1", held)
	}
}

func TestAPodsCheckThatIsToStopAnAgentIsHeld(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo) values
			('FIX-21', 'FIX-1', 'FIX-1', 'FIX', 'a finished child', 'done', 1, 'done', 'z', 21, 'done', 'acme/widgets', 'acme/widgets');
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, locator)
			values ('legion-fix-fix-21-implementer', 'fix', 'FIX-1', 'FIX-21', 'implementer', 1, 'session-21', 'file-21', 'idle', 0, 0, 0, 0,
				'{"runtime":"sandbox","claim":"legion-fix-fix-21-implementer","incarnation":"pod-b/1","sandbox":{"namespace":"n","name":"s","podUid":"pod-b","container":"roles","generation":1}}');
		insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('issue_bundle', 'FIX-21', '{"tree":"FIX-1","generation":1,"treeGeneration":1,"role":"implementer","closeRoles":["implementer"],"podUid":"pod-b","turnStart":"2026-12-20T00:00:00Z"}', 0, now(), ''),
			('issue_suspend', 'FIX-21', '{"tree":"FIX-1","generation":1,"treeGeneration":1,"podUid":"pod-b","turnStart":"2026-12-20T00:00:00Z"}', 0, now(), '')`)
	requireRefused(t, rehearse(t, store, options{}, "boot"), "boot", "outbox deleted kind=issue_bundle", "FIX-21", "hold (boot.outbox.issue_bundle)", "each agent that the check was to stop seen ended")
}

func TestAnAlertThatNamesNoKnownRoleIsHeld(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	for _, role := range []string{``, `"role":null,`, `"role":"zzrolemarker",`} {
		alter(t, store, queueRow, "controller_notice", `{"kind":"provider-errors",`+role+`"reason":"a run of errors"}`)
	}
	o := rehearse(t, store, options{}, "diff")
	requireRefused(t, o, "diff", "outbox deleted kind=controller_notice notice=provider-errors", "3 row(s) (FIX-1), hold (outbox.provider-errors-architect)")
	requireNoMarker(t, o)
}

func TestAStopOfUnknownOriginIsHeld(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, strings.Join([]string{
		`update claims set state = 'suspended', suspended_by = 'unknown', locator = null where token = 'legion-fix-fix-1-implementer'`,
		`update claims set suspended_by = '' where token = 'legion-fix-fix-5-reviewer'`}, ";"))
	o := rehearse(t, store, options{}, "diff")
	for _, issue := range []string{"FIX-1", "FIX-5"} {
		requireRefused(t, o, "diff", "claims changed", issue, "hold (claims.suspended-by-another)")
		requireRefused(t, o, "diff", "claims column dropped [suspended_by]", issue, "hold (claims.suspended_by)")
	}
}
