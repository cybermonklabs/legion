package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Each embedded migration's way back (migrations.WayBack) is SQL that PostgreSQL runs: on a store
// that holds every migration, the chain of every way back, newest first as a rollback runs them
// (runTheWaysBack), runs with no error, a block that names <PROJECT> once for the one project. A
// header whose last paragraph holds prose as well as its block gives that prose to PostgreSQL, which
// refuses the whole block before it runs any statement of it.
//
// The control is the newest way back with a line of prose before it, as such a header gives it:
// PostgreSQL refuses it with a syntax error (SQLSTATE 42601), so a block that holds prose fails this
// test where its turn in the chain comes.
func TestEveryWayBackIsSQLThatPostgreSQLRuns(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	chain, err := migrations.WaysBackAbove(0)
	if err != nil {
		t.Fatalf("read the ways back: %v", err)
	}
	if len(chain) == 0 {
		t.Fatal("no embedded migration carries a way back, so the chain would pass while running nothing")
	}
	conn := openWayBackConn(t, st)
	const prose = "Way back, with every daemon sharing this database stopped:\n"
	_, err = conn.run(t, prose+chain[0].Block, "")
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "42601" {
		t.Fatalf("the way back of %s with a line of prose before it = %v, want a syntax error (42601): the run cannot see a block that holds prose",
			chain[0].Name, err)
	}
	runTheWaysBack(t, conn, 0, 0, "ACME")
}

func TestPullRequestApprovalWayBackRetiresWorkflowRoundObligations(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	const previous = pullRequestApprovalVersion - 1
	migrateThrough(t, st, previous)
	oldSchema := schemaShape(t, st)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('ACME-20', 'ACME-20', 'ACME', 'legacy merge', 'merging', 1, 'retro', 'A', 1)`,
		`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
			blocked_attempts, check_runs, generation, snapshot, head_counted, state, base)
			values ('ACME-20', 'acme/widgets', 42, 'legion/ACME-20', 'h2', now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'main')`)
	execAll(t, st, planSQL("ACME-20", "a:running:merge:0")...)
	execAll(t, st, `insert into plan_steps (issue, generation, task, position, role, type, agent)
		values ('ACME-20', 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
			('ACME-20', 1, 'a', 2, 'reviewer', 'review', 'reviewer')`)
	requireDefaults := func(when string) {
		t.Helper()
		const snapshot = `select p.head_sha || ' ' || t.running_kind || ' ' || (p.approval is null)::text || ' ' || t.reruns::text
			from pull_requests p join plan_tasks t using (issue, generation)
			where p.repo = 'acme/widgets' and p.number = 42 and t.task = 'a'`
		if got, want := rowsAsText(t, st, snapshot), []string{"h2 merge true {}"}; !slices.Equal(got, want) {
			t.Fatalf("%s: legacy pull request and task = %q, want %q (head, place, approval absent, no reruns)", when, got, want)
		}
	}
	if got := migrateThrough(t, st, pullRequestApprovalVersion); got != 1 {
		t.Fatalf("upgrade applied %d migrations, want only pull-request approval", got)
	}
	requireDefaults("first upgrade")
	upgradedSchema := schemaShape(t, st)
	execAll(t, st,
		`update pull_requests set approval = '{"yes":false,"resetWhy":"new work","mergerTold":"hold@h2"}'
			where issue = 'ACME-20'`,
		`update plan_tasks set reruns = '{2}' where issue = 'ACME-20' and task = 'a'`)

	// Take the survivor snapshots before adding round material. The two start entries deliberately
	// stand in reverse subject order; the other core's round even has the same subject and episode.
	execAll(t, st,
		`insert into core_obligation_tables (core, project, now, state) values
		('workflow', 'ACME', 300, '{"Table":{"Entries":[
			{"ID":{"Kind":"start","Subject":"ACME-1/z/1/implementer/agent-wait","Episode":11},"Outage":3},
			{"ID":{"Kind":"start","Subject":"ACME-1/a/1/implementer/agent-wait","Episode":13},"Outage":0}
		],"Highest":[
			{"Kind":"start","Subject":"ACME-1/z/1/implementer/agent-wait","Episode":11},
			{"Kind":"start","Subject":"ACME-1/a/1/implementer/agent-wait","Episode":13}
		],"Outage":3,"LastOutage":3,"LastEffect":39},"Issues":null}'),
		('other', 'ACME', 300, '{"Table":{"Entries":[
			{"ID":{"Kind":"round","Subject":"ACME-1/a/reviewer/round","Episode":12},"Outage":0}
		],"Highest":[{"Kind":"round","Subject":"ACME-1/a/reviewer/round","Episode":12}],
		"Outage":0,"LastOutage":0,"LastEffect":3},"Issues":null}'),
		('workflow', 'SOLO', 300, '{"Table":{"Entries":null,"Highest":null,
		"Outage":0,"LastOutage":7,"LastEffect":21},"Issues":null}')`,
		`insert into core_live_obligations (core, project, issue, generation, kind, subject, episode) values
		('workflow', 'ACME', 'ACME-1', 2, 'start', 'ACME-1/z/1/implementer/agent-wait', 11),
		('workflow', 'ACME', 'ACME-1', 2, 'start', 'ACME-1/a/1/implementer/agent-wait', 13),
		('other', 'ACME', 'ACME-1', 2, 'round', 'ACME-1/a/reviewer/round', 12)`,
		`insert into core_outage_origins (core, project, item, issue) values
		('workflow', 'ACME', 3, 'ACME-1'), ('workflow', 'SOLO', 7, 'SOLO-2')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('core_point', 'ACME-1', '{"core":"workflow","project":"ACME","id":39,"due":400,
			"obligation":{"kind":"start","subject":"ACME-1/a/1/implementer/agent-wait","episode":13},"point":"work"}',
			0, to_timestamp(0.4), ''),
		('core_point', 'ACME-1', '{"core":"other","project":"ACME","id":1,"due":400,
			"obligation":{"kind":"round","subject":"ACME-1/a/reviewer/round","episode":12},"point":"work"}',
			0, to_timestamp(0.4), ''),
		('core_outage', 'SOLO-2', '{"project":"SOLO","action":"join","item":7,"effect":18,
			"obligation":{"kind":"round","subject":"SOLO-2/old/reviewer/round","episode":2},"lastError":"no start error is recorded"}',
			0, to_timestamp(0.2), '')`)
	checks := []struct {
		name, query string
		added       int
	}{
		{"live obligations", `select to_jsonb(l)::text from core_live_obligations l order by core, project, kind, subject`, 2},
		{"queued points", `select to_jsonb(o)::text from outbox o where kind = 'core_point' order by id`, 1},
		{"stored obligation tables", `select to_jsonb(t)::text from core_obligation_tables t order by core, project`, 0},
	}
	want := make([][]string, len(checks))
	for i, check := range checks {
		want[i] = rowsAsText(t, st, check.query)
		if len(want[i]) == 0 {
			t.Fatalf("fixture has no surviving %s", check.name)
		}
	}
	const originRows = `select to_jsonb(o)::text from core_outage_origins o order by project`
	origins := rowsAsText(t, st, originRows)
	const outages = `select issue || ' ' || project || ' ' || payload::text from outbox where kind = 'core_outage' order by id`
	joins := rowsAsText(t, st, outages)
	if len(joins) != 1 {
		t.Fatalf("fixture queued %d outage joins, want one", len(joins))
	}
	// The end uses the original issue's lane, even though that issue's round has already ended.
	wantOutages := append(joins, rowsAsText(t, st, `select 'SOLO-2 SOLO ' ||
		'{"item":7,"action":"end","effect":21,"project":"SOLO"}'::jsonb::text`)...)
	execAll(t, st,
		`update core_obligation_tables set state =
			jsonb_insert(jsonb_insert(jsonb_insert(state, '{Table,Entries,1}',
				'{"ID":{"Kind":"round","Subject":"ACME-1/a/reviewer/round","Episode":12},"Outage":3}'),
				'{Table,Highest,1}', '{"Kind":"round","Subject":"ACME-1/a/reviewer/round","Episode":12}'),
				'{Table,Highest,3}', '{"Kind":"round","Subject":"ACME-1/done/reviewer/round","Episode":14}')
			where core = 'workflow' and project = 'ACME'`,
		`update core_obligation_tables set state = '{"Table":{"Entries":[
			{"ID":{"Kind":"round","Subject":"SOLO-1/a/reviewer/round","Episode":3},"Outage":7}
		],"Highest":[{"Kind":"round","Subject":"SOLO-2/old/reviewer/round","Episode":2},
			{"Kind":"round","Subject":"SOLO-1/a/reviewer/round","Episode":3}],
		"Outage":7,"LastOutage":7,"LastEffect":20},"Issues":null}' where core = 'workflow' and project = 'SOLO'`,
		`insert into core_live_obligations (core, project, issue, generation, kind, subject, episode) values
			('workflow', 'ACME', 'ACME-1', 2, 'round', 'ACME-1/a/reviewer/round', 12),
			('workflow', 'SOLO', 'SOLO-1', 1, 'round', 'SOLO-1/a/reviewer/round', 3)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until) values
			('core_point', 'ACME-1', '{"core":"workflow","project":"ACME","id":36,"due":300,
				"obligation":{"kind":"round","subject":"ACME-1/a/reviewer/round","episode":12},"point":"outage"}',
				1, to_timestamp(0.3), '', 'stopped-daemon', to_timestamp(1))`)
	for i, check := range checks {
		if got := rowsAsText(t, st, check.query); len(got) != len(want[i])+check.added || slices.Equal(got, want[i]) {
			t.Fatalf("fixture did not add workflow round material to %s: %q", check.name, got)
		}
	}

	conn := openWayBackConn(t, st)
	for run := 1; run <= 2; run++ {
		runTheWaysBack(t, conn, previous, pullRequestApprovalVersion)
		if got := schemaShape(t, st); !slices.Equal(got, oldSchema) {
			extra, missing := shapeDiff(got, oldSchema)
			t.Fatalf("way back run %d changed the previous schema: extra %q; missing %q", run, extra, missing)
		}
		for i, check := range checks {
			if got := rowsAsText(t, st, check.query); !slices.Equal(got, want[i]) {
				t.Errorf("way back run %d: %s = %q, want only the unchanged survivors %q", run, check.name, got, want[i])
			}
		}
		if got := rowsAsText(t, st, outages); !slices.Equal(got, wantOutages) {
			t.Errorf("way back run %d: queued outages = %q, want only the round-only outage's end after its unchanged join %q", run, got, wantOutages)
		}
		if got := rowsAsText(t, st, originRows); !slices.Equal(got, origins) {
			t.Errorf("way back run %d: outage origins changed from %q to %q", run, origins, got)
		}
	}
	if got := migrateThrough(t, st, pullRequestApprovalVersion); got != 1 {
		t.Fatalf("roll forward applied %d migrations, want only pull-request approval", got)
	}
	if got := schemaShape(t, st); !slices.Equal(got, upgradedSchema) {
		extra, missing := shapeDiff(got, upgradedSchema)
		t.Fatalf("roll forward changed the upgraded schema: extra %q; missing %q", extra, missing)
	}
	requireDefaults("roll forward")
}

// attestationBlockIdentityRelease names the release whose way back the header of
// 20261221211005_attestation_block_identity carries, as a failure to read that block names it.
const attestationBlockIdentityRelease = "the release that binds attestations to the registered plan"

func TestAttestationIdentityMigrationRollsBackAndReapplies(t *testing.T) {
	t.Parallel()
	const version = AttestationBlockIdentityVersion
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-1', 1, 1, 'owner', 'plan-md', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 values ('LEGION-1', 1, 'a', 1, 'Work', 'waiting'), ('LEGION-1', 1, 'c', 1, 'Check', 'waiting')`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
		 values ('LEGION-1', 1, 'a', 'c', 1, 2, 3, 'source', 'read', 'pass', ''), ('LEGION-1', 1, 'a', 'c', 2, 5, 3, 'source', 'read', 'pass', '')`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role) values
		 ('LEGION-1', 1, 'c', 'step', 1, 1, 'legion-legion-legion-1-tester', now(), 'ended', '{"id": "3f0c7d1e-5b2a-4c8d-9e6f-1a2b3c4d5e6f"}', 2, 'legion/LEGION-1', 'tester'),
		 ('LEGION-1', 1, 'c', 'step', 2, 1, 'legion-legion-legion-1-tester', now(), 'ended', '{"id": "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}', 5, 'legion/LEGION-1', 'tester'),
		 ('LEGION-1', 1, 'c', 'step', 2, 2, 'legion-legion-legion-1-reviewer', now(), 'ended', '{"id": "9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a"}', 5, 'legion/LEGION-1', 'reviewer')`)
	// The upgrade and the roll forward apply this migration alone (applyVersion), so the test does
	// not depend on how many later migrations the binary embeds.
	applyVersion(t, st, version)
	// The verdict at place 1 has one run of its place and entry; the one at place 2 has two, a
	// tester's and a reviewer's, so the migration names no run for it.
	if got := rowsAsText(t, st, `select position || ':' || step_id from task_attestations order by position`); !slices.Equal(got, []string{"1:3f0c7d1e-5b2a-4c8d-9e6f-1a2b3c4d5e6f", "2:"}) {
		t.Fatalf("the upgrade named the steps %v, want the one run of place 1 and none for place 2", got)
	}
	execAll(t, st,
		`update plan_tasks set block_id = 'LEGION-1/plan-md#' || task || '@2'`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head,
		     verdict, report, task_block_id, attester_block_id, step_id)
		 values ('LEGION-1', 1, 'a', 'c', 1, 1, 0, 'source', 'read', 'fail', '',
		     'LEGION-1/plan-md#a@2', 'LEGION-1/plan-md#c@2', 'edd9409c-d488-4da1-a3d0-79f99bd689ae')`)
	execAll(t, st, wayBackOf(t, version, attestationBlockIdentityRelease))
	if got := rowsAsText(t, st, `select verdict from task_attestations`); len(got) != 1 || got[0] != "fail" {
		t.Fatalf("rollback read %v, want only the verdict of the current task incarnations", got)
	}
	applyVersion(t, st, version)
	if got := rowsAsText(t, st, `select version::text from schema_version where version = `+strconv.Itoa(version)); len(got) != 1 {
		t.Fatalf("the roll forward recorded %v, want the attestation identity migration", got)
	}
	if got := rowsAsText(t, st, `select verdict from task_attestations where task_block_id = '' and attester_block_id = '' and step_id = ''`); len(got) != 1 || got[0] != "fail" {
		t.Fatalf("roll-forward read %v, want the preserved verdict with no invented identity", got)
	}
}
