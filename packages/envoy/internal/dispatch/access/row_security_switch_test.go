package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestNobodyIsLimitedBeforeRowSecurityIsOn: the controls are the writes that limit nobody, which go on while it is off, one
// that makes a project private among them, and the same write once it is on.
func TestNobodyIsLimitedBeforeRowSecurityIsOn(t *testing.T) {
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	visibility := func(key, visibility string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, _, err := SetVisibility(context.Background(), tx, broker, key, visibility, by)
			return err
		}
	}
	kind := func(email string, kind model.MemberKind) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := SetMemberKind(context.Background(), tx, email, kind)
			return err
		}
	}
	held := func() (held string) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `select
			(select string_agg(key || ' ' || visibility, ', ' order by key) from projects) || '; ' ||
			(select string_agg(email || ' ' || member_kind, ', ' order by email) from people) || '; ' ||
			(select count(*) from events)`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	limitDave := kind("dave@example.com", model.MemberRestricted)

	if _, err := database.Pool.Exec(context.Background(), `update row_security_switch set turned_on_at = null, seen_at = null`); err != nil {
		t.Fatal(err)
	}
	before := held()
	if err := inTx(t, database, limitDave); !errors.Is(err, store.ErrRowSecurityNotReady) {
		t.Errorf("limit dave while row security is off is answered %v, want %v", err, store.ErrRowSecurityNotReady)
	}
	if after := held(); after != before {
		t.Errorf("the refused write left %q, want %q", after, before)
	}
	for _, row := range []struct {
		name  string
		write func(pgx.Tx) error
	}{
		{"make PUB private", visibility("PUB", model.ProjectPrivate)},
		{"make PRIV public", visibility("PRIV", model.ProjectPublic)},
		{"free bob", kind("bob@other.example", model.MemberFull)},
	} {
		if err := inTx(t, database, row.write); err != nil {
			t.Errorf("%s while row security is off: %v", row.name, err)
		}
	}
	if err := inTx(t, database, limitDave); !errors.Is(err, store.ErrRowSecurityNotReady) {
		t.Errorf("limit dave beside a private project while row security is off is answered %v, want %v", err, store.ErrRowSecurityNotReady)
	}

	storetest.TurnRowSecurityOn(t, database)
	if err := inTx(t, database, limitDave); err != nil {
		t.Errorf("limit dave once row security is on: %v", err)
	}
}
