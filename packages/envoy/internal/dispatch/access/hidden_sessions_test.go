package access

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// hiddenSessionsControls are HiddenSessionsStatement with one clause broken each: the old text,
// which the statement must hold, and what it reads instead. Each must part from SessionClause for
// some session and viewer of the seed, or the comparison could not see that clause break.
var hiddenSessionsControls = []struct{ name, old, broken string }{
	{"the unfinished fill passes sessions", `when ` + ViewerFlag("$2", "private") + ` and not exists (select from public.session_projects_filled) then false`,
		`when false then false`},
	{"an open viewer reads a session's unseen public pair", `then not ` + hiddenSessionPairs.unseen, `then not ` + hiddenSessionPairs.unseenPrivate},
	{"a viewer that is not open reads a session's unseen private pair", `or not ` + hiddenSessionPairs.unseenPrivate, `or true`},
	{"a viewer that is not open reads an empty listener list", `<> '[]'::jsonb and `, `is not null and `},
	{"a session of no pair passes an open viewer", `and (` + hiddenSessionPairs.any + ` or coalesce`, `and (true or coalesce`},
	{"a pair of a project the viewer sees is read as one of a project it does not", `when ` + hiddenSessionPairs.seen + ` then`, `when not ` + hiddenSessionPairs.seen + ` then`},
}

// hiddenSessionsOfOpenViewerControls are hiddenSessionsOfOpenViewer's controls, as
// hiddenSessionsControls are HiddenSessionsStatement's.
var hiddenSessionsOfOpenViewerControls = []struct{ name, old, broken string }{
	{"the unfinished fill passes sessions", `not exists (select from public.session_projects_filled)`, `false`},
	{"a pair of a project the viewer does not see passes", `bool_or(not (($2::jsonb->'sees') ? acted.project_key))`, `bool_or(false)`},
	{"a session of no pair is read as one whose pairs the viewer sees", `coalesce(pairs.unseen, not coalesce`, `coalesce(pairs.unseen, false and not coalesce`},
	{"the listener record is not read", `not coalesce((` + hiddenSessionListener + `) <@ ($2::jsonb->'sees'), false)`, `true`},
	{"the viewer's own session is judged as another's", `named.id is distinct from $2::jsonb->>'session' and `, ``},
}

// TestHiddenSessionsAreWhatSessionClauseFails: HiddenSessionsStatement, and the statement
// HiddenSessions chooses for each viewer (none where it chooses none), answer exactly the sessions
// SessionClause fails, for every session of the seed and every viewer of a matrix of viewer shapes
// (the server's; open and not; a private project or none; each set of the seed's projects seen;
// the viewer's own session none, a placed one, a listed one and one nothing holds), with the fill
// finished and unfinished and with and without a listener record, under custom and generic plans.
// The sessions are each kind of placement: a pair in a public project, in a private one, in both,
// in two private ones, a pair held twice (session_projects has no unique key), a pair beside a
// listener record, a listener record listing a private project, a public one, both, none ([]) and
// no projects key, and sessions nothing holds.
//
// Controls: each of hiddenSessionsControls and hiddenSessionsOfOpenViewerControls, one clause
// broken, parts from SessionClause somewhere, which the test requires.
func TestHiddenSessionsAreWhatSessionClauseFails(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects (session_id, project_key) values ('ses_priv', 'PRIV'), ('ses_pub', 'PUB'), ('ses_both', 'PUB'),
			('ses_both', 'PRIV'), ('ses_priv_other', 'PRIV'), ('ses_priv_other', 'OTHER'), ('ses_twice', 'PUB'), ('ses_twice', 'PUB'),
			('ses_other', 'OTHER');
		insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
			'[{"session_id":"ses_new_priv","projects":["PRIV"]},{"session_id":"ses_new_pub","projects":["PUB"]},{"session_id":"ses_new_mixed","projects":["PRIV","PUB"]},{"session_id":"ses_new_empty","projects":[]},{"session_id":"ses_new_none"},{"session_id":"ses_priv","projects":["PUB"]}]',
			now(), now() + interval '1 hour');
	`); err != nil {
		t.Fatalf("seed sessions: %v", err)
	}
	sessions := []string{"ses_priv", "ses_pub", "ses_both", "ses_priv_other", "ses_twice", "ses_other", "ses_new_priv", "ses_new_pub",
		"ses_new_mixed", "ses_new_empty", "ses_new_none", "ses_unknown"}
	projectSets := [][]string{{}, {"PUB"}, {"PRIV"}, {"OTHER"}, {"PUB", "PRIV"}, {"PUB", "OTHER"}, {"PRIV", "OTHER"}, {"PUB", "PRIV", "OTHER"}}
	viewers := []model.Viewer{{All: true, Open: true, AnyPrivate: true}, {All: true, Open: true}}
	for _, open := range []bool{true, false} {
		for _, private := range []bool{true, false} {
			for _, sees := range projectSets {
				for _, own := range []string{"", "ses_priv", "ses_new_empty", "ses_unknown"} {
					viewers = append(viewers, model.Viewer{Person: alice, Session: own, Open: open, Restricted: !open, Sees: sees, AnyPrivate: private})
				}
			}
		}
	}
	for _, caller := range seededCallers() {
		viewers = append(viewers, caller.want)
	}
	breakEach := func(statement string, controls []struct{ name, old, broken string }) []string {
		broken := make([]string, len(controls))
		for index, control := range controls {
			if strings.Count(statement, control.old) != 1 {
				t.Fatalf("control %q: the statement holds %q %d times, want once", control.name, control.old, strings.Count(statement, control.old))
			}
			broken[index] = strings.Replace(statement, control.old, control.broken, 1)
		}
		return broken
	}
	controls := breakEach(HiddenSessionsStatement, hiddenSessionsControls)
	openControls := breakEach(hiddenSessionsOfOpenViewer, hiddenSessionsOfOpenViewerControls)
	rule := `select named.id from unnest($1::text[]) as named (id) where not ` + SessionClause("named.id", "$2")

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	hiddenBy := func(statement string, argument []byte) map[string]bool {
		t.Helper()
		rows, err := conn.Query(ctx, statement, sessions, argument)
		if err != nil {
			t.Fatalf("read the hidden sessions for %s: %v", argument, err)
		}
		defer rows.Close()
		hidden := map[string]bool{}
		for rows.Next() {
			var session string
			if err := rows.Scan(&session); err != nil {
				t.Fatalf("scan a hidden session: %v", err)
			}
			hidden[session] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the hidden sessions for %s: %v", argument, err)
		}
		return hidden
	}

	states := []struct {
		name     string
		setup    string
		listener bool
	}{
		{"filled, listed", `insert into session_projects_filled default values`, true},
		{"unfilled, listed", `delete from session_projects_filled`, true},
		{"filled, no listener record", `insert into session_projects_filled default values; delete from route_roster`, false},
		{"unfilled, no listener record", `delete from session_projects_filled`, false},
	}
	compared, hiddenVerdicts, parted := 0, 0, 0
	caught, openCaught := make([]bool, len(controls)), make([]bool, len(openControls))
	for _, state := range states {
		if _, err := conn.Exec(ctx, state.setup); err != nil {
			t.Fatalf("%s: %v", state.name, err)
		}
		for _, mode := range planModes {
			if _, err := conn.Exec(ctx, `set plan_cache_mode = `+mode); err != nil {
				t.Fatalf("set plan_cache_mode %s: %v", mode, err)
			}
			for _, viewer := range viewers {
				argument := VisibilityArgument(viewer)
				want := hiddenBy(rule, argument)
				got := hiddenBy(HiddenSessionsStatement, argument)
				chosen, reads := HiddenSessions(viewer)
				gotChosen := map[string]bool{}
				if reads {
					gotChosen = hiddenBy(chosen, argument)
				}
				compared += 2 * len(sessions)
				hiddenVerdicts += 2 * len(want)
				for _, answer := range []struct {
					name string
					got  map[string]bool
				}{{"HiddenSessionsStatement", got}, {"HiddenSessions' statement", gotChosen}} {
					if !maps.Equal(answer.got, want) {
						parted++
						if parted <= 20 {
							t.Errorf("%s, %s, viewer %s: %s hides %v, SessionClause fails %v",
								state.name, mode, argument, answer.name, slices.Sorted(maps.Keys(answer.got)), slices.Sorted(maps.Keys(want)))
						}
					}
				}
				for index, control := range controls {
					if !caught[index] && !maps.Equal(hiddenBy(control, argument), want) {
						caught[index] = true
					}
				}
				if chosen != hiddenSessionsOfOpenViewer {
					continue
				}
				for index, control := range openControls {
					if !openCaught[index] && !maps.Equal(hiddenBy(control, argument), want) {
						openCaught[index] = true
					}
				}
			}
		}
	}
	if _, err := conn.Exec(ctx, `reset plan_cache_mode`); err != nil {
		t.Fatalf("reset plan_cache_mode: %v", err)
	}
	t.Logf("compared %d (session, viewer, state, plan mode, statement) verdicts, %d of them hidden; %d (viewer, state, mode, statement) answers parted",
		compared, hiddenVerdicts, parted)
	if hiddenVerdicts == 0 || hiddenVerdicts == compared {
		t.Fatalf("SessionClause hid %d of %d verdicts: a comparison of all one answer tells nothing", hiddenVerdicts/2, compared/2)
	}
	for index, control := range hiddenSessionsControls {
		if !caught[index] {
			t.Errorf("control %q answered as SessionClause for every session and viewer: the comparison cannot see that clause break", control.name)
		}
	}
	for index, control := range hiddenSessionsOfOpenViewerControls {
		if !openCaught[index] {
			t.Errorf("open viewer's control %q answered as SessionClause for every session and open viewer: the comparison cannot see that clause break", control.name)
		}
	}
	if want := 2 * len(states) * len(planModes) * len(viewers) * len(sessions); compared != want {
		t.Fatalf("compared %d verdicts, want %d", compared, want)
	}
}

// TestHiddenSessionsOfAnOpenViewerReadTheCIndexAlone: the statement HiddenSessions chooses for an
// open viewer of a deployment that holds a private project reads the named sessions' pairs through
// session_projects_session_c (migration 20261216121238), keyed on its session
// (explaintest.IndexKeys.RequireIndexKeyed), and reads session_projects through no other index and
// under no other condition, under a plan made for its values and under the generic plan, at the
// planner's own settings: over a page's 600 sessions, sorted in byte order as the caller sends them,
// among 10,000 placed sessions of two pairs each, the table vacuumed and analyzed.
// TestHiddenSessionsAreWhatSessionClauseFails holds what it answers; this holds how it reads.
//
// Control (explaintest.RequireControlFails): the same statement with the range's `collate "C"`
// taken out compares the ids under the database's collation, which session_projects_session_c
// cannot serve, and its generic plan must fail the check.
func TestHiddenSessionsOfAnOpenViewerReadTheCIndexAlone(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, statement := range []string{
		`insert into session_projects (session_id, project_key)
			select 'ses_page_' || lpad(n::text, 5, '0'), project from generate_series(1, 10000) n, unnest(array['PUB', 'PRIV']) project`,
		`insert into session_projects_filled default values`,
		`vacuum (analyze) session_projects`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the pairs (%s): %v", statement, err)
		}
	}
	viewer := model.Viewer{Person: alice, Open: true, Sees: []string{"PUB"}, AnyPrivate: true}
	statement, reads := HiddenSessions(viewer)
	if !reads || statement != hiddenSessionsOfOpenViewer {
		t.Fatalf("HiddenSessions chose another statement (reads %t) for an open viewer of a deployment that holds a private project", reads)
	}
	names := make([]string, 600)
	for index := range names {
		names[index] = fmt.Sprintf("ses_page_%05d", 1+index*16)
	}
	if !slices.IsSorted(names) {
		t.Fatal("the page's sessions are not in byte order, as the caller sends them")
	}
	argument := VisibilityArgument(viewer)
	literal := func(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }
	literals := []string{literal("{"+strings.Join(names, ",")+"}") + "::text[]", literal(string(argument)) + "::jsonb"}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer conn.Release()
	generic := func(statement string) json.RawMessage {
		return explaintest.GenericPlan(t, ctx, conn, "open_viewer_sessions", statement, []string{"text[]", "jsonb"}, literals)
	}
	var others []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(indexrelid::regclass::text), '{}') from pg_index
		where indrelid = 'session_projects'::regclass and indexrelid <> 'session_projects_session_c'::regclass`).Scan(&others); err != nil {
		t.Fatalf("read session_projects' other indexes: %v", err)
	}
	if len(others) == 0 {
		t.Fatal("session_projects holds no index but session_projects_session_c, so no read of another could be seen")
	}
	keys := explaintest.NewIndexKeys(database.Pool)
	readsTheCIndexAlone := func(t testing.TB, subject string, plan json.RawMessage) {
		t.Helper()
		keys.RequireIndexKeyed(t, plan, "session_projects_session_c", subject, explaintest.CondRequired)
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "session_projects"); len(unkeyed) != 0 {
			t.Errorf("%s reads session_projects by %v, under no index condition:\n%s", subject, unkeyed, explaintest.Outline(t, plan))
		}
		for _, scan := range explaintest.IndexScans(t, plan) {
			if slices.Contains(others, scan.Index) {
				t.Errorf("%s reads session_projects by %s, not through session_projects_session_c:\n%s", subject, scan, explaintest.Outline(t, plan))
			}
		}
	}
	for _, read := range []struct {
		subject string
		plan    json.RawMessage
	}{
		{"the plan made for its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, nil, names, argument)},
		{"the generic plan", generic(statement)},
	} {
		explaintest.LogPlan(t, read.subject, read.plan)
		readsTheCIndexAlone(t, read.subject, read.plan)
	}
	const keyed = `(acted.session_id collate "C")`
	if strings.Count(statement, keyed) != 1 {
		t.Fatalf("the statement holds %q %d times, want once", keyed, strings.Count(statement, keyed))
	}
	control := generic(strings.Replace(statement, keyed, `acted.session_id`, 1))
	explaintest.RequireControlFails(t, "the generic plan of the range under the database's collation", "the control",
		"a read of session_projects_session_c from one of another index", control,
		func(t testing.TB) { readsTheCIndexAlone(t, "the control's generic plan", control) })
}
