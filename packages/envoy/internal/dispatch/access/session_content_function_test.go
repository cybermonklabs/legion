package access

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheContentFunctionIsTheBodyGoRenders(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, function := range []struct {
		name, parameters, signature, body string
	}{
		{"session_clause_visible", "session_id text, viewer jsonb, filled boolean", "text,jsonb,boolean", sessionClauseFunctionBody()},
		{"session_content_visible", "session_id text, viewer jsonb", "text,jsonb", sessionContentFunctionBody()},
	} {
		var held string
		var settings []string
		var cost float32
		var owner, public bool
		if err := tx.QueryRow(ctx, `select coalesce(pg_get_function_sqlbody(oid), ''), coalesce(proconfig, '{}'), procost,
			prosecdef, has_function_privilege('public'::name, oid, 'EXECUTE')
			from pg_proc where oid = $1::text::regprocedure`, "public."+function.name+"("+function.signature+")").Scan(&held, &settings, &cost, &owner, &public); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "create function pg_temp."+function.name+"("+function.parameters+") returns boolean language sql stable cost 0.0001 begin atomic "+function.body+"; end"); err != nil {
			t.Fatal(err)
		}
		var rendered string
		if err := tx.QueryRow(ctx, `select pg_get_function_sqlbody($1::text::regprocedure)`, "pg_temp."+function.name+"("+function.signature+")").Scan(&rendered); err != nil {
			t.Fatal(err)
		}
		if held != rendered {
			t.Errorf("%s body differs from the canonical renderer\nheld: %s\nrendered: %s", function.name, held, rendered)
		}
		if !owner || public || !slices.Contains(settings, "search_path=pg_catalog, public, pg_temp") || cost != float32(0.0001) {
			t.Errorf("%s owner=%t PUBLIC=%t settings=%v cost=%v; want bounded owner metadata read, app-only, pinned search path, cost .0001", function.name, owner, public, settings, cost)
		}
	}
}

func TestSessionIdentityUsesItsFirstProjectWhileContentUsesEveryCredential(t *testing.T) {
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values
		('initial-public', 'PUB', true, $1, array['PUB','PRIV']),
		('initial-private', 'PRIV', true, $1, array['PRIV','PUB']),
		('unplaced-private-work', null, null, $1, array['PRIV']),
		('sole-person', null, null, $2, array['PRIV']),
		('multiple-people', null, null, null, array['PRIV']),
		('personless', null, null, null, '{}')`, alice, bob); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, session string
		viewer        model.Viewer
		identity      bool
		content       bool
	}{
		{"public identity ignores later private work", "initial-public", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, true, false},
		{"private initial identity stays private", "initial-private", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, false, false},
		{"unplaced identity survives private work", "unplaced-private-work", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, true, false},
		{"a sole person whose session's history is incomplete", "sole-person", model.Viewer{Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, false, false},
		{"a proven session sees itself and no other person's content", "sole-person", model.Viewer{Session: "sole-person", Person: alice, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, true, false},
		{"another person poisons limited transcript access", "multiple-people", model.Viewer{Session: "multiple-people", Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, true, false},
		{"no person grants no limited content", "personless", model.Viewer{Session: "personless", Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, true, false},
		{"a proven session does not see another", "personless", model.Viewer{Session: "sole-person", Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, false, false},
		{"full member covers cumulative held projects", "multiple-people", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}, true, true},
		{"limited reader fails closed before metadata exists", "unfilled", model.Viewer{Session: "unfilled", Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, false, false},
		{"full public answers unchanged", "unfilled", model.Viewer{Open: true, Sees: []string{"PUB"}}, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var identity, content bool
			if err := database.Pool.QueryRow(ctx, `select `+SessionClause("$1", "$2")+`, `+SessionContentClause("$1", "$2"), row.session, VisibilityArgument(row.viewer)).Scan(&identity, &content); err != nil {
				t.Fatal(err)
			}
			if identity != row.identity || content != row.content {
				t.Errorf("identity=%t content=%t; want %t, %t", identity, content, row.identity, row.content)
			}
		})
	}
	storetest.CompleteSessionHistory(t, database)
	for _, row := range []struct {
		name       string
		seenBefore bool
		viewer     model.Viewer
		reads      bool
	}{
		{"its sole person once the history is complete", false, model.Viewer{Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, true},
		{"another person once the history is complete", false, model.Viewer{Person: alice, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, false},
		{"its sole person where the session is older than its row", true, model.Viewer{Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `update agent_sessions set seen_before = $1 where id = 'sole-person'`, row.seenBefore); err != nil {
				t.Fatal(err)
			}
			var identity, content bool
			if err := database.Pool.QueryRow(ctx, `select `+SessionClause("$1", "$2")+`, `+SessionContentClause("$1", "$2"), "sole-person", VisibilityArgument(row.viewer)).Scan(&identity, &content); err != nil {
				t.Fatal(err)
			}
			if identity != row.reads || content != row.reads {
				t.Errorf("identity=%t content=%t; want %t for both", identity, content, row.reads)
			}
		})
	}
}

func TestSessionNamesNeverGrantRowContent(t *testing.T) {
	database := seedAccess(t)
	for _, row := range []struct {
		name    string
		parties []string
		viewer  model.Viewer
		want    bool
	}{
		{"session self is not a person party", []string{"session:mine"}, model.Viewer{Person: bob, Session: "mine", Restricted: true}, false},
		{"person party", []string{"person:" + bob}, model.Viewer{Person: bob, Session: "mine", Restricted: true}, true},
		{"another person's words", []string{"person:" + alice, "session:mine"}, model.Viewer{Person: bob, Session: "mine", Restricted: true}, false},
		{"full member unprojected words", nil, model.Viewer{Open: true, AnyPrivate: true}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var readable bool
			if err := database.Pool.QueryRow(t.Context(), `select `+PartyClause("$1::text[]", "$2"), row.parties, VisibilityArgument(row.viewer)).Scan(&readable); err != nil {
				t.Fatal(err)
			}
			if readable != row.want {
				t.Errorf("readable=%t; want %t", readable, row.want)
			}
		})
	}
}

// TestAnExpiredListenerRecordStillRecordsTheProjectsItReached: an earlier build that serves beside this one hides a
// session by every private project that a listener record ever listed for it, so an expired record writes the pair and
// a later record that lists less removes none.
func TestAnExpiredListenerRecordStillRecordsTheProjectsItReached(t *testing.T) {
	database := seedAccess(t)
	ctx := t.Context()
	for _, record := range []struct{ name, statement string }{
		{"an expired record that lists PRIV", `insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, '[{"session_id":"ses_late","projects":["PRIV"]}]', now() - interval '2 hours', now() - interval '1 hour')`},
		{"a fresh record that lists PUB alone", `update route_roster set sessions = '[{"session_id":"ses_late","projects":["PUB"]}]',
			sent_at = now(), expires_at = now() + interval '1 hour'`},
	} {
		if _, err := database.Pool.Exec(ctx, record.statement); err != nil {
			t.Fatalf("write %s: %v", record.name, err)
		}
		var reached int
		if err := database.Pool.QueryRow(ctx, `select count(*) from session_reached_projects where session_id = 'ses_late' and project_key = 'PRIV'`).Scan(&reached); err != nil {
			t.Fatalf("read ses_late's reached pairs: %v", err)
		}
		if reached != 1 {
			t.Errorf("after %s, ses_late has reached PRIV %d times, want once", record.name, reached)
		}
	}
}

func TestTheListenerTriggerWritesPublicsTablesWhateverTheWritersSearchPath(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		create schema shadow;
		create table shadow.route_roster_session_projects (id boolean primary key, projects jsonb not null);
		create table shadow.session_reached_projects (session_id text, project_key text);
	`); err != nil {
		t.Fatalf("seed the shadow schema: %v", err)
	}
	connection, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open a connection of its own: %v", err)
	}
	defer connection.Close(ctx)
	if _, err := connection.Exec(ctx, `set search_path = shadow, public`); err != nil {
		t.Fatalf("set search_path = shadow, public: %v", err)
	}
	if _, err := connection.Exec(ctx, `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_listed","projects":["PRIV"]}]', now(), now() + interval '1 hour')
	`); err != nil {
		t.Fatalf("write the listener record under search_path shadow, public: %v", err)
	}
	var listed, reached, shadowed int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from public.route_roster_session_projects where projects ? 'ses_listed'),
		       (select count(*) from public.session_reached_projects where session_id = 'ses_listed' and project_key = 'PRIV'),
		       (select count(*) from shadow.route_roster_session_projects) + (select count(*) from shadow.session_reached_projects)
	`).Scan(&listed, &reached, &shadowed); err != nil {
		t.Fatalf("read the projection and the pairs: %v", err)
	}
	if listed != 1 || reached != 1 || shadowed != 0 {
		t.Errorf("a listener record written under search_path shadow, public left public's projection naming ses_listed %d times, "+
			"public's reached pair (ses_listed, PRIV) %d times and shadow's tables %d rows; want 1, 1 and 0", listed, reached, shadowed)
	}
}

func TestTheRuleFunctionsReadTheirTablesWhateverTheCallersSearchPath(t *testing.T) {
	database := seedAccess(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create schema shadow;
		create table shadow.agent_sessions (id text, project_key text, person text, target_project_keys text[]);
		insert into shadow.agent_sessions values ('shadowed', 'PRIV', '`+bob+`', array['PRIV'])`); err != nil {
		t.Fatal(err)
	}
	connection, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(ctx)
	if _, err := connection.Exec(ctx, `set search_path = shadow, public`); err != nil {
		t.Fatal(err)
	}
	viewer := model.Viewer{Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}
	var identity, content bool
	if err := connection.QueryRow(ctx, `select `+SessionClause("'shadowed'", "$1")+`, `+SessionContentClause("'shadowed'", "$1"), VisibilityArgument(viewer)).Scan(&identity, &content); err != nil {
		t.Fatal(err)
	}
	if identity || content {
		t.Errorf("shadow metadata passed identity=%t content=%t; public metadata must decide", identity, content)
	}
}
