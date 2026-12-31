package main

import (
	"slices"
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
	const release = `insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, id, suspended)
		overriding system value values ('fix', 'FIX-5', 1, 1, 0, 'reviewer', 1, 1, 71, '{legion-fix-fix-5-reviewer}');`
	const stopsFIX5 = `update plan_tasks set state = 'stopped' where issue = 'FIX-5';
		update issues set phase = 'held', held_from = 'reviewing', hold_reason = 'task-stopped' where key = 'FIX-5';`
	const unmarked, awake, back, ends = "outbox.start-unmarked", "outbox.exit-unmarked", "outbox.start-resumed", "outbox.end_session"
	const reviews = `{"releaseResume":true,"phase":"reviewing","entry":1,"planTask":"default","task":"Review it."}`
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
		"a start of a cancelled release, for a task that needs a newer plugin": {before: resumed("reviewer", `{"minPluginContract":100000,"task":"Go on."}`), entry: unmarked, issue: "FIX-1"},
		"a start of a cancelled release, for a role that no plan defines":      {before: resumed("ghost", `{}`), entry: unmarked, issue: "FIX-1"},
		"a start of a step": {before: unsent, entry: unmarked, issue: "FIX-5", kept: true},
		"a start of a step, with an entry that its agent was given": {before: unsent, after: claimed("fix-5-reviewer", `given_entry = 1`), entry: unmarked, issue: "FIX-5"},
		"the first start of an architect, which only Dispatch can admit": {before: `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo, default_branch)
				values ('FIX-7', 'FIX-7', 'FIX', 'new', 'admitted', 1, 'in_progress', 'h', 18, 'admitted', 'acme/widgets', 'acme/widgets', 'main');
				insert into tree_lifecycles (project, tree, epoch, authority) values ('fix', 'FIX-7', 1, 'workflow');` + queued("FIX-7", "architect", `{"releaseResume":true}`),
			entry: unmarked, issue: "FIX-7"},
		"an architect at a step of its own": {before: `update step_starts set role = 'architect', claim = 'legion-fix-fix-5-architect' where issue = 'FIX-5';
				update plan_steps set role = 'architect', agent_key = 'owner' where issue = 'FIX-5' and position = 4;` + queued("FIX-5", "architect", `{"releaseResume":true,"phase":"accepting","task":"Accept it.","entry":1}`),
			entry: unmarked, issue: "FIX-5"},
		"the architect of an acceptance that is stopped": {before: resumed("architect", `{}`), entry: unmarked, issue: "FIX-1",
			after: `update plan_tasks set state = 'stopped' where issue = 'FIX-1'; update issues set phase = 'held', held_from = 'accepting', hold_reason = 'task-stopped' where key = 'FIX-1';`},
		"the wake of an agent that its own exit stopped":                                  {before: queued("FIX-1", "architect", wake), entry: awake, issue: "FIX-1", kept: true},
		"the wake of an agent that its own exit stopped, of an issue out of the workflow": {before: queued("FIX-1", "architect", wake), after: `update issues set status = 'backlog' where key = 'FIX-1';`, entry: awake, issue: "FIX-1"},
		"an agent that a release stopped":                                                 {before: release, entry: back, issue: "FIX-5", kept: true},
		"an agent that a release stopped, of an issue out of the workflow":                {before: release, after: `update issues set status = 'backlog' where key = 'FIX-5';`, entry: back, issue: "FIX-5"},
		"an agent that a release stopped, whose step is stopped":                          {before: release, after: stopsFIX5, entry: back, issue: "FIX-5"},
		"an agent that a release stopped, with the session of another agent":              {before: release, after: claimed("fix-5-reviewer", `session_agent = 'step:2:default'`), entry: back, issue: "FIX-5"},
		"a stop":                                        {entry: ends, issue: "FIX-1", kept: true},
		"a stop of an earlier run of the issue":         {before: stop(`{"generation":2}`), entry: ends, issue: "FIX-1"},
		"a stop in another tree":                        {before: stop(`{"tree":"FIX-2"}`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that is not stored":         {before: stop(`{"role":"reviewer"}`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that started after it":      {after: claimed("fix-1-tester", `last_start_row = 9000`), entry: ends, issue: "FIX-1"},
		"a stop of an agent that failed on its own":     {after: claimed("fix-1-tester", `state = 'failed'`), entry: ends, issue: "FIX-1"},
		"a stop that names the last turn of its agent":  {before: stop(`{"turnStart":"2026-12-22T00:00:00Z"}`), entry: ends, issue: "FIX-1", kept: true},
		"a stop of an agent that began a turn after it": {before: stop(`{"turnStart":"2026-12-22T00:00:00Z"}`), after: claimed("fix-1-tester", `last_turn_start = '2026-12-23 00:00:00+00'`), entry: ends, issue: "FIX-1"},
		"a stop of an agent in one pod alone":           {before: stop(`{"podUid":"pod-1"}`), entry: ends, issue: "FIX-1"},
		"a stop of an agent in one phase alone":         {before: stop(`{"phase":"testing"}`), entry: ends, issue: "FIX-1"},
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
