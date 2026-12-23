package access

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMakingAProjectPrivateRecordsTheListenerAtCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('PRV', 'Privacy switch', 'alice');
		insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, '[{"session_id":"ses_before","projects":["PRV"]}]', now(), now() + interval '1 hour');
		create schema shadow;
		create table shadow.route_roster_session_projects (id boolean, projects jsonb);
		create table shadow.session_reached_projects (session_id text, project_key text);
		insert into shadow.route_roster_session_projects values (true, '{"ses_shadow":["PRV"]}');
	`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		set local search_path = shadow, public;
		update public.projects set visibility = 'private' where key = 'PRV';
		update public.route_roster_session_projects
			set projects = '{"ses_at_commit":["PRV"],"ses_other":["OTHER"]}' where id;
	`); err != nil {
		t.Fatal(err)
	}
	var reached int
	if err := tx.QueryRow(ctx, `select count(*) from public.session_reached_projects where project_key = 'PRV'`).Scan(&reached); err != nil {
		t.Fatal(err)
	}
	if reached != 0 {
		t.Fatalf("the project has %d reached sessions before commit, want none", reached)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var sessions []string
	var shadowRows int
	if err := database.Pool.QueryRow(ctx, `
		select array(select session_id from public.session_reached_projects where project_key = 'PRV' order by 1),
		       (select count(*) from shadow.session_reached_projects)
	`).Scan(&sessions, &shadowRows); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0] != "ses_at_commit" || shadowRows != 0 {
		t.Fatalf("the switch recorded public sessions %v and %d shadow rows, want [ses_at_commit] and 0", sessions, shadowRows)
	}
}
