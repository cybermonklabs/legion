package access

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATokensTieAndListedReachAnnounceThemselves(t *testing.T) {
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

	if err := RecordListedReach(ctx, database.Pool, "ses_token", []string{"PUB"}); err != nil {
		t.Fatalf("record a public project's reach: %v", err)
	}
	silent("a list naming only a public project")
	if err := RecordListedReach(ctx, database.Pool, "ses_token", []string{"PRIV", "PUB"}); err != nil {
		t.Fatalf("record a private project's reach: %v", err)
	}
	announced("the session's first reach of PRIV")
	if err := RecordListedReach(ctx, database.Pool, "ses_token", []string{"PRIV"}); err != nil {
		t.Fatalf("record PRIV's reach again: %v", err)
	}
	silent("a reach a row already holds")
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
