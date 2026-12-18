package storetest

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// ClonePendingRecords expands one real pending secret request into count distinct
// records on the same enrollment. Each keeps the original signed request; only
// the canonical record's runtime label differs. Equal timestamps exercise the
// pages' unique id tie-breaker; the complete list leaves such ties in no set
// order. The returned ids are in descending page order.
// Its requests and request_secrets retain the original visibility facts, so a
// PendingForApprover or approval-page read exercises the real person rule. Each
// request keeps the original's allowed_approver, which createPending writes from
// the same approver as the record's approver column.
func ClonePendingRecords(t testing.TB, st *store.Store, first string, count int) []string {
	t.Helper()
	if count < 1 {
		t.Fatal("ClonePendingRecords needs at least its original record")
	}
	var canonical string
	var at time.Time
	if err := st.Pool.QueryRow(t.Context(), `select body, created_at from credential_requests where id=$1`, first).Scan(&canonical, &at); err != nil {
		t.Fatal(err)
	}
	original, err := record.ParseBody(canonical)
	if err != nil {
		t.Fatal(err)
	}
	batch := &pgx.Batch{}
	ids := []string{first}
	for i := 1; i < count; i++ {
		body := original
		body.Enrollment.RuntimeID = fmt.Sprintf("pending-corpus-%06d", i)
		id := body.ID()
		ids = append(ids, id)
		batch.Queue(`insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at,created_at,notify)
			select $2,$3,kind,approver,enrollment_id,expires_at,$4,notify from credential_requests where id=$1`, first, id, body.Canonical(), at)
		batch.Queue(`insert into requests (id,enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,record_id,pending_expires_at,created_at,session_id)
			select gen_random_uuid(),enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,$2,pending_expires_at,$3,session_id from requests where record_id=$1`, first, id, at)
		batch.Queue(`insert into request_secrets
			select (jsonb_populate_record(null::request_secrets, to_jsonb(s) || jsonb_build_object('request_id', r.id))).*
			from request_secrets s cross join requests r
			where s.request_id=(select id from requests where record_id=$1) and r.record_id=$2`, first, id)
	}
	if err := st.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := st.Pool.Query(t.Context(), `select id from credential_requests where id=any($1::text[]) order by created_at desc,id desc`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ordered []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ordered = append(ordered, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ordered) != count {
		t.Fatalf("cloned corpus has %d records, want %d", len(ordered), count)
	}
	return ordered
}
