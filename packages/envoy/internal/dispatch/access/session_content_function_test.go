package access

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/accessrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func sessionContentFunctionBody() string {
	held := `(select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())`
	ownOnly := fmt.Sprintf(`(exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = %[1]s
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from %[1]s
				offset 0))`, ViewerPerson("$2"))
	coversItsPerson := fmt.Sprintf(`not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = %[1]s
				where not (($2->'sees') ? seen.key) and %[2]s
				offset 0)`,
		ViewerPerson("$2"), accessrule.PersonSeesProjectSQLIn("public.", ViewerPerson("$2"), "viewer_person.member_kind", "seen"))
	return fmt.Sprintf(`select case when %[1]s then
				public.session_clause_visible($1, $2, exists (select 1 from public.session_projects_filled offset 0))
			else coalesce(not exists (
				select 1 from public.session_projects unseen
				where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
				offset 0)
			and not exists (
				select 1 from public.session_reached_projects reached
				where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
				offset 0)
			and case when coalesce(%[2]s ? $1, false) then
				(%[2]s->$1) <@ ($2->'sees') and %[3]s
			else
				%[3]s and %[4]s
			end, false) end`,
		ViewerFlag("$2", "open"), held, ownOnly, coversItsPerson)
}

func TestTheContentFunctionIsTheBodyGoRenders(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var held string
	var settings []string
	var cost float32
	if err := tx.QueryRow(ctx, `
		select coalesce(pg_get_function_sqlbody(oid), ''), coalesce(proconfig, '{}'), procost
		from pg_proc where oid = 'public.session_content_visible(text, jsonb)'::regprocedure`).Scan(&held, &settings, &cost); err != nil {
		t.Fatalf("read session_content_visible: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		create function pg_temp.session_content_visible(session_id text, viewer jsonb) returns boolean
		language sql stable cost 0.0001
		begin atomic `+sessionContentFunctionBody()+`; end`); err != nil {
		t.Fatalf("create pg_temp.session_content_visible from sessionContentFunctionBody: %v", err)
	}
	var rendered string
	if err := tx.QueryRow(ctx, `
		select pg_get_function_sqlbody('pg_temp.session_content_visible(text, jsonb)'::regprocedure)`).Scan(&rendered); err != nil {
		t.Fatalf("render pg_temp.session_content_visible: %v", err)
	}
	if held != rendered {
		at := 0
		for at < len(held) && at < len(rendered) && held[at] == rendered[at] {
			at++
		}
		t.Errorf("session_content_visible's stored body differs from the one sessionContentFunctionBody makes, from byte %d: held %q, rendered %q; a migration must replace the function\nheld:     %s\nrendered: %s",
			at, held[at:min(at+120, len(held))], rendered[at:min(at+120, len(rendered))], held, rendered)
	}
	if want := []string{"search_path=pg_catalog, public, pg_temp"}; !slices.Equal(settings, want) {
		t.Errorf("session_content_visible runs with the settings %q, want %q alone, since it runs as its owner", settings, want)
	}

	if cost != float32(0.0001) {
		t.Errorf("session_content_visible is declared at cost %v, want 0.0001", cost)
	}
}

// TestARequestAsksTheSessionRuleOnANewDatabase asks both functions as the roles of a request, once these may no longer read
// two tables of the rule. A migration that writes a body anew also takes the owner's rights, unless it gives them again.
func TestARequestAsksTheSessionRuleOnANewDatabase(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses_public', 'PUB'), ('ses_private', 'PRIV');
		revoke all on session_projects, session_reached_projects from dispatch_app, dispatch_open;
	`); err != nil {
		t.Fatalf("place a session in each project, and close the tables: %v", err)
	}
	const (
		full    = `{"open":true,"private":true,"sees":["PUB"],"person":"erin@example.com"}`
		limited = `{"open":false,"private":true,"sees":["PUB"],"person":"erin@example.com"}`
	)
	ask := func(role, prepare, read, session, viewer string) (bool, error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, prepare+"set local role "+role); err != nil {
			t.Fatalf("become %s: %v", role, err)
		}
		var sees bool
		err = tx.QueryRow(ctx, read, session, viewer).Scan(&sees)
		return sees, err
	}
	for signature, read := range map[string]string{
		"public.session_clause_visible(text, jsonb, boolean)": `select public.session_clause_visible($1, $2::jsonb, true)`,
		"public.session_content_visible(text, jsonb)":         `select public.session_content_visible($1, $2::jsonb)`,
	} {
		for _, role := range []string{store.RequestRole, store.OpenRole} {
			for session, want := range map[string]bool{"ses_public": true, "ses_private": false} {
				if sees, err := ask(role, "", read, session, full); err != nil || sees != want {
					t.Errorf("%s asks %s about %s: %t, %v, want %t", role, signature, session, sees, err, want)
				}
			}
			if _, err := ask(role, "", read, "ses_public", limited); err != nil {
				t.Errorf("%s asks %s for a limited member: %v", role, signature, err)
			}
		}
		if _, err := ask(store.RequestRole, "alter function "+signature+" security invoker; ", read, "ses_public", limited); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: %s asks %s, which runs with its caller's rights: %v, want insufficient_privilege", store.RequestRole, signature, err)
		}
	}
}

func TestTheRuleFunctionsReadTheirTablesWhateverTheCallersSearchPath(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, function := range []string{"public.session_clause_visible(text, jsonb, boolean)", "public.session_content_visible(text, jsonb)"} {
		var stored bool
		if err := database.Pool.QueryRow(ctx, `select prosqlbody is not null from pg_proc where oid = $1::text::regprocedure`, function).Scan(&stored); err != nil {
			t.Fatalf("read %s: %v", function, err)
		}
		if !stored {
			t.Errorf("%s keeps its body as text, whose names bind under each caller's search_path, want a stored body (`begin atomic … end`)", function)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		create schema shadow;
		create table shadow.session_projects (session_id text, project_key text);
		create table shadow.session_owners (session_id text, login text);
		insert into shadow.session_projects values ('ses_shadowed', 'PRIV');
		insert into shadow.session_owners values ('ses_shadowed', '`+bob+`');
	`); err != nil {
		t.Fatalf("seed the shadow schema: %v", err)
	}
	viewer, err := Resolve(ctx, database.Pool, cookie(bob))
	if err != nil {
		t.Fatalf("bob: Resolve: %v", err)
	}
	if viewer.Open || !viewer.AnyPrivate {
		t.Fatalf("bob resolves as %+v, want a restricted member of a deployment that holds a private project", viewer)
	}
	connection, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open a connection of its own: %v", err)
	}
	defer connection.Close(ctx)
	for _, path := range []string{"public", "shadow, public"} {
		if _, err := connection.Exec(ctx, `set search_path = `+path); err != nil {
			t.Fatalf("set search_path = %s: %v", path, err)
		}
		for name, rule := range map[string]string{
			"SessionClause":        SessionClause("$2", "$1"),
			"SessionContentClause": SessionContentClause("$2", "$1"),
		} {
			var passes bool
			if err := connection.QueryRow(ctx, `select `+rule, viewerArg(t, viewer), "ses_shadowed").Scan(&passes); err != nil {
				t.Fatalf("search_path %s: %s: %v", path, name, err)
			}
			if passes {
				t.Errorf("search_path %s: %s passes ses_shadowed for bob, want false: public holds no row placing or tying it", path, name)
			}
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

func TestAnExpiredListenerRecordListsNoProjectsForALimitedMembersContentRule(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_owners (session_id, login) values ('ses_stale', '`+bob+`');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_stale","projects":["PRIV"]}]', now() - interval '2 hours', now() - interval '1 hour');
	`); err != nil {
		t.Fatalf("seed ses_stale's tie and its expired listener record: %v", err)
	}
	watches := func(state string, caller model.Actor) bool {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, caller)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", state, err)
		}
		var passes bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionContentClause("$2", "$1"), viewerArg(t, viewer), "ses_stale").Scan(&passes); err != nil {
			t.Fatalf("%s: SessionContentClause ses_stale: %v", state, err)
		}
		return passes
	}
	ofPriv := personalToken(bob, "PRIV")
	if watches("the record expired, PRIV private", ofPriv) {
		t.Error("with the listener record past its expires_at, bob's token for PRIV may watch ses_stale, whose person sees OTHER too: an expired record must list nothing")
	}
	if _, err := database.Pool.Exec(ctx, `update route_roster set expires_at = now() + interval '1 hour'`); err != nil {
		t.Fatalf("make the record fresh: %v", err)
	}
	if !watches("the record fresh, PRIV private", ofPriv) {
		t.Error("with the listener record fresh, listing PRIV alone, bob's token for PRIV may not watch ses_stale, want it to: the fresh list is trusted")
	}
	if _, err := database.Pool.Exec(ctx, `
		update route_roster set expires_at = now() - interval '1 hour';
		update projects set visibility = 'public';
	`); err != nil {
		t.Fatalf("expire the record and make every project public: %v", err)
	}
	if !watches("the record expired, no private project", cookie(alice)) {
		t.Error("with no private project alice may not watch ses_stale, want her to (R9)")
	}
}

func TestAnExpiredListenerRecordStillRecordsTheProjectsItReached(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_owners (session_id, login) values ('ses_late', '`+alice+`');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_late","projects":["PRIV"]}]', now() - interval '2 hours', now() - interval '1 hour');
	`); err != nil {
		t.Fatalf("write ses_late's expired listener record: %v", err)
	}
	var reached int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_reached_projects where session_id = 'ses_late' and project_key = 'PRIV'`).Scan(&reached); err != nil {
		t.Fatalf("read ses_late's reached pairs: %v", err)
	}
	if reached != 1 {
		t.Errorf("an expired listener record listing PRIV for ses_late recorded (ses_late, PRIV) %d times, want once", reached)
	}
	if _, err := database.Pool.Exec(ctx, `
		update route_roster set sessions = '[{"session_id":"ses_late","projects":["PUB"]}]', sent_at = now(), expires_at = now() + interval '1 hour'
	`); err != nil {
		t.Fatalf("write a fresh record listing PUB alone: %v", err)
	}
	viewer, err := Resolve(ctx, database.Pool, cookie(alice))
	if err != nil {
		t.Fatalf("alice: Resolve: %v", err)
	}
	var passes bool
	if err := database.Pool.QueryRow(ctx, `select `+SessionContentClause("$2", "$1"), viewerArg(t, viewer), "ses_late").Scan(&passes); err != nil {
		t.Fatalf("SessionContentClause ses_late: %v", err)
	}
	if passes {
		t.Error("alice may watch ses_late, whose expired record listed PRIV, once a fresh record lists PUB alone: the reached pair was not recorded")
	}
}

func TestTheContentRuleAsksItsFunctionOncePerSessionAndNeverUnderR9(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	read := `select count(*) from generate_series(1, 50) as n where ` + SessionContentClause("'ses_' || n", "$1")
	conversations := `select count(*) from generate_series(1, 50) as n where ` + PartyClause("array['session:ses_' || n]", "$1")
	resolve := func(person string) model.Viewer {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, cookie(person))
		if err != nil {
			t.Fatalf("%s: Resolve: %v", person, err)
		}
		return viewer
	}
	for person, asked := range map[string]int{alice: 3, bob: 1} {
		viewer := resolve(person)
		if !viewer.AnyPrivate {
			t.Fatalf("%s resolves as %+v, want a deployment that holds a private project", person, viewer)
		}
		for _, mode := range planModes {
			for what, statement := range map[string]string{"sessions": read, "conversations of one agent each": conversations} {
				if calls := functionCalls(t, database, mode, statement, viewerArg(t, viewer)); len(calls) != 50*asked {
					t.Errorf("under %s, %s's read over fifty %s made %d calls, want %d for each: session_content_visible, which for a full member asks session_clause_visible, which asks dispatch_session_recorded", mode, person, what, len(calls), asked)
				}
			}
		}
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	viewer := resolve(alice)
	if viewer.AnyPrivate || !viewer.Open {
		t.Fatalf("alice resolves as %+v with every project public, want an open viewer of no private project", viewer)
	}
	for _, mode := range planModes {
		if calls := functionCalls(t, database, mode, read, viewerArg(t, viewer)); len(calls) != 0 {
			t.Errorf("under %s, with no private project, alice's read over fifty sessions made %d calls of session_content_visible, want none (R9)", mode, len(calls))
		}
	}
	var passed int
	if err := database.Pool.QueryRow(ctx, read, viewerArg(t, viewer)).Scan(&passed); err != nil {
		t.Fatalf("count the sessions alice reads: %v", err)
	}
	if passed != 50 {
		t.Errorf("with no private project alice reads the content of %d of fifty sessions nobody tied or listed, want every one (R9)", passed)
	}
}
