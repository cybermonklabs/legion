package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// These words belong to historical v1 audit fixtures, not a production writer.
const (
	JudgedGranted    = "granted"
	JudgedHandedOver = "handed to the person"
)

// oldWriterGrant seeds the v1 decision an earlier broker wrote. Its callers test
// release, reuse, listing, revocation or historical record reads, never current
// judge admission. The signed v1 record was written by pendingJudgeable.
func oldWriterGrant(t *testing.T, m *Machine, req Request) Decision {
	t.Helper()
	ctx := t.Context()
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var mode, approver, enrollment string
	if err := tx.QueryRow(ctx, `select decision_mode,allowed_approver,enrollment_id from requests where id=$1 and state='pending' for update`, req.ID).Scan(&mode, &approver, &enrollment); err != nil {
		t.Fatal(err)
	}
	if mode != "legacy" {
		t.Fatal("old writer fixture requires a signed v1 request")
	}
	var canonical string
	if err := tx.QueryRow(ctx, `select body from credential_requests where id=$1`, *req.RecordID).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	body, err := record.ParseBody(canonical)
	if err != nil || body.ID() != *req.RecordID {
		t.Fatalf("old writer parent = %+v, %v", body, err)
	}
	actor := record.JudgeActor(judgeModel)
	if _, err := tx.Exec(ctx, `update requests set state='granted',decided_at=now(),decided_by=$2 where id=$1`, req.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into credential_request_events(record_id,event,actor) values($1,'approved',$2)`, *req.RecordID, actor); err != nil {
		t.Fatal(err)
	}
	names, err := requestedSecrets(ctx, tx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := decidedUnder(ctx, tx, req.ID, names, m.Policy.Get()); err != nil {
		t.Fatal(err)
	}
	grant, err := insertGrant(ctx, tx, req.ID, enrollment, approver, body.LifetimeSeconds)
	if err != nil {
		t.Fatal(err)
	}
	if err := audit(ctx, tx, "request.granted", enrollment, req.ID, &grant, actor, auditDetail{"record_id": *req.RecordID, "detail": ""}); err != nil {
		t.Fatal(err)
	}
	if err := audit(ctx, tx, judgedKind, enrollment, req.ID, &grant, actor, auditDetail{"model": judgeModel, "asked": true, "verdict": JudgedGranted, "applied": true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := readDecided(t, m, *req.RecordID)
	if got.events != 1 || got.login != nil || got.actor != actor || got.state != "granted" ||
		got.decidedBy != actor || len(got.approvers) != 1 || got.approvers[0] != approver {
		t.Fatalf("old writer decision = %+v", got)
	}
	judged := readJudged(t, m, *req.RecordID)
	if len(judged) != 1 || judged[0].grantID != grant || judged[0].actor != actor ||
		judged[0].verdict != JudgedGranted || judged[0].applied != "true" {
		t.Fatalf("old writer audit = %+v", judged)
	}
	return Decision{RequestID: req.ID, State: "granted", GrantID: grant}
}

// oldWriterHandOver seeds the earlier runner's v1 handover. Its original
// whole-record person path remains exercised after the legacy hold ends.
func oldWriterHandOver(t *testing.T, m *Machine, id string) {
	t.Helper()
	tx, err := m.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var request, enrollment string
	if err := tx.QueryRow(t.Context(), `update requests set judge_until=null where record_id=$1 and decision_mode='legacy' and state='pending' returning id,enrollment_id`, id).Scan(&request, &enrollment); err != nil {
		t.Fatal(err)
	}
	if err := audit(t.Context(), tx, judgedKind, enrollment, request, nil, record.JudgeActor(judgeModel), auditDetail{"model": judgeModel, "asked": true, "verdict": JudgedHandedOver, "error": "the model did not answer"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}
