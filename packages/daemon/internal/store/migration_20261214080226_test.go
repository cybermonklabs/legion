package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const lingerAndPromotionDeletedRelease = "the release that deletes the linger and the promotion"

// lingerRows is every row the migration and its way back rewrite, in one sorted list: each queued
// row's kind, payload and whether it is due, and each processed outbox event.
const lingerRows = `select o.kind || ' ' || o.payload::text || ' due:' || (o.next_at <= now())::text from outbox o
	union all select 'processed ' || p.event_id from processed_events p where p.source = 'outbox'
	order by 1`

// The migration carries a lingering tree's queued rows into the close that replaces the linger:
// its linger_close row becomes a close_tree row due at once, the tree closes and workspace removals
// name treeClose, the processed close is renamed, and the hand-over status row goes. Its way back
// writes them back in the earlier release's words, gives the root with a close still queued a
// linger that ends at the rollback, and puts back the column and the table that release reads; the
// roll forward then applies the migration again.
func TestTheLingerDeletionCarriesTheQueuedClosesAndRollsBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerAndPromotionDeletedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'done', 1, 'done', 'A', 1, now() + interval '72 hours'),
			('LEGION-2', 'LEGION-1', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'B', 1, null)`,
		`insert into handovers (issue, tree, linger_generation) values ('LEGION-2', 'LEGION-1', 1)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token) values
			('linger_close', 'LEGION-1', '{"generation":1}', 0, now() + interval '72 hours', '', ''),
			('supervise', 'LEGION-2', '{"op":"tree_close","tree":"LEGION-1","role":"implementer","generation":1,"linger":1}', 0, now(), '', ''),
			('workspace_remove', 'LEGION-2', '{"linger":1,"tree":"LEGION-1"}', 0, now(), '', ''),
			('dispatch_status', 'LEGION-2', '{"kind":"hand-over","status":"todo","observedStatus":"in_progress","handOverTree":"LEGION-1","handOverLinger":1}', 0, now(), '', '')`,
		`insert into processed_events (source, event_id) values ('outbox', 'linger:LEGION-9:2'), ('dispatch', 'linger:kept')`,
	)
	before := rowsAsText(t, st, lingerRows)

	if got := migrateThrough(t, st, lingerAndPromotionDeletedVersion); got != 1 {
		t.Fatalf("the upgrade applied %d migrations, want this one", got)
	}
	carried := []string{
		`close_tree {"generation": 1} due:true`,
		"processed close-tree:LEGION-9:2",
		`supervise {"op": "tree_close", "role": "implementer", "tree": "LEGION-1", "treeClose": 1, "generation": 1} due:true`,
		`workspace_remove {"tree": "LEGION-1", "treeClose": 1} due:true`,
	}
	if got := rowsAsText(t, st, lingerRows); !reflect.DeepEqual(got, carried) {
		t.Fatalf("the rows after the upgrade = %q, want %q", got, carried)
	}
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and (table_name = 'issues' and column_name = 'linger_until' or table_name = 'handovers')`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("linger_until and handovers columns after the upgrade = %v, want none", got)
	}

	back := wayBackOf(t, lingerAndPromotionDeletedVersion, lingerAndPromotionDeletedRelease)
	for range 2 {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("the way back: %v", err)
		}
		if got := timesRecorded(t, st, lingerAndPromotionDeletedVersion); got != 0 {
			t.Fatalf("version rows after the way back = %d, want none", got)
		}
		if got := rowsAsText(t, st, `select key || ' ' || (linger_until is not null and linger_until <= now())::text from issues order by key`); !reflect.DeepEqual(got,
			[]string{"LEGION-1 true", "LEGION-2 false"}) {
			t.Fatalf("lingers after the way back = %v, want the root's ended at the rollback and none on the child", got)
		}
		if got := rowsAsText(t, st, `select count(*)::text from handovers`); !reflect.DeepEqual(got, []string{"0"}) {
			t.Fatalf("handovers after the way back = %v, want the table back and empty", got)
		}
	}
	wantBack := []string{
		`linger_close {"generation": 1} due:true`,
		"processed linger:LEGION-9:2",
		`supervise {"op": "tree_close", "role": "implementer", "tree": "LEGION-1", "linger": 1, "generation": 1} due:true`,
		`workspace_remove {"tree": "LEGION-1", "linger": 1} due:true`,
	}
	if got := rowsAsText(t, st, lingerRows); !reflect.DeepEqual(got, wantBack) {
		t.Fatalf("the rows after the way back = %q, want %q (the hand-over status row of %q does not come back)", got, wantBack, before)
	}

	if got := migrateThrough(t, st, lingerAndPromotionDeletedVersion); got != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", got)
	}
	if got := rowsAsText(t, st, lingerRows); !reflect.DeepEqual(got, carried) {
		t.Fatalf("the rows after the roll forward = %q, want %q", got, carried)
	}
}

func TestLingerDeletionRollbackKeepsLeftRootsOutOfWorkflow(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerAndPromotionDeletedVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-10', 'LEGION-10', 'LEGION', 'parked', 'done', 1, 'backlog', 'A', 1),
			('LEGION-11', 'LEGION-11', 'LEGION', 'closed', 'done', 1, 'done', 'A', 1),
			('LEGION-12', 'LEGION-12', 'LEGION', 'operator parked', 'done', 1, 'backlog', 'A', 1),
			('LEGION-13', 'LEGION-13', 'LEGION', 'operator closed', 'done', 1, 'done', 'A', 1),
			('LEGION-14', 'LEGION-14', 'LEGION', 'live', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into tree_lifecycles (project, tree, epoch, authority) values
			('legion', 'LEGION-10', 1, 'workflow'), ('legion', 'LEGION-11', 1, 'workflow'),
			('legion', 'LEGION-12', 1, 'operator'), ('legion', 'LEGION-13', 1, 'operator'),
			('legion', 'LEGION-14', 1, 'workflow')`,
		`insert into processed_events (source, event_id) values
			('outbox', 'close-tree:LEGION-11:1'), ('outbox', 'close-tree:LEGION-13:1')`,
	)
	if err := runWayBack(t, st, wayBackOf(t, lingerAndPromotionDeletedVersion, lingerAndPromotionDeletedRelease)); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	want := []string{"LEGION-10 true", "LEGION-11 true", "LEGION-12 false", "LEGION-13 false", "LEGION-14 false"}
	if got := rowsAsText(t, st, `select key || ' ' || (linger_until is not null and linger_until <= now())::text from issues order by key`); !reflect.DeepEqual(got, want) {
		t.Fatalf("roots with an ended linger after rollback = %v, want %v", got, want)
	}
}

func TestLingerDeletionKeepsStepRunWitnessCompatible(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, lingerAndPromotionDeletedVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
		('LEGION-20', 'LEGION-20', 'LEGION', 'left', 'done', 1, 'done', 'A', 1, now()),
		('LEGION-21', 'LEGION-21', 'LEGION', 'live', 'implementing', 1, 'in_progress', 'A', 1, null)`)
	query := `select key || ' ' || coalesce(step_run_witness(key, tree)->>'lingers', '<missing>') from issues order by key`
	want := []string{"LEGION-20 true", "LEGION-21 false"}
	if got := rowsAsText(t, st, query); !reflect.DeepEqual(got, want) {
		t.Fatalf("witness before migration = %v, want %v", got, want)
	}
	migrateThrough(t, st, lingerAndPromotionDeletedVersion)
	if got := rowsAsText(t, st, query); !reflect.DeepEqual(got, want) {
		t.Fatalf("witness after migration = %v, want %v for the existing roll-forward reader", got, want)
	}
}

// An old task remains readable when the nested-task columns are added, the migration is rolled
// back, and the migration is applied again. The newer metadata is removed before rollback; the
// earlier release cannot represent it.
func TestNestedTaskMigrationUpDownUpKeepsExistingTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	const beforeNested = 20261214111712
	migrateThrough(t, st, beforeNested)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-208', 3, 7, 'owner', 'plan', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 values ('LEGION-208', 3, 'top', 7, 'legacy text', 'waiting')`,
	)
	columns := func() int {
		t.Helper()
		var n int
		err := st.Pool().QueryRow(ctx, `select count(*) from information_schema.columns
			where table_schema = current_schema() and table_name = 'plan_tasks'
			and column_name in ('part_of', 'owner_role', 'attests')`).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := columns(); n != 0 {
		t.Fatalf("baseline has %d nested-task columns, want none", n)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var version int
	for _, migration := range all {
		if migration.Version <= beforeNested {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		if columns() == 3 {
			version = migration.Version
			break
		}
	}
	if version == 0 {
		t.Fatal("no migration adds plan_tasks.part_of, owner_role, and attests")
	}
	checkUp := func() {
		t.Helper()
		got := rowsAsText(t, st, `select issue || ' ' || generation::text || ' ' || task || ' ' ||
			plan_version::text || ' ' || block_text || ' parent=' || part_of || ' owner=' || owner_role ||
			' attests-null=' || (attests is null)::text from plan_tasks order by task`)
		want := []string{"LEGION-208 3 top 7 legacy text parent= owner= attests-null=true"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("upgraded task = %v, want %v", got, want)
		}
	}
	checkUp()
	back := wayBackOf(t, version, "nested-task metadata")
	execAll(t, st,
		`update plan_tasks set owner_role = 'architect', attests = array['part'] where issue = 'LEGION-208' and task = 'top'`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, part_of)
		 values ('LEGION-208', 3, 'part', 7, 'part text', 'waiting', 'top')`)
	if err := runWayBack(t, st, back); err == nil {
		t.Fatal("rollback accepted a persisted nested plan the earlier release cannot execute")
	}
	if got := rowsAsText(t, st, `select task || ':' || part_of || ':' || owner_role || ':' || coalesce(array_to_string(attests, ','), '<absent>')
		from plan_tasks order by task`); !reflect.DeepEqual(got, []string{"part:top::<absent>", "top::architect:part"}) {
		t.Fatalf("refused rollback changed the nested plan: %v", got)
	}
	execAll(t, st, `delete from plan_tasks where issue = 'LEGION-208' and task = 'part'`,
		`update plan_tasks set owner_role = '', attests = null where issue = 'LEGION-208' and task = 'top'`)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('supervise', 'LEGION-208', '{"op":"start","ownerRunId":"attempt-one"}', 0, now(), '', '')`)
	if err := runWayBack(t, st, back); err == nil {
		t.Fatal("rollback accepted a queued owner start whose attempt fence the older decoder cannot read")
	}
	if got := rowsAsText(t, st, `select payload->>'ownerRunId' from outbox where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"attempt-one"}) {
		t.Fatalf("refused rollback changed the queued owner start: %v", got)
	}
	execAll(t, st, `delete from outbox where issue = 'LEGION-208'`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		 values ('legion-legion-legion-208-architect', 'legion', 'LEGION-208', 'LEGION-208', 'architect', 3, '', '', 'working', 0, 0, 0, 0)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, owner_run_id)
		 values ('legion-legion-legion-208-architect', 'delivery', 'task', now(), 'attempt-two')`)
	if err := runWayBack(t, st, back); err == nil {
		t.Fatal("rollback accepted a persisted delivery whose attempt fence the older decoder cannot read")
	}
	if got := rowsAsText(t, st, `select owner_run_id from pending_task_deliveries`); !reflect.DeepEqual(got, []string{"attempt-two"}) {
		t.Fatalf("refused rollback changed the pending delivery: %v", got)
	}
	execAll(t, st, `delete from pending_task_deliveries where claim_token = 'legion-legion-legion-208-architect'`)
	execAll(t, st, `update claims set start_owner_run_id = 'attempt-three' where token = 'legion-legion-legion-208-architect'`)
	if err := runWayBack(t, st, back); err == nil {
		t.Fatal("rollback accepted an owner launch whose attempt fence would be lost")
	}
	if got := rowsAsText(t, st, `select start_owner_run_id from claims`); !reflect.DeepEqual(got, []string{"attempt-three"}) {
		t.Fatalf("refused rollback changed the owner launch: %v", got)
	}
	execAll(t, st, `update claims set start_owner_run_id = '' where token = 'legion-legion-legion-208-architect'`)
	execAll(t, st, `update claims set role = 'sub-owner' where token = 'legion-legion-legion-208-architect'`)
	if err := runWayBack(t, st, back); err == nil {
		t.Fatal("rollback accepted a sub-owner claim the earlier release cannot decode")
	}
	execAll(t, st, `update claims set role = 'architect' where token = 'legion-legion-legion-208-architect'`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind)
		 values ('legion', 'LEGION-208', 1, 18, 20, 22, 0, 'sub-owner', 'idle')`)
	if err := runWayBack(t, st, back); err == nil {
		t.Fatal("rollback accepted a sub-owner release the earlier release cannot decode")
	}
	execAll(t, st, `delete from issue_releases where issue = 'LEGION-208'`)
	if err := runWayBack(t, st, back); err != nil {
		t.Fatalf("nested-task way back: %v", err)
	}
	if n := columns(); n != 0 {
		t.Fatalf("way back leaves %d nested-task columns, want none", n)
	}
	if got := rowsAsText(t, st, `select issue || ' ' || generation::text || ' ' || task || ' ' ||
		plan_version::text || ' ' || block_text from plan_tasks`); !reflect.DeepEqual(got, []string{"LEGION-208 3 top 7 legacy text"}) {
		t.Fatalf("task after rollback = %v", got)
	}
	if got := migrateThrough(t, st, version); got != 1 {
		t.Fatalf("roll forward applied %d migrations, want one", got)
	}
	checkUp()
}
