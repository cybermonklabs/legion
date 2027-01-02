package main

import (
	"slices"
	"strings"
	"testing"
)

const queueRow = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'FIX-1', $2, 0, now(), '')`

const keptPod = "The daemon did not close this issue's pod. Its workspace holds work that no branch or tag on origin holds."

func retired(t *testing.T, o outcome, id string, rows int64) bool {
	t.Helper()
	requireOK(t, o)
	return slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
		return g.Rows == rows && slices.Equal(g.Issues, []string{"FIX-1"}) && g.reviewed(id, string(verdictUnneeded))
	})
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
		if !retired(t, rehearse(t, seed(t), options{}, "read"), "outbox.resting-root", 1) {
			t.Error("the report does not say that the entry outbox.resting-root lets the notice go")
		}
	})
	t.Run("a store that never had it", func(t *testing.T) {
		t.Parallel()
		o := rehearse(t, seededStore(t), options{}, "read")
		if retired(t, o, "outbox.resting-root", 1) || !retired(t, o, "outbox.provider-errors", 1) {
			t.Error("another notice of the issue passes for the notice of a resting root")
		}
	})
	for name, c := range map[string]struct {
		sql  string
		says []string
	}{
		"the task's own approval":               {`delete from design_gates where issue = 'FIX-1';`, []string{"design_gates deleted", "FIX-1", "hold (design_gates.decisions): The rows do not prove what this entry says of them"}},
		"an approval that nobody gave":          {`update design_gates set approved_version = 2 where issue = 'FIX-1';`, []string{"design_gates changed [approved_version]", "FIX-1", "no reviewed change explains"}},
		"an open child of the issue":            {`delete from dispatch_issues where key = 'FIX-7';`, []string{"dispatch_issues deleted", "FIX-7", "no reviewed change explains"}},
		"a child that no longer has its parent": {`update dispatch_issues set parent = '' where key = 'FIX-7';`, []string{"dispatch_issues changed [parent]", "FIX-7", "no reviewed change explains"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireRefused(t, rehearse(t, seed(t), losing(c.sql), "diff"), "diff", c.says...)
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
		"another notice of the controller":    {"controller_notice", `{"kind":"architect-stalled","reason":"r"}`},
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
		o := rehearse(t, store, options{}, "read")
		requireOK(t, o)
		if !strings.Contains(o.markdown, "outbox deleted kind=role_message kept_pod=true | none | 2 | FIX-1 | no longer needed |") {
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
			requireRefused(t, o, "diff", "kind=check_look", "1 row(s) (FIX-1), hold (outbox.check_look)")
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
			requireRefused(t, o, "diff", "kind=check_look", "1 row(s) (FIX-1), hold (outbox.check_look)")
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

func TestAMessageOnAKeptPodWithMoreThanItsTextStays(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, queueRow, "role_message", `{"role":"legion-fix-fix-1-architect","body":"`+keptPod+`","conflict":{"generation":1,"phase":"implementing","repo":"acme/widgets","number":101,"head":"h"}}`)
	requireRefused(t, rehearse(t, store, options{}, "boot"), "boot", "outbox deleted kind=role_message kept_pod=true", "FIX-1", "hold (boot.outbox.kept-pod-message)")
}

func TestTheReminderOfADesignGateGoesOnlyWhereItsRootHasOneOrHasLeftIt(t *testing.T) {
	t.Parallel()
	const root = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, default_branch, github_repo, dispatch_status) values
			('FIX-7', 'FIX-7', 'FIX', 'a root', '%PHASE%', 1, 'in_progress', 'g', 17, 'admitted', 'acme/widgets', 'main', 'acme/widgets', 'in_progress');
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, given_entry)
			values ('legion-fix-fix-7-architect', 'fix', 'FIX-7', 'FIX-7', 'architect', 1, 'session-9', 'file-9', 'idle', 0, 0, 0, 0, 1, 1, 1);
		insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('notice', 'FIX-7', '{"kind":"design-gate-overdue","role":"architect","treeGeneration":1,"reason":"a gate"}', 0, now(), '');`
	const gate = `insert into design_gates (issue, artifact_id, latest_version, step) values ('FIX-7', 'a-FIX-7', 1, 'spec');`
	waiting := strings.ReplaceAll(root, "%PHASE%", "admitted")
	for name, c := range map[string]struct {
		sql string
		ok  bool
	}{
		"its gate is registered":                                 {waiting + gate, true},
		"it works at a later phase":                              {strings.ReplaceAll(root, "%PHASE%", "implementing"), true},
		"its architect is idle and registered no gate":           {waiting, false},
		"only the document of a step that is gone is registered": {waiting + strings.ReplaceAll(gate, "'spec'", "'decisions'"), false},
		"the reminder is of a run that has ended": {waiting + `update issues set generation = 2, tree_generation = 2 where key = 'FIX-7';
			update claims set generation = 2 where issue = 'FIX-7';`, true},
		"it is in another tree now": {waiting + `update issues set tree = 'FIX-1', parent = 'FIX-1' where key = 'FIX-7';
			delete from claims where issue = 'FIX-7';`, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "diff")
			if c.ok {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "outbox deleted kind=notice notice=design-gate-overdue: 1 row(s) (FIX-7), hold (outbox.design-gate-overdue)",
				"that root's design gate seen registered, or its architect told")
		})
	}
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
			o := rehearse(t, store, options{}, "diff")
			if c.issue == "" {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "diff", "claims column dropped", c.issue, "hold (claims.")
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
			('issue_bundle', 'FIX-21', '{"tree":"FIX-1","generation":1,"treeGeneration":1,"launcher":true,"close":true}', 0, now(), '');`
	const check = `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('issue_bundle', 'FIX-2', '{"tree":"FIX-2","generation":1,"treeGeneration":1,"launcher":true,"close":true,"podUid":"pod-b","turnStart":"2026-12-20T00:00:00Z"}', 0, now(), '');`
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
		"it names no workspace":                "implementer of FIX-1 cannot start. The cache of its node is not ready.",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, queueRow, "controller_notice", `{"kind":"pod-wait-held","role":"implementer","reason":"`+reason+`"}`)
			requireRefused(t, rehearse(t, store, options{}, "boot"), "boot", "outbox deleted kind=controller_notice notice=pod-wait-held", "FIX-1", "hold (boot.outbox.pod-wait-held)")
		})
	}
}

func TestARetiredNoticeIsHeldWhereTheNewDaemonTellsAnArchitectInstead(t *testing.T) {
	t.Parallel()
	for kind, held := range map[string]bool{
		"todo": false, "slot-free": false, "triage": false, "project-paused": false, "project-resumed": false, "memory-guard-kill": false, "production-check-held": false,
		"parked-decision": true, "intake-gave-up": true, "update-stalled": true, "core-obligation-controller": true,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, queueRow, "controller_notice", `{"kind":"`+kind+`","reason":"r"}`)
			o := rehearse(t, store, options{}, "read")
			deleted := "outbox deleted kind=controller_notice notice=" + kind
			if held {
				requireRefused(t, o, "boot", deleted, "FIX-1", "hold (boot.outbox.notice-for-an-architect)")
				return
			}
			requireOK(t, o)
			if !strings.Contains(o.markdown, deleted) {
				t.Errorf("report.md does not list %q", deleted)
			}
		})
	}
}

func TestANoticeThatAsksForAnActStaysQueued(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ kind, notice, payload string }{
		"a merge forward of an issue in accepting": {"notice", "checks-red", `{"kind":"checks-red","role":"architect","phase":"accepting","reason":"a conflict"}`},
		"a missing pull request":                   {"notice", "pull-request-missing", `{"kind":"pull-request-missing","role":"architect","reason":"no pull request"}`},
		"an escalated hold":                        {"controller_notice", "held", `{"kind":"held","phase":"planning","reason":"escalated"}`},
		"a hold told to the architect":             {"notice", "held", `{"kind":"held","role":"architect","phase":"planning","reason":"escalated"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, queueRow, row.kind, row.payload)
			o := rehearse(t, store, options{}, "read")
			requireOK(t, o)
			if deleted := "outbox deleted kind=" + row.kind + " notice=" + row.notice; strings.Contains(o.markdown, deleted) {
				t.Errorf("report.md lists %q, want the row kept", deleted)
			}
		})
	}
}

func TestAProvenRowDoesNotHideAnUnprovenOneOfItsKind(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, queueRow, "core_point", `{"core":"workflow","project":"FIX","id":2,"due":2,"obligation":{"kind":"step","subject":"FIX-1/default/2/implementer/1","episode":2},"point":"work"}`)
	requireRefused(t, rehearse(t, store, options{}, "diff"), "diff", "outbox deleted kind=core_point", "1 row(s) (FIX-1), hold (outbox.core_point)")
}

func TestAnOpenedOutageItemKeepsItsEnd(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) string {
		store := seededStore(t)
		alter(t, store, `update core_obligation_tables set state = jsonb_set(state, '{Table,Outage}', '8');
			insert into core_outage_origins (core, project, item, issue) values ('workflow', 'FIX', 8, 'FIX-1')`)
		return store
	}
	t.Run("the migration queues it", func(t *testing.T) {
		t.Parallel()
		requireOK(t, rehearse(t, seed(t), options{}, "read"))
	})
	t.Run("it is lost", func(t *testing.T) {
		t.Parallel()
		o := rehearse(t, seed(t), losing(`delete from outbox where kind = 'core_outage';`), "diff")
		requireRefused(t, o, "diff", "FIX-1", "hold (core_outage_origins)")
		requireRefused(t, o, "diff", "hold (core_obligation_tables.owed)")
	})
}
