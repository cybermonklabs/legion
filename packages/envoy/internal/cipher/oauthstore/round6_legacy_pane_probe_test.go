package oauthstore_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRound6LegacyPaneZeroRowRereadsTheRecordedPerson(t *testing.T) {
	const (
		session       = "legacy-pane-round6"
		legacyMachine = "account:system:serviceaccount:example-ns:example-legacy"
		firstMachine  = "account:system:serviceaccount:example-ns:example-first"
		secondMachine = "account:system:serviceaccount:example-ns:example-second"
		owner         = "ada@example.com"
	)
	type answer struct {
		stored oauthstore.PaneSessionRegistration
		err    error
	}
	for _, row := range []struct {
		name, secondPerson string
		allowed, existing  bool
	}{
		{name: "same-person", secondPerson: "Ada@Example.com", allowed: true},
		{name: "different-person-no-insert", secondPerson: "grace@example.com"},
		{name: "different-person-no-update", secondPerson: "grace@example.com", existing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			s, pool := newStore(t)
			if _, err := pool.Exec(ctx, `insert into pane_session_registrars (session_name, machine) values ($1, $2)`, session, legacyMachine); err != nil {
				t.Fatalf("seed the name with no recorded person: %v", err)
			}
			var oldExpiry, oldRelease time.Time
			if row.existing {
				if err := pool.QueryRow(ctx, `insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at, released_at)
					values ($1, $2, 'old-thumbprint', 1, now() + interval '1 day', now() - interval '1 hour') returning expires_at, released_at`, secondMachine, session).
					Scan(&oldExpiry, &oldRelease); err != nil {
					t.Fatalf("seed the second machine's released pane: %v", err)
				}
			}
			blocker, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback(ctx) }()
			if _, err := blocker.Exec(ctx, `select 1 from pane_session_registrars where session_name = $1 for update`, session); err != nil {
				t.Fatalf("lock the legacy name row: %v", err)
			}
			blockerPID := blocker.Conn().PgConn().PID()
			register := func(machine, person string, waiters int) <-chan answer {
				answered := make(chan answer, 1)
				lookedUp := make(chan string, 1)
				go func() {
					stored, err := s.RegisterPaneSession(ctx, oauthstore.PaneRegistrant{Machine: machine, Person: person, PersonOf: func(registered string) string {
						lookedUp <- registered
						if registered == legacyMachine {
							return person
						}
						return ""
					}}, session, "new-"+machine, 2)
					answered <- answer{stored, err}
				}()
				testwait.UntilBeforeAnswer(t, "legacy writers wait for conditional update", machine, answered, func() ([]int32, bool) {
					waiting := storetest.LockWaitersBehind(t, pool, blockerPID)
					return waiting, len(waiting) == waiters
				})
				select {
				case seen := <-lookedUp:
					if seen != legacyMachine {
						t.Fatalf("%s looked up %q; want legacy owner %q", machine, seen, legacyMachine)
					}
				default:
					t.Fatalf("%s waited before looking up the owner of the legacy row", machine)
				}
				return answered
			}
			first := register(firstMachine, owner, 1)
			second := register(secondMachine, row.secondPerson, 2)
			if err := blocker.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if win := <-first; win.err != nil || !win.stored.Applied {
				t.Fatalf("first write = %+v, %v; want it applied", win.stored, win.err)
			}
			got := <-second
			if row.allowed {
				if got.err != nil || !got.stored.Applied {
					t.Errorf("same person's second write = %+v, %v; want it applied", got.stored, got.err)
				}
			} else {
				var held *oauthstore.PaneSessionHeldError
				if !errors.As(got.err, &held) || held.Bound || held.Holder != legacyMachine || held.Person != owner || got.stored.Applied {
					t.Errorf("different person's second write = %+v, %v; want a refusal naming the recorded owner", got.stored, got.err)
				}
			}
			var recorded string
			if err := pool.QueryRow(ctx, `select person from pane_session_registrars where session_name = $1`, session).Scan(&recorded); err != nil || recorded != owner {
				t.Errorf("recorded owner = %q, %v; want %q", recorded, err, owner)
			}
			wantMachines := []string{firstMachine}
			if row.allowed || row.existing {
				wantMachines = append(wantMachines, secondMachine)
			}
			var machines []string
			if err := pool.QueryRow(ctx, `select array_agg(machine order by machine) from oauth_pane_sessions where session = $1`, session).Scan(&machines); err != nil || !slices.Equal(machines, wantMachines) {
				t.Errorf("persisted pane machines = %v, %v; want %v", machines, err, wantMachines)
			}
			if row.existing {
				var jkt string
				var gen int64
				var expiry time.Time
				var release *time.Time
				if err := pool.QueryRow(ctx, `select jkt, generation, expires_at, released_at from oauth_pane_sessions where machine = $1 and session = $2`, secondMachine, session).
					Scan(&jkt, &gen, &expiry, &release); err != nil || jkt != "old-thumbprint" || gen != 1 || !expiry.Equal(oldExpiry) || release == nil || !release.Equal(oldRelease) {
					t.Errorf("the second machine's pre-existing pane changed: key=%q generation=%d expiry=%s release=%v err=%v", jkt, gen, expiry, release, err)
				}
			}
		})
	}
}
