package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheContentFunctionIsTheBodyGoRenders: session_content_visible, the function a migrated
// database holds, is sessionContentFunctionBody as it renders now. The function's body is
// SQL-standard (`begin atomic … end`), which PostgreSQL stores parsed (prosqlbody) and keeps no
// text of, so the test compares PostgreSQL's rendering of that stored body
// (pg_get_function_sqlbody) with its rendering of a function made the same way from the Go text in
// pg_temp, in a transaction it rolls back. The scratch function has the same name and argument
// names, since the rendering qualifies an argument by its function's name, so the two renderings
// are equal exactly when the two bodies parse to the same tree, whatever their whitespace and
// comments. The rule is written once, in Go over store.PersonSeesProjectSQL, which it reads; a
// change of either that ships without a migration replacing the function fails here rather than
// leaving the database answering the old rule. The function sets nothing for its calls (no SET
// clause), as session_clause_visible does not, and is declared at the cost that keeps statements
// on their indexes.
//
// Control: a word of the rendered body changed (the open viewer's tie test dropped), and the test
// fails naming where the two renderings part and both renderings whole.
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
	var cost float32 // pg_proc.procost is a float4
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
	switch {
	case held == "":
		t.Errorf("session_content_visible keeps its body as text, want a stored body: a migration must create it with `begin atomic … end`")
	case held != rendered:
		at := 0
		for at < len(held) && at < len(rendered) && held[at] == rendered[at] {
			at++
		}
		t.Errorf("session_content_visible's stored body differs from the one sessionContentFunctionBody makes, from byte %d: held %q, rendered %q; a migration must replace the function\nheld:     %s\nrendered: %s",
			at, held[at:min(at+120, len(held))], rendered[at:min(at+120, len(rendered))], held, rendered)
	}
	if len(settings) > 0 {
		t.Errorf("session_content_visible sets %v on each of its calls, want none", settings)
	}
	if cost != float32(0.0001) {
		t.Errorf("session_content_visible is declared at cost %v, want 0.0001", cost)
	}
}

// TestTheRuleFunctionsReadTheirTablesWhateverTheCallersSearchPath: session_content_visible and
// session_clause_visible set no search_path, and their bodies are stored parsed (SQL-standard), so
// each name in them was bound once, when the migration created the function, under the runner's
// search_path, whose current schema the runner requires to be public; each body also names every
// table it reads by its schema. A caller's search_path does not reach either body, so a caller
// whose search_path puts another schema first, holding tables of the same names, is answered from
// public's rows all the same. That rests on both bodies being stored, so the test first requires
// each function to have one (prosqlbody) and names each whose body is text. Schema shadow holds a
// session_projects that places ses_shadowed in PRIV and a session_owners that ties it to bob
// alone; public holds neither row. bob, a restricted member PRIV names, reads ses_shadowed by
// neither rule under the default search_path, and by neither under `shadow, public`.
//
// Control: session_content_visible created again under `shadow, public`, its tables named without
// their schema, and bob reads ses_shadowed's content under either search_path.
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

// TestTheListenerTriggerWritesPublicsTablesWhateverTheWritersSearchPath: route_roster's trigger
// function (sync_route_roster_session_projects, migration 20261121150500) runs under the
// search_path of whoever writes the listener record and sets none, so it names each table it
// writes by its schema, as the rule functions name theirs. A writer whose search_path is
// `shadow, public`, where shadow holds a route_roster_session_projects and a
// session_reached_projects of its own, records ses_listed, listed with PRIV, in public's projection
// and public's reached pairs, the tables access.SessionClause and access.SessionContentClause read,
// and in neither of shadow's.
//
// Control: the trigger's tables named without their schema (the migration's first text), and the
// projection and the pair land in shadow's tables.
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

// TestAnExpiredListenerRecordListsNoProjectsForTheContentRule: the content rule trusts a session's
// listener list only while route_roster's row has not passed its expires_at, since a row past it
// is an answer nobody asked again, and a token traded again since may name a private project the
// list leaves out. ses_stale's record lists PUB alone; its writes tied it to carol, who sees PRIV,
// so its credential could read PRIV. With the row past its expires_at, alice, an open member who
// does not see PRIV, may not watch it (SessionContentClause): the record is no list, and the
// session is judged by its people. With the row fresh, its list lets her, as it did before. With no
// private project she watches it either way (R9).
//
// Control: session_content_visible reading the record whatever its expires_at (the function before
// this check), and alice watches ses_stale from the expired row.
func TestAnExpiredListenerRecordListsNoProjectsForTheContentRule(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_owners (session_id, login) values ('ses_stale', '`+carol+`');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_stale","projects":["PUB"]}]', now() - interval '2 hours', now() - interval '1 hour');
	`); err != nil {
		t.Fatalf("seed ses_stale's tie and its expired listener record: %v", err)
	}
	watches := func(state string) bool {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, cookie(alice))
		if err != nil {
			t.Fatalf("%s: alice: Resolve: %v", state, err)
		}
		var passes bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionContentClause("$2", "$1"), viewerArg(t, viewer), "ses_stale").Scan(&passes); err != nil {
			t.Fatalf("%s: SessionContentClause ses_stale: %v", state, err)
		}
		return passes
	}
	if watches("the record expired, PRIV private") {
		t.Error("with the listener record past its expires_at and PRIV private, alice may watch ses_stale, tied to carol, who sees PRIV: an expired record must list nothing")
	}
	if _, err := database.Pool.Exec(ctx, `update route_roster set expires_at = now() + interval '1 hour'`); err != nil {
		t.Fatalf("make the record fresh: %v", err)
	}
	if !watches("the record fresh, PRIV private") {
		t.Error("with the listener record fresh, listing PUB alone, alice may not watch ses_stale, want her to: the fresh list is trusted")
	}
	if _, err := database.Pool.Exec(ctx, `
		update route_roster set expires_at = now() - interval '1 hour';
		update projects set visibility = 'public';
	`); err != nil {
		t.Fatalf("expire the record and make every project public: %v", err)
	}
	if !watches("the record expired, no private project") {
		t.Error("with no private project alice may not watch ses_stale, want her to (R9)")
	}
}

// TestAnExpiredListenerRecordStillRecordsTheProjectsItReached: a listener record written already
// past its expires_at still records each private project it lists for a session as one that
// session reached (session_reached_projects). The pair is a project the listener said the
// session's credential names, so recording it invents nothing, and it only narrows what the content
// rule passes; expiry decides only that the list itself is not trusted to pass the session.
// ses_late's record lists PRIV and expired an hour before it was written: the pair (ses_late, PRIV)
// is recorded, and alice, who does not see PRIV, may not watch it once a fresh record lists PUB
// alone.
//
// Control: the trigger recording pairs only from a row that has not expired, and the pair is
// missing, so alice watches ses_late from the fresh record.
func TestAnExpiredListenerRecordStillRecordsTheProjectsItReached(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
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

// TestTheContentRuleAsksItsFunctionOncePerSessionAndNeverUnderR9: SessionContentClause asks
// session_content_visible about every row its own SQL does not answer. For a read over fifty
// sessions, by an open viewer and by one that is not open, of a deployment that holds a private
// project, it calls the function once a session (functionCalls, auto_explain's plans of nested
// statements). With no private project an open viewer's read calls it not at all and passes every
// session: SessionContentClause's own `open and not private` arm answers it (R9), as it answers
// every party of every conversation PartyClause reads. Each count holds under custom plans and
// under generic plans (planModes), and every failure names the mode.
//
// Control: that arm taken out of SessionContentClause's own SQL, and the read with no private
// project makes fifty calls under each mode, which the test names.
func TestTheContentRuleAsksItsFunctionOncePerSessionAndNeverUnderR9(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	read := `select count(*) from generate_series(1, 50) as n where ` + SessionContentClause("'ses_' || n", "$1")
	resolve := func(person string) model.Viewer {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, cookie(person))
		if err != nil {
			t.Fatalf("%s: Resolve: %v", person, err)
		}
		return viewer
	}
	for _, person := range []string{alice, bob} {
		viewer := resolve(person)
		if !viewer.AnyPrivate {
			t.Fatalf("%s resolves as %+v, want a deployment that holds a private project", person, viewer)
		}
		for _, mode := range planModes {
			if calls := functionCalls(t, database, mode, read, viewerArg(t, viewer)); len(calls) != 50 {
				t.Errorf("under %s, %s's read over fifty sessions made %d calls of session_content_visible, want one a session", mode, person, len(calls))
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
