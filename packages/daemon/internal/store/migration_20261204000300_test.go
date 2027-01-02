package store

import (
	"context"
	"strings"
	"testing"
)

const deliveryBranchVersion = 20261204000300

const deliveryBranchRelease = "the delivery's branch"

func TestADeliveryKeepsItsBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-implementer")
	if _, err := store.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `delete from pending_task_deliveries where claim_token = $1`, string(c.Token)); err != nil {
		t.Fatalf("retire the delivery: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, 'outbox:9', 'Implement it.', 'implementing', 1, now())`, string(c.Token)); err != nil {
		t.Fatalf("write the delivery as the release before writes it: %v", err)
	}
}

func TestMigrationDeliveryBranchKeepsEachDeliveryAndItsWayBackTakesTheBranchOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, deliveryBranchVersion-1)
	if _, err := store.pool.Exec(ctx, `update pending_task_deliveries set branch = 'legion/LEGION-214.b'`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update pending_task_deliveries set branch before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	const token = "legion-LEGION-214-implementer"
	if _, err := store.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-214', 'LEGION-214', 'implementer', 1, 'ses_implementer', '/state/sessions/implementer.jsonl',
		'idle', 0, 0, 0, 0)`, token); err != nil {
		t.Fatalf("write the claim in the old schema: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, 'outbox:0', 'Implement it.', 'implementing', 1, now())`, token); err != nil {
		t.Fatalf("write the delivery in the old schema: %v", err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the delivery's branch: %v", err)
	}
	for _, payload := range []string{
		`{"op":"start","tree":"LEGION-214","role":"implementer","task":"Implement task b.","generation":1,"branch":"legion/LEGION-214.b"}`,
		`{"op":"start","tree":"LEGION-214","role":"implementer","task":"Implement it.","generation":1}`,
	} {
		if _, err := store.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'LEGION-214', $1::jsonb, 0, now(), '')`, payload); err != nil {
			t.Fatalf("queue a start: %v", err)
		}
	}

	if _, err := store.pool.Exec(ctx, wayBackOf(t, deliveryBranchVersion, deliveryBranchRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, store, `select (payload ? 'branch')::text || ' ' || (payload->>'task') from outbox where kind = 'supervise' order by id`); len(got) != 2 ||
		got[0] != "false Implement task b." || got[1] != "false Implement it." {
		t.Fatalf("the starts after the way back = %q, want each without the key branch and its task kept", got)
	}
	if _, err := store.pool.Exec(ctx, `update pending_task_deliveries set branch = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update pending_task_deliveries set branch after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, deliveryBranchVersion); got[0] != "0" {
		t.Fatalf("schema_version rows of %d after the way back = %s, want none", deliveryBranchVersion, got[0])
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
}
