package access

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryWriteAPolicyReadsAnnounces: a write of each input the viewer's projects are read from -
// a project's owner and visibility, its access list, a group and its members, a person's member
// kind and a token's projects (access.VisibleProjectsSQL and the credential's list), and the
// session a token ties to its person (the parties an owner row is read by) - notifies
// store.AccessChangedChannel or events.SessionAccessChannel once it commits, so every reader that
// holds a viewer reads it again. Each row writes through the writer the server uses where one
// exists, and as a statement where none does (the member kind and a token's projects, whose
// triggers announce them). After each write a marker goes on the same channel: the write's own
// notification must come first, since Postgres delivers notifications in commit order, and the
// marker next. A write that changes no input (a sign-in's update of people, a token's use, a member
// kind set to the one it holds) must leave the marker first.
func TestEveryWriteAPolicyReadsAnnounces(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	if _, err := database.Pool.Exec(ctx, `insert into agent_tokens (owner, name, token_hash, prefix) values ('carol@example.com', 'carol''s token', $1, 'probe')`, []byte("carol's token")); err != nil {
		t.Fatalf("seed a token: %v", err)
	}
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the LISTEN connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, channel := range []string{store.AccessChangedChannel, events.SessionAccessChannel} {
		if _, err := conn.Exec(ctx, `listen `+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	next := func() (string, string) {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		notification, err := conn.WaitForNotification(wait)
		if err != nil {
			t.Fatalf("wait for a notification: %v", err)
		}
		return notification.Channel, notification.Payload
	}
	heard := func(what, channel string, announces bool) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, channel); err != nil {
			t.Fatalf("send the marker on %s: %v", channel, err)
		}
		first, payload := next()
		if !announces {
			if first != channel || payload != "marker" {
				t.Fatalf("%s announced itself on %s (payload %q) before the marker; want no notification", what, first, payload)
			}
			return
		}
		if first != channel || payload != "" {
			t.Fatalf("%s: the first notification after it is %q on %s, want its own empty one on %s before the marker", what, payload, first, channel)
		}
		if second, payload := next(); second != channel || payload != "marker" {
			t.Fatalf("%s: the second notification is %q on %s, want the marker on %s", what, payload, second, channel)
		}
	}
	statement := func(sql string, args ...any) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
	}
	written := func(write func(tx pgx.Tx) error) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			committed(t, database, write)
		}
	}
	for _, row := range []struct {
		input     string
		channel   string
		announces bool
		write     func(t *testing.T)
	}{
		{"a project's owner", store.AccessChangedChannel, true, written(func(tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, broker, "PUB", carol, by)
			return err
		})},
		{"a project's visibility", store.AccessChangedChannel, true, written(func(tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPublic, by)
			return err
		})},
		{"a project's access list", store.AccessChangedChannel, true, written(func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "OTHER", PrincipalPerson, carol, by)
			return err
		})},
		{"a new group", store.AccessChangedChannel, true, written(func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "reviewers", olga, []string{alice}, by)
			return err
		})},
		{"a group's members", store.AccessChangedChannel, true, written(func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "crew", olga, []string{dave}, by)
			return err
		})},
		{"a person's member kind", store.AccessChangedChannel, true,
			statement(`update people set member_kind = 'restricted' where email = $1`, alice)},
		{"a member kind set to the one it holds", store.AccessChangedChannel, false,
			statement(`update people set member_kind = 'restricted' where email = $1`, alice)},
		{"a sign-in's update of people", store.AccessChangedChannel, false,
			statement(`update people set signed_in_at = now() where email = $1`, carol)},
		{"a token's projects", store.AccessChangedChannel, true,
			statement(`update agent_tokens set projects = array['PUB'] where name = 'carol''s token'`)},
		{"a token's use", store.AccessChangedChannel, false,
			statement(`update agent_tokens set last_used_at = now() where name = 'carol''s token'`)},
		{"a session tied to its person", events.SessionAccessChannel, true, func(t *testing.T) {
			t.Helper()
			if err := TieSession(ctx, database.Pool, "ses_announced", carol); err != nil {
				t.Fatalf("tie the session: %v", err)
			}
		}},
	} {
		row.write(t)
		heard(row.input, row.channel, row.announces)
	}
}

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
