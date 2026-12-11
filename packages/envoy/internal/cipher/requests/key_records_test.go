package requests

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestKeyedRecordWriterKeepsParentBindingsAndConflicts(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
	s := keyState(t, m, r)
	var born time.Time
	if err := m.Store.Pool.QueryRow(t.Context(), `select created_at from credential_requests where id=$1`, s.RecordID).Scan(&born); err != nil {
		t.Fatal(err)
	}
	child := record.ScopedKey{Request: s.Parent.Request, Parent: s.RecordID, Name: "DEEL_API_KEY", Approver: fixtureOperator, LifetimeSeconds: s.Parent.LifetimeSeconds, Authority: s.Parent.Keys[0].Authority}
	body := record.KeyedBody{Mode: "scoped-key", Scoped: &child}
	event := &record.TerminalEvent{Event: "approved", Actor: record.JudgeActor(judgeModel)}
	for _, row := range []struct {
		name, enrollment string
		at               time.Time
		event            *record.TerminalEvent
	}{
		{"different-enrollment", "another-enrollment", born.Add(time.Second), event},
		{"before-parent", enr, born.Add(-time.Second), event},
		{"at-original-expiry", enr, s.Parent.ExpiresAt, event},
		{"missing-event", enr, born.Add(time.Second), nil},
		{"nonterminal-event", enr, born.Add(time.Second), &record.TerminalEvent{Event: "revoked", Actor: event.Actor}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := committedOf(t, m)
			tx, err := m.Store.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := appendKeyedRecordTx(t.Context(), tx, body, row.enrollment, row.at, row.event); err == nil {
				t.Fatal("record writer accepted an invalid parent binding or event")
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := committedOf(t, m); after != before {
				t.Fatal("refused append wrote a record or actor event")
			}
		})
	}
	canonical, err := body.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(canonical))
	wantID := hex.EncodeToString(digest[:])
	tx, err := m.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	id, err := appendKeyedRecordTx(t.Context(), tx, body, enr, born.Add(time.Second), event)
	if err != nil || id != wantID {
		t.Fatalf("content-addressed append = %s,%v; want %s", id, err, wantID)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var raw, owner, actor, decision string
	var expiry time.Time
	var login *string
	if err := m.Store.Pool.QueryRow(t.Context(), `select cr.body,cr.enrollment_id,cr.expires_at,ev.event,ev.actor,ev.login from credential_requests cr join credential_request_events ev on ev.record_id=cr.id where cr.id=$1`, id).Scan(&raw, &owner, &expiry, &decision, &actor, &login); err != nil {
		t.Fatal(err)
	}
	if raw != canonical || owner != enr || !expiry.Equal(s.Parent.ExpiresAt) || decision != event.Event || actor != event.Actor || login != nil {
		t.Fatal("append changed canonical bytes, parent enrollment/deadline or actor provenance")
	}
	before := committedOf(t, m)
	duplicate, err := m.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer duplicate.Rollback(t.Context())
	_, err = appendKeyedRecordTx(t.Context(), duplicate, body, enr, born.Add(2*time.Second), event)
	var conflict *pgconn.PgError
	if !errors.As(err, &conflict) || conflict.Code != "23505" {
		t.Fatalf("duplicate canonical record = %v; want the existing uniqueness conflict", err)
	}
	if err := duplicate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := committedOf(t, m); after != before {
		t.Fatal("duplicate append wrote a second record or event")
	}
	aggregate := record.KeyedBody{Mode: "aggregate", Aggregate: &record.Aggregate{
		Request: s.Parent.Request, Parent: s.RecordID, Approver: record.AggregateApprover,
		LifetimeSeconds: s.Parent.LifetimeSeconds, Keys: []record.ScopedReference{{Name: child.Name, RecordID: id}},
	}}
	for _, invalid := range []record.TerminalEvent{
		{Event: "approved", Actor: event.Actor},
		{Event: "denied", Actor: record.AggregateActor},
		{Event: "approved", Actor: record.AggregateActor, Login: fixtureOperator},
	} {
		tx, err := m.Store.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := appendKeyedRecordTx(t.Context(), tx, aggregate, enr, born.Add(3*time.Second), &invalid); err == nil {
			t.Fatal("aggregate accepted something other than its broker assembly event")
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after := committedOf(t, m); after != before {
			t.Fatal("invalid aggregate event wrote a record or event")
		}
	}
}
