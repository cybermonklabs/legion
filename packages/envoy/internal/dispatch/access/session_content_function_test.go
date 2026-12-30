package access

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		{"dispatch_session_visible", "session_id text, viewer jsonb", "text,jsonb", sessionClauseFunctionBody()},
		{"dispatch_session_content_visible", "session_id text, viewer jsonb", "text,jsonb", sessionContentFunctionBody()},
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

// TestAConversationCountsAProjectsNameOnceAProjectHasIt: an agent's token can name a project that Dispatch does not have.
// The controls are the body that counts every name, which shuts out everybody, and the question whether a project exists
// with the caller's rights, which takes a hidden project for a missing one.
func TestAConversationCountsAProjectsNameOnceAProjectHasIt(t *testing.T) {
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values
		('names-missing', 'PUB', true, $1, array['PUB','NOPE']),
		('names-private', 'PUB', true, $1, array['PUB','NOPE','PRIV'])`, alice); err != nil {
		t.Fatal(err)
	}
	seeing := func(person string, projects ...string) model.Viewer {
		return model.Viewer{Person: person, Open: true, AnyPrivate: true, Sees: projects}
	}
	require := func(when, session string, viewer model.Viewer, want bool) {
		t.Helper()
		var reads bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionContentClause("$1", "$2"), session, VisibilityArgument(viewer)).Scan(&reads); err != nil {
			t.Fatal(err)
		}
		if reads != want {
			t.Errorf("%s: %s, who sees %v, reads the conversation of %s: %t, want %t", when, viewer.Person, viewer.Sees, session, reads, want)
		}
	}
	const missing = "no project has the name"
	require(missing, "names-missing", seeing(alice, "PUB"), true)
	require(missing, "names-missing", seeing(carol, "PRIV", "PUB"), true)
	require(missing, "names-private", seeing(alice, "PUB"), false)
	require(missing, "names-private", seeing(carol, "PRIV", "PUB"), true)

	everyName := strings.Replace(sessionContentFunctionBody(), "and exists (select from public.projects known where known.key = project.key offset 0)", "", 1)
	if everyName == sessionContentFunctionBody() {
		t.Fatal("the control did not take the condition out of the body")
	}
	if _, err := database.Pool.Exec(ctx, "create function public.every_name_counts(session_id text, viewer jsonb) returns boolean language sql stable begin atomic "+everyName+"; end"); err != nil {
		t.Fatal(err)
	}
	var reads bool
	if err := database.Pool.QueryRow(ctx, `select public.every_name_counts('names-missing', $1::jsonb)`, VisibilityArgument(seeing(carol, "OTHER", "PRIV", "PUB"))).Scan(&reads); err != nil || reads {
		t.Errorf("control: where every name counts, a member who sees every project reads %t, %v; want false", reads, err)
	}
	var known bool
	asAlice := store.WithViewer(ctx, store.Viewer{Person: alice, Sees: []string{"PUB"}, Open: true})
	if err := storetest.Request(t, database).Pool.QueryRow(asAlice, `select exists (select from public.projects known where known.key = 'PRIV'), `+SessionContentClause("$1", "$2"),
		"names-private", VisibilityArgument(seeing(alice, "PUB"))).Scan(&known, &reads); err != nil || known || reads {
		t.Errorf("with alice's rights PRIV exists: %t, and she reads its conversation: %t, %v; want false for both", known, reads, err)
	}

	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('NOPE', 'Later', 'olga@example.com', 'private')`); err != nil {
		t.Fatal(err)
	}
	const taken = "a private project has the name"
	require(taken, "names-missing", seeing(alice, "PUB"), false)
	require(taken, "names-missing", seeing(carol, "PRIV", "PUB"), false)
	require(taken, "names-missing", seeing(carol, "NOPE", "PUB"), true)
}

// TestTheFunctionsOfEarlierBuildsJudgeTheSessionsThatTheyRecord: a server of an earlier build writes a session's projects
// where this build doesn't read them, so agent_sessions names no project for such a session and this build's rule passes
// it. The two functions that such a server asks have to read what it writes, for the server of a build that knows no
// request role, which is the tables' owner, and for one of the release before, whose requests run as dispatch_app. The test
// closes session_projects to requests, so that the functions are held to work without the caller's right to read it.
func TestTheFunctionsOfEarlierBuildsJudgeTheSessionsThatTheyRecord(t *testing.T) {
	database := seedAccess(t)
	execute := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	execute(`insert into people (email, member_kind) values ('erin@example.com', 'full');
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values
			('wrote in PRIV', 'PRIV'), ('wrote in PUB and PRIV', 'PUB'), ('wrote in PUB and PRIV', 'PRIV'),
			('wrote in PUB, reached PRIV', 'PUB'), ('wrote in PUB, its person sees PRIV', 'PUB'), ('wrote in PUB alone', 'PUB');
		insert into session_reached_projects (session_id, project_key) values ('wrote in PUB, reached PRIV', 'PRIV');
		insert into session_owners (session_id, login)
			select distinct session_id, case session_id when 'wrote in PUB, its person sees PRIV' then 'carol@example.com' else 'erin@example.com' end
			from session_projects;
		insert into agent_sessions (id, person) select session_id, login from session_owners;
		revoke all on session_projects from dispatch_app`)
	sessions := []struct {
		id                 string
		listed, transcript bool
	}{
		{"wrote in PRIV", false, false},
		{"wrote in PUB and PRIV", false, false},
		{"wrote in PUB, reached PRIV", true, false},
		{"wrote in PUB, its person sees PRIV", true, false},
		{"wrote in PUB alone", true, true},
	}
	viewer := VisibilityArgument(model.Viewer{Person: alice, Open: true, AnyPrivate: true, Sees: []string{"PUB"}})
	misjudged := func(ctx context.Context, server *store.Store, asRequest bool) ([]string, error) {
		var wrong []string
		for _, session := range sessions {
			var role string
			var listed, transcript bool
			if err := server.Pool.QueryRow(ctx, `select current_user::text, public.session_clause_visible($1, $2::jsonb, true), public.session_content_visible($1, $2::jsonb)`,
				session.id, viewer).Scan(&role, &listed, &transcript); err != nil {
				return nil, err
			}
			if (role == store.RequestRole) != asRequest {
				t.Fatalf("the session was judged as %s, want %s: %t", role, store.RequestRole, asRequest)
			}
			if listed != session.listed || transcript != session.transcript {
				wrong = append(wrong, session.id)
			}
		}
		return wrong, nil
	}
	request := storetest.Request(t, database)
	asAlice := store.WithViewer(t.Context(), store.Viewer{Person: alice, Sees: []string{"PUB"}, Open: true})
	requireOwner := func(when string, want []string) {
		t.Helper()
		if wrong, err := misjudged(t.Context(), database, false); err != nil || !slices.Equal(wrong, want) {
			t.Errorf("%s, the tables' owner misjudges %q, %v; want %q", when, wrong, err, want)
		}
	}
	requireRequest := func(when string, want []string) {
		t.Helper()
		if wrong, err := misjudged(asAlice, request, true); err != nil || !slices.Equal(wrong, want) {
			t.Errorf("%s, %s misjudges %q, %v; want %q", when, store.RequestRole, wrong, err, want)
		}
	}
	requireOwner("as migrated", nil)
	requireRequest("as migrated", nil)

	execute(`alter function public.session_clause_visible(text, jsonb, boolean) security invoker;
		alter function public.session_content_visible(text, jsonb) security invoker`)
	const callers = "control: with the caller's rights"
	requireOwner(callers, nil)
	if _, err := misjudged(asAlice, request, true); err == nil || !strings.Contains(err.Error(), "permission denied for table session_projects") {
		t.Errorf("%s, %s gets %v, want permission denied for table session_projects", callers, store.RequestRole, err)
	}

	execute(`create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
		language sql stable security definer set search_path = pg_catalog, public, pg_temp begin atomic ` + sessionClauseFunctionBody() + `; end;
		create or replace function public.session_content_visible(session_id text, viewer jsonb) returns boolean
		language sql stable security definer set search_path = pg_catalog, public, pg_temp begin atomic ` + sessionContentFunctionBody() + `; end`)
	const rules = "control: with the bodies of this build's rule"
	opened := []string{"wrote in PRIV", "wrote in PUB and PRIV", "wrote in PUB, reached PRIV", "wrote in PUB, its person sees PRIV"}
	requireOwner(rules, opened)
	requireRequest(rules, opened)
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
