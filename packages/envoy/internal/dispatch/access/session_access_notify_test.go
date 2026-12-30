package access

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATokensTieAndCanonicalUseAnnounceThemselves(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice'), ('PUB', 'Public', 'alice')`,
		`update projects set visibility = 'private' where key = 'PRIV'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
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
	announced := func(what string) {
		t.Helper()
		if payload := next(); payload != "" {
			t.Fatalf("%s announced %q, want the empty payload", what, payload)
		}
		silent(what + "'s second notification")
	}

	if err := TieSession(ctx, database.Pool, "ses_token", "carol@example.com"); err != nil {
		t.Fatalf("tie the session: %v", err)
	}
	announced("the session's first tie")
	if err := TieSession(ctx, database.Pool, "ses_token", "carol@example.com"); err != nil {
		t.Fatalf("tie the session again: %v", err)
	}
	silent("a tie a row already holds")

	use := store.SessionUse{Session: "ses_token", Person: "carol@example.com", Projects: []string{"PUB"}}
	if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	announced("the session's canonical first use")
	if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	silent("unchanged canonical credential metadata")
	use.Projects = []string{"PRIV", "PUB"}
	if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	announced("the session's wider credential")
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
	if err := TieSession(ctx, database.Pool, session, alice); err != nil {
		t.Fatalf("tie the session to alice on a new proof: %v", err)
	}
	check(alice, false)
	check(bob, true)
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
	if _, err := hold.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1), hashtext($2))`, accessrule.SessionOwnerLock, login); err != nil {
		t.Fatalf("hold the person's session-owner lock: %v", err)
	}
	finished := make(chan error, 2)
	for range 2 {
		go func() { finished <- TieSession(ctx, database.Pool, session, login) }()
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

// TestAHiddenSessionIsStillFoundToBeAnotherPersons: the guard against writing as another person's session reads the
// session's ties as the tables' owner, since a request does not see those of a session that is hidden from it.
func TestAHiddenSessionIsStillFoundToBeAnotherPersons(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	const alice = "alice@example.com"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into agent_sessions (id, project_key, placed_by_broker, person) values
			('ses-of-the-hidden-project', 'PRIV', true, $1), ('ses-of-no-project', null, null, $1)`, alice); err != nil {
		t.Fatalf("seed the sessions: %v", err)
	}
	for _, session := range []string{"ses-of-the-hidden-project", "ses-of-no-project"} {
		if err := TieSession(t.Context(), database.Pool, session, alice); err != nil {
			t.Fatalf("tie %s to its person: %v", session, err)
		}
	}
	requests := storetest.Request(t, database)
	for _, writer := range []struct {
		name, session, person string
		viewer                store.Viewer
	}{
		{"a full member and the hidden project's session", "ses-of-the-hidden-project", "carol@example.com",
			store.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PUB"}}},
		{"a limited member and a session of no project", "ses-of-no-project", "bob@other.example",
			store.Viewer{Person: "bob@other.example", Sees: []string{"PUB"}}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			ctx := store.WithViewer(t.Context(), writer.viewer)
			var seen int
			if err := requests.Pool.QueryRow(ctx, `select count(*) from session_owners where session_id = $1`, writer.session).Scan(&seen); err != nil {
				t.Fatalf("read the session's ties as the request: %v", err)
			}
			if seen != 0 {
				t.Fatalf("the request sees %d ties of the session, so the guard's own read proves nothing", seen)
			}
			for person, want := range map[string]bool{writer.person: true, alice: false} {
				if another, err := SessionOfAnotherPerson(ctx, requests.Pool, writer.session, person); err != nil || another != want {
					t.Errorf("the session is another person's than %s: %t (%v), want %t", person, another, err, want)
				}
			}
		})
	}
}
