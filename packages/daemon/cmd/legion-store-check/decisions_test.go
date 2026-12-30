package main

import (
	"strings"
	"testing"
)

const queueRow = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'FIX-1', $2, 0, now(), '')`

const keptPod = "The daemon did not close this issue's pod. Its workspace holds work that no branch or tag on origin holds."

func requireRetired(t *testing.T, o outcome, id string, rows string) {
	t.Helper()
	requireOK(t, o)
	for _, m := range strings.Split(o.markdown, "\n") {
		if strings.Contains(m, "| "+rows+" | FIX-1 | no longer needed |") {
			return
		}
	}
	t.Errorf("report.md does not say that %s row(s) of %s are no longer needed", rows, id)
}

func TestTheNoticeOfARestingRootRetiresAndTheTasksOwnWaitsStay(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) string {
		store := seededStore(t)
		alter(t, store, queueRow, "notice", `{"kind":"resting-root","role":"architect","version":1,"ref":"FIX-1/spec","reason":"FIX-9 waits for the approval of its document."}`)
		alter(t, store, `insert into design_gates (issue, artifact_id, latest_version, step, ever_opened) values ('FIX-1', 'a-FIX-1', 2, 'spec', false);
insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent, labels, rank) values ('FIX-7', 'FIX', 'in_progress', '{}', 17, 'FIX-1', '{legion}', 'g')`)
		return store
	}
	t.Run("the notice", func(t *testing.T) {
		t.Parallel()
		requireRetired(t, checkStore(t, seed(t), options{}), "outbox.resting-root", "1")
	})
	for name, c := range map[string]struct {
		sql  string
		says []string
	}{
		"the task's own approval":               {`delete from design_gates where issue = 'FIX-1';`, []string{"design_gates deleted", "FIX-1"}},
		"an approval that nobody gave":          {`update design_gates set approved_version = 2 where issue = 'FIX-1';`, []string{"design_gates changed [approved_version]", "FIX-1"}},
		"an open child of the issue":            {`delete from dispatch_issues where key = 'FIX-7';`, []string{"dispatch_issues deleted", "FIX-7"}},
		"a child that no longer has its parent": {`update dispatch_issues set parent = '' where key = 'FIX-7';`, []string{"dispatch_issues changed [parent]", "FIX-7"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireRefused(t, rehearse(t, seed(t), losing(c.sql), "diff"), "diff", append(c.says, "no reviewed change explains")...)
		})
	}
}

func TestTheRetiredWordsOfTheWorkspaceTakeNoOtherMessageWithThem(t *testing.T) {
	t.Parallel()
	retired := []struct{ kind, payload string }{
		{"notice", `{"kind":"workspace-kept","role":"architect","reason":"r"}`}, {"notice", `{"kind":"workspace-taken","role":"architect","reason":"r"}`},
		{"controller_notice", `{"kind":"workspace-no-reader","reason":"r"}`}, {"controller_notice", `{"kind":"workspace-kept","reason":"r"}`},
		{"role_message", `{"role":"architect","body":"` + keptPod + `"}`},
		{"role_message", `{"role":"architect","body":"` + keptPod + ` The pod stays until that work is resolved."}`},
	}
	stay := map[string]struct{ kind, payload string }{
		"another notice":                      {"notice", `{"kind":"worker-died","role":"architect","reason":"r"}`},
		"another notice of the controller":    {"controller_notice", `{"kind":"triage","reason":"r"}`},
		"one of the words on another kind":    {"role_message", `{"role":"architect","kind":"workspace-kept","body":"b"}`},
		"a word that begins with one of them": {"notice", `{"kind":"workspace-kept-elsewhere","role":"architect","reason":"r"}`},
		"the sentence in the middle":          {"role_message", `{"role":"architect","body":"Note: ` + keptPod + `"}`},
		"the sentence with another letter":    {"role_message", `{"role":"architect","body":"` + strings.Replace(keptPod, "origin holds", "origin holdz", 1) + `"}`},
		"an ordinary message":                 {"role_message", `{"role":"architect","body":"Please look at the review."}`},
		"the text of the idle release":        {"role_message", `{"role":"architect","body":"The daemon did not release this issue's idle pod. Its workspace holds work that no branch or tag on origin holds."}`},
		"the text of the replacement":         {"role_message", `{"role":"architect","body":"The daemon did not replace this issue's pod (pod p-1) for an update round. The workspace holds work that no branch or tag on origin holds."}`},
	}
	t.Run("the retired rows go and the others stay", func(t *testing.T) {
		t.Parallel()
		store := seededStore(t)
		for _, row := range retired {
			alter(t, store, queueRow, row.kind, row.payload)
		}
		for name, row := range stay {
			if name != "a word that begins with one of them" && name != "one of the words on another kind" {
				alter(t, store, queueRow, row.kind, row.payload)
			}
		}
		o := checkStore(t, store, options{})
		requireOK(t, o)
		if !strings.Contains(o.markdown, "outbox deleted kind=role_message kept_pod=true | 2 | FIX-1 | no longer needed |") {
			t.Error("report.md does not count the two kept-pod messages alone")
		}
	})
	for name, row := range stay {
		t.Run(name+" is missed where it goes", func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, `insert into pod_holds (project, issue, reason, first_at, at) values ('fix', 'FIX-1', 'unpushed_work', now(), now())`)
			alter(t, store, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) overriding system value values (4001, $1, 'FIX-1', $2, 0, now(), '')`, row.kind, row.payload)
			o := rehearse(t, store, losing(`create function planted_boot_loss() returns trigger language plpgsql as $$ begin delete from outbox where id = 4001; return null; end $$;
create trigger planted_boot_loss after update on pod_holds for each statement execute function planted_boot_loss();`), "boot")
			requireRefused(t, o, "boot", "outbox deleted kind="+row.kind, "FIX-1", "no reviewed change explains it")
			if strings.Contains(o.everything(), "workspace-kept-elsewhere") {
				t.Error("the check printed a notice that nobody listed")
			}
		})
	}
}

func TestAHoldCountsLeasedAndDelayedRows(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
		('close_read', 'FIX-1', '{"generation":1}', 0, now(), '', '', null),
		('close_read', 'FIX-2', '{"generation":1}', 3, now(), 'e', 'lease-1', now() + interval '1 minute'),
		('close_read', 'FIX-5', '{"generation":1}', 0, now() + interval '30 days', '', '', null)`)
	o := rehearse(t, store, options{}, "diff")
	requireRefused(t, o, "diff", "outbox deleted kind=close_read: 3 row(s) (FIX-1 FIX-2 FIX-5), hold (outbox.close_read)", "Needed before the move: the exact delivery and its checks")
}

func TestALookIsKnownByItsOpeningTimeAndItsNumber(t *testing.T) {
	t.Parallel()
	const checks = `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, looks, look_open, role, closed_at) values
		('FIX-1', 'FIX', 'FIX-1', 'acme/widgets', 101, repeat('1', 40), '2026-12-20 00:00:00.123456+00', '2026-12-30 00:00:00+00', 1, false, 'tester', now()),
		('FIX-1', 'FIX', 'FIX-1', 'acme/widgets', 101, repeat('1', 40), '%OPEN%', '2026-12-30 00:00:00+00', 1, true, 'tester', null)`
	const later, next = "2026-12-21 00:00:00+00", "2026-12-20 00:00:00.123457+00"
	for name, c := range map[string]struct {
		open, payload string
		ended         bool
	}{
		"the look of the check that closed":           {later, `{"look":1,"openedAt":"2026-12-20T00:00:00.123456789Z"}`, true},
		"the same look number of the check that runs": {later, `{"look":1,"openedAt":"2026-12-21T00:00:00Z"}`, false},
		"a check that opened a microsecond later":     {next, `{"look":1,"openedAt":"2026-12-20T00:00:00.123457Z"}`, false},
		"the closed check a microsecond before it":    {next, `{"look":1,"openedAt":"2026-12-20T00:00:00.123456Z"}`, true},
		"a look of a check that the store lacks":      {later, `{"look":1,"openedAt":"2026-12-22T00:00:00Z"}`, false},
		"a look without its opening time":             {later, `{"look":1}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, strings.ReplaceAll(checks, "%OPEN%", c.open))
			alter(t, store, queueRow, "check_look", c.payload)
			o := rehearse(t, store, options{}, "diff")
			if c.ended {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "kind=check_look", "1 row(s) (FIX-1), hold (outbox.check_look-open)")
		})
	}
}

const openCheck = `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, looks, look_open, role) values
	('FIX-1', 'FIX', 'FIX-1', 'acme/widgets', 101, repeat('1', 40), '2026-12-20 00:00:00+00', '2026-12-30 00:00:00+00', 1, true, 'tester')`

func TestATimerThatCannotBeReadHoldsItsRow(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]string{
		"its opening time": `{"look":1,"openedAt":"` + planted + `"}`,
		"its number":       `{"look":"` + planted + `","openedAt":"2026-12-20T00:00:00Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, openCheck)
			alter(t, store, queueRow, "check_look", payload)
			o := rehearse(t, store, options{}, "diff")
			requireRefused(t, o, "diff", "kind=check_look", "1 row(s) (FIX-1), hold (outbox.check_look-open)")
			requireNothingPlanted(t, o)
		})
	}
}

func TestARetroThatMayBelongToMoreThanOneTaskIsRefused(t *testing.T) {
	t.Parallel()
	const open = `update run_retros set retro_started_at = now(), opened_at = now(), bound_at = now() + interval '1 day', agent = 'legion-fix-fix-1-implementer' where issue = 'FIX-1';`
	const second = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, needs, steps_by_default) values ('FIX-1', 1, 'other', 1, 'more', 'waiting', '{default}', false);`
	const third = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, steps_by_default) values ('FIX-1', 1, 'third', 1, 'more', 'waiting', false);`
	began := func(task string) string {
		return `insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role)
			select issue, '` + task + `', 'retro', 0, 1, 'legion-fix-fix-1-implementer', now() - interval '1 hour', 'ended', generation, entry, 'legion/FIX-1', 'implementer' from run_retros where issue = 'FIX-1';`
	}
	for name, c := range map[string]struct {
		sql       string
		ambiguous bool
	}{
		"the plan ends in two tasks":   {second + third, true},
		"two tasks began it":           {second + began("default") + began("other"), true},
		"the plan ends in one task":    {second, false},
		"one task of two began it":     {second + began("default"), false},
		"the plan has one task at all": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql+open)
			o := rehearse(t, store, options{}, "read")
			if !c.ambiguous {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "read", "1 open retro(s) may belong to more than one task", "FIX-1")
		})
	}
}

func TestAnApprovalThatWaitsForItsComparisonIsHeld(t *testing.T) {
	t.Parallel()
	const read = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('forward_merge_read', 'FIX-1', jsonb_build_object('id', 'read-1', 'generation', 1,
		'task', 'default', 'repo', 'acme/widgets', 'number', 101, 'baseBranch', 'main', 'from', repeat('1', 40), 'head', %HEAD%), 0, now(), '')`
	const answered = `update pull_requests set forward_read = jsonb_build_object('id', 'read-1', 'head', %HEAD%, 'answer', jsonb_build_object('from', 'x')) where number = 101`
	for name, c := range map[string]struct {
		sql, says string
	}{
		"asked at the current head":     {strings.ReplaceAll(read, "%HEAD%", "repeat('2', 40)"), "hold (outbox.forward_merge_read-outstanding)"},
		"asked at an earlier head":      {strings.ReplaceAll(read, "%HEAD%", "repeat('9', 40)"), ""},
		"answered for the current head": {strings.ReplaceAll(answered, "%HEAD%", "repeat('2', 40)"), "hold (pull_requests.forward_read-current)"},
		"answered for an earlier head":  {strings.ReplaceAll(answered, "%HEAD%", "repeat('9', 40)"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "diff")
			if c.says == "" {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", c.says, "FIX-1", "proof that the original approval still applies to the current head")
		})
	}
}

func TestAMergeOfTheBaseIsHeldInEachPlaceThatHoldsIt(t *testing.T) {
	t.Parallel()
	const message = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('merge_forward', 'FIX-1',
		jsonb_build_object('role', 'implementer', 'step', 'ask', 'head', repeat('2', 40), 'base', '%BASE%', 'phase', 'implementing', 'pullRequest', 101), 0, now(), '');`
	const state = `update pull_requests set merge_forward = jsonb_build_object('head', repeat('%HEAD%', 40), 'base', 'main', 'role', 'implementer', 'phase', 'implementing', 'why', 'merge-next', 'askedAt', '2026-12-20T00:00:00Z') where number = 101;`
	const notice = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('phase_ended', 'FIX-1',
		'{"role":"implementer","from":"implementing","to":"awaiting_children","reason":"r","mergeForward":{"head":"h","base":"main","role":"implementer"}}', 0, now(), '');`
	current := strings.ReplaceAll(state, "%HEAD%", "2")
	for name, c := range map[string]struct {
		sql  string
		says []string
	}{
		"a message and the same request on its pull request": {strings.ReplaceAll(message, "%BASE%", "main") + current, []string{"hold (boot.outbox.merge_forward):", "hold (boot.pull_requests.merge_forward-current):"}},
		"a message for another base":                         {strings.ReplaceAll(message, "%BASE%", "release") + current, []string{"hold (boot.outbox.merge_forward-astray):"}},
		"a request with no message left":                     {current, []string{"hold (boot.pull_requests.merge_forward-current):"}},
		"the notice of the ended phase":                      {notice, []string{"hold (boot.outbox.phase_ended):"}},
		"a request at an earlier head":                       {strings.ReplaceAll(state, "%HEAD%", "9"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "boot")
			if c.says == nil {
				requireOK(t, o)
			}
			for _, says := range c.says {
				requireRefused(t, o, "boot", says, "FIX-1")
			}
		})
	}
}

func TestAnOutageItemThatDispatchMayHoldKeepsItsEnd(t *testing.T) {
	t.Parallel()
	const join = `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values ('core_outage', 'FIX-1',
		'{"project":"FIX","action":"join","item":8,"effect":4,"obligation":{"kind":"step","subject":"FIX-1/default/2/implementer/1","episode":13}}', %TRIED%);`
	const end = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('core_outage', 'FIX-1', '{"project":"FIX","action":"end","item":8,"effect":5}', 0, now(), '');`
	const standing = `update core_obligation_tables set state = jsonb_set(state, '{Table,Outage}', '8');
		insert into core_outage_origins (core, project, item, issue) values ('workflow', 'FIX', 8, 'FIX-1');`
	never, failed, leased := strings.ReplaceAll(join, "%TRIED%", "0, now(), '', '', null"), strings.ReplaceAll(join, "%TRIED%", "1, now(), 'no answer', '', null"),
		strings.ReplaceAll(join, "%TRIED%", "0, now(), '', 'lease-1', now() + interval '1 minute'")
	for name, c := range map[string]struct {
		sql  string
		held bool
	}{
		"no try to open it was made":            {never + end, false},
		"no try, and the table names the item":  {never + standing, false},
		"a try to open it failed":               {failed + end, true},
		"a try to open it is under way":         {leased + end, true},
		"a failed try, and the table names it":  {failed + standing, true},
		"it was opened, and the table names it": {standing, false},
		"it was opened and ended, and no more":  {`insert into core_outage_origins (core, project, item, issue) values ('workflow', 'FIX', 6, 'FIX-1');`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "diff")
			if !c.held {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "hold (outbox.core_outage-tried)", "FIX-1", "the outage item read in Dispatch")
		})
	}
}

const alertText = "Obligation step FIX-1/default/2/implementer/1 episode 1 remains open at its alert point; no agent carries it, and it joins the project's outage item if it is still open at its outage point."

func TestTheOldDaemonsOwnMessageOnAnObligationIsKnownWhole(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		payload string
		ok      bool
		kept    string
	}{
		"its own sentence":                             {`{"body":"` + alertText + `"}`, true, ""},
		"with an error that the store still holds":     {`{"body":"` + alertText + ` Its start failed: the pod did not answer."}`, true, "1, 'the pod did not answer.'"},
		"with an error that the store no longer holds": {`{"body":"` + alertText + ` Its start failed: the pod did not answer."}`, false, ""},
		"with an error that the store holds otherwise": {`{"body":"` + alertText + ` Its start failed: the pod did not answer."}`, false, "1, 'the image is missing.'"},
		"with an error of another start":               {`{"body":"` + alertText + ` Its start failed: the pod did not answer."}`, false, "2, 'the pod did not answer.'"},
		"with a document beside it":                    {`{"body":"` + alertText + `","artifact":{"name":"notes","content":"work"}}`, false, ""},
		"with more text behind it":                     {`{"body":"` + alertText + ` Please look at the review."}`, false, ""},
		"a text that begins and goes on":               {`{"body":"Obligation step FIX-1 episode 1 remains open at its alert point; no agent carries it. Who takes it?"}`, false, ""},
		"a text that quotes it further on":             {`{"body":"Seen: ` + alertText + `"}`, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, queueRow, "dispatch_message", c.payload)
			if c.kept != "" {
				alter(t, store, "insert into core_start_errors (project, issue, generation, owed_effect, last_error) values ('FIX', 'FIX-1', 1, "+c.kept+")")
			}
			o := rehearse(t, store, options{}, "diff")
			if c.ok {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "outbox deleted kind=dispatch_message", "FIX-1", "hold (outbox.obligation-message)")
		})
	}
}

func TestAMessageOnAKeptPodWithMoreThanItsTextStays(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, queueRow, "role_message", `{"role":"legion-fix-fix-1-architect","body":"`+keptPod+`","conflict":{"generation":1,"phase":"implementing","repo":"acme/widgets","number":101,"head":"h"}}`)
	requireRefused(t, rehearse(t, store, options{}, "boot"), "boot", "outbox deleted kind=role_message kept_pod=true", "FIX-1", "hold (boot.outbox.kept-pod-message)")
}

func TestAPersonsStopIsExcusedOnlyWhereTheNewDaemonLeavesTheAgentAlone(t *testing.T) {
	t.Parallel()
	const stopped = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, retired_at_write_mark)
		values ('legion-fix-fix-2-tester', 'fix', 'FIX-2', 'FIX-2', 'tester', 1, 'session-9', 'file-9', %STOP%);`
	person, marked := strings.ReplaceAll(stopped, "%STOP%", "'suspended', 0, 0, 0, 0, 'operator', 0"), strings.ReplaceAll(stopped, "%STOP%", "'retired', 0, 0, 0, 0, '', 7")
	check := strings.ReplaceAll(openCheck, "'FIX-1'", "'FIX-2'") + ";"
	for name, c := range map[string]struct {
		sql, issue string
	}{
		"the agent of a done issue":                                 {person, ""},
		"the same agent while its check is open":                    {person + check, "FIX-2"},
		"the same agent while another role's check is open":         {person + strings.ReplaceAll(check, "'tester'", "'implementer'"), ""},
		"an agent of a done issue whose stop is marked":             {marked, ""},
		"an agent whose stop is marked, while its check is open":    {marked + check, "FIX-2"},
		"the agent of an issue that the new daemon does not let go": {`update issues set status = 'backlog' where key = 'FIX-3';`, "FIX-3"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "read")
			if c.issue == "" {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "claims column dropped", c.issue, "hold (claims.")
			requireRefused(t, o, "read", "an agent that a person or the controller had stopped is live for the new daemon, which can start it", c.issue)
		})
	}
}

func TestAPodsCheckIsExcusedOnlyWhereTheCloseOfThatPodIsQueued(t *testing.T) {
	t.Parallel()
	const child = `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo) values
			('FIX-21', 'FIX-1', 'FIX-1', 'FIX', 'a finished child', 'done', 1, 'done', 'z', 21, 'done', 'acme/widgets', 'acme/widgets');
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-fix-fix-21-implementer', 'fix', 'FIX-1', 'FIX-21', 'implementer', 1, 'session-21', 'file-21', 'retired', 0, 0, 0, 0);
		insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('issue_bundle', 'FIX-21', '{"tree":"FIX-1","generation":1,"treeGeneration":1,"role":"implementer","close":true}', 0, now(), '');`
	const check = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('issue_bundle', 'FIX-2', '{"tree":"FIX-2","generation":1,"treeGeneration":1,"role":"implementer","close":true,"podUid":"pod-b","turnStart":"2026-12-20T00:00:00Z"}', 0, now(), '');`
	const resumed = `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = '';`
	closing := func(pod, treeGeneration, turn string) string {
		return `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('issue_suspend', 'FIX-2', '{"tree":"FIX-2","generation":1,"treeGeneration":` +
			treeGeneration + `,"podUid":"` + pod + `","turnStart":"` + turn + `"}', 0, now(), '');`
	}
	const turn = "2026-12-20T00:00:00Z"
	for name, c := range map[string]struct{ sql, held string }{
		"the boot queues that close":                          {resumed + check, ""},
		"that close is queued already":                        {closing("pod-b", "1", turn) + check, ""},
		"the close of another pod is queued":                  {closing("pod-a", "1", turn) + check, "FIX-2"},
		"the close of another generation of the tree":         {closing("pod-b", "2", turn) + check, "FIX-2"},
		"the close of another turn is queued":                 {closing("pod-b", "1", "2026-12-21T00:00:00Z") + check, "FIX-2"},
		"a pause keeps the boot from queueing a close":        {check, "FIX-2"},
		"a pause does so for a finished child of a live tree": {child, "FIX-21"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "boot")
			if c.held == "" {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "boot", "outbox deleted kind=issue_bundle", c.held, "hold (boot.outbox.issue_bundle)")
		})
	}
}

func TestANoticeOfAWaitingRoleIsHeldWhateverItSays(t *testing.T) {
	t.Parallel()
	const obsolete = "implementer of FIX-1 cannot start. The pod p-1 of FIX-1 was made for tester. The last read of its workspace that did not fail found work that no branch or tag on origin holds. " +
		"No role runs in the pod, so the daemon keeps the pod and opens no update round for it."
	for name, reason := range map[string]string{
		"it names work in the workspace alone": obsolete,
		"it names another cause too":           obsolete + " The image of the pod cannot be pulled.",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, queueRow, "controller_notice", `{"kind":"pod-wait-held","role":"implementer","reason":"`+reason+`"}`)
			requireRefused(t, rehearse(t, store, options{}, "boot"), "boot", "outbox deleted kind=controller_notice notice=pod-wait-held", "FIX-1", "hold (boot.outbox.pod-wait-held)")
		})
	}
}

func TestAProvenRowDoesNotHideAnUnprovenOneOfItsKind(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, queueRow, "dispatch_message", `{"body":"`+alertText+`"}`)
	alter(t, store, queueRow, "dispatch_message", `{"body":"`+alertText+` Please look at the review."}`)
	requireRefused(t, rehearse(t, store, options{}, "diff"), "diff", "outbox deleted kind=dispatch_message", "1 row(s) (FIX-1)", "hold (outbox.obligation-message)")
}

func TestTheEndOfAnOpenedOutageItemMustStay(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) string {
		store := seededStore(t)
		for _, payload := range []string{
			`{"project":"FIX","action":"end","item":7,"effect":3}`,
			`{"project":"FIX","action":"join","item":8,"effect":4,"obligation":{"kind":"step","subject":"FIX-1/default/2/implementer/1","episode":13}}`,
			`{"project":"FIX","action":"end","item":8,"effect":5}`,
		} {
			alter(t, store, queueRow, "core_outage", payload)
		}
		return store
	}
	t.Run("an item whose opening is still queued needs no end", func(t *testing.T) {
		t.Parallel()
		requireRetired(t, rehearse(t, seed(t), options{}, "read"), "outbox.core_outage", "1")
	})
	t.Run("an opened item keeps its end", func(t *testing.T) {
		t.Parallel()
		o := rehearse(t, seed(t), losing(`delete from outbox where kind = 'core_outage';`), "diff")
		requireRefused(t, o, "diff", "outbox deleted", "action=end", "FIX-1", "hold (outbox.core_outage)")
	})
}
