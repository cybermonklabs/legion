package access

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAProjectMadePrivateAndAMemberLimitedAtOneTimeBothEnd: each write takes the locks that its route takes. The control
// takes the project's lock before the lock of a restriction, and PostgreSQL ends one of the two writes.
func TestAProjectMadePrivateAndAMemberLimitedAtOneTimeBothEnd(t *testing.T) {
	for name, restrictionFirst := range map[string]bool{"in the order of the routes": true, "control: the project's lock first": false} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := seedAccess(t)
			project, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer project.Rollback(context.Background())
			if _, err := LockForAccessWrite(ctx, project, "PUB", "", "", restrictionFirst); err != nil {
				t.Fatal(err)
			}
			limited := make(chan error, 1)
			go func() {
				limited <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					_, err := SetMemberKind(ctx, tx, "dave@example.com", model.MemberRestricted)
					return err
				})
			}()
			testwait.UntilBeforeAnswer(t, "the member's write to wait for the project's", "the member's write", limited, func() (bool, bool) {
				var waits bool
				if err := project.QueryRow(ctx, `select exists (select from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits, waits
			})
			_, _, err = SetVisibility(ctx, project, events.NewBroker(), "PUB", model.ProjectPrivate, model.Actor{Kind: "user", ID: olga})
			if err == nil {
				err = project.Commit(ctx)
			} else if err := project.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			other := testwait.Receive(t, "the member's write", limited)
			deadlocked := 0
			for _, ended := range []error{err, other} {
				if store.ReadSQLState(ended).Is(pgerrcode.DeadlockDetected) {
					deadlocked++
				} else if ended != nil {
					t.Errorf("a write ends with %v, want none but a deadlock in the control", ended)
				}
			}
			if want := map[bool]int{true: 0, false: 1}[restrictionFirst]; deadlocked != want {
				t.Errorf("PostgreSQL ended %d of the two writes for a deadlock, want %d (the project's: %v, the member's: %v)", deadlocked, want, err, other)
			}
		})
	}
}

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

// TestAMemberIsLimitedByAllTheyHoldWhateverTheWriterSees: an administrator who does not see a private project cannot
// limit its owner, and the refusal names only the projects that they see. The control, dave, owns nothing: he is limited,
// and his session keeps PUB, which he lost, though the session belongs to a project that the administrator does not see.
func TestAMemberIsLimitedByAllTheyHoldWhateverTheWriterSees(t *testing.T) {
	database := seedAccess(t)
	if _, err := database.Pool.Exec(context.Background(), `
		update projects set owner = 'carol@example.com' where key = 'PRIV';
		insert into agent_sessions (id, project_key, placed_by_broker, person) values ('ses_dave', 'PRIV', true, 'dave@example.com');
		insert into session_owners (session_id, login) values ('ses_dave', 'dave@example.com');
	`); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	ctx := store.WithOwnerRules(store.WithViewer(context.Background(), store.Viewer{Open: true, Sees: []string{"PUB"}}),
		"PUT /members/{email}", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerManagesProjectAccess})
	limit := func(email string) error {
		return pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
			var sees []string
			if err := tx.QueryRow(ctx, `select array(select key from projects order by key)`).Scan(&sees); err != nil {
				return err
			}
			if !slices.Equal(sees, []string{"PUB"}) {
				t.Fatalf("the administrator's transaction reads the projects %q, want PUB alone", sees)
			}
			_, err := SetMemberKind(ctx, tx, email, model.MemberRestricted)
			return err
		})
	}
	kindOf := func(email string) model.MemberKind {
		t.Helper()
		kind, err := MemberKind(context.Background(), database.Pool, email)
		if err != nil {
			t.Fatal(err)
		}
		return kind
	}

	for email, owns := range map[string][]string{carol: {"PRIV"}, olga: {"OTHER", "PUB"}} {
		err := limit(email)
		var refusal *MemberOwns
		if !errors.As(err, &refusal) || !slices.Equal(refusal.Projects, owns) {
			t.Errorf("limiting %s, who owns %q, is answered %v, want a refusal that counts each", email, owns, err)
			continue
		}
		message := refusal.Message(func(key string) bool { return key == "PUB" })
		for _, key := range owns {
			if named := strings.Contains(message, key); named != (key == "PUB") {
				t.Errorf("the refusal to an administrator who sees PUB alone names %s: %t: %s", key, named, message)
			}
		}
		if kind := kindOf(email); kind != model.MemberFull {
			t.Errorf("%s is %q after the refusal, want full", email, kind)
		}
	}

	if err := limit(dave); err != nil {
		t.Fatalf("limit dave, who owns nothing: %v", err)
	}
	var reached []string
	if err := database.Pool.QueryRow(context.Background(), `
		select array(select project_key from session_reached_projects where session_id = 'ses_dave' order by project_key)
	`).Scan(&reached); err != nil || !slices.Equal(reached, []string{"PUB"}) || kindOf(dave) != model.MemberRestricted {
		t.Errorf("dave is %q and his session reached %q (%v), want him limited and PUB, which he lost", kindOf(dave), reached, err)
	}
}
