package access

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func sessionContentFunctionBody() string {
	ownOnly := fmt.Sprintf(`exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = %[1]s
				offset 0)
			and exists (
				select 1 from public.agent_sessions held
				where held.id = $1 and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) = %[1]s
					and not exists (
						select 1 from unnest(held.target_project_keys || held.project_key) named(key)
						where not (($2->'sees') ? named.key) and exists (select 1 from public.projects known where known.key = named.key offset 0)
						offset 0)
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from %[1]s
				offset 0)`, ViewerPerson("$2"))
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
			and %[2]s
			and %[3]s, false) end`,
		ViewerFlag("$2", "open"), ownOnly, coversItsPerson)
}

func TestTheContentFunctionIsTheBodyGoRenders(t *testing.T) {
	holdsTheRenderedBody(t, "session_content_visible", "session_id", sessionContentFunctionBody())
}

func TestThePersonVisibleFunctionStoresTheRuleOfAProject(t *testing.T) {
	holdsTheRenderedBody(t, "dispatch_person_visible", "person", `select exists (
		select from unnest(case when public.dispatch_request_role() then public.dispatch_viewer_projects()
			else array(select jsonb_array_elements_text($2->'sees')) end) sees (key)
		join public.projects seen on seen.key = sees.key
		where `+accessrule.PersonSeesProjectSQLIn("public.", "$1", "(select kind.member_kind from public.people kind where kind.email = $1)", "seen")+`
		offset 0)`)
}

// holdsTheRenderedBody compares what the database stores for the function public.name(argument text, viewer jsonb) with the
// body that Go renders. PostgreSQL stores a standard body as it has read it, so the rendered one is stored too, and read back.
func holdsTheRenderedBody(t *testing.T, name, argument, body string) {
	t.Helper()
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
		from pg_proc where oid = ('public.' || $1 || '(text, jsonb)')::regprocedure`, name).Scan(&held, &settings, &cost); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if _, err := tx.Exec(ctx, `
		create function pg_temp.`+name+`(`+argument+` text, viewer jsonb) returns boolean
		language sql stable cost 0.0001
		begin atomic `+body+`; end`); err != nil {
		t.Fatalf("create pg_temp.%s from the rendered body: %v", name, err)
	}
	var rendered string
	if err := tx.QueryRow(ctx, `
		select pg_get_function_sqlbody(('pg_temp.' || $1 || '(text, jsonb)')::regprocedure)`, name).Scan(&rendered); err != nil {
		t.Fatalf("render pg_temp.%s: %v", name, err)
	}
	if held != rendered {
		at := 0
		for at < len(held) && at < len(rendered) && held[at] == rendered[at] {
			at++
		}
		t.Errorf("%s's stored body differs from the one that Go renders, from byte %d: held %q, rendered %q; a migration must replace the function\nheld:     %s\nrendered: %s",
			name, at, held[at:min(at+120, len(held))], rendered[at:min(at+120, len(rendered))], held, rendered)
	}
	if want := []string{"search_path=pg_catalog, public, pg_temp"}; !slices.Equal(settings, want) {
		t.Errorf("%s runs with the settings %q, want %q alone, since it runs as its owner", name, settings, want)
	}
	if cost != float32(0.0001) {
		t.Errorf("%s is declared at cost %v, want 0.0001", name, cost)
	}
}

// TestARequestAsksTheSessionRuleOnANewDatabase asks both functions as the roles of a request, which may not read two tables
// of the rule. A migration that writes a body anew also takes the owner's rights, unless it gives them again.
func TestARequestAsksTheSessionRuleOnANewDatabase(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses_public', 'PUB'), ('ses_private', 'PRIV');
	`); err != nil {
		t.Fatalf("place a session in each project: %v", err)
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

func TestALimitedMembersTokenReadsNoSessionWhosePersonSeesMore(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into agent_sessions (id, person) values ('ses_tied', '`+bob+`');
		insert into session_owners (session_id, login) values ('ses_tied', '`+bob+`');
	`); err != nil {
		t.Fatalf("tie ses_tied to bob: %v", err)
	}
	reads := func(state string, caller model.Actor) bool {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, caller)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", state, err)
		}
		var passes bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionContentClause("$2", "$1"), viewerArg(t, viewer), "ses_tied").Scan(&passes); err != nil {
			t.Fatalf("%s: SessionContentClause ses_tied: %v", state, err)
		}
		return passes
	}
	if !reads("PRIV private", cookie(bob)) {
		t.Error("bob may not read ses_tied, which is tied to him alone and reached no project, want him to")
	}
	if reads("PRIV private", personalToken(bob, "PRIV")) {
		t.Error("bob's token for PRIV may read ses_tied, whose person sees OTHER too, want it not to: a wider credential of his can have served the session")
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	if !reads("no private project", cookie(alice)) {
		t.Error("with no private project alice may not read ses_tied, want her to (R9)")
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
