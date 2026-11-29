package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A committed kind change wakes access readers once. Rolling back or repeating a write does not.
func TestMemberKindAnnouncesOnlyCommittedChanges(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	const email = "member@example.com"
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `listen `+store.AccessChangedChannel); err != nil {
		t.Fatal(err)
	}
	write := func(tx pgx.Tx, kind model.MemberKind, wantChanged bool) error {
		t.Helper()
		_, changed, err := SetMemberKind(ctx, tx, noBucket(), email, kind, model.Actor{Kind: "system", ID: "member kind test"})
		if err == nil && changed != wantChanged {
			t.Errorf("set kind %q: changed=%t, want %t", kind, changed, wantChanged)
		}
		return err
	}
	next := func(want string) {
		t.Helper()
		got, err := conn.WaitForNotification(testwait.Context(t))
		if err != nil || got.Payload != want {
			t.Fatalf("notification = %+v (%v), want payload %q", got, err, want)
		}
	}
	marker := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, store.AccessChangedChannel); err != nil {
			t.Fatal(err)
		}
		next("marker")
	}
	if err := inTx(t, database, func(tx pgx.Tx) error { return write(tx, model.MemberRestricted, true) }); err != nil {
		t.Fatal(err)
	}
	next("")
	marker()
	if err := inTx(t, database, func(tx pgx.Tx) error { return write(tx, model.MemberRestricted, false) }); err != nil {
		t.Fatal(err)
	}
	marker()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx, model.MemberFull, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	marker()
	if kind, err := MemberKind(ctx, database.Pool, email); err != nil || kind != model.MemberRestricted {
		t.Fatalf("after rollback: kind %q (%v), want restricted", kind, err)
	}
}
