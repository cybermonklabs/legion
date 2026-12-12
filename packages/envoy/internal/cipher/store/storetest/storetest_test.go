package storetest

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testcheckout"
)

// containerModule is the import prefix every testcontainers package shares.
const containerModule = "github.com/testcontainers/testcontainers-go"

// storetest links no testcontainers package. Every Postgres-backed broker test binary links this
// package, ciphertest's and cmd/cipher's among them, and testcontainers' internal/core init
// walks every process on the machine, before any test runs, to name its session: on a box running
// 26,582 processes that took 9.8 s of an agent-secrets test binary's start (GODEBUG=inittrace=1),
// past the 10 s a prompt test gives its helper process to start. storetest makes a database on a
// server it is given (testdb.DatabaseOn) and starts no container, so it needs none of it.
//
// Control: import internal/testpg here again (or in testdb) and this fails, naming the path.
func TestStoretestLinksNoContainerRuntime(t *testing.T) {
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps .: %v: %s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps .: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps . listed no package, so it read nothing this test can judge")
	}
	for _, dep := range deps {
		if dep == containerModule || strings.HasPrefix(dep, containerModule+"/") {
			t.Errorf("storetest links %s: every broker test binary would run testcontainers' process walk at start", dep)
		}
	}
}

// Existing computed anchors make a missed final batch fail real reconciliation:
// migrate must not seed or backfill the changed source rows on the fixture's behalf.
func TestBulkFixtureDerivesEveryAffectedBatchWithoutRewritingUnchangedAnchors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := Open(t)
	const affectedKeys = 50001
	const records = affectedKeys + 1
	BulkFixture(t, st, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into launcher_credentials(id,operator,host,key_thumbprint,public_jwk,expires_at)
			values ('00000000-0000-0000-0000-0000000000c1','approver@example.com','host','key','{}',now()+interval '1 day');
			insert into enrollments(id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at)
			values ('00000000-0000-0000-0000-0000000000e1','session','bulk-fixture','thumbprint',
				'00000000-0000-0000-0000-0000000000c1',now()+interval '1 day')`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into credential_requests(id,kind,approver,body,expires_at)
			select 'bulk-'||lpad(n::text,6,'0'),case when n=2 then 'agent_secret' else 'launcher_credential' end,
				'approver@example.com','{}',now()+interval '1 day'
			from generate_series(1,$1::integer) n`, records); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into requests(id,enrollment_id,reason,state,rules_version,record_id,pending_expires_at)
			values (gen_random_uuid(),'00000000-0000-0000-0000-0000000000e1','bulk fixture','pending','v1',
				'bulk-000002',now()+interval '1 day');
			insert into bulk_fixture_affected select id from credential_requests on conflict do nothing`)
		return err
	})
	var computedPending int
	if err := st.Pool.QueryRow(ctx, `select count(*) from pending_memberships
		where computed and stored_pending @> now() and pending @> now() and not dismissed`).Scan(&computedPending); err != nil {
		t.Fatal(err)
	}
	if computedPending != records {
		t.Fatalf("initial computed pending anchors=%d, want %d", computedPending, records)
	}
	var seeded, backfilled int64
	if err := st.Pool.QueryRow(ctx, `select seeded_rows,backfilled_rows from pending_membership_generations
		where generation=pending_membership_version()`).Scan(&seeded, &backfilled); err != nil {
		t.Fatal(err)
	}
	snapshot := func(id string) string {
		t.Helper()
		var row string
		if err := st.Pool.QueryRow(ctx, `select jsonb_build_array(to_jsonb(a),a.xmin::text,a.ctid::text,
			to_jsonb(e),e.xmin::text,e.ctid::text)::text
			from pending_memberships a left join pending_membership_entries e using(record_id) where a.record_id=$1`, id).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	unchanged := snapshot("bulk-000001")
	untouched := snapshot("bulk-050002")

	BulkFixture(t, st, func(tx pgx.Tx) error {
		// Terminal events change already-computed membership, including key 50,001.
		// Deleting the secret's request leaves its existing anchor with no membership.
		if _, err := tx.Exec(ctx, `insert into credential_request_events(record_id,event,actor)
			select id,'expired','broker' from credential_requests
			where id between 'bulk-000003' and 'bulk-050001';
			delete from requests where record_id='bulk-000002'`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `insert into bulk_fixture_affected
			select id from credential_requests where id<='bulk-050001' on conflict do nothing`)
		if err == nil && tag.RowsAffected() != affectedKeys {
			return errors.New("bulk fixture did not declare all 50,001 affected keys")
		}
		return err
	})
	var expired int
	if err := st.Pool.QueryRow(ctx, `select count(*) from pending_memberships
		where record_id between 'bulk-000003' and 'bulk-050001' and computed and not dismissed
			and stored_pending is null and pending is null and expired=tstzrange(null,null,'[)')`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if expired != affectedKeys-2 {
		t.Fatalf("derived expired anchors across the 50,000-key boundary=%d, want %d", expired, affectedKeys-2)
	}
	var deletedRequestEmpty bool
	if err := st.Pool.QueryRow(ctx, `select a.computed and not a.dismissed
		and a.stored_pending is null and a.pending is null and a.expired is null
		and a.approver=cr.approver and a.created_at=cr.created_at
		and not exists(select 1 from requests where record_id=a.record_id)
		from pending_memberships a join credential_requests cr on cr.id=a.record_id
		where a.record_id='bulk-000002'`).Scan(&deletedRequestEmpty); err != nil {
		t.Fatal(err)
	}
	if !deletedRequestEmpty {
		t.Fatal("deleted source request did not retain an empty computed anchor")
	}
	var active, activeMismatches int
	if err := st.Pool.QueryRow(ctx, `select count(*),count(*) filter(where
		(e.approver,e.created_at,e.stored_pending,e.pending,e.expired)
			is distinct from (a.approver,a.created_at,a.stored_pending,a.pending,a.expired))
		from pending_membership_entries e left join pending_memberships a using(record_id)`).Scan(&active, &activeMismatches); err != nil || active != records-1 || activeMismatches != 0 {
		t.Fatalf("active population=%d mismatches=%d error=%v, want %d exact non-empty anchors", active, activeMismatches, err, records-1)
	}
	for _, check := range []struct{ id, before string }{
		{"bulk-000001", unchanged},
		{"bulk-050002", untouched},
	} {
		if after := snapshot(check.id); after != check.before {
			t.Errorf("anchor %s changed revision, physical row or membership:\nbefore %s\nafter  %s", check.id, check.before, after)
		}
	}
	var reconciledWithoutRepair bool
	if err := st.Pool.QueryRow(ctx, `select ready and reconciled and completed_at is not null and seed_complete
		and reconciled_anchors=$1 and reconciled_records=$1 and seeded_rows=$2 and backfilled_rows=$3
		from pending_membership_generations where generation=pending_membership_version()`,
		records, seeded, backfilled).Scan(&reconciledWithoutRepair); err != nil {
		t.Fatal(err)
	}
	if !reconciledWithoutRepair {
		t.Fatal("fixture did not reconcile every anchor and source without seeding or backfill repairs")
	}
	t.Logf("computed population=%d affected keys=%d derived expired=%d deleted request empty=%t unchanged physical anchors=2",
		records, affectedKeys, expired, deletedRequestEmpty)
}

func TestBulkFixtureMaintainsActiveEntriesThroughComputedAnchorWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := Open(t)
	BulkFixture(t, st, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into launcher_credentials(id,operator,host,key_thumbprint,public_jwk,expires_at)
			values ('00000000-0000-0000-0000-0000000000c1','approver@example.com','host','key','{}',now()+interval '1 day');
			insert into enrollments(id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at)
			values ('00000000-0000-0000-0000-0000000000e1','session','bulk-active','thumbprint',
				'00000000-0000-0000-0000-0000000000c1',now()+interval '1 day');
			insert into credential_requests(id,kind,approver,body,expires_at) values
				('bulk-login','launcher_credential','approver@example.com','{}',now()+interval '1 day'),
				('bulk-held','agent_secret','approver@example.com','{}',now()+interval '1 day'),
				('bulk-empty','agent_secret','approver@example.com','{}',now()+interval '1 day');
			insert into requests(id,enrollment_id,reason,state,rules_version,record_id,pending_expires_at,judge_until)
			values (gen_random_uuid(),'00000000-0000-0000-0000-0000000000e1','held','pending','v1',
				'bulk-held',now()+interval '1 day',now()+interval '1 hour');
			insert into bulk_fixture_affected select id from credential_requests`)
		return err
	})
	check := func(want int) {
		t.Helper()
		var anchors, active, mismatches int
		if err := st.Pool.QueryRow(ctx, `select (select count(*) from pending_memberships),
			(select count(*) from pending_membership_entries),
			(select count(*) from pending_memberships a full join pending_membership_entries e using(record_id)
			 where (coalesce(not isempty(a.stored_pending),false) or coalesce(not isempty(a.pending),false) or coalesce(not isempty(a.expired),false))
			  is distinct from (e.record_id is not null)
			 or e.record_id is not null and (e.approver,e.created_at,e.stored_pending,e.pending,e.expired)
			  is distinct from (a.approver,a.created_at,a.stored_pending,a.pending,a.expired))`).Scan(&anchors, &active, &mismatches); err != nil || anchors != 3 || active != want || mismatches != 0 {
			t.Fatalf("computed fixture anchors=%d active=%d mismatches=%d error=%v; want 3/%d/0", anchors, active, mismatches, err, want)
		}
	}
	check(2)
	var future bool
	if err := st.Pool.QueryRow(ctx, `select lower(stored_pending)>now() and not (stored_pending @> now())
		from pending_membership_entries where record_id='bulk-held'`).Scan(&future); err != nil || !future {
		t.Fatalf("computed INSERT dropped the future held interval: future=%v error=%v", future, err)
	}
	BulkFixture(t, st, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into credential_request_events(record_id,event,actor) values('bulk-login','denied','broker');
			update requests set state='denied' where record_id='bulk-held';
			insert into bulk_fixture_affected select id from credential_requests`)
		return err
	})
	check(0)
	BulkFixture(t, st, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from credential_request_events where record_id='bulk-login';
			update requests set state='pending' where record_id='bulk-held';
			insert into bulk_fixture_affected select id from credential_requests`)
		return err
	})
	check(2)
}
