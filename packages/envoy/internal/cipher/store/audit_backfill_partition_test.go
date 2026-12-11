package store_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/auditpartitiontest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestBackfillBreaksAGenerationTieAtAPageBoundary: on the month-partitioned form
// (testdata/audit_partition_by_month.sql), whose primary key (at, id) lets an id repeat across
// generations, the previous release's writer appends a row with no facts in the initial
// generation, a rotation makes a generation that sorts after it active, and a row of the same id
// with no facts is written in that generation. The first row's facts pass the batch's byte bound
// (store.BackfillBatchBytes), so its batch ends at that row and the second row, the other half of
// the tie, opens the next page. With no other writer, the pass freezes both, each under its own
// generation and in its own batch, the wide one whole, and completes on the fresh count after its
// first walk (backfill-generation-tie-single-walk): a walk whose cursor compared the id alone
// would pass over the second row and need a second walk to find it.
func TestBackfillBreaksAGenerationTieAtAPageBoundary(t *testing.T) {
	ctx := t.Context()
	databaseURL := auditpartitiontest.ConvertedURL(t)
	trace := &store.BackfillTrace{}
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open a store: %v", err)
	}
	t.Cleanup(st.Close)
	admin := storetest.AdminPool(t, st.Pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var partitioned bool
	if err := st.Pool.QueryRow(ctx, `select relkind = 'p' from pg_class where oid = 'audit'::regclass`).Scan(&partitioned); err != nil || !partitioned {
		t.Fatalf("audit is partitioned: %t, %v; want the converted form", partitioned, err)
	}

	credential, enrollment, request := uuid.NewString(), uuid.NewString(), uuid.NewString()
	reason := strings.Repeat("ordinary caller text ", store.BackfillBatchBytes/len("ordinary caller text ")+1)
	exec(`insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'claimed-service', 'devbox', $2, '{}'::jsonb, now() + interval '30 days')`, credential, uuid.NewString())
	exec(`insert into enrollments (id, kind, runtime_id, operator, session_id, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'pod-uid-1', 'ada@example.com', 'sess-1', 'tp-1', $2, now() + interval '1 hour')`, enrollment, credential)
	exec(`insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds)
		values ($1, $2, $3, 'cancelled', 'ada@example.com', 'v1', 1800)`, request, enrollment, reason)

	var initial uuid.UUID
	if err := admin.QueryRow(ctx, `select active from audit_generation_registry`).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	var tieID int64
	var tieAt time.Time
	if err := st.Pool.QueryRow(ctx, `insert into audit (kind, enrollment_id, request_id, actor, detail)
		values ('request.cancelled', $1, $2, 'broker', '{}') returning id, at`, enrollment, request).Scan(&tieID, &tieAt); err != nil {
		t.Fatal(err)
	}
	// A fresh generation that sorts after the initial one, so the wide row opens the tie.
	fresh := uuid.New()
	for bytes.Compare(fresh[:], initial[:]) <= 0 {
		fresh = uuid.New()
	}
	migration, err := store.OpenPreparedMigrations(ctx, storetest.MigrationURL(t, databaseURL),
		func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	if err != nil {
		t.Fatalf("open prepared migrations on the converted fixture: %v", err)
	}
	t.Cleanup(migration.Close)
	if rotation, err := migration.RotateAuditGeneration(ctx, fresh); err != nil || rotation.Result != store.Rotated {
		t.Fatalf("rotate to a generation after %s: %+v, %v", initial, rotation, err)
	}
	exec(`insert into audit (id, at, kind, actor, detail) values ($1, $2, 'grant.revoked', 'broker', '{}')`, tieID, tieAt.Add(time.Millisecond))
	var rows, generations int
	if err := st.Pool.QueryRow(ctx, `select count(*), count(distinct source_generation) from audit where id = $1 and facts is null`, tieID).Scan(&rows, &generations); err != nil || rows != 2 || generations != 2 {
		t.Fatalf("id %d holds %d rows with no facts in %d generations, %v; want the tie, 2 in 2", tieID, rows, generations, err)
	}
	trace.Counts()

	pass, err := migration.BackfillAuditFacts(ctx)
	if err != nil || !pass.Complete() || pass.Inserted != 2 {
		t.Fatalf("the pass answered %+v, %v; want both rows of the tie inserted and none missing", pass, err)
	}
	if walks, observations := trace.Counts(); walks != 1 || observations != 1 {
		t.Errorf("the pass took %d walks and %d fresh observations; want one of each: its first walk passed over a row of the tie", walks, observations)
	}
	type frozenRow struct {
		Generation uuid.UUID
		At         time.Time
		FrozenAt   time.Time
		Whole      bool
	}
	got, err := st.Pool.Query(ctx, `select source_generation, at, frozen_at, coalesce(facts->>'reason' = $2, false)
		from audit_facts_backfill where audit_id = $1 order by source_generation`, tieID, reason)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	var frozen []frozenRow
	for got.Next() {
		var row frozenRow
		if err := got.Scan(&row.Generation, &row.At, &row.FrozenAt, &row.Whole); err != nil {
			t.Fatal(err)
		}
		frozen = append(frozen, row)
	}
	if err := got.Err(); err != nil {
		t.Fatal(err)
	}
	if len(frozen) != 2 || frozen[0].Generation != initial || frozen[1].Generation != fresh {
		t.Fatalf("id %d's backfilled facts are %+v; want one under %s and one under %s", tieID, frozen, initial, fresh)
	}
	if !frozen[0].At.Equal(tieAt) || !frozen[1].At.Equal(tieAt.Add(time.Millisecond)) {
		t.Errorf("the tie's backfilled rows hold at %s and %s; want each row's own, %s and %s", frozen[0].At, frozen[1].At, tieAt, tieAt.Add(time.Millisecond))
	}
	if !frozen[0].Whole || frozen[1].Whole {
		t.Errorf("the wide row's reason is whole: %t, and the keyless row's holds it: %t; want the wide one whole and the other without it", frozen[0].Whole, frozen[1].Whole)
	}
	if !frozen[1].FrozenAt.After(frozen[0].FrozenAt) {
		t.Errorf("the tie's rows were frozen at %s and %s; want the second by the batch after the cut", frozen[0].FrozenAt, frozen[1].FrozenAt)
	}
}
