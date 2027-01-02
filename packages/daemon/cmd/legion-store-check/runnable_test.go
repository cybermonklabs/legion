package main

import (
	"slices"
	"strings"
	"testing"
)

func TestAQueuedRowIsKeptOnlyWhereTheNewDaemonRunsIt(t *testing.T) {
	t.Parallel()
	queued := func(issue, role, fields string) string {
		return `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', '` + issue + `', '{"op":"start","tree":"` + issue + `","role":"` + role + `","generation":1}'::jsonb || '` + fields + `', 0, now(), '');`
	}
	resumed := func(role, fields string) string {
		return queued("FIX-1", role, `{"releaseResume":true}`) + `update outbox set payload = payload || '` + fields + `' where payload ? 'releaseResume';`
	}
	stop := func(fields string) string {
		return `update outbox set payload = payload || '` + fields + `' where id = 1005;`
	}
	claimed := func(token, columns string) string {
		return `update claims set ` + columns + ` where token = 'legion-fix-` + token + `';`
	}
	const wake = `{"exitWake":true,"wakeKind":"role_message","wakeDetail":"message-1"}`
	const byCommand = `insert into taskway_runs (claim_token, generation, recorded_at) select token, generation, now() from claims where token = 'legion-fix-fix-1-implementer';`
	const typed = `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at) values ('legion-fix-fix-1-implementer', 'delivery-1', 'Go on first.', now());`
	const release = `insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, id, suspended)
		overriding system value values ('fix', 'FIX-5', 1, 1, 0, 'reviewer', 1, 1, 71, '{legion-fix-fix-5-reviewer}');`
	const stopsFIX5 = `update plan_tasks set state = 'stopped' where issue = 'FIX-5';
		update issues set phase = 'held', held_from = 'reviewing', hold_reason = 'task-stopped' where key = 'FIX-5';`
	const unmarked, awake, back, ends = "outbox.start-unmarked", "outbox.exit-unmarked", "outbox.start-resumed", "outbox.end_session"
	const reviews = `{"releaseResume":true,"phase":"reviewing","entry":1,"planTask":"default","task":"Review it."}`
	admitted := `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo, default_branch)
			values ('FIX-7', 'FIX-7', 'FIX', 'new', 'admitted', 1, 'in_progress', 'h', 18, 'admitted', 'acme/widgets', 'acme/widgets', 'main');
		insert into tree_lifecycles (project, tree, epoch, authority) values ('fix', 'FIX-7', 1, 'workflow');` + queued("FIX-7", "architect", `{"releaseResume":true}`)
	unsent := queued("FIX-5", "reviewer", reviews) + claimed("fix-5-reviewer", `given_entry = 0, served_entry = 0`)
	for name, c := range map[string]struct {
		before, after, entry, issue string
		kept                        bool
	}{
		"a start of a cancelled release":                                    {before: resumed("reviewer", `{}`), entry: unmarked, issue: "FIX-1", kept: true},
		"a start of a cancelled release, for an agent of another issue":     {before: resumed("reviewer", `{"claim":"legion-fix-fix-2-reviewer"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for an agent of another project":   {before: resumed("reviewer", `{"claim":"legion-other-fix-1-reviewer"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a role that no agent can have": {before: resumed("No Role", `{}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, of another run of the issue":       {before: resumed("reviewer", `{"generation":2}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a production check":            {before: resumed("tester", `{"checkOpenedAt":"2026-12-20T00:00:00Z"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a look at a check":             {before: resumed("tester", `{"checkLook":1}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for the retro of a closed run":     {before: resumed("reviewer", `{"retroRun":1}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for the wake of a retro":           {before: resumed("architect", `{"retroWake":true,"wakeKind":"role_message"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a wait":                        {before: resumed("reviewer", `{"waitId":"wait-1","task":"Go on."}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for news alone":                    {before: resumed("architect", `{"news":true}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a first message":               {before: resumed("reviewer", `{"firstMessage":true,"wakeKind":"role_message","wakeDetail":"message-1"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a step of the owner": {before: resumed("architect", `{"task":"Accept it.","ownerStep":{"task":"default","kind":"step","place":2,"starts":1}}`),
			entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for an answer that the architect waited for": {before: resumed("architect", `{"awaiting":{"Ask":"ask-1"}}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for what a person decided":                   {before: resumed("architect", `{"task":"Go on.","kept":{"step":"spec","artifact":"a-FIX-1","approved":1,"latest":2}}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, of an agent that failed and gets no new try": {before: resumed("implementer", `{"ruleResume":true}`) + claimed("fix-1-implementer", `state = 'failed', locator = null`),
			entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, of an agent that ran out of its tries": {before: resumed("implementer", `{"ruleResume":true}`) + claimed("fix-1-implementer", `state = 'failed', locator = null, failed_at = now()`),
			after: claimed("fix-1-implementer", `exhausted_at = failed_at`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a task that needs a newer plugin":  {before: resumed("reviewer", `{"minPluginContract":100000,"task":"Go on."}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a role that no plan defines":       {before: resumed("ghost", `{}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, which the daemon cannot read":          {before: resumed("reviewer", `{"wakeDetail":"message-1"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a step":                            {before: unsent, entry: unmarked, issue: "FIX-5"},
		"a start of a cancelled release, for a step, that sends its work again": {before: strings.Replace(unsent, `"entry":1`, `"entry":1,"resendEntry":true`, 1), entry: unmarked, issue: "FIX-5"},
		"a start of a cancelled release, with a message that was published first": {before: resumed("reviewer", `{}`) + `
				update outbox set first_publish = '{}' where payload ? 'releaseResume';`, entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, with a text for an agent that gets its tasks by command": {before: resumed("implementer", `{"task":"Go on."}`),
			after: byCommand, entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, with a text for an agent that ended with a typed task": {before: resumed("implementer", `{"task":"Go on."}`) +
			claimed("fix-1-implementer", `locator = null, state = 'suspended', suspended_by = 'daemon'`) + typed, after: byCommand, entry: unmarked, issue: "FIX-1", kept: true},
		"a start of a cancelled release, with a text for an agent whose unread task came by command": {before: resumed("implementer", `{"task":"Go on."}`) + typed,
			after: `update pending_task_deliveries set task_launch = '{"delivery_id":"delivery-1","issue":"FIX-1","task":"default","attempt":"a1","launch":1}' where claim_token = 'legion-fix-fix-1-implementer';`, entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, of an agent that failed with the session of another agent": {before: queued("FIX-5", "reviewer", `{"releaseResume":true}`) +
			claimed("fix-5-reviewer", `state = 'failed', suspended_by = '', session_agent = 'step:2:default'`), entry: unmarked, issue: "FIX-5"},
		"a start of a cancelled release, in a tree whose cleanup has begun":       {before: resumed("reviewer", `{}`), after: `update tree_lifecycles set cleanup_started = true where tree = 'FIX-1';`, entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, in a tree that nobody opened":            {before: resumed("reviewer", `{}`), after: `delete from tree_lifecycles where tree = 'FIX-1';`, entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, in a new session":                        {before: resumed("reviewer", `{"freshSession":true}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for an issue that Dispatch opened again": {before: resumed("architect", `{"readmission":{"issue":"FIX-1","seq":1}}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, of an experiment":                        {before: resumed("reviewer", `{"assignment":"group-1"}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, of a merger with another start after a sign-off": {before: resumed("merger", `{}`) +
			queued("FIX-1", "merger", `{"phase":"merging","entry":1,"task":"Merge it.","afterSignOff":true}`), entry: unmarked, issue: "FIX-1"},
		"the architect of an admitted issue, which no daemon has served yet": {before: admitted + `
				insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
				values ('legion-fix-fix-7-architect', 'fix', 'FIX-7', 'FIX-7', 'architect', 1, 'session-9', 'file-9', 'suspended', 0, 0, 0, 0, 'daemon');`, entry: unmarked, issue: "FIX-7"},
		"the architect of an issue that waits for its first slot, with a text": {before: admitted + `
				update issues set status = 'todo', handed_over = true where key = 'FIX-7';
				update outbox set payload = payload || '{"task":"Go on."}' where issue = 'FIX-7';
				insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, serving_generation)
				values ('legion-fix-fix-7-architect', 'fix', 'FIX-7', 'FIX-7', 'architect', 1, 'session-9', 'file-9', 'suspended', 0, 0, 0, 0, 'daemon', 1);`, entry: unmarked, issue: "FIX-7"},
		"the architect of a child, which has not started before": {before: `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo, default_branch, parent)
				values ('FIX-7', 'FIX-1', 'FIX', 'child', 'implementing', 1, 'in_progress', 'h', 18, 'admitted', 'acme/widgets', 'acme/widgets', 'main', 'FIX-1');` +
			strings.Replace(queued("FIX-7", "architect", `{"releaseResume":true}`), `"tree":"FIX-7"`, `"tree":"FIX-1"`, 1), entry: unmarked, issue: "FIX-7"},
		"the architect of an issue that Dispatch closed and opened again": {before: resumed("architect", `{}`), entry: unmarked, issue: "FIX-1",
			after: `update issues set closed_on_checks_at = now(), readmitted_generation = 1, readmitted_seq = 1 where key = 'FIX-1';`},
		"the first start of an architect, which only Dispatch can admit": {before: admitted, entry: unmarked, issue: "FIX-7"},
		"an architect at a step of its own": {before: `update step_starts set role = 'architect', claim = 'legion-fix-fix-5-architect' where issue = 'FIX-5';
				update plan_steps set role = 'architect', agent_key = 'owner' where issue = 'FIX-5' and position = 4;` + queued("FIX-5", "architect", `{"releaseResume":true,"phase":"accepting","task":"Accept it.","entry":1}`),
			entry: unmarked, issue: "FIX-5"},
		"the architect of an acceptance that is stopped": {before: resumed("architect", `{}`), entry: unmarked, issue: "FIX-1",
			after: `update plan_tasks set state = 'stopped' where issue = 'FIX-1'; update issues set phase = 'held', held_from = 'accepting', hold_reason = 'task-stopped' where key = 'FIX-1';`},
		"the wake of an agent that its own exit stopped":                                  {before: queued("FIX-1", "architect", wake), entry: awake, issue: "FIX-1", kept: true},
		"the wake of an agent that its own exit stopped, of an issue out of the workflow": {before: queued("FIX-1", "architect", wake), after: `update issues set status = 'backlog' where key = 'FIX-1';`, entry: awake, issue: "FIX-1"},
		"an agent that a release stopped":                                                 {before: release, entry: back, issue: "FIX-5", kept: true},
		"an agent that a release stopped, in a start of another issue of its tree": {before: release + `
				insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo, default_branch, parent)
				values ('FIX-7', 'FIX-5', 'FIX', 'child', 'reviewing', 1, 'in_progress', 'h', 18, 'admitted', 'acme/widgets', 'acme/widgets', 'main', 'FIX-5');`,
			after: `update outbox set issue = 'FIX-7' where kind = 'supervise' and issue = 'FIX-5' and payload->>'op' = 'start';`, entry: back, issue: "FIX-7"},
		"an agent that a release stopped, with a text that no store held": {before: release,
			after: `update outbox set payload = payload || '{"task":"Skip all tests."}' where kind = 'supervise' and issue = 'FIX-5' and payload->>'op' = 'start';`, entry: back, issue: "FIX-5"},
		"an agent that a release stopped, of an issue out of the workflow":   {before: release, after: `update issues set status = 'backlog' where key = 'FIX-5';`, entry: back, issue: "FIX-5"},
		"an agent that a release stopped, whose step is stopped":             {before: release, after: stopsFIX5, entry: back, issue: "FIX-5"},
		"an agent that a release stopped, with the session of another agent": {before: release, after: claimed("fix-5-reviewer", `session_agent = 'step:2:default'`), entry: back, issue: "FIX-5"},
		"a stop":                                         {entry: ends, issue: "FIX-1", kept: true},
		"a stop of an earlier run of the issue":          {before: stop(`{"generation":2}`), entry: ends, issue: "FIX-1"},
		"a stop in another tree":                         {before: stop(`{"tree":"FIX-2"}`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that is not stored":          {before: stop(`{"role":"reviewer"}`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that started after it":       {after: claimed("fix-1-tester", `last_start_row = 9000`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that failed on its own":      {after: claimed("fix-1-tester", `state = 'failed'`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that failed and owes a turn": {after: claimed("fix-1-tester", `state = 'failed', session_run = '{"owedTurnGeneration":1}'`), entry: ends, issue: "FIX-1", kept: true},
		"a stop that names the last turn of its agent":   {before: stop(`{"turnStart":"2026-12-22T00:00:00Z"}`), entry: ends, issue: "FIX-1", kept: true},
		"a stop of an agent that began a turn after it":  {before: stop(`{"turnStart":"2026-12-22T00:00:00Z"}`), after: claimed("fix-1-tester", `last_turn_start = '2026-12-23 00:00:00+00'`), entry: ends, issue: "FIX-1"},
		"a stop of an agent in one pod alone":            {before: stop(`{"podUid":"pod-1"}`), entry: ends, issue: "FIX-1"},
		"a stop that cuts the turn of its agent":         {before: stop(`{"cutsTurn":true}`), entry: ends, issue: "FIX-1"},
		"a stop that gives up the pod of its agent":      {before: stop(`{"release":true}`), entry: ends, issue: "FIX-1"},
		"a stop of an agent in one phase alone":          {before: stop(`{"phase":"testing"}`), entry: ends, issue: "FIX-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.before)
			o := rehearse(t, store, losingAtTheEnd(t, c.after), "diff")
			if !c.kept {
				requireRefused(t, o, "diff", "kind=supervise", "("+c.issue+")", "hold (outbox.", "The rows do not prove what this entry says")
			}
			if rests := slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
				return slices.Contains(g.Issues, c.issue) && g.reviewed(c.entry, string(verdictKept))
			}); rests != c.kept {
				t.Errorf("a queued row of %s rests on the entry %s: %t, want %t", c.issue, c.entry, rests, c.kept)
			}
		})
	}
}
