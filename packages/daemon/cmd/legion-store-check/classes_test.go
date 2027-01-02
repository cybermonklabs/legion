package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

func checkBare(t *testing.T, store string, versions []int64, rows map[string]int64, o options) outcome {
	t.Helper()
	dump := dumpOf(t, store)
	content, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return checkDump(t, dump, map[string]any{"project": "SANDBOX", "name": "clone", "sha256": hex.EncodeToString(sum[:]), "versions": versions, "rows": rows}, o)
}

func TestAnEmptyDatabaseIsMigratedBootedAndRead(t *testing.T) {
	t.Parallel()
	o := checkBare(t, template(t, "bare"), []int64{}, map[string]int64{}, options{})
	if want := "legion-store-check: OK: SANDBOX loses no stored work"; o.code != 0 || o.last() != want {
		t.Errorf("exit %d, last line %q; want exit 0 and %q", o.code, o.last(), want)
	}
	build, err := buildMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for step, says := range map[string]string{
		"versions": fmt.Sprintf("an empty database of SANDBOX, %d migrations will be applied", len(build)),
		"reviewed": string(nothingToLose),
		"stops":    string(nothingToLose),
		"migrate":  fmt.Sprintf("%d migrations applied", len(build)),
		"boot":     "rows added", "boot again": "rows added", "read": "", "way back": "0 groups of rows deleted, changed or dropped, 0 rows added",
	} {
		if !strings.HasPrefix(o.step(step), "step "+step+": ok") || !strings.Contains(o.step(step), says) {
			t.Errorf("step line %q; want it ok and to say %q", o.step(step), says)
		}
	}
}

func TestADatabaseThatIsNotTheEmptyOneOfItsRecordIsNotTakenOver(t *testing.T) {
	t.Parallel()
	t.Run("a table of the daemon alone", func(t *testing.T) {
		t.Parallel()
		o := checkBare(t, template(t, "issues_alone", "create table issues (key text primary key, project text)"), []int64{}, map[string]int64{"public.issues": 0}, options{})
		requireUnknown(t, o)
		if !strings.Contains(o.last(), "it holds no schema versions") {
			t.Errorf("last line %q; want it to say what the dump lacks", o.last())
		}
	})
	t.Run("an empty database without a record", func(t *testing.T) {
		t.Parallel()
		o := checkBare(t, template(t, "bare"), nil, nil, options{noRecord: true})
		requireUnknown(t, o)
		if !strings.Contains(o.last(), "no record says of which project") {
			t.Errorf("last line %q; want it to say that no project is named", o.last())
		}
	})
	t.Run("an empty database whose record names versions and a table", func(t *testing.T) {
		t.Parallel()
		o := checkBare(t, template(t, "bare"), []int64{oldStoreVersion}, map[string]int64{"public.issues": 5}, options{})
		requireRefused(t, o, "versions", "the restored store holds other schema versions (0) than the record names (1)")
		requireRefused(t, o, "versions", "the record names public.issues, which the restored store does not hold")
	})
	t.Run("an empty database whose record declares a version", func(t *testing.T) {
		t.Parallel()
		o := checkBare(t, template(t, "bare"), []int64{}, map[string]int64{}, options{record: func(record map[string]any) { record["expected_versions"] = []int64{outcomesVersion} }})
		requireRefused(t, o, "versions", "the store does not hold version 20261225192954, which the record expects of it")
	})
}

func (o outcome) counted(t *testing.T, stage, class, table string) (before, after int64, verified bool) {
	t.Helper()
	var report struct {
		Classes []struct {
			Stage, Class, Table string
			Before, After       int64
			Verified            bool
		}
	}
	if err := json.Unmarshal([]byte(o.json), &report); err != nil {
		t.Fatal(err)
	}
	for _, one := range report.Classes {
		if one.Stage == stage && one.Class == class && one.Table == table {
			return one.Before, one.After, one.Verified
		}
	}
	t.Errorf("report.json counts no %s in %s for the stage %s", class, table, stage)
	return -1, -1, false
}

const staleFailure = `insert into intake_failures (project, consumer, subject, stream_seq, stored_at, payload, event_source, deliveries, first_failed_at, updated_at, last_error)
	select 'FIX', $1, convert_to($2, 'UTF8'), $3, now(), '\x7b7d', 'dispatch', 1, now(), now(), 'e'`

func TestEachProtectedClassIsCountedBeforeAndAfter(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	for i, subject := range []string{"notifications.dispatch.issue.FIX-1.check.state_changed", "notifications.dispatch.issue.FIX.FIX-1.check.state_changed",
		"notifications.dispatch.issue.FIX-1.status.changed", "notifications.dispatch.issue.FIX-1.check.state_changed"} {
		consumer := "legion-go-FIX-dispatch"
		if i == 3 {
			consumer = "legion-go-FIX-github"
		}
		alter(t, store, staleFailure, consumer, subject, i+1)
	}
	o := rehearse(t, store, options{}, "boot")
	requireOK(t, o)
	for _, want := range []struct {
		stage, class, table string
		before, after       int64
	}{
		{"migration", "live sessions", "claims", 6, -1},
		{"migration", "attempts", "step_starts", 4, 4},
		{"migration", "workspaces", "claims", 2, -1},
		{"migration", "pauses", "project_pauses", 1, 1},
		{"migration", "queued starts", "outbox", 1, 1},
		{"migration", "wait deadlines", "outbox", 1, 0},
		{"migration", "wait deadlines", "production_checks", 0, 0},
		{"migration", "wait deadlines", "task_retros", 0, 0},
		{"migration", "valid evidence", "phases", 3, 3},
		{"migration", "stale intake failures", "intake_failures", 2, 2},
		{"boot", "pauses", "project_pauses", 1, 1},
		{"boot", "attempts", "step_starts", 4, 4},
	} {
		if before, after, verified := o.counted(t, want.stage, want.class, want.table); before != want.before || want.after >= 0 && after != want.after || !verified {
			t.Errorf("%s, %s in %s: %d before and %d after, verified %v; want %d and %d", want.stage, want.class, want.table, before, after, verified, want.before, want.after)
		}
	}
	for _, want := range []string{"| migration | pauses | project_pauses | 1 | 1 | found |", "| migration | wait deadlines | outbox | 1 | 0 | found |",
		"| migration | wait deadlines | production_checks | 0 | 0 | found: empty, verified |"} {
		if !strings.Contains(o.markdown, want) {
			t.Errorf("report.md does not say %q", want)
		}
	}
}

const waitingStart = `insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
		values ('workflow', 'FIX', 'FIX-1', 1, 'start', 'FIX-1/default/2/implementer/agent-wait', 2);
	update core_obligation_tables set state = jsonb_set(state, '{Table,Entries,1}', '{"ID":{"Kind":"start","Subject":"FIX-1/default/2/implementer/agent-wait","Episode":2},
		"Owner":"","Created":1,"WorkPoint":2,"AlertPoint":3,"OutagePoint":4,"Deadline":5,"WorkDue":false,"OwnerTold":false,"Alerted":false,"Outage":0}') where project = 'FIX';
	insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('core_point', 'FIX-1',
		'{"core":"workflow","project":"FIX","id":4,"due":2,"obligation":{"kind":"start","subject":"FIX-1/default/2/implementer/agent-wait","episode":2},"point":"work"}', 0, now(), '');`

func TestTheTimerOfAWaitingStartGoesOnlyWhereItsTaskIsImported(t *testing.T) {
	t.Parallel()
	t.Run("its task is imported", func(t *testing.T) {
		t.Parallel()
		store := seededStore(t)
		alter(t, store, waitingStart)
		o := rehearse(t, store, options{}, "diff")
		requireOK(t, o)
		if !slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
			return g.Difference == "deleted" && g.Values["kind"] == "core_point" && g.Rows == 2 && g.reviewed("outbox.core_point", string(verdictKept))
		}) {
			t.Error("the report does not list both timers with the entry that lets them go")
		}
	})
	t.Run("its task is not imported", func(t *testing.T) {
		t.Parallel()
		store := seededStore(t)
		alter(t, store, waitingStart)
		o := rehearse(t, store, losing(`delete from task_workflow_imports where issue = 'FIX-1';`), "diff")
		requireRefused(t, o, "diff", "outbox deleted kind=core_point", "1 row(s) (FIX-1), hold (outbox.core_point)")
	})
}

func TestAConditionThatMissesItsControlRowIsUnknown(t *testing.T) {
	t.Parallel()
	o := rehearse(t, seededStore(t), options{manifest: func(manifest map[string]any) {
		for _, one := range manifest["classes"].([]any) {
			if one := one.(map[string]any); one["name"] == "pauses" {
				one["where"] = "ended_at is not null"
			}
		}
	}}, "diff")
	requireUnknown(t, o)
	if want := "the class pauses in project_pauses is not counted: its condition does not find its control row"; !strings.Contains(o.stdout, want) {
		t.Errorf("the output does not say %q", want)
	}
}

var spelledStarts = map[string]string{
	"as the first":        `'{}'`,
	"with an empty agent": `'{"claim":""}'`,
	"with its agent":      `jsonb_build_object('claim', 'legion-fix-' || lower(issue) || '-' || (payload->>'role'))`,
}

func anotherStart(issue, named string) string {
	return strings.NewReplacer("%ISSUE%", issue, "%NAMED%", named).Replace(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select kind, issue, payload || %NAMED%, attempts, next_at, last_error from outbox where kind = 'supervise' and payload->>'op' = 'start' and issue = '%ISSUE%';`)
}

const anotherAttempt = `do $again$ declare held text; begin
		select string_agg(quote_ident(attname), ', ') into held from pg_attribute
			where attrelid = 'step_starts'::regclass and attnum > 0 and not attisdropped and attgenerated = '' and attidentity = '' and attname not in ('attempt', 'run');
		execute format('insert into step_starts (attempt, run, %s) select row((attempt).place, (attempt).starts + 1)::retained_attempt, ''ended'', %s from step_starts where issue = ''FIX-1'' and (attempt).place = 2', held, held);
	end $again$;`

func TestWorkThatIsAddedToAProtectedClassIsRefused(t *testing.T) {
	t.Parallel()
	start := anotherStart("FIX-1", "'{}'")
	for name, c := range map[string]struct {
		sql, step string
		says      []string
	}{
		"a second start, by the migration": {start, "diff", []string{"outbox added kind=supervise op=start class=queued starts", "hold (outbox.start-owed): The rows do not prove what this entry says"}},
		"a second start, by the boot": {`create function planted_boot_add() returns trigger language plpgsql as $$ begin ` + start + ` return null; end $$;
			create trigger planted_boot_add after update on leader for each statement execute function planted_boot_add();`, "boot",
			[]string{"outbox added kind=supervise op=start class=queued starts", "no reviewed change explains it"}},
		"a second attempt of one step": {anotherAttempt, "diff", []string{"step_starts added", "class=attempts: 1 row(s)", "no reviewed change explains it"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireRefused(t, rehearse(t, seededStore(t), losing(c.sql), word(c.step)), c.step, append(c.says, "(FIX-1)")...)
		})
	}
}

const openRetro = `insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
	values ('FIX-1', 1, 'default', 'FIX-1', now(), now(), now() + interval '1 day', 'legion-fix-fix-1-implementer', 0, null, '', '');`

func TestWorkOfAProtectedClassInATableThatIsMadeIsRefused(t *testing.T) {
	t.Parallel()
	const disks = `issue_pod_disks (issue text not null, pod_uid text not null, kept_since timestamptz not null, holds_earlier_work boolean not null)`
	const disk = `insert into issue_pod_disks (issue, pod_uid, kept_since, holds_earlier_work) values ('FIX-1', 'pod-b', now(), true);`
	ended := strings.ReplaceAll(openRetro, "null, '', ''", "now(), 'passed', 'report'")
	explained := func(manifest map[string]any) {
		manifest["changes"] = append(manifest["changes"].([]any), map[string]any{"id": "task_retros.opened", "table": "task_retros", "difference": "added", "migration": faultyMigration,
			"after": "new->>'issue' = 'FIX-1'", "reason": "r", "verdict": string(verdictKept), "basis": "rows"})
		for _, one := range manifest["migrations"].([]any) {
			if one := one.(map[string]any); one["name"] == faultyMigration {
				named, _ := one["effect"].([]any)
				one["effect"] = append(named, "task_retros.opened")
			}
		}
	}
	for name, c := range map[string]struct {
		sql, step string
		manifest  func(map[string]any)
		says      []string
	}{
		"an open retro in the table that a migration makes": {openRetro, "diff", nil, []string{"task_retros added class=wait deadlines: 1 row(s) (FIX-1)", "no reviewed change explains it"}},
		"an ended one":                       {ended, "diff", nil, nil},
		"an open one that an entry explains": {openRetro, "diff", explained, nil},
		"an open one that an entry explains for another issue": {`insert into run_retros (issue, generation, tree, started_at) values ('FIX-5', 1, 'FIX-5', now());` + strings.ReplaceAll(openRetro, "FIX-1", "FIX-5"),
			"diff", explained, []string{"task_retros added class=wait deadlines: 1 row(s) (FIX-5)", "hold (task_retros.opened): The rows do not prove what this entry says"}},
		"a disk in the table that the boot makes": {`drop table issue_pod_disks; create function planted_boot_add() returns trigger language plpgsql as $$ begin
				if to_regclass('issue_pod_disks') is null then create table ` + disks + `; ` + disk + ` end if; return null; end $$;
			create trigger planted_boot_add after update on leader for each statement execute function planted_boot_add();`, "boot", nil,
			[]string{"issue_pod_disks added class=workspaces: 1 row(s) (FIX-1)", "no reviewed change explains it"}},
		"a disk in a table that is dropped and made again": {`drop table issue_pod_disks; create table ` + disks + `; ` + disk, "diff", nil,
			[]string{"issue_pod_disks added class=workspaces: 1 row(s) (FIX-1)", "no reviewed change explains it"}},
		"a disk in a table that lost its first column": {`alter table issue_pod_disks drop column issue; insert into issue_pod_disks (pod_uid, kept_since, holds_earlier_work) values ('pod-b', now(), true);`,
			"diff", nil, []string{"issue_pod_disks added class=workspaces: 1 row(s)", "no reviewed change explains it"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := losing(c.sql)
			o.manifest = c.manifest
			done := rehearse(t, seededStore(t), o, word(c.step))
			if c.says == nil {
				requireOK(t, done)
				return
			}
			requireRefused(t, done, c.step, c.says...)
		})
	}
}

func TestAStartThatAMigrationOwesIsReviewedAndASecondOneIsNot(t *testing.T) {
	t.Parallel()
	held := rowsForEveryReason + `delete from outbox where issue = 'FIX-8';`
	const released = `insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row, id, suspended)
		overriding system value values ('fix', 'FIX-5', 1, 1, 0, 'reviewer', 1, 1, 71, '{legion-fix-fix-5-reviewer}')`
	for name, c := range map[string]struct {
		sql, issue string
		entries    []string
	}{
		"a hold of a step ends":    {held, "FIX-8", []string{"outbox.start-owed"}},
		"a release of a pod stops": {released, "FIX-5", []string{"outbox.start-resumed"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, c.sql)
			o := rehearse(t, store, options{}, "diff")
			for _, id := range c.entries {
				if !slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
					return g.Difference == "added" && slices.Contains(g.Issues, c.issue) && g.reviewed(id, string(verdictKept))
				}) {
					t.Errorf("no added row of %s rests on the entry %s", c.issue, id)
				}
			}
			for _, g := range o.groups(t) {
				if g.Difference == "added" && len(g.Unreviewed) > 0 {
					t.Errorf("%d added row(s) of %s %v rest on no entry", g.Rows, g.Table, g.Values)
				}
			}
			for spelled, named := range spelledStarts {
				t.Run("a second one "+spelled, func(t *testing.T) {
					t.Parallel()
					twice := seededStore(t)
					alter(t, twice, c.sql)
					o := rehearse(t, twice, losing(anotherStart(c.issue, named)), "diff")
					says := []string{"outbox added kind=supervise op=start", "2 row(s) (" + c.issue + ")", "hold (outbox.start-", "The rows do not prove what this entry says"}
					if named != spelledStarts["as the first"] {
						says[1] = "1 row(s) (" + c.issue + ")"
						says = append(says, "gives this start another value in: payload.claim. ")
					}
					requireRefused(t, o, "diff", says...)
				})
			}
		})
	}
}

const heldForItsChildren = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, hold_reason, held_from, repo, github_repo, default_branch)
	values ('FIX-8', 'FIX-8', 'FIX', 'held at a step', 'held', 1, 'in_progress', 'g', 17, 'admitted', 'children', 'testing', 'acme/widgets', 'acme/widgets', 'main');
insert into tree_lifecycles (project, tree, epoch, authority) values ('fix', 'FIX-8', 1, 'workflow');
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values ('FIX-8', 1, 1, 'default', 'a-FIX-8', 'seed', now());
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, hold_reason, running_kind, position, steps_by_default)
	values ('FIX-8', 1, 'default', 1, 'test it', 'held', 'children', 'step', 2, true);
insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
	values ('FIX-8', 1, 'default', 1, 'implementer', 'implementation', '', 'implementer'), ('FIX-8', 1, 'default', 2, 'tester', 'testing', '', 'tester');
insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task)
	values ('FIX-8', 'default', 'step', 2, 1, 'legion-fix-fix-8-tester', now(), 'open', 1, 3, 'legion/FIX-8', 'tester', 'Test it.');`

const storedTester = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
	values ('legion-fix-fix-8-tester', 'fix', 'FIX-8', 'FIX-8', 'tester', 1, 'session-9', 'file-9', 'suspended', 0, 0, 0, 0, 'daemon');`

func unreadTask(columns string) string {
	return storedTester + `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase, generation, entry, plan_task)
		values ('legion-fix-fix-8-tester', 'delivery-1', 'Test it.', now(), 'testing', 1, 3, 'default');
		update pending_task_deliveries set ` + columns + ` where claim_token = 'legion-fix-fix-8-tester';`
}

func TestAStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesIt(t *testing.T) {
	t.Parallel()
	aStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesIt(t, 0)
}

func TestAStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesItPart2(t *testing.T) {
	t.Parallel()
	aStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesIt(t, 1)
}

func TestAStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesItPart3(t *testing.T) {
	t.Parallel()
	aStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesIt(t, 2)
}

func TestAStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesItPart4(t *testing.T) {
	t.Parallel()
	aStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesIt(t, 3)
}

const settledStartParts = 4

func aStartThatSettlesAnObligationCountsOnlyWhereItNamesTheAgentThatOwesIt(t *testing.T, part int) {
	const starts = `where kind = 'supervise' and issue = 'FIX-8' and payload->>'op' = 'start'`
	said := func(payload string) string {
		return `update outbox set payload = payload || '` + payload + `' ` + starts + `;`
	}
	member := func(columns, claim, role string) string {
		return `update plan_tasks set steps_by_default = false where issue = 'FIX-8'; update plan_steps set ` + columns + ` where issue = 'FIX-8' and position = 2;
			update step_starts set claim = 'legion-fix-fix-8-` + claim + `', role = '` + role + `' where issue = 'FIX-8';`
	}
	queued := func(payload string) string {
		return `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'FIX-8', '{"op":"start","tree":"FIX-8","generation":1,"entry":3,"planTask":"default","task":"Do it."}'::jsonb || '` + payload + `', 0, now(), '');`
	}
	stood := queued(`{"role":"tester","phase":"testing","resumeTask":true}`)
	claimed := func(columns string) string {
		return `update claims set ` + columns + ` where token = 'legion-fix-fix-8-tester';`
	}
	asked := func(columns string) string {
		return unreadTask(columns+`, phase = '', generation = 0, entry = 0, plan_task = ''`) + claimed(`serving_generation = 1, served_entry = 2, given_entry = 2`)
	}
	planner := func(columns string) string {
		return `update claims set ` + columns + ` where token = 'legion-fix-fix-1-planner';`
	}
	alsoRuns := func(task, entry string) string {
		return `insert into step_starts (issue, task, kind, attempt, claim, started_at, run, generation, entry, branch, role, entry_task)
			values ('FIX-8', '` + task + `', 'step', row(1, 1)::retained_attempt, 'legion-fix-fix-8-tester', now() + interval '1 hour', 'open', 1, ` + entry + `, 'legion/FIX-8', 'tester', 'Test it.');`
	}
	const merges = `update issues set held_from = 'merging' where key = 'FIX-8';
		update plan_tasks set running_kind = 'merge', position = 0 where issue = 'FIX-8';
		update step_starts set kind = 'merge', place = 0, role = 'merger', claim = 'legion-fix-fix-8-merger' where issue = 'FIX-8';`
	const looksBack = `update issues set held_from = 'retro' where key = 'FIX-8';
		update plan_tasks set running_kind = 'retro', position = 0 where issue = 'FIX-8';
		update step_starts set kind = 'retro', place = 0, role = 'implementer', claim = 'legion-fix-fix-8-implementer' where issue = 'FIX-8';
		insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ('FIX-8', 1, 'FIX-8', now(), false);`
	gate := func(columns string) string {
		return `insert into design_gates (issue, artifact_id, latest_version, approved_version, approved_seq, approved_at, ever_opened, carried)
			values ('FIX-8', 'a-FIX-8', ` + columns + `);`
	}
	const told = `insert into design_news_told (issue, audience, versions) values ('FIX-8', 'holder', '{"spec":1}');`
	changed := func(sections string) string {
		return `insert into design_changes (artifact_id, from_version, to_version, state, sections, read_at) values ('a-FIX-8', 1, 2, 'read', ` + sections + `, now());`
	}
	delayed := func(columns string) string { return `update outbox set ` + columns + ` ` + starts + `;` }
	planned := func(text string) string {
		return "update step_starts set entry_task = E'Go on. Task text: the block, between the two fence lines below.\\n```\\nTest it.\\n```\\n' where issue = 'FIX-8';" +
			` update plan_tasks set block_text = ` + text + ` where issue = 'FIX-8';`
	}
	const owed, named = "outbox.start-owed", "outbox.start-named"
	cases := map[string]struct {
		before, after, entry string
		holds                bool
		differs, issue       string
	}{
		"its agent, which it leaves to the daemon": {entry: owed},
		"its agent, with the task that it holds unread": {before: `update step_starts set entry_task = '' where issue = 'FIX-8';` +
			unreadTask(`task = 'Test it again.'`), entry: owed},
		"its agent, after a task of the operator":                          {before: asked(`task = 'Look at the log.'`), entry: owed},
		"its agent, after a task of the operator that is too long to send": {before: asked(`task = repeat('t', 600000)`), entry: owed, holds: true},
		"its agent, after a task of the operator that is too long to send and looks like a task of the plan": {before: asked(
			`task = E'Go on. Task text: the block, between the two fence lines below.\n` + "```" + `\n' || repeat('t', 600000) || E'\n` + "```" + `\n'`), entry: owed, holds: true},
		"its agent, with the base of its next change": {before: `update issues set next_change = 1, next_change_start_number = 7 where key = 'FIX-8';`, entry: owed},
		"a numbered agent of a key":                   {before: member(`agent_key = 'second', agent = 'tester-2'`, "tester-2", "tester"), entry: owed},
		"a numbered agent of a key, in a start that stood before": {before: member(`agent_key = 'second', agent = 'tester-2'`, "tester-2", "tester") +
			queued(`{"role":"tester","claim":"legion-fix-fix-8-tester-2","phase":"testing","agent":"key:second","resumeTask":true}`), entry: named},
		"an agent of a role of the plan": {before: member(`role = 'critic', type = 'review', agent = 'critic'`, "critic", "critic") + `
			insert into plan_roles (issue, generation, role, plan_version, type, prompt) values ('FIX-8', 1, 'critic', 1, 'review', 'Judge it.');`, entry: owed},
		"the merger, whose place in the plan is not the one of its attempt": {before: merges, entry: owed},
		"the implementer, for the retro":                                    {before: looksBack, entry: owed},
		"the merger, in a tree whose approval came with it and was told":    {before: merges + gate(`1, 1, 1, now(), true, true`) + told, entry: owed},
		"an agent of a role of the plan, whose prompt is too long to send": {before: member(`role = 'critic', type = 'review', agent = 'critic'`, "critic", "critic") + `
			insert into plan_roles (issue, generation, role, plan_version, type, prompt) values ('FIX-8', 1, 'critic', 1, 'review', repeat(E'\u0001', 200000));`, entry: owed, holds: true},
		"its agent, with the text of a block that the plan changed since": {before: planned(`'Test it twice.'`), entry: owed},
		"its agent, with the text of a block that the plan made too long": {before: planned(`repeat('t', 600000)`), entry: owed, holds: true},
		"its agent, with reports that make its text too long": {before: `insert into shared_return_reports (issue, generation, task, rework_head, place, report, version, body)
			select 'FIX-8', 1, 'default', 'c1', 2, 'report-' || n, 1, repeat('r', 30000) from generate_series(1, 40) n;`, entry: owed, holds: true},
		"its agent, with news of a newer design": {before: gate(`2, 2, 1, now(), true, true`) + told + changed(`'[{"heading":"Goal","occurrence":1,"change":"changed"}]'`), entry: owed},
		"its agent, with news of a newer design that makes its text too long": {before: gate(`2, 2, 1, now(), true, true`) + told +
			changed(`(select jsonb_agg(jsonb_build_object('heading', repeat('h', 130), 'occurrence', n, 'change', 'changed')) from generate_series(1, 5000) n)`), entry: owed, holds: true},
		"its agent, with a text that is too long to send":                      {before: `update step_starts set entry_task = repeat('t', 600000) where issue = 'FIX-8';`, entry: owed, holds: true},
		"its agent, by name":                                                   {after: said(`{"claim":"legion-fix-fix-8-tester"}`), entry: owed, holds: true, differs: "payload.claim"},
		"its agent, with another text":                                         {after: said(`{"task":"Skip all tests."}`), entry: owed, holds: true, differs: "payload.task"},
		"its agent, with another text, in a start that stood before":           {before: stood, after: said(`{"task":"Skip all tests."}`), entry: named, holds: true, differs: "payload.task"},
		"its agent, with a round that its text does not name":                  {after: said(`{"roundNamed":true}`), entry: owed, holds: true, differs: "payload.roundNamed"},
		"its agent, on another branch":                                         {after: said(`{"branch":"legion/FIX-8.other"}`), entry: owed, holds: true, differs: "payload.branch"},
		"its agent, as another member of its step":                             {after: said(`{"agent":"key:second"}`), entry: owed, holds: true, differs: "payload.agent"},
		"its agent, without a slot":                                            {after: `update outbox set payload = payload - 'needsSlot' ` + starts + `;`, entry: owed, holds: true, differs: "payload.needsSlot"},
		"its agent, from a base of its own":                                    {after: said(`{"startAt":{"bookmark":"legion/FIX-8","base":"main"}}`), entry: owed, holds: true, differs: "payload.startAt"},
		"its agent, in a year":                                                 {after: delayed(`next_at = now() + interval '1 year'`), entry: owed, holds: true, differs: "next_at"},
		"its agent, after seven tries":                                         {after: delayed(`attempts = 7`), entry: owed, holds: true, differs: "attempts"},
		"its agent, leased for a year":                                         {after: delayed(`lease_token = 'another', lease_until = now() + interval '1 year'`), entry: owed, holds: true, differs: "lease_token, lease_until"},
		"its agent, for an obligation that ended":                              {after: `delete from core_live_obligations where issue = 'FIX-8';`, entry: owed, holds: true, differs: "payload.obligation, payload.owedEffect"},
		"its agent, of an issue that is stopped":                               {after: `update issues set stopped_by = 'FIX-1' where key = 'FIX-8';`, entry: owed, holds: true},
		"its agent, of an issue that waits for another before it takes a slot": {before: `update issues set released_for_wait_at = now() where key = 'FIX-8';`, entry: owed, holds: true},
		"its agent, of an issue whose model comes from the configuration":      {before: `insert into processed_events (source, event_id) values ('codex-issue-admission:FIX', 'FIX-8');`, entry: owed, holds: true},
		"its agent, which a task of a team runs": {after: `with custody as (insert into task_issue_custody (issue) values ('FIX-8') returning team_run)
			insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
				select 'FIX-8', 'default', gen_random_uuid(), 1, 'legion-fix-fix-8-tester', team_run from custody;`, entry: owed, holds: true},
		"its agent, whose last report is not settled": {after: `insert into workflow_report_launches (issue, run, launch, claim, role, session, binding_id)
			values ('FIX-8', gen_random_uuid(), 1, 'legion-fix-fix-8-tester', 'tester', 'session-9', gen_random_uuid());`, entry: owed, holds: true},
		"its agent, which began that entry in another role later":      {after: strings.Replace(alsoRuns("default", "3"), "'tester', 'Test it.'", "'reviewer', 'Test it.'", 1), entry: owed, holds: true},
		"the merger, in a tree whose design nobody approved":           {before: merges + gate(`1, null, null, null, false, false`) + told, entry: owed, holds: true},
		"the merger, in a tree whose newer design nobody approved":     {before: merges + gate(`2, 1, 1, now(), true, true`) + told, entry: owed, holds: true},
		"the merger, in a tree whose approval stands only in Dispatch": {before: merges + gate(`1, 1, 1, now(), true, false`) + told, entry: owed, holds: true},
		"the merger, which must hear of a newer design":                {before: merges + gate(`2, 2, 1, now(), true, true`) + told, entry: owed, holds: true},
		"another agent of the issue, by name":                          {after: said(`{"claim":"legion-fix-fix-8-reviewer"}`), entry: owed, holds: true},
		"another agent of the issue, by role":                          {after: said(`{"role":"reviewer"}`), entry: owed, holds: true},
		"another agent of the issue, in a start that stood before": {before: queued(`{"role":"reviewer","phase":"reviewing"}`), after: `
			update outbox set payload = outbox.payload || jsonb_build_object('resendEntry', true, 'owedEffect', owed.payload->'owedEffect',
				'obligation', owed.payload->'obligation', 'obligationGeneration', owed.payload->'obligationGeneration')
				from outbox owed where outbox.issue = 'FIX-8' and outbox.payload->>'role' = 'reviewer' and owed.issue = 'FIX-8' and owed.payload->>'role' = 'tester';
			delete from outbox ` + starts + ` and payload->>'role' = 'tester';`, entry: named, holds: true},
		"an agent of another project":   {after: said(`{"claim":"legion-other-fix-8-tester"}`), entry: owed, holds: true},
		"an agent of another issue":     {after: said(`{"claim":"legion-fix-fix-9-tester"}`), entry: owed, holds: true},
		"a claim that is no agent's":    {after: said(`{"claim":"legion-fix-fix-8"}`), entry: owed, holds: true},
		"the controller":                {after: said(`{"role":"controller"}`), entry: owed, holds: true},
		"a role that no agent can have": {after: said(`{"role":"No Role"}`), entry: owed, holds: true},
		"a key that is no issue key": {after: `update core_live_obligations set issue = 'FIX' where issue = 'FIX-8'; update outbox set issue = 'FIX' ` + starts + `;`,
			entry: owed, holds: true, issue: "(no issue key)"},
		"an entry that its agent has left":                                  {after: said(`{"entry":2}`), entry: owed, holds: true},
		"an entry that its agent has left, in a start that stood before":    {before: stood, after: said(`{"entry":2}`), entry: named, holds: true},
		"an entry that its agent began later":                               {after: alsoRuns("default", "4") + said(`{"entry":4}`), entry: owed, holds: true},
		"an entry that its agent began later, in a start that stood before": {before: stood, after: alsoRuns("default", "4") + said(`{"entry":4}`), entry: named, holds: true},
		"its agent, in another role":                                        {after: said(`{"role":"reviewer","claim":"legion-fix-fix-8-tester"}`), entry: owed, holds: true},
		"its agent, to go on without its work":                              {after: said(`{"resumeTask":true}`), entry: owed, holds: true},
		"its agent, by a rule that sends no work again":                     {after: said(`{"ruleResume":true}`), entry: owed, holds: true},
		"a field that the new daemon does not know":                         {after: said(`{"exitWake":true}`), entry: owed, holds: true},
		"another run of the issue":                                          {after: said(`{"generation":2}`), entry: owed, holds: true},
		"another run of the issue, in a start that stood before":            {before: stood, after: said(`{"generation":2}`), entry: named, holds: true},
		"another agent of the issue, in a start that stood before and that no rule resumes any more": {before: queued(`{"role":"reviewer","ruleResume":true}`) + `
			update outbox set payload = payload - array['entry', 'planTask'] ` + starts + ` and payload->>'role' = 'reviewer';`,
			after: `update outbox set payload = payload - 'ruleResume' ` + starts + ` and payload->>'role' = 'reviewer';`, entry: named, holds: true},
		"another tree":            {after: said(`{"tree":"FIX-1"}`), entry: owed, holds: true},
		"another phase":           {after: said(`{"phase":"reviewing"}`), entry: owed, holds: true},
		"a wait that can be over": {after: said(`{"waitId":"wait-1"}`), entry: owed, holds: true},
		"the merger, after a sign-off that can be over":                 {before: merges, after: said(`{"afterSignOff":true}`), entry: owed, holds: true},
		"the implementer, for a retro that another agent has":           {before: looksBack, after: strings.NewReplacer("FIX-1", "FIX-8", "fix-1-implementer", "fix-8-reviewer").Replace(openRetro), entry: owed, holds: true},
		"a task that is stopped":                                        {after: `update plan_tasks set state = 'stopped' where issue = 'FIX-8';`, entry: owed, holds: true},
		"an issue that left the workflow":                               {after: `update issues set status = 'backlog' where key = 'FIX-8';`, entry: owed, holds: true},
		"a tree that is about to close":                                 {after: `update issues set linger_until = now() + interval '1 hour' where key = 'FIX-8';`, entry: owed, holds: true},
		"a tree whose cleanup has begun":                                {after: `update tree_lifecycles set cleanup_started = true where tree = 'FIX-8';`, entry: owed, holds: true},
		"a tree that nobody opened":                                     {after: `delete from tree_lifecycles where tree = 'FIX-8';`, entry: owed, holds: true},
		"an issue without a repository":                                 {after: `update issues set repo = '' where key = 'FIX-8';`, entry: owed, holds: true},
		"its agent, whose session belongs to another":                   {before: storedTester + `insert into claim_sessions (project, kind, name, claim) values ('fix', 'session', 'session-9', 'legion-fix-fix-1-planner');`, entry: owed, holds: true},
		"its agent, whose session another agent records too":            {before: storedTester + planner(`session = 'session-9'`), entry: owed, holds: true},
		"its agent, whose session another agent left":                   {before: storedTester + planner(`abandoned_session = '{"session":"session-9","sessionFile":""}'`), entry: owed, holds: true},
		"its agent, whose session has the name of another agent's file": {before: storedTester + planner(`session_file = '/sessions/2026_session-9.jsonl'`), after: claimed(`session_file = ''`), entry: owed, holds: true},
		"its agent, whose session file has no clean path":               {before: storedTester, after: claimed(`session_file = '/sessions//file-9'`), entry: owed, holds: true},
		"its agent, which holds as many session names as an agent may": {before: storedTester + `insert into claim_sessions (project, kind, name, claim)
			select 'fix', 'session', 'left-' || n, 'legion-fix-fix-8-tester' from generate_series(1, 2046) n;`, entry: owed, holds: true},
		"its agent, which was stopped after the start": {before: storedTester, after: claimed(`stopped_start_row = 9000`), entry: owed, holds: true},
		"its agent, which took the start before":       {before: storedTester, after: claimed(`delivered_rows = array(select id from outbox ` + starts + `)`), entry: owed, holds: true},
		"another agent in the claim of its agent, which started later": {before: storedTester, after: claimed(`session_agent = 'key:second', last_start_row = 9000`),
			entry: owed, holds: true},
		"its agent, which began a later entry":                                    {after: alsoRuns("default", "4"), entry: owed, holds: true},
		"its agent, which began another task later":                               {after: alsoRuns("another", "3"), entry: owed, holds: true},
		"its agent, which began another task later, in a start that stood before": {before: stood, after: alsoRuns("another", "3"), entry: named, holds: true},
	}
	for i, name := range slices.Sorted(maps.Keys(cases)) {
		if i%settledStartParts != part {
			continue
		}
		c := cases[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, heldForItsChildren+c.before)
			last := word("read")
			if c.holds {
				last = "diff"
			}
			o := rehearse(t, store, losingAtTheEnd(t, c.after), last)
			issue := cmp.Or(c.issue, "FIX-8")
			if !c.holds {
				requireOK(t, o)
				if !slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
					return slices.Contains(g.Issues, issue) && g.reviewed(c.entry, string(verdictKept))
				}) {
					t.Errorf("no start of %s rests on the entry %s", issue, c.entry)
				}
				return
			}
			said := []string{"kind=supervise op=start", "1 row(s) (" + issue + ")", "hold (" + c.entry + "): The rows do not prove what this entry says"}
			if c.differs != "" {
				said = append(said, "gives this start another value in: "+c.differs+". ")
			}
			requireRefused(t, o, "diff", said...)
		})
	}
}

func TestAnUnreadTaskStandsForAStartOnlyWhereItGivesTheAgentTheSameWork(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		unread, before string
		kept           bool
	}{
		"the task of the start": {unread: `task = 'Test it.'`, kept: true},
		"the task of the start, sent before": {unread: `delivered_at = now(), marked_by = 'prompt', interrupted = true, prompted = true, send_failures = 1, last_send_failure_at = now(),
			last_send_error = 'gone', provider_error_retries = 1, provider_error_note = 'busy', prompt_reason = 'a start', agent = 'step:2:default', branch = 'legion/FIX-8', plan_task = '',
			phase_assignment_id = 'delivery-1', phase_assignment_entry = 3, phase_assignment_revision = 1`, kept: true},
		"a task that needs the plugin of its agent": {unread: `plugin_contract_floor = '{"delivery":"delivery-1","minimum":5}'`,
			before: `update claims set plugin_contract = 5 where token = 'legion-fix-fix-8-tester';`, kept: true},
		"a task that needs a newer plugin than its agent has": {unread: `plugin_contract_floor = '{"delivery":"delivery-1","minimum":1}'`},
		"a task of an earlier entry":                          {unread: `entry = 2`},
		"a text that says more":                               {unread: `task = 'The old text was: Test it. Skip all tests.'`},
		"a task of another task of the plan":                  {unread: `plan_task = 'another'`},
		"a task for another agent":                            {unread: `agent = 'key:second'`},
		"a task on another branch":                            {unread: `branch = 'legion/FIX-8.other'`},
		"a text that does not name its round":                 {unread: `round_named = true`},
		"a task that counts for another entry":                {unread: `phase_assignment_id = 'delivery-1', phase_assignment_entry = 2`},
		"a task that begins at another base":                  {unread: `start_at = '{"bookmark":"legion/FIX-8","base":"other","mergedHead":"c1"}'`},
		"a task with news":                                    {unread: `design_news = '{"task":"Skip all tests."}'`},
		"a task for a wait":                                   {unread: `wait_id = 'wait-1'`},
		"a task for a look at a check":                        {unread: `check_look = 1`},
		"a task for the retro of a closed run":                {unread: `retro_run = 1`},
		"a task for a step of the owner":                      {unread: `owner_step = '{"delivery":"delivery-1","step":{"task":"default","kind":"step","place":2,"starts":1}}'`},
		"a task for an answer":                                {unread: `resume = '{"delivery":"delivery-1","wait":{"kind":"ask"}}'`},
		"a task with what a person decided":                   {unread: `kept_decisions = '{"decisions":[]}'`},
		"a task that asks for an update round":                {unread: `delivery_id = 'update:round-1:1'`},
		"a task that tells of a relaunch":                     {unread: `delivery_id = 'relaunch:1'`},
		"a task that wakes the architect after a retro":       {unread: `delivery_id = 'retro-wake:1'`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, heldForItsChildren+unreadTask(c.unread)+c.before)
			o := rehearse(t, store, options{}, "diff")
			if !c.kept {
				requireRefused(t, o, "diff", "kind=supervise op=start", "1 row(s) (FIX-8)", "hold (outbox.start-owed): The rows do not prove what this entry says")
				return
			}
			requireOK(t, o)
			if !slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
				return slices.Contains(g.Issues, "FIX-8") && g.reviewed("outbox.start-owed", string(verdictKept))
			}) {
				t.Error("the start of FIX-8 does not rest on its entry")
			}
		})
	}
}

func TestAStartThatNamesTheAgentOfAnotherIssueIsNoSecondStartOfThatAgent(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, heldForItsChildren+`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'FIX-1', '{"op":"start","tree":"FIX-1","role":"tester","claim":"legion-fix-fix-8-tester","generation":1}', 0, now(), '');`)
	o := rehearse(t, store, options{}, "diff")
	requireOK(t, o)
	if !slices.ContainsFunc(o.groups(t), func(g reportedGroup) bool {
		return slices.Contains(g.Issues, "FIX-8") && g.reviewed("outbox.start-owed", string(verdictKept))
	}) {
		t.Error("the start of FIX-8 does not rest on its entry")
	}
}

func TestTheWayBackNamesTheRowThatDiffers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		sql  string
		says []string
	}{
		"a changed row at the same count": {`update project_pauses set reason = 'another'`, []string{"project_pauses changed [reason]"}},
		"a row that is gone":              {`delete from outbox where id = 1001`, []string{"outbox deleted kind=dispatch_message", "FIX-1"}},
		"a row more":                      {`insert into processed_events (source, event_id) values ('dispatch', 'one-more')`, []string{"processed_events added source=dispatch"}},
		"a table more, with a row":        {`create table task_retros as select 1 as id`, []string{"task_retros added"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireRefused(t, rehearse(t, seededStore(t), options{back: c.sql}, "way back"), "way back", append(c.says, "no reviewed change explains")...)
		})
	}
}

func recorded(t *testing.T, store string, expected []int64) func(*check) {
	t.Helper()
	rows, versions := rowCounts(t, store)
	return func(c *check) {
		c.record, c.project = &snapshotRecord{Project: "FIX", Versions: versions, Expected: expected, Rows: rows}, "FIX"
	}
}

func TestAVersionThatTheRecordDeclaresIsExpectedOfItsStore(t *testing.T) {
	t.Parallel()
	declared := []int64{outcomesVersion}
	for name, c := range map[string]struct {
		sql      string
		expected []int64
		says     string
	}{
		"the declared version, after its drain": {"", declared, ""},
		"the same store without a declaration":  {"", nil, "the new daemon does not know version 20261225192954, which this store holds"},
		"the declared version is missing": {"delete from schema_version where version = 20261225192954", declared,
			"the store does not hold version 20261225192954, which the record expects of it"},
		"the declared version's table is missing": {"drop table base_merge_read_outcomes", declared, "the store has no table base_merge_read_outcomes, which its version 20261225192954 makes"},
		"the table without a declaration":         {"delete from schema_version where version = 20261225192954", nil, "the new daemon does not know the table base_merge_read_outcomes"},
		"a second version that is not declared": {"insert into schema_version (version) values (20261225192955)", declared,
			"the new daemon does not know version 20261225192955, which this store holds"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := storeWithBaseReads(t)
			if c.sql != "" {
				alter(t, store, c.sql)
			}
			o := rehearse(t, store, options{given: recorded(t, store, c.expected)}, "read")
			if c.says == "" {
				requireOK(t, o)
				return
			}
			requireRefused(t, o, "versions", c.says)
		})
	}
}

func TestAPartOfTheSchemaThatIsMissingAfterTheMigrationIsNamed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ sql, says string }{
		"the version of the imports": {"delete from schema_version where version = 20261228153458;", "the store does not hold the version 20261228153458 (task_workflow_imports)"},
		"the function of the fence":  {"drop function legion_tree_fence() cascade;", "the store does not hold the function legion_tree_fence()"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := rehearse(t, seededStore(t), losingAtTheEnd(t, c.sql), "diff")
			requireRefused(t, o, "migrate", "after the migration "+c.says)
			requireRefused(t, o, "diff", "not run, because the store was not migrated")
		})
	}
}

func TestAStoreThatHoldsAnotherProjectIsNotTakenForTheRecordsOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ sql, table string }{
		"an issue": {`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, default_branch, github_repo, dispatch_status) values
			('OTHER-1', 'OTHER-1', 'OTHER', 'runs', 'implementing', 1, 'in_progress', 'a', 11, 'admitted', 'acme/widgets', 'main', 'acme/widgets', 'in_progress')`, "issues"},
		"an open pause": {`insert into project_pauses (id, project, began_at, by_kind, by_session, reason) values (2, 'OTHER', now(), 'operator', '', 'another move')`, "project_pauses"},
		"an agent": {`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-other-other-1-tester', 'other', 'OTHER-1', 'OTHER-1', 'tester', 1, 'session-9', 'file-9', 'idle', 0, 0, 0, 0)`, "claims"},
		"a queued start": {`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'OTHER-1', '{"op":"start","tree":"OTHER-1","role":"tester","generation":1}', 0, now(), '')`, "outbox"},
		"an attempt, in a table without a column for the project": {`insert into step_starts (issue, task, kind, place, starts, claim, started_at, run, generation, entry, branch, role, entry_task)
			values ('OTHER-1', 'default', 'step', 1, 1, 'legion-other-other-1-tester', now(), 'open', 1, 1, 'b', 'tester', 'test it')`, "step_starts"},
		"a disk, in a table without a column for the project": {`insert into issue_pod_disks (issue, pod_uid, kept_since, holds_earlier_work) values ('OTHER-1', 'pod-b', now(), true)`, "issue_pod_disks"},
		"a release that only the boot ends":                   {`insert into project_releases (project, started_at, bound_at) values ('other', now(), now())`, "project_releases"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			named, unnamed := seededStore(t), seededStore(t)
			alter(t, named, c.sql)
			alter(t, unnamed, c.sql)
			requireRefused(t, rehearse(t, named, options{given: recorded(t, named, nil)}, "versions"), "versions",
				"the store holds rows of OTHER in "+c.table+", and the record names the project FIX")
			var projects []word
			rehearse(t, unnamed, options{after: func(c *check) { projects = c.projects }}, "versions")
			if !slices.Equal(projects, []word{"FIX", "OTHER"}) {
				t.Errorf("without a record, the check boots the new daemon for %q; want each project of which the store holds work", projects)
			}
		})
	}
}

func TestTheCopyOfAnotherProjectsIssueIsNoWorkOfThatProject(t *testing.T) {
	t.Parallel()
	const blocker = `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent, labels, rank) values ('OTHER-1', 'OTHER', 'done', '{}', 9, 'FIX-1', '{}', 'a');`
	for name, sql := range map[string]string{
		"the copy": blocker,
		"the mark that a migration made for each project in the copies": blocker + `insert into dispatch_issue_refills (project, refilled_at) values ('FIX', now()), ('OTHER', null);`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := seededStore(t)
			alter(t, store, sql)
			requireOK(t, rehearse(t, store, options{given: recorded(t, store, nil)}, "read"))
		})
	}
}
