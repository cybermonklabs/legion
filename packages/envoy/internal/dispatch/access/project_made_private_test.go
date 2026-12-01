package access

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheMadePrivateTriggerIsTheBodyGoRenders: record_project_made_private, the function of the
// projects table's trigger, is projectMadePrivateFunctionBody as it renders now, word for word
// (whitespace aside), so what it records at a switch is written once, in Go; it runs as its owner
// (security definer), since it records reached projects of sessions the writer does not see, with
// search_path pinned to pg_catalog, public (plan D5); and its trigger,
// projects_made_private_reached, is a constraint trigger deferred to commit, so it reads the
// listener record as the switch's transaction leaves it.
//
// Control: a word of the rendered body changed (the listed sessions' insert dropped), and the test
// names the difference.
func TestTheMadePrivateTriggerIsTheBodyGoRenders(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	var source string
	var definer bool
	var settings []string
	if err := database.Pool.QueryRow(ctx, `
		select prosrc, prosecdef, coalesce(proconfig, '{}') from pg_proc where proname = 'record_project_made_private'`).Scan(&source, &definer, &settings); err != nil {
		t.Fatalf("read record_project_made_private: %v", err)
	}
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if held, rendered := words(source), words(projectMadePrivateFunctionBody()); held != rendered {
		t.Errorf("record_project_made_private's body differs from projectMadePrivateFunctionBody: a migration must replace the function\nheld:     %s\nrendered: %s", held, rendered)
	}
	if !definer || !slices.Equal(settings, []string{"search_path=pg_catalog, public"}) {
		t.Errorf("record_project_made_private runs as its owner %t and sets %v on each of its calls, want security definer with search_path=pg_catalog, public alone", definer, settings)
	}
	var deferrable, deferred bool
	if err := database.Pool.QueryRow(ctx, `
		select tgdeferrable, tginitdeferred from pg_trigger
		where tgname = 'projects_made_private_reached' and tgrelid = 'public.projects'::regclass`).Scan(&deferrable, &deferred); err != nil {
		t.Fatalf("read the trigger projects_made_private_reached: %v", err)
	}
	if !deferrable || !deferred {
		t.Errorf("projects_made_private_reached is deferrable=%t initially deferred=%t, want both: it must read the listener record as the switch's transaction leaves it", deferrable, deferred)
	}
}

// TestASwitchToPrivateBySQLAloneAnnouncesTheAccessChange: an SQL statement alone that switches a
// public project to private, with no Go code around it, notifies store.AccessChangedChannel once
// through the projects table's trigger (record_project_made_private), on which each Dispatch
// process forgets its reach memory (api.Background.ForgetSessionReach). An update that is no
// switch notifies nothing: a private project set private again, and a public project's name
// changed. Each silence is checked by order: a marker notification sent after it is the next one
// heard, as Postgres delivers notifications in commit order. The switch is the control: the
// listener hears it, so the silences after it are silences.
func TestASwitchToPrivateBySQLAloneAnnouncesTheAccessChange(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice'), ('OPEN', 'Open', 'alice')`,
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
	if _, err := conn.Exec(ctx, `listen `+store.AccessChangedChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	next := func() string {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		notification, err := conn.WaitForNotification(wait)
		if err != nil {
			t.Fatalf("wait for a notification on %s: %v", store.AccessChangedChannel, err)
		}
		return notification.Payload
	}
	silent := func(what string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, store.AccessChangedChannel); err != nil {
			t.Fatalf("send the marker: %v", err)
		}
		if payload := next(); payload != "marker" {
			t.Fatalf("%s announced itself (payload %q) before the marker; want no notification", what, payload)
		}
	}
	update := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	update(`update projects set visibility = 'private' where key = 'PUB'`)
	if payload := next(); payload != "" {
		t.Fatalf("the switch of PUB to private announced %q, want the empty payload", payload)
	}
	silent("the switch of PUB to private's second notification")

	update(`update projects set visibility = 'private' where key = 'PRIV'`)
	silent("a private project set private again")
	update(`update projects set name = 'Opened' where key = 'OPEN'`)
	silent("a public project's name changed")
}
