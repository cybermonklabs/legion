package api

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheNamePassHidesTheSessionsSessionClauseFails: of the sessions a held answer names,
// hiddenRowNames hides exactly those access.SessionClause fails, on the sight fixture: its session
// of HIDDEN, a session of SEEN, one of both (its HIDDEN pair held twice), sessions of no project
// whose listener record lists SEEN, HIDDEN, no project ([]) or no projects key, a session nothing
// holds, and every session the fixture's own rows name. The viewers are each person of the fixture
// at a browser, the open ones (sightControl, who sees HIDDEN, and sightOutsider, who does not) and
// the restricted one (sightRestricted), each also with HIDDEN's session as its own, and the
// server's viewer, with HIDDEN private and then public, and the session pairs filled and unfilled
// in each.
func TestTheNamePassHidesTheSessionsSessionClauseFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSightFixture(t)
	database := fixture.rig.database
	seedExec(t, database, "place sessions in SEEN and in both", `insert into session_projects (session_id, project_key) values
		('session-of-SEEN', $1), ('session-of-both', $1), ('session-of-both', $2), ('session-of-both', $2)`, sightSeen, sightHidden)
	seedExec(t, database, "list sessions of no project", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at,
			expires_at = excluded.expires_at`,
		`[{"session_id":"session-listed-SEEN","projects":["SEEN"]},{"session_id":"session-listed-HIDDEN","projects":["HIDDEN"]},`+
			`{"session_id":"session-listed-none","projects":[]},{"session_id":"session-listed-unknown"}]`)
	rows, err := database.Pool.Query(ctx, `select session_id from session_projects
		union select actor->>'id' from events where actor->>'kind' = 'session' and actor->>'id' <> ''
		union select listed->>'session_id' from route_roster, jsonb_array_elements(sessions) listed where listed->>'session_id' <> ''
		union select unnest(array['session-nobody-holds', $1::text])`, sightHiddenSession)
	if err != nil {
		t.Fatalf("read the fixture's sessions: %v", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the fixture's sessions: %v", err)
	}
	rule := `select named.id from unnest($1::text[]) as named (id) where not ` + access.SessionClause("named.id", "$2")
	viewers := func() []model.Viewer { return namePassSightViewers(t, database) }
	compared, hidden := 0, 0
	judge := func(state string) {
		t.Helper()
		for _, viewer := range viewers() {
			rows, err := database.Pool.Query(ctx, rule, sessions, access.VisibilityArgument(viewer))
			if err != nil {
				t.Fatalf("%s: read the sessions SessionClause fails for %+v: %v", state, viewer, err)
			}
			failed, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("%s: read the sessions SessionClause fails for %+v: %v", state, viewer, err)
			}
			named := newRowNames()
			for _, session := range sessions {
				named[namedSession][session] = true
			}
			got, err := hiddenRowNames(ctx, database.Pool, viewer, named)
			if err != nil {
				t.Fatalf("%s: hiddenRowNames for %+v: %v", state, viewer, err)
			}
			want := map[string]bool{}
			for _, session := range failed {
				want[session] = true
			}
			compared += len(sessions)
			hidden += len(want)
			if !maps.Equal(got[namedSession], want) {
				t.Errorf("%s, viewer %s: the name pass hides %v, SessionClause fails %v", state, access.VisibilityArgument(viewer),
					slices.Sorted(maps.Keys(got[namedSession])), slices.Sorted(maps.Keys(want)))
			}
		}
	}
	unfill := func() { seedExec(t, database, "unfinish the fill", `delete from session_projects_filled`) }
	fill := func() { seedExec(t, database, "finish the fill", `insert into session_projects_filled default values`) }
	judge("HIDDEN private, filled")
	unfill()
	judge("HIDDEN private, unfilled")
	fixture.hiddenNoLonger(t)
	judge("HIDDEN public, unfilled")
	fill()
	judge("HIDDEN public, filled")
	t.Logf("compared %d (session, viewer, state) verdicts over %d sessions, %d of them hidden", compared, len(sessions), hidden)
	if hidden == 0 || hidden == compared {
		t.Fatalf("SessionClause hid %d of %d verdicts: a comparison of all one answer tells nothing", hidden, compared)
	}
}

// namePassSightViewers are the viewers the name pass's sight tests judge for: each person of the
// fixture at a browser, the open ones (sightControl, who sees HIDDEN, and sightOutsider, who does
// not) and the restricted one (sightRestricted), each also with HIDDEN's session as its own, and the
// server's viewer, resolved as the fixture stands now.
func namePassSightViewers(t *testing.T, database *store.Store) []model.Viewer {
	t.Helper()
	viewers := []model.Viewer{{All: true, Open: true}}
	for _, login := range []string{sightControl, sightOutsider, sightRestricted} {
		viewer, err := access.Resolve(context.Background(), database.Pool, model.Actor{Kind: "user", ID: login, Credential: &model.Credential{Scopes: model.Scopes}})
		if err != nil {
			t.Fatalf("resolve %s: %v", login, err)
		}
		own := viewer
		own.Session = sightHiddenSession
		viewers = append(viewers, viewer, own)
	}
	return viewers
}

// TestTheNamePassHidesTheOwnedRowsTheirClausesFail: of the asks, documents and messages a held
// answer names, hiddenRowNames hides exactly those the kind's whole clause fails (each kind's
// statement of the names of a conversation, hiddenNameStatements' conversation, over every name),
// though it judges a row a project owns by that project's rule alone. The names are every ask,
// document and message of the sight fixture - its projects' rows, HIDDEN's session's file - and an
// ask on that file, a file of SEEN's session, a message to each session on no issue, and an id no
// row holds, for the viewers of namePassSightViewers, with HIDDEN private and public and the session
// pairs filled and unfilled.
func TestTheNamePassHidesTheOwnedRowsTheirClausesFail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSightFixture(t)
	database := fixture.rig.database
	seedExec(t, database, "place SEEN's session", `insert into session_projects (session_id, project_key) values ('session-of-SEEN', $1)`, sightSeen)
	seedExec(t, database, "store SEEN's session's file", `insert into artifacts (session_id, slug, name, kind, created_by)
		values ('session-of-SEEN', 'seen-png', 'SEEN.png', 'image', '{"kind":"session","id":"session-of-SEEN"}')`)
	seedExec(t, database, "ask on HIDDEN's session's file", `insert into asks (artifact_id, author, question, state)
		values ($1::uuid, '{"kind":"user","id":"alice"}', 'Which file?', 'open')`, fixture.hiddenFile)
	seedExec(t, database, "message each session on no issue", `insert into messages (issue_key, author, body, target)
		values (null, '{"kind":"user","id":"alice"}', 'To HIDDEN''s session.', 'session:' || $1::text),
			(null, '{"kind":"user","id":"alice"}', 'To SEEN''s session.', 'session:session-of-SEEN')`, sightHiddenSession)
	type ownedKind struct {
		kind         namedRow
		ids          string
		conversation string
	}
	var kinds []ownedKind
	for _, statement := range hiddenNameStatements {
		if statement.conversation == "" {
			continue
		}
		table := map[namedRow]string{namedAskID: "asks", namedDocumentID: "artifacts", namedMessage: "messages"}[statement.kind]
		if table == "" {
			t.Fatalf("kind %d has a conversation statement and no table here", statement.kind)
		}
		kinds = append(kinds, ownedKind{statement.kind, `select id::text from ` + table + ` union select gen_random_uuid()::text`, statement.conversation})
	}
	if len(kinds) != 3 {
		t.Fatalf("judged %d kinds of owned rows, want the ask, the document and the message", len(kinds))
	}
	compared, hidden := 0, 0
	judge := func(state string) {
		t.Helper()
		for _, kind := range kinds {
			rows, err := database.Pool.Query(ctx, kind.ids)
			if err != nil {
				t.Fatalf("read the fixture's rows of kind %d: %v", kind.kind, err)
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the fixture's rows of kind %d: %v", kind.kind, err)
			}
			for _, viewer := range namePassSightViewers(t, database) {
				rows, err := database.Pool.Query(ctx, kind.conversation, ids, access.VisibilityArgument(viewer))
				if err != nil {
					t.Fatalf("%s: read the rows of kind %d the whole clause fails for %+v: %v", state, kind.kind, viewer, err)
				}
				failed, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("%s: read the rows of kind %d the whole clause fails for %+v: %v", state, kind.kind, viewer, err)
				}
				want := map[string]bool{}
				for _, id := range failed {
					want[id] = true
				}
				named := newRowNames()
				for _, id := range ids {
					named[kind.kind][id] = true
				}
				got, err := hiddenRowNames(ctx, database.Pool, viewer, named)
				if err != nil {
					t.Fatalf("%s: hiddenRowNames for %+v: %v", state, viewer, err)
				}
				compared += len(ids)
				hidden += len(want)
				if !maps.Equal(got[kind.kind], want) {
					t.Errorf("%s, kind %d, viewer %s: the name pass hides %v, the whole clause fails %v", state, kind.kind,
						access.VisibilityArgument(viewer), slices.Sorted(maps.Keys(got[kind.kind])), slices.Sorted(maps.Keys(want)))
				}
			}
		}
	}
	judge("HIDDEN private, filled")
	seedExec(t, database, "unfinish the fill", `delete from session_projects_filled`)
	judge("HIDDEN private, unfilled")
	fixture.hiddenNoLonger(t)
	judge("HIDDEN public, unfilled")
	seedExec(t, database, "finish the fill", `insert into session_projects_filled default values`)
	judge("HIDDEN public, filled")
	t.Logf("compared %d (row, viewer, state) verdicts, %d of them hidden", compared, hidden)
	if hidden == 0 || hidden == compared {
		t.Fatalf("the clauses hid %d of %d verdicts: a comparison of all one answer tells nothing", hidden, compared)
	}
}
