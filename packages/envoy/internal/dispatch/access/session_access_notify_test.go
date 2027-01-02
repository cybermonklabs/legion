package access

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATiesAndAUsesNoticesNameASessionAlike: the statement of a tie, the trigger of a changed agent and events.SessionAccessName
// each decide by themselves which ids a message names.
func TestATiesAndAUsesNoticesNameASessionAlike(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the LISTEN connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `listen `+events.SessionAccessChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	next := func() string {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		notification, err := conn.WaitForNotification(wait)
		if err != nil {
			t.Fatalf("wait for a notification on %s: %v", events.SessionAccessChannel, err)
		}
		return notification.Payload
	}
	silent := func(what string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, events.SessionAccessChannel); err != nil {
			t.Fatalf("send the marker: %v", err)
		}
		if payload := next(); payload != "marker" {
			t.Fatalf("%s announced itself (payload %q) before the marker; want no notification", what, payload)
		}
	}
	announced := func(what, want string) {
		t.Helper()
		if payload := next(); payload != want {
			t.Fatalf("%s announced %q, want %q", what, payload, want)
		}
		silent(what + "'s second notification")
	}

	const random = "01a28a04-a90d-79d8-b84e-8db5dd2243f4"
	for session, named := range map[string]bool{
		random: true, strings.ToUpper(random): false, "{" + random + "}": false, "pod/" + random: false, random + "\n": false, "legion-daemon:QUILL": false,
	} {
		name := events.SessionAccessName(session)
		if (name != "") != named {
			t.Errorf("the message of %q is %q; it names the session %t, want %t", session, name, name != "", named)
		}
		if _, err := TieSession(ctx, database.Pool, session, "carol@example.com", ProofUnasked); err != nil {
			t.Fatalf("tie %q: %v", session, err)
		}
		announced(fmt.Sprintf("the first tie of %q", session), name)
		if _, err := TieSession(ctx, database.Pool, session, "carol@example.com", ProofUnasked); err != nil {
			t.Fatalf("tie %q again: %v", session, err)
		}
		silent(fmt.Sprintf("a tie of %q that a row already holds", session))
		if _, err := store.RecordSessionUse(ctx, database.Pool, store.SessionUse{Session: session}); err != nil {
			t.Fatalf("record the first use of %q: %v", session, err)
		}
		announced(fmt.Sprintf("the first use of %q", session), name)
	}
}

func TestABrokerProofSupersedesConflictingTiesAtTheSameTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const session = "ses-tied-at-the-same-time"
	const alice, bob = "alice@example.com", "bob@example.com"
	if _, err := database.Pool.Exec(ctx, `
		insert into session_owners (session_id, login, first_at)
		values ($1, $2, now() + interval '1 hour'), ($1, $3, now() + interval '1 hour')
	`, session, alice, bob); err != nil {
		t.Fatalf("seed two ties at the same time: %v", err)
	}
	check := func(login string, wantAnother bool) {
		t.Helper()
		another, err := SessionOfAnotherPerson(ctx, database.Pool, session, login)
		if err != nil || another != wantAnother {
			t.Errorf("session belongs to someone other than %s = %t, err %v, want %t", login, another, err, wantAnother)
		}
	}
	check(alice, true)
	check(bob, true)
	if _, err := TieSession(ctx, database.Pool, session, alice, ProofHeld); err != nil {
		t.Fatalf("tie the session to alice on a new proof: %v", err)
	}
	check(alice, false)
	check(bob, true)
}

func TestOnlyTheBrokersWordTakesASessionFromItsPerson(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const handed, unowned = "ses-handed-from-alice-to-bob-and-back", "ses-first-proved-by-an-earlier-person"
	const alice, bob = "alice@example.com", "bob@example.com"
	for _, step := range []struct {
		what, session, login string
		proof                SessionProof
		want                 error
		newest               string
		ties                 int
	}{
		{"alice's first proof", handed, alice, ProofUnasked, nil, alice, 1},
		{"bob's, with the broker not asked", handed, bob, ProofUnasked, ErrSessionHolderUnasked, alice, 1},
		{"bob's, while alice holds the name", handed, bob, ProofHeldByAnother, nil, alice, 2},
		{"bob's again, while alice holds the name", handed, bob, ProofHeldByAnother, nil, alice, 2},
		{"bob's, once no other person holds the name", handed, bob, ProofHeld, nil, bob, 3},
		{"bob's next, with the broker not asked", handed, bob, ProofUnasked, nil, bob, 3},
		{"alice's, with the broker not asked", handed, alice, ProofUnasked, ErrSessionHolderUnasked, bob, 3},
		{"alice's, while bob holds the name", handed, alice, ProofHeldByAnother, nil, bob, 3},
		{"alice's, once she has the name back", handed, alice, ProofHeld, nil, alice, 4},
		{"the first proof of a session, while another person holds its name", unowned, alice, ProofHeldByAnother, nil, alice, 1},
		{"bob's of that session, once no other person holds its name", unowned, bob, ProofHeld, nil, bob, 2},
	} {
		newest, err := TieSession(ctx, database.Pool, step.session, step.login, step.proof)
		if !errors.Is(err, step.want) {
			t.Fatalf("%s: %v, want %v", step.what, err, step.want)
		}
		if want := step.login == step.newest; newest != want {
			t.Errorf("%s answers that its person is the newest: %t, want %t", step.what, newest, want)
		}
		for _, login := range []string{alice, bob} {
			another, err := SessionOfAnotherPerson(ctx, database.Pool, step.session, login)
			if want := login != step.newest; err != nil || another != want {
				t.Errorf("after %s the session is another person's than %s: %t, err %v, want %t", step.what, login, another, err, want)
			}
		}
		var ties int
		if err := database.Pool.QueryRow(ctx, `select count(*) from session_owners where session_id = $1`, step.session).Scan(&ties); err != nil || ties != step.ties {
			t.Errorf("after %s the session has %d ties, err %v, want %d", step.what, ties, err, step.ties)
		}
	}
}

func TestConcurrentProofsOfTheSamePersonWriteOneTie(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const session, login = "ses-concurrent-proofs", "alice@example.com"
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx)
	if _, err := advisorystore.LockSessionOwners([]string{login}).Exec(ctx, hold); err != nil {
		t.Fatalf("hold the person's session-owner lock: %v", err)
	}
	finished := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := TieSession(ctx, database.Pool, session, login, ProofUnasked)
			finished <- err
		}()
	}
	testwait.UntilBeforeAnswer(t, "both proofs wait on the held advisory lock", "a proof", finished, func() (int, bool) {
		var waiting int
		err := hold.QueryRow(ctx, `select count(*) from pg_locks
			where locktype = 'advisory' and not granted and pg_backend_pid() = any(pg_blocking_pids(pid))`).Scan(&waiting)
		return waiting, err == nil && waiting == 2
	})
	if err := hold.Commit(ctx); err != nil {
		t.Fatalf("release the person's session-owner lock: %v", err)
	}
	for range 2 {
		if err := <-finished; err != nil {
			t.Fatalf("tie the session: %v", err)
		}
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_owners where session_id = $1`, session).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("the two concurrent proofs wrote %d rows, err %v, want one row", rows, err)
	}
}
