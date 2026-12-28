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

// TestNothingIsHiddenBeforeRowSecurityIsOn: the controls are the writes that hide nothing, which go on while it is off,
// and the same writes once it is on.
func TestNothingIsHiddenBeforeRowSecurityIsOn(t *testing.T) {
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
	hiding := []struct {
		name  string
		write func(pgx.Tx) error
	}{
		{"make PUB private", visibility("PUB", model.ProjectPrivate)},
		{"limit dave", kind("dave@example.com", model.MemberRestricted)},
	}

	if _, err := database.Pool.Exec(context.Background(), `update row_security_switch set turned_on_at = null, seen_at = null`); err != nil {
		t.Fatal(err)
	}
	before := held()
	for _, row := range hiding {
		if err := inTx(t, database, row.write); !errors.Is(err, store.ErrRowSecurityNotReady) {
			t.Errorf("%s while row security is off is answered %v, want %v", row.name, err, store.ErrRowSecurityNotReady)
		}
	}
	if after := held(); after != before {
		t.Errorf("the refused writes left %q, want %q", after, before)
	}
	for name, write := range map[string]func(pgx.Tx) error{
		"make PRIV public": visibility("PRIV", model.ProjectPublic),
		"free bob":         kind("bob@other.example", model.MemberFull),
	} {
		if err := inTx(t, database, write); err != nil {
			t.Errorf("%s while row security is off: %v", name, err)
		}
	}

	storetest.TurnRowSecurityOn(t, database)
	for _, row := range hiding {
		if err := inTx(t, database, row.write); err != nil {
			t.Errorf("%s once row security is on: %v", row.name, err)
		}
	}
}
