package access

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestATokensTieAndListedReachAnnounceThemselves: the tie a broker-issued token records
// (TieSession) and the private projects it lists (RecordListedReach) each announce their write on
// events.SessionAccessChannel, on which the document sockets' access epoch moves; the same call
// again, which writes no row, announces nothing, and neither does a list naming only a public
// project. Each silence is checked by order: a marker notification sent after it is the next one
// heard, as Postgres delivers notifications in commit order. The first write of each is the
// control: the listener hears it, so the silences after it are silences.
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

	reach := func(what string, projects []string, want []string) {
		t.Helper()
		if err := RecordListedReach(ctx, database.Pool, "ses_token", projects); err != nil {
			t.Fatalf("record %s: %v", what, err)
		}
		rows, err := database.Pool.Query(ctx, `select project_key from session_reached_projects where session_id = 'ses_token' order by 1`)
		if err != nil {
			t.Fatalf("read the session's reach after %s: %v", what, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the session's reach after %s: %v", what, err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("after %s the session reached %v, want %v", what, got, want)
		}
	}
	reach("a public project's reach", []string{"PUB"}, []string{})
	silent("a list naming only a public project")
	reach("a private project's reach, beside a key no project holds", []string{"PRIV", "PUB", "NONE"}, []string{"PRIV"})
	announced("the session's first reach of PRIV")
	reach("PRIV's reach again", []string{"PRIV"}, []string{"PRIV"})
	silent("a reach a row already holds")
	if _, err := RecordListedProjects(ctx, database.Pool, "ses_token", []string{"PRIV", "PUB", "NONE"}); err != nil {
		t.Fatalf("record the session's list: %v", err)
	}
	silent("the session's list, which the content rule does not read")
}
