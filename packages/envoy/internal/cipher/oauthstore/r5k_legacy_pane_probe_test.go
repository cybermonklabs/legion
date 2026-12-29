package oauthstore_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	r5kThirdMachine = "account:system:serviceaccount:example-ns:example-third"
	r5kOtherPerson  = "grace@example.com"
	r5kSamePerson   = "ADA@Example.COM"
)

// TestR5KALegacyNameRecordsOnePersonAndRegistersOnlyThatPersonsWrites races three writes of a
// name bound before names were bound to a person, which records its machine and no person. Each
// reads the name with no person while a third transaction locks the name's row, so each one's
// record of its person waits on the lock, and only the first changes a row. The two that change
// none read the person the first recorded in a statement of their own: the write of another
// person is refused and registers nothing, and the write of the same person in another case of
// letters registers, as fold.Login compares persons. So one race drives both outcomes of the
// zero-row re-read, and no row of the name belongs to the other person.
func TestR5KALegacyNameRecordsOnePersonAndRegistersOnlyThatPersonsWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, pool := newStore(t)
	const session = legacyNameSession
	if _, err := pool.Exec(ctx, `insert into pane_session_registrars (session_name, machine) values ($1, $2)`, session, legacyMachine); err != nil {
		t.Fatalf("bind %s to %s and no person, as a broker before migration 0073 left it: %v", session, legacyMachine, err)
	}
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `select 1 from pane_session_registrars where session_name = $1 for update`, session); err != nil {
		t.Fatalf("lock the row of %s: %v", session, err)
	}
	blockerPID := blocker.Conn().PgConn().PID()
	observer, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatalf("open the pool that reads the waiters, so the race can hold every connection of its own: %v", err)
	}
	defer observer.Close()
	writes := []struct {
		name, machine, person string
		applied               bool
	}{
		{"the first write", firstMachine, firstPerson, true},
		{"the write of another person", secondMachine, r5kOtherPerson, false},
		{"the write of the same person in another case of letters", r5kThirdMachine, r5kSamePerson, true},
	}
	answers := make([]<-chan paneWrite, 0, len(writes))
	for at, write := range writes {
		machine, person := write.machine, write.person
		answered := make(chan paneWrite, 1)
		go func() {
			stored, err := s.RegisterPaneSession(ctx, oauthstore.PaneRegistrant{Machine: machine, Person: person, PersonOf: func(string) string { return person }},
				session, "thumbprint-of-"+machine, 1)
			answered <- paneWrite{stored, err}
		}()
		answers = append(answers, answered)
		waiting := at + 1
		testwait.UntilBeforeAnswer(t, write.name+" waits on the lock of the name's row", write.name, answered, func() ([]int32, bool) {
			behind := storetest.LockWaitersBehind(t, observer, blockerPID)
			return behind, len(behind) == waiting
		})
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for at, write := range writes {
		got := <-answers[at]
		if write.applied {
			if got.err != nil || !got.stored.Applied {
				t.Fatalf("%s = %+v, %v; want it applied", write.name, got.stored, got.err)
			}
			continue
		}
		var held *oauthstore.PaneSessionHeldError
		if !errors.As(got.err, &held) || held.Bound || held.Holder != legacyMachine || held.Person != firstPerson {
			t.Fatalf("%s = %+v, %v; want *oauthstore.PaneSessionHeldError naming %s and %s", write.name, got.stored, got.err, legacyMachine, firstPerson)
		}
	}
	var person, machine string
	if err := pool.QueryRow(ctx, `select machine, coalesce(person, '') from pane_session_registrars where session_name = $1`, session).Scan(&machine, &person); err != nil ||
		machine != legacyMachine || person != firstPerson {
		t.Fatalf("%s is bound to %q and records the person %q (%v); want %s and %s", session, machine, person, err, legacyMachine, firstPerson)
	}
	var machines []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(machine order by machine), '{}') from oauth_pane_sessions where session = $1`, session).Scan(&machines); err != nil {
		t.Fatalf("read the registrations of %s: %v", session, err)
	}
	want := []string{firstMachine, r5kThirdMachine}
	slices.Sort(want)
	if !slices.Equal(machines, want) {
		t.Fatalf("the registrations of %s are those of %v; want %v, and none of %s, whose write names another person", session, machines, want, secondMachine)
	}
}
