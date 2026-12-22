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

func TestTakeoverMigrationRetypesOnlyTreeLingerSuspensionsAndRollsBack(t *testing.T) {
	t.Parallel()
	const version = 20261222010854
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into outbox (issue, kind, payload, attempts, next_at, last_error) values
		('LEGION-1', 'supervise', '{"op":"suspend","tree":"LEGION-1","role":"architect","reason":"the tree of LEGION-1 lingers"}', 0, now(), ''),
		('LEGION-2', 'supervise', '{"op":"suspend","tree":"LEGION-1","role":"tester","reason":"the issue left the workflow"}', 0, now(), ''),
		('LEGION-3', 'supervise', '{"op":"suspend","tree":"LEGION-1","role":"tester","reason":"the tree of LEGION-9 lingers"}', 0, now(), ''),
		('LEGION-4', 'supervise', '{"op":"release","tree":"LEGION-1","role":"tester","reason":"the tree of LEGION-1 lingers"}', 0, now(), '')`)
	const kept = `select issue || ' ' || kind || ' ' || (payload - 'op')::text from outbox order by issue`
	payloads := rowsAsText(t, st, kept)
	if len(payloads) != 4 {
		t.Fatalf("seeded %d outbox rows, want four", len(payloads))
	}
	assertRows := func(want ...string) {
		t.Helper()
		if got := rowsAsText(t, st, `select issue || ':' || (payload->>'op') from outbox order by issue`); !slices.Equal(got, want) {
			t.Fatalf("outbox operations = %v, want %v", got, want)
		}
		if got := rowsAsText(t, st, kept); !slices.Equal(got, payloads) {
			t.Fatalf("changing the operation rewrote outbox payloads: got %v, want %v", got, payloads)
		}
	}
	applyVersion(t, st, version)
	assertRows("LEGION-1:tree_linger_suspend", "LEGION-2:suspend", "LEGION-3:suspend", "LEGION-4:release")
	execAll(t, st, wayBackOf(t, version, "the release that adds workflow takeover"))
	assertRows("LEGION-1:suspend", "LEGION-2:suspend", "LEGION-3:suspend", "LEGION-4:release")
}

func TestTakeoverWayBackRestoresThePhysicalDesignNewsReader(t *testing.T) {
	t.Parallel()
	const version = 20261222010854
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'former root', 'implementing', 1, 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'receiving root', 'planning', 2, 2, 'in_progress', 'B', 1)`,
		`insert into design_news_told (issue, audience, versions, told_at)
		values ('LEGION-1', 'holder', '{"spec":3}', now())`)
	const oldTree = `select issue from design_news_told_in('LEGION-1')`
	const receivingTree = `select issue from design_news_told_in('LEGION-2')`
	const oldCredit = `select issue from design_news_credits(
		'{"items":[{"issue":"LEGION-1","audience":"holder","step":"spec","from":3,"to":4,"generation":1,"tree_generation":1}]}')`
	check := func(query string, want ...string) {
		t.Helper()
		if got := rowsAsText(t, st, query); !slices.Equal(got, want) {
			t.Errorf("%s returned %v, want %v", query, got, want)
		}
	}
	check(oldTree, "LEGION-1")
	check(oldCredit, "LEGION-1")

	applyVersion(t, st, version)
	execAll(t, st, `insert into issue_managers (issue, tree, managed_away, operation) values
		('LEGION-1', 'LEGION-2', true, '9fb266d3-ecb8-4ee3-ab1c-1cda14c404ae')`)
	check(oldTree)
	check(receivingTree)
	check(oldCredit)

	// This fixture has no committed takeover; remove the synthetic overlay before downgrading.
	execAll(t, st, `delete from issue_managers where issue = 'LEGION-1'`,
		wayBackOf(t, version, "the release that adds workflow takeover"))
	check(oldTree, "LEGION-1")
	check(receivingTree)
	check(oldCredit, "LEGION-1")
}

func TestTakeoverMigrationKeepsUnattributedDesignNewsAsHistory(t *testing.T) {
	t.Parallel()
	const version = 20261222010854
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 1, 'in_progress', 'A', 1)`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version)
		values ('LEGION-1', 'spec', 'replacement', 2, 2)`,
		`insert into design_news_told (issue, audience, versions, unreached, told_at)
		values ('LEGION-1', 'holder', '{"spec":8}', '[{"step":"spec","from":10,"to":12}]', now())`)
	const active = `select versions::text from design_news_told_in('LEGION-1')`
	if got := rowsAsText(t, st, active); !slices.Equal(got, []string{`{"spec": 8}`}) {
		t.Fatalf("the previous reader credits %v; want the unscoped version 8", got)
	}
	applyVersion(t, st, version)
	if got := rowsAsText(t, st, active); !slices.Equal(got, []string{`{}`}) {
		t.Fatalf("the new reader credits %v; legacy history must not satisfy the replacement", got)
	}
	execAll(t, st, `select design_news_folded('LEGION-1', 'holder', '', '',
		'[{"step":"spec","artifact":"replacement","from":null,"to":10}]', now(), 'LEGION-1')`)
	if got := rowsAsText(t, st, active); !slices.Equal(got, []string{`{"spec": 10}`}) {
		t.Fatalf("after telling replacement 10, the reader credits %v; want 10 without the unattributed link to 12", got)
	}
	if got := rowsAsText(t, st, `select ((versions->>'spec') = '8' and unreached @> '[{"step":"spec","from":10,"to":12}]')::text
		from design_news_told`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the old versions and unreached links were not both kept as history: %v", got)
	}
}

func TestTakeoverWayBackPacksOnlyTheCurrentDesignDocument(t *testing.T) {
	t.Parallel()
	const version = 20261222010854
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 1, 'in_progress', 'A', 1)`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version)
		values ('LEGION-1', 'spec', 'doc-a', 5, 5), ('LEGION-1', 'criteria', 'doc-c', 4, 4)`)
	applyVersion(t, st, version)
	execAll(t, st, `select design_news_folded('LEGION-1', 'holder', '', '', '[
		{"step":"spec","artifact":"doc-a","from":null,"to":5},
		{"step":"criteria","artifact":"doc-c","from":null,"to":4},
		{"step":"spec","artifact":"doc-a","from":7,"to":8}
	]', now(), 'LEGION-1')`,
		`update design_gates set artifact_id = 'doc-b', latest_version = 2, approved_version = 2 where step = 'spec'`)
	back := wayBackOf(t, version, "the release that adds workflow takeover")
	conn := openWayBackConn(t, st)
	_, err := conn.run(t, back, "")
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Message != "cannot roll back design news whose versions or credits cannot be assigned to the current document of their step" {
		t.Fatalf("roll back after replacing doc-a = %v; want refusal to treat its credits as doc-b's", err)
	}

	// Once the original document is the current document again, all credits can be packed.
	execAll(t, st, `update design_gates set artifact_id = 'doc-a', latest_version = 5, approved_version = 5 where step = 'spec'`)
	if _, err := conn.run(t, back, ""); err != nil {
		t.Fatalf("roll back with only current-document versions and links: %v", err)
	}
	if got := rowsAsText(t, st, `select versions::text from design_news_told_in('LEGION-1')`); !slices.Equal(got, []string{`{"spec": 5, "criteria": 4}`}) {
		t.Fatalf("the restored reader credits %v; want spec 5 and criteria 4", got)
	}
	if got := rowsAsText(t, st, `select (unreached = '[{"step":"spec","from":7,"to":8}]')::text from design_news_told`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the restored ledger did not keep the unreached link in the earlier format: %v", got)
	}
}
