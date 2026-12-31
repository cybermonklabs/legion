package access

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestRosterSessionsMatchTheScalarVisibilityRule(t *testing.T) {
	ctx := t.Context()
	database := seedAccess(t)
	longest, tooLong := strings.Repeat("s", store.MaxSessionIDBytes), strings.Repeat("s", store.MaxSessionIDBytes+1)
	if _, err := database.Pool.Exec(ctx, `
		delete from session_projects_filled;
		insert into projects (key, name, default_assignee) values ('OUTPUB', 'Unseen public project', 'alice');
		insert into session_projects (session_id, project_key) values
			('self', 'PRIV'), ('public', 'PUB'), ('private', 'PRIV'),
			('mixed-private', 'PUB'), ('mixed-private', 'PRIV'),
			('mixed-public', 'PUB'), ('mixed-public', 'OUTPUB'),
			('written-used-private', 'PUB'), ('written-reached-private', 'PUB'), ('written-listed-unseen', 'PUB'),
			('gone', 'GONE'), ('mixed-gone', 'PUB'), ('mixed-gone', 'GONE'),
			(repeat('s', 1024), 'PUB'), (repeat('s', 1025), 'PUB');
		insert into session_owners (session_id, login) values
			('tied', 'carol@example.com'), ('tied', 'alice@example.com'), ('tied-reached-private', 'alice@example.com'),
			('tied-listed-unseen', 'alice@example.com'), ('tied-used-private', 'alice@example.com');
		insert into session_reached_projects (session_id, project_key) values
			('written-reached-private', 'PRIV'), ('tied-reached-private', 'PRIV');
		insert into agent_sessions (id, project_key, target_project_keys) values
			('used-public', 'PUB', '{PUB}'), ('used-nowhere', null, '{}'), ('placed-private', 'PRIV', '{}'),
			('used-private', 'PUB', '{PUB,PRIV}'), ('written-used-private', 'PUB', '{PRIV}'), ('tied-used-private', null, '{PRIV}');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[
			{"session_id":"listed-public","projects":["PUB"]},
			{"session_id":"listed-mixed","projects":["PUB","PRIV"]},
			{"session_id":"listed-empty","projects":[]},
			{"session_id":"listed-unknown"},
			{"session_id":"written-listed-unseen","projects":["OUTPUB"]},
			{"session_id":"tied-listed-unseen","projects":["PUB","OUTPUB"]},
			{"session_id":"private","projects":["PUB"]}
		]', now(), now() + interval '1 hour');
	`); err != nil {
		t.Fatal(err)
	}
	ids := []string{"self", "public", "public", "private", "mixed-private", "mixed-public",
		"listed-public", "listed-mixed", "listed-empty", "listed-unknown", "not-listed",
		"written-used-private", "written-reached-private", "written-listed-unseen", longest, tooLong,
		"tied", "tied-reached-private", "tied-listed-unseen", "tied-used-private",
		"used-public", "used-nowhere", "placed-private", "used-private", "gone", "mixed-gone"}
	long := slices.Clone(ids)
	for number := range rosterLookups {
		long = append(long, fmt.Sprintf("unrecorded-%d", number))
	}
	scalar := `select id from unnest($1::text[]) as roster(id) where ` + SessionClause("id", "$2")
	content := `select id from unnest($1::text[]) as roster(id) where ` + SessionContentClause("id", "$2")
	rowsOf := func(t *testing.T, statement string, ids []string, viewer model.Viewer) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, statement, ids, VisibilityArgument(viewer))
		if err != nil {
			t.Fatal(err)
		}
		visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(visible)
		return visible
	}

	type mutant struct{ name, from, to string }
	arm := func(name, table, gate, from, to string) mutant {
		start := strings.Index(RosterSessionsSQL, "from public."+table+"\n\t\t\t\twhere ("+gate)
		if start < 0 {
			t.Fatalf("%s: no arm of %s under %q", name, table, gate)
		}
		line := RosterSessionsSQL[strings.LastIndex(RosterSessionsSQL[:start], "\n")+1:]
		end := strings.Index(line, "\n")
		end += 1 + strings.IndexAny(line[end+1:], "\n")
		whole := line[:end]
		if !strings.Contains(whole, from) {
			t.Fatalf("%s: the arm %q does not hold %q", name, whole, from)
		}
		return mutant{name, whole, strings.Replace(whole, from, to, 1)}
	}
	mutants := []mutant{
		arm("long pairs left out", "session_projects", "select check_projects and long_roster", "select check", "select false and check"),
		arm("short pairs left out", "session_projects", "select check_projects and not long_roster", "select check", "select false and check"),
		arm("long agents left out", "agent_sessions", "select open_viewer and check_projects and long_roster", "select open", "select false and open"),
		arm("short agents left out", "agent_sessions", "select open_viewer and check_projects and not long_roster", "select open", "select false and open"),
		arm("long reached left out", "session_reached_projects", "select open_viewer and check_projects and long_roster", "select open", "select false and open"),
		arm("short reached left out", "session_reached_projects", "select open_viewer and check_projects and not long_roster", "select open", "select false and open"),
		arm("long agents for a limited member", "agent_sessions", "select open_viewer and check_projects and long_roster", "open_viewer and ", ""),
		arm("short agents for a limited member", "agent_sessions", "select open_viewer and check_projects and not long_roster", "open_viewer and ", ""),
		arm("long reached for a limited member", "session_reached_projects", "select open_viewer and check_projects and long_roster", "open_viewer and ", ""),
		arm("short reached for a limited member", "session_reached_projects", "select open_viewer and check_projects and not long_roster", "open_viewer and ", ""),
		arm("long reached counts as a record", "session_reached_projects", "select open_viewer and check_projects and long_roster", "[], false", "[], true"),
		arm("short reached counts as a record", "session_reached_projects", "select open_viewer and check_projects and not long_roster", "[], false", "[], true"),
		{"no listener", "where viewer.has_private and viewer.check_projects and (not", "where false and (not"},
		{"listener without a private project", "where viewer.has_private and viewer.check_projects and (not", "where viewer.check_projects and (not"},
		{"no owners", "or exists (\n\t\t\t\t\tselect 1 from public.session_owners", "or false and exists (\n\t\t\t\t\tselect 1 from public.session_owners"},
		{"no fill mark", "exists (select 1 from session_projects_filled)", "true"},
		{"no length", "octet_length(listed.id) <= 1024", "true"},
		{"not the own session", "listed.id = viewer.session", "false"},
		{"hidden pairs pass a limited member", "not viewer.has_private or not known.hidden", "true"},
		{"hidden pairs stop without a private project", "not viewer.has_private or not known.hidden", "not known.hidden"},
		{"unseen passes", "not coalesce(known.unseen, false)", "true"},
		{"the listener's unseen passes", "and listener.id is null", ""},
		{"a listed session with no project passes", "listener.placed and listener.seen", "listener.seen"},
		{"a listed session with an unseen project passes", "listener.placed and listener.seen", "listener.placed"},
		{"a listed session with an unseen pair passes", "viewer.has_private and known.id is null", "viewer.has_private"},
		{"a listed session passes without a private project", "viewer.has_private and known.id is null", "known.id is null"},
		{"nothing for an open viewer without a private project", "(viewer.open_viewer and not viewer.has_private)", "false"},
		{"unseen public projects hide", "visibility = 'private' and key not in", "key not in"},
		{"the session's own project left out", "?& (used_keys || project_key)", "?& used_keys"},
		{"the credential's projects left out", "?& (used_keys || project_key)", "?& (null::text[] || project_key)"},
	}
	caught := map[string]int{}
	defer func() {
		for _, one := range mutants {
			t.Logf("MUTANT %-60s red for %d comparisons", one.name, caught[one.name])
			if caught[one.name] == 0 {
				t.Errorf("SURVIVES %s", one.name)
			}
		}
	}()
	mutate := func(viewer model.Viewer) {
		for _, one := range mutants {
			if strings.Count(RosterSessionsSQL, one.from) != 1 {
				t.Fatalf("%s: %q is there %d times", one.name, one.from, strings.Count(RosterSessionsSQL, one.from))
			}
			changed := strings.Replace(RosterSessionsSQL, one.from, one.to, 1)
			for _, asked := range [][]string{ids, long} {
				if !slices.Equal(rowsOf(t, changed, asked, viewer), rowsOf(t, RosterSessionsSQL, asked, viewer)) {
					caught[one.name]++
				}
			}
		}
	}
	for _, filled := range []bool{false, true} {
		if filled {
			if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
				t.Fatal(err)
			}
		}
		for _, open := range []bool{false, true} {
			for _, private := range []bool{false, true} {
				for _, sees := range [][]string{nil, {"PUB"}, {"PUB", "PRIV"}} {
					viewer := model.Viewer{Open: open, AnyPrivate: private, Session: "self", Sees: sees}
					t.Run(fmt.Sprintf("filled=%t/open=%t/private=%t/sees=%v", filled, open, private, sees), func(t *testing.T) {
						mutate(viewer)
						want := rowsOf(t, scalar, ids, viewer)
						if !slices.Contains(want, "self") {
							t.Fatal("scalar control did not return the viewer's own session")
						}
						if private && !filled && !slices.Equal(want, []string{"self"}) {
							t.Fatalf("unfilled control exposed %v, want only the viewer's session", want)
						}
						if got := rowsOf(t, RosterSessionsSQL, ids, viewer); !slices.Equal(got, want) {
							t.Errorf("batch returned %v, scalar returned %v", got, want)
						}
						ofLong := rowsOf(t, RosterSessionsSQL, long, viewer)
						padding := slices.DeleteFunc(slices.Clone(ofLong), func(id string) bool { return !strings.HasPrefix(id, "unrecorded-") })
						if unrecorded := slices.Contains(want, "not-listed"); unrecorded && len(padding) != rosterLookups || !unrecorded && len(padding) != 0 {
							t.Errorf("a long batch returned %d of %d sessions with no record, scalar returned one: %t", len(padding), rosterLookups, unrecorded)
						}
						if got := slices.DeleteFunc(ofLong, func(id string) bool { return strings.HasPrefix(id, "unrecorded-") }); !slices.Equal(got, want) {
							t.Errorf("a long batch returned %v, scalar returned %v", got, want)
						}
						if got := rowsOf(t, content, ids, viewer); open && !slices.Equal(got, want) {
							t.Errorf("the content rule returned %v, scalar returned %v", got, want)
						}
					})
				}
			}
		}
	}
	for _, full := range []struct{ sees, want []string }{
		{nil, []string{"self", "tied", "used-nowhere"}},
		{[]string{"PUB"}, []string{"public", "public", "self", longest, "tied", "used-nowhere", "used-public"}},
		{[]string{"PUB", "PRIV"}, []string{
			"mixed-private", "placed-private", "private", "public", "public", "self", longest, "tied", "tied-reached-private",
			"tied-used-private", "used-nowhere", "used-private", "used-public", "written-reached-private", "written-used-private",
		}},
	} {
		viewer := model.Viewer{Open: true, AnyPrivate: true, Session: "self", Sees: full.sees}
		if got := rowsOf(t, scalar, ids, viewer); !slices.Equal(got, full.want) {
			t.Errorf("a full member who sees %v is passed %v, want %v", full.sees, got, full.want)
		}
	}
	if got, want := rowsOf(t, RosterSessionsSQL, ids, *model.ServerViewer), rowsOf(t, scalar, ids, *model.ServerViewer); !slices.Equal(got, want) {
		t.Errorf("server batch returned %v, scalar returned %v", got, want)
	}
}

func TestAnOpenViewerReadsNoOtherSessionWhileTheFillIsUnfinished(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		delete from session_projects_filled;
		insert into session_projects (session_id, project_key) values ('ses_pub', 'PUB');
		insert into session_owners (session_id, login) values ('ses_unrecorded', '`+carol+`');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_unrecorded","projects":["PUB"]}]', now(), now() + interval '1 hour');
	`); err != nil {
		t.Fatalf("seed ses_pub's pair, and ses_unrecorded's tie and listener record: %v", err)
	}
	aliceSession := model.Actor{Kind: "session", ID: "ses_alice", Owner: new(alice), Credential: &model.Credential{Scopes: model.Scopes, Session: "ses_alice"}}
	resolve := func(name string, actor model.Actor) model.Viewer {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", name, err)
		}
		if !viewer.Open {
			t.Fatalf("%s resolves as %+v, want an open viewer", name, viewer)
		}
		return viewer
	}
	answers := func(viewer model.Viewer, sql string, arg any) bool {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(ctx, `select `+sql, viewerArg(t, viewer), arg).Scan(&got); err != nil {
			t.Fatalf("%.40s…: %v", sql, err)
		}
		return got
	}
	type probe struct {
		name string
		sql  string
		arg  any
	}
	others := []probe{
		{"SessionClause ses_pub", SessionClause("$2", "$1"), "ses_pub"},
		{"SessionClause ses_unrecorded", SessionClause("$2", "$1"), "ses_unrecorded"},
		{"PartyClause carol and ses_unrecorded", PartyClause("$2", "$1"), []string{"person:" + carol, "session:ses_unrecorded"}},
	}
	own := probe{"SessionClause ses_alice, her own", SessionClause("$2", "$1"), "ses_alice"}

	alicePerson, aliceAgent := resolve("alice", cookie(alice)), resolve("alice's session", aliceSession)
	if !alicePerson.AnyPrivate {
		t.Fatalf("alice resolves as %+v, want a deployment that holds a private project", alicePerson)
	}
	for _, p := range others {
		if answers(alicePerson, p.sql, p.arg) {
			t.Errorf("unfilled, with PRIV private: %s for alice = true, want false", p.name)
		}
	}
	if !answers(aliceAgent, own.sql, own.arg) {
		t.Errorf("unfilled, with PRIV private: %s = false, want true", own.name)
	}

	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("write the fill's marker: %v", err)
	}
	for _, p := range others {
		if !answers(alicePerson, p.sql, p.arg) {
			t.Errorf("filled: %s for alice = false, want true", p.name)
		}
	}
	if !answers(aliceAgent, own.sql, own.arg) {
		t.Errorf("filled: %s = false, want true", own.name)
	}

	if _, err := database.Pool.Exec(ctx, `
		delete from session_projects_filled;
		update projects set visibility = 'public';
	`); err != nil {
		t.Fatalf("empty the marker and make every project public: %v", err)
	}
	alicePerson = resolve("alice, with no private project", cookie(alice))
	if alicePerson.AnyPrivate {
		t.Fatalf("alice resolves as %+v with every project public, want no private project", alicePerson)
	}
	for _, p := range others {
		if !answers(alicePerson, p.sql, p.arg) {
			t.Errorf("unfilled, with no private project: %s for alice = false, want true (R9)", p.name)
		}
	}
}

func TestARestrictedViewerReadsNoOtherSessionWhileTheFillIsUnfinished(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		delete from session_projects_filled;
		insert into session_projects (session_id, project_key) values ('ses_refilled', 'PRIV');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_listed","projects":["PRIV"]}]', now(), now() + interval '1 hour');
	`); err != nil {
		t.Fatalf("seed ses_refilled's pair and ses_listed's listener record: %v", err)
	}
	bobSession := model.Actor{Kind: "session", ID: "ses_bob", Owner: new(bob), Credential: &model.Credential{Scopes: model.Scopes, Session: "ses_bob"}}
	resolve := func(name string, actor model.Actor) model.Viewer {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", name, err)
		}
		if viewer.Open {
			t.Fatalf("%s resolves as %+v, want a viewer that is not open", name, viewer)
		}
		return viewer
	}
	passes := func(viewer model.Viewer, session string) bool {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(ctx, `select `+SessionClause("$2", "$1"), viewerArg(t, viewer), session).Scan(&got); err != nil {
			t.Fatalf("SessionClause %s: %v", session, err)
		}
		return got
	}
	others := []string{"ses_refilled", "ses_listed"}
	restricted := func(state string) map[string]model.Viewer {
		t.Helper()
		return map[string]model.Viewer{
			"bob":                         resolve(state+": bob", cookie(bob)),
			"bob's token that lists PRIV": resolve(state+": bob's token that lists PRIV", personalToken(bob, "PRIV")),
		}
	}

	bobAgent := resolve("bob's session", bobSession)
	for name, viewer := range restricted("unfilled") {
		if !viewer.AnyPrivate {
			t.Fatalf("%s resolves as %+v, want a deployment that holds a private project", name, viewer)
		}
		for _, session := range others {
			if passes(viewer, session) {
				t.Errorf("unfilled, with PRIV private: SessionClause %s for %s = true, want false", session, name)
			}
		}
	}
	if !passes(bobAgent, "ses_bob") {
		t.Error("unfilled, with PRIV private: SessionClause ses_bob, his own, = false, want true")
	}

	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("write the fill's marker: %v", err)
	}
	for name, viewer := range restricted("filled") {
		for _, session := range others {
			if !passes(viewer, session) {
				t.Errorf("filled: SessionClause %s for %s = false, want true", session, name)
			}
		}
	}

	if _, err := database.Pool.Exec(ctx, `
		delete from session_projects_filled;
		update projects set visibility = 'public';
	`); err != nil {
		t.Fatalf("empty the marker and make every project public: %v", err)
	}
	for name, viewer := range restricted("with no private project") {
		if viewer.AnyPrivate {
			t.Fatalf("%s resolves as %+v with every project public, want no private project", name, viewer)
		}
		if !passes(viewer, "ses_refilled") {
			t.Errorf("unfilled, with no private project: SessionClause ses_refilled for %s = false, want true by its PRIV pair (R9)", name)
		}
		if passes(viewer, "ses_listed") {
			t.Errorf("unfilled, with no private project: SessionClause ses_listed for %s = true, want false: with no private project a viewer that is not open reads a session by its pairs alone (R9)", name)
		}
	}
}

func TestTheFillMarkerIsReadOncePerStatement(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, person := range []string{alice, bob} {
		viewer, err := Resolve(ctx, database.Pool, cookie(person))
		if err != nil {
			t.Fatalf("%s: Resolve: %v", person, err)
		}
		for _, state := range []struct{ name, sql string }{
			{"unfilled", `delete from session_projects_filled`},
			{"filled", `insert into session_projects_filled default values`},
		} {
			if _, err := database.Pool.Exec(ctx, state.sql); err != nil {
				t.Fatalf("%s: %v", state.name, err)
			}
			if scans, total := planLoops(t, database.Pool, "session_projects_filled",
				`select count(*) from generate_series(1, 50) as n where `+SessionClause("'ses_' || n", "$1"),
				viewerArg(t, viewer)); total != 1 {
				t.Errorf("%s, %s: the read over fifty sessions scans session_projects_filled in %d nodes, %d loops in all; want one loop", person, state.name, scans, total)
			}
		}
	}
}

func planLoops(t *testing.T, q store.Queryer, relation, sql string, args ...any) (scans, total int) {
	t.Helper()
	var raw []byte
	if err := q.QueryRow(context.Background(), `explain (analyze, costs off, timing off, format json) `+sql, args...).Scan(&raw); err != nil {
		t.Fatalf("explain the read: %v", err)
	}
	for _, scan := range explaintest.Scans(t, explaintest.OnePlan(t, raw)) {
		if scan.Relation == relation {
			scans++
			total += int(scan.Loops)
		}
	}
	if scans == 0 {
		var plan []map[string]any
		_ = json.Unmarshal(raw, &plan)
		encoded, _ := json.Marshal(plan)
		t.Fatalf("the plan reads %s nowhere, so this measures nothing:\n%s", relation, encoded)
	}
	return scans, total
}

func TestTheListenerRecordUsesItsPrimaryKey(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into route_roster (answered, sessions, sent_at, expires_at)
		select true, jsonb_agg(jsonb_build_object('session_id', 'ses_' || n, 'projects', jsonb_build_array(case when n % 2 = 0 then 'PUB' else 'PRIV' end))),
			now(), now() + interval '1 hour'
		from generate_series(1, 50) as n;
	`); err != nil {
		t.Fatalf("seed the listener's record of fifty sessions: %v", err)
	}
	var settings []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(proconfig, '{}') from pg_proc where proname = 'session_clause_visible'`).Scan(&settings); err != nil {
		t.Fatalf("read session_clause_visible's settings: %v", err)
	}
	if len(settings) > 0 {
		t.Errorf("session_clause_visible sets %v on each of its calls, want none: it names its tables by their schema", settings)
	}
	const projection = "route_roster_session_projects"
	read := `select count(*) from generate_series(1, 50) as n where ` + SessionClause("'ses_' || n", "$1")
	keys := explaintest.NewIndexKeys(database.Pool)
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
			calls := functionCalls(t, database, mode, read, viewerArg(t, viewer))
			if len(calls) != 50 {
				t.Errorf("under %s, %s's read over fifty sessions made %d calls of session_clause_visible, want one a session", mode, person, len(calls))
			}
			for index, call := range calls {
				subject := fmt.Sprintf("under %s, call %d of session_clause_visible for %s", mode, index+1, person)
				keys.RequireIndexKeyed(t, call, projection+"_pkey", subject, explaintest.CondRequired)
				for _, scan := range explaintest.Scans(t, call) {
					if scan.Relation == projection && scan.Loops > 1 {
						t.Errorf("%s reads %s %v times in one node, want once:\n%s", subject, projection, scan.Loops, call)
					}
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
			t.Errorf("under %s, with no private project, alice's read over fifty sessions made %d calls of session_clause_visible, want none (R9)", mode, len(calls))
		}
	}
}

var planModes = []string{"force_custom_plan", "force_generic_plan"}

func functionCalls(t *testing.T, database *store.Store, mode, sql string, args ...any) []json.RawMessage {
	t.Helper()
	ctx := context.Background()
	config := database.Pool.Config().ConnConfig.Copy()
	var logged []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { logged = append(logged, notice.Message) }
	connection, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a connection for the plans: %v", err)
	}
	defer connection.Close(ctx)
	for _, setting := range []string{
		`load 'auto_explain'`,
		`set auto_explain.log_min_duration = 0`,
		`set auto_explain.log_nested_statements = on`,
		`set auto_explain.log_analyze = on`,
		`set auto_explain.log_timing = off`,
		`set auto_explain.log_format = json`,
		`set auto_explain.log_level = notice`,
		`set client_min_messages = notice`,
		`set enable_seqscan = off`,
		`set plan_cache_mode = ` + mode,
	} {
		if _, err := connection.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	if _, err := connection.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("run the read: %v", err)
	}
	var calls []json.RawMessage
	ranItself := false
	for _, message := range logged {
		start := strings.Index(message, "{")
		if start < 0 {
			continue
		}
		var entry struct {
			Query string          `json:"Query Text"`
			Plan  json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal([]byte(message[start:]), &entry); err != nil {
			t.Fatalf("read the plan auto_explain sent: %v\n%s", err, message)
		}
		if entry.Query == sql {
			ranItself = true
			continue
		}
		calls = append(calls, entry.Plan)
	}
	if !ranItself {
		t.Fatalf("auto_explain sent no plan of the read itself, so the calls it names mean nothing: %q", logged)
	}
	return calls
}
