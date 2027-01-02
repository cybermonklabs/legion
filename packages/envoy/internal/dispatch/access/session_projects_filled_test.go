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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
			('written-used-private', 'PUB'), ('written-reached-private', 'PUB'),
			('gone', 'GONE'), ('mixed-gone', 'PUB'), ('mixed-gone', 'GONE'),
			(repeat('s', 1024), 'PUB'), (repeat('s', 1025), 'PUB');
		insert into session_owners (session_id, login) values
			('tied', 'carol@example.com'), ('tied', 'alice@example.com'), ('tied-reached-private', 'alice@example.com'),
			('tied-used-private', 'alice@example.com');
		insert into session_reached_projects (session_id, project_key) values
			('written-reached-private', 'PRIV'), ('tied-reached-private', 'PRIV'), ('reached-public', 'PUB');
		insert into agent_sessions (id, project_key, target_project_keys, person) values
			('used-public', 'PUB', '{PUB}', 'alice@example.com'), ('used-nowhere', null, '{}', null), ('placed-private', 'PRIV', '{}', null),
			('used-private', 'PUB', '{PUB,PRIV}', 'alice@example.com'), ('written-used-private', 'PUB', '{PRIV}', 'carol@example.com'),
			('tied-used-private', null, '{PRIV}', null);
	`); err != nil {
		t.Fatal(err)
	}
	ids := []string{"self", "public", "public", "private", "mixed-private", "mixed-public",
		"no-record", "written-used-private", "written-reached-private", longest, tooLong,
		"tied", "tied-reached-private", "tied-used-private",
		"used-public", "used-nowhere", "placed-private", "used-private", "gone", "mixed-gone", "reached-public"}
	alone := ` select id from unnest($1::text[]) as roster(id) where `
	scalar, content := alone+SessionClause("id", "$2"), alone+SessionContentClause("id", "$2")
	askedOf := map[string]string{
		"every agent":      `select unnest($1::text[])`,
		"every other one":  `select id from unnest($1::text[]) with ordinality as named(id, n) where n % 2 = 0`,
		"none":             `select null::text`,
		"agents and nulls": `select unnest($1::text[] || null::text)`,
	}
	rowsOf := func(t *testing.T, statement string, viewer model.Viewer) []string {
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
	requests := storetest.Request(t, database)
	for _, filled := range []bool{false, true} {
		if filled {
			if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
				t.Fatal(err)
			}
		}
		for _, open := range []bool{false, true} {
			for _, private := range []bool{false, true} {
				for _, sees := range [][]string{nil, {"PUB"}, {"PUB", "PRIV"}} {
					viewer := model.Viewer{Person: alice, Open: open, AnyPrivate: private, Session: "self", Sees: sees}
					t.Run(fmt.Sprintf("filled=%t/open=%t/private=%t/sees=%v", filled, open, private, sees), func(t *testing.T) {
						want := rowsOf(t, scalar, viewer)
						if !slices.Contains(want, "self") {
							t.Fatal("scalar control did not return the viewer's own session")
						}
						if private && !filled && !slices.Equal(want, []string{"self"}) {
							t.Fatalf("unfilled control exposed %v, want only the viewer's session", want)
						}
						if got := rowsOf(t, RosterSessionsSQL, viewer); !slices.Equal(got, want) {
							t.Errorf("batch returned %v, scalar returned %v", got, want)
						}
						asRequest := store.WithViewer(ctx, store.Viewer{Person: viewer.Person, Session: viewer.Session, Open: open, Sees: sees})
						seen, err := SeenSessions(asRequest, requests.Pool, ids, viewer)
						if err != nil {
							t.Fatal(err)
						}
						if got := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !seen[id] }); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
							t.Errorf("a request under the row policies gets %v, scalar returned %v", got, want)
						}
						judged := rowsOf(t, alone+PartyClause("array['session:' || id]", "$2"), viewer)
						for asked, sessions := range askedOf {
							if got := rowsOf(t, `with `+AskedSessions(sessions, "$2")+alone+SessionClauseAmongAsked("id", "$2"), viewer); !slices.Equal(got, judged) {
								t.Errorf("a statement that asks about %s passes %v, and PartyClause passes %v", asked, got, judged)
							}
						}
						if got := rowsOf(t, content, viewer); open && !slices.Equal(got, want) {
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
		if got := rowsOf(t, scalar, viewer); !slices.Equal(got, full.want) {
			t.Errorf("a full member who sees %v is passed %v, want %v", full.sees, got, full.want)
		}
	}
	for _, limited := range []struct{ sees, want []string }{
		{nil, []string{"self", "used-public"}},
		{[]string{"PUB"}, []string{"self", "used-public"}},
		{[]string{"PUB", "PRIV"}, []string{"self", "tied-reached-private", "tied-used-private", "used-private", "used-public"}},
	} {
		viewer := model.Viewer{Person: alice, AnyPrivate: true, Session: "self", Sees: limited.sees}
		if got := rowsOf(t, scalar, viewer); !slices.Equal(got, limited.want) {
			t.Errorf("alice, limited to %v, is passed %v, want her own agents %v", limited.sees, got, limited.want)
		}
	}
	if got, want := rowsOf(t, RosterSessionsSQL, *model.ServerViewer), rowsOf(t, scalar, *model.ServerViewer); !slices.Equal(got, want) {
		t.Errorf("server batch returned %v, scalar returned %v", got, want)
	}
}

func TestARosterIsReadThroughTheIndexOfEachTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("write the fill's marker: %v", err)
	}
	viewer := viewerArg(t, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}})
	keys := explaintest.NewIndexKeys(database.Pool)
	const seqScanOff = "set local enable_seqscan = off"
	plans := map[string]json.RawMessage{}
	for name, statement := range map[string]string{
		"roster_sessions": RosterSessionsSQL,
		"asked_sessions":  `with ` + AskedSessions(`select named.id from unnest($1::text[]) named(id)`, "$2") + ` select id from visible_session`,
	} {
		plans["a fresh plan of "+name] = explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, []string{seqScanOff}, []string{"no-record-one", "no-record-two"}, viewer)
		plans["a reused plan of "+name] = explaintest.AnalyzedGenericPlan(t, ctx, database.Pool, name, statement,
			[]string{"text[]", "jsonb"}, []string{"'{no-record-one,no-record-two}'", "'" + string(viewer) + "'"}, seqScanOff)
	}
	for name, plan := range plans {
		for _, index := range []string{"session_projects_session_bytes", "agent_sessions_id_bytes", "session_reached_projects_session_bytes", "session_owners_pair"} {
			keys.RequireIndexKeyed(t, plan, index, "under "+name+", the roster's visibility", explaintest.CondRequired)
		}
	}
}

func TestAnOpenViewerReadsNoOtherSessionWhileTheFillIsUnfinished(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		delete from session_projects_filled;
		insert into session_projects (session_id, project_key) values ('ses_pub', 'PUB');
		insert into session_owners (session_id, login) values ('ses_unrecorded', '`+carol+`');
	`); err != nil {
		t.Fatalf("seed ses_pub's pair and ses_unrecorded's tie: %v", err)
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
		insert into session_owners (session_id, login) values ('ses_refilled', 'bob@other.example');
		insert into session_reached_projects (session_id, project_key) values ('ses_reached', 'PRIV');
	`); err != nil {
		t.Fatalf("seed ses_refilled, an agent of bob, and the project that ses_reached reached: %v", err)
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
		for _, session := range []string{"ses_refilled", "ses_reached"} {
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
		if !passes(viewer, "ses_refilled") {
			t.Errorf("filled: SessionClause ses_refilled for %s = false, want true", name)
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
			t.Errorf("unfilled, with no private project: SessionClause ses_refilled for %s = false, want true: it is his own", name)
		}
		if passes(viewer, "ses_reached") {
			t.Errorf("unfilled, with no private project: SessionClause ses_reached for %s = true, want false: nothing says that it is his own", name)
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

func TestTheSessionRuleAsksItsFunctionOncePerSessionAndNeverUnderR9(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	var settings []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(proconfig, '{}') from pg_proc where proname = 'session_clause_visible'`).Scan(&settings); err != nil {
		t.Fatalf("read session_clause_visible's settings: %v", err)
	}
	if want := []string{"search_path=pg_catalog, public, pg_temp"}; !slices.Equal(settings, want) {
		t.Errorf("session_clause_visible runs with the settings %q, want %q alone, since it runs as its owner", settings, want)
	}

	read := `select count(*) from generate_series(1, 50) as n where ` + SessionClause("'ses_' || n", "$1")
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
			calls := slices.DeleteFunc(functionCalls(t, database, mode, read, viewerArg(t, viewer)), func(call json.RawMessage) bool {
				return !slices.ContainsFunc(explaintest.Scans(t, call), func(scan explaintest.Scan) bool { return scan.Relation == "session_reached_projects" })
			})
			if len(calls) != 50 {
				t.Errorf("under %s, %s's read over fifty sessions made %d calls of session_clause_visible, want one a session", mode, person, len(calls))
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
