package access

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeSessionAct stores one event on the issue issueKey, the document artifactID or the project
// projectKey (one of them non-empty), at at, whose actor is actor, under seq, the owner's next
// sequence.
func storeSessionAct(t *testing.T, database *store.Store, issueKey, artifactID, projectKey string, seq int, actor map[string]any, at time.Time) {
	t.Helper()
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode %v: %v", actor, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, created_at)
		values (nullif($1, ''), nullif($2, '')::uuid, nullif($3, ''), $4, 'comment.created', $5, '{}', false, $6)
	`, issueKey, artifactID, projectKey, seq, encoded, at); err != nil {
		t.Fatalf("store %v's act at %s: %v", actor, at, err)
	}
}

// fillSessionProjects runs one boot's fill in a transaction of its own through the newest stored
// event, every one of which is committed, and commits it, and answers its pairs and whether it ran
// the first fill.
func fillSessionProjects(t *testing.T, database *store.Store) (int64, bool) {
	t.Helper()
	ctx := context.Background()
	var through int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&through); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fill: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pairs, full, err := FillSessionProjects(ctx, tx, through)
	if err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fill: %v", err)
	}
	return pairs, full
}

// sessionPairs is every session_projects pair, as "session project" mapped to its first_at.
func sessionPairs(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select session_id || ' ' || project_key, first_at from session_projects`)
	if err != nil {
		t.Fatalf("read session_projects: %v", err)
	}
	defer rows.Close()
	pairs := map[string]time.Time{}
	for rows.Next() {
		var pair string
		var at time.Time
		if err := rows.Scan(&pair, &at); err != nil {
			t.Fatalf("read session_projects: %v", err)
		}
		if _, twice := pairs[pair]; twice {
			t.Fatalf("session_projects holds the pair %q twice", pair)
		}
		pairs[pair] = at.UTC()
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read session_projects: %v", err)
	}
	return pairs
}

// TestAFillPlacesEverySessionInTheProjectsItActedIn: the start fill (FillSessionProjects) reads
// the stored events and records one pair for each session a credential proved and each project it
// acted in, with the time of its first act there. A session acts as itself (its actor carries
// the proven mark) or for its person (the act names it, marked session_proven), on an issue, on a
// project's document and on a project itself, so each owner's current project places it. An act
// with no mark stored before the line - the first marked event plus SessionActsMarkMargin, when a
// build of the release before could still store a proved act unmarked - records its pair, and one
// stored after it records none, as a session a body named does not. A pair no stored act shows is
// removed, and the marker is written.
//
// Control: drop either arm of the fill's sessions (the actor's, or its act's), and the sessions
// that arm names are left out of what it records.
func TestAFillPlacesEverySessionInTheProjectsItActedIn(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U');
		insert into session_projects (session_id, project_key) values ('ses_stale', 'PUB');
	`); err != nil {
		t.Fatalf("seed the issues and a pair no stored act shows: %v", err)
	}
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('OTHER', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"olga@example.com"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatalf("seed OTHER's document: %v", err)
	}
	session := func(id string, proven bool) map[string]any {
		return map[string]any{"kind": "session", "id": id, "proven": proven}
	}
	forPerson := func(id string, proven bool) map[string]any {
		return map[string]any{"kind": "user", "id": alice, "act": map[string]any{"session": id, "session_proven": proven}}
	}
	// line is the first stored event that carries the mark: the fill's line is a margin past it.
	line := time.Now().UTC().Add(-10 * 24 * time.Hour).Truncate(time.Microsecond)
	margin := SessionActsMarkMargin
	storeSessionAct(t, database, "PUB-1", "", "", 1, session("ses_issue", true), line)
	storeSessionAct(t, database, "PUB-1", "", "", 2, session("ses_issue", true), line.Add(time.Hour))
	storeSessionAct(t, database, "PRIV-1", "", "", 1, session("ses_issue", true), line.Add(2*time.Hour))
	storeSessionAct(t, database, "", document, "", 1, forPerson("ses_person", true), line.Add(3*time.Hour))
	storeSessionAct(t, database, "", "", "PUB", 1, session("ses_project", true), line.Add(4*time.Hour))
	storeSessionAct(t, database, "PRIV-1", "", "", 2, session("ses_early", false), line.Add(-time.Hour))
	storeSessionAct(t, database, "PRIV-1", "", "", 3, forPerson("ses_early_person", false), line.Add(margin-time.Minute))
	storeSessionAct(t, database, "PRIV-1", "", "", 4, session("ses_named", false), line.Add(margin+time.Minute))
	storeSessionAct(t, database, "PUB-1", "", "", 3, forPerson("ses_named_person", false), line.Add(margin+time.Hour))

	want := map[string]time.Time{
		"ses_issue PUB":         line,
		"ses_issue PRIV":        line.Add(2 * time.Hour),
		"ses_person OTHER":      line.Add(3 * time.Hour),
		"ses_project PUB":       line.Add(4 * time.Hour),
		"ses_early PRIV":        line.Add(-time.Hour),
		"ses_early_person PRIV": line.Add(margin - time.Minute),
	}
	pairs, full := fillSessionProjects(t, database)
	if !full {
		t.Fatalf("the fill ran as a catch-up before any fill ran")
	}
	got := sessionPairs(t, database)
	if !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("after the fill session_projects holds\n%v\nwant\n%v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
		for pair, at := range want {
			if stored, ok := got[pair]; ok && !stored.Equal(at) {
				t.Errorf("%s: first_at %s, want its first act's time %s", pair, stored, at)
			}
		}
	}
	if pairs != int64(len(want)) {
		t.Errorf("the fill answered %d pairs, want %d", pairs, len(want))
	}
	var markers int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_projects_filled`).Scan(&markers); err != nil {
		t.Fatalf("read the marker: %v", err)
	}
	if markers != 1 {
		t.Fatalf("session_projects_filled holds %d rows after the fill, want its one marker", markers)
	}
}

// TestEachBootCatchesUpTheActsAnOlderBuildStored: a build that predates the live write stores a
// proven session's act with no pair, as the release before does while this one rolls out, or
// after a rollback to it. The next boot's fill, which finds the marker written, places each
// session such an act proved, acting as itself or for its person, in the project it acted in, and
// an act whose session no credential proved stays unplaced. A boot with nothing stored since
// places nothing.
//
// Control: a fill that does nothing where the marker is written, and the older build's acts stay
// unplaced.
func TestEachBootCatchesUpTheActsAnOlderBuildStored(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	now := time.Now().UTC()
	storeSessionAct(t, database, "PUB-1", "", "", 1, map[string]any{"kind": "session", "id": "ses_first", "proven": true}, now.Add(-2*time.Hour))
	if _, full := fillSessionProjects(t, database); !full {
		t.Fatalf("the first boot's fill ran as a catch-up")
	}
	storeSessionAct(t, database, "PRIV-1", "", "", 1, map[string]any{"kind": "session", "id": "ses_older", "proven": true}, now.Add(-time.Hour))
	storeSessionAct(t, database, "PRIV-1", "", "", 2, map[string]any{
		"kind": "user", "id": alice, "act": map[string]any{"session": "ses_older_person", "session_proven": true},
	}, now.Add(-time.Hour))
	storeSessionAct(t, database, "PUB-1", "", "", 2, map[string]any{"kind": "session", "id": "ses_named"}, now.Add(-time.Hour))

	pairs, full := fillSessionProjects(t, database)
	if full {
		t.Fatalf("the next boot's fill ran the first fill again")
	}
	want := []string{"ses_first PUB", "ses_older PRIV", "ses_older_person PRIV"}
	if got := slices.Sorted(maps.Keys(sessionPairs(t, database))); !slices.Equal(got, want) {
		t.Fatalf("after the next boot's catch-up session_projects holds %v, want %v", got, want)
	}
	if pairs != 2 {
		t.Errorf("the catch-up answered %d pairs, want the 2 the older build left unplaced", pairs)
	}
	if pairs, full = fillSessionProjects(t, database); full || pairs != 0 {
		t.Errorf("a boot with nothing stored since answered %d pairs, first fill %t; want a catch-up of none", pairs, full)
	}
}

// TestWithAPrivateProjectTheSessionRuleShowsOtherPublicSessionsAfterTheFill: the stored listener
// answer lists alice's own session; ses_pub, which acted in PUB alone and whose projects the
// listener does not know, so only a pair can place it; and ses_priv, which acted in PRIV, a
// private project alice does not see, and whose credential the listener lists with PUB alone, so
// only its PRIV pair keeps it from her. Before the start fill has written its marker,
// SessionClause shows alice her own session alone. Once the real fill has run over their stored
// acts, it shows her ses_pub beside her own, and still not ses_priv.
//
// Control: a fill that records no pair of a session acting as itself, and ses_pub stays hidden
// while ses_priv shows.
func TestWithAPrivateProjectTheSessionRuleShowsOtherPublicSessionsAfterTheFill(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U');
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"ses_alice"},{"session_id":"ses_pub"},{"session_id":"ses_priv","projects":["PUB"]}]', now(), now() + interval '1 hour');
	`); err != nil {
		t.Fatalf("seed the issues and the listener's answer: %v", err)
	}
	at := time.Now().UTC().Add(-time.Hour)
	storeSessionAct(t, database, "PUB-1", "", "", 1, map[string]any{"kind": "session", "id": "ses_pub", "proven": true}, at)
	storeSessionAct(t, database, "PRIV-1", "", "", 1, map[string]any{"kind": "session", "id": "ses_priv", "proven": true}, at)

	aliceSession := model.Actor{Kind: "session", ID: "ses_alice", Owner: new(alice), Credential: &model.Credential{Scopes: model.Scopes, Session: "ses_alice"}}
	viewer, err := Resolve(ctx, database.Pool, aliceSession)
	if err != nil {
		t.Fatalf("Resolve alice's session: %v", err)
	}
	if !viewer.Open || !viewer.AnyPrivate || slices.Contains(viewer.Sees, "PRIV") {
		t.Fatalf("alice's session resolves as %+v, want an open viewer of a deployment with a private project she does not see", viewer)
	}
	listed := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select listed->>'session_id' from route_roster roster
			cross join lateral jsonb_array_elements(roster.sessions) listed
			where `+SessionClause("listed->>'session_id'", "$1")+`
			order by 1`, viewerArg(t, viewer))
		if err != nil {
			t.Fatalf("read the listed sessions alice sees: %v", err)
		}
		sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the listed sessions alice sees: %v", err)
		}
		return sessions
	}
	if got := listed(); !slices.Equal(got, []string{"ses_alice"}) {
		t.Fatalf("before the fill alice sees the listed sessions %v, want her own alone", got)
	}
	if _, full := fillSessionProjects(t, database); !full {
		t.Fatalf("the fill ran as a catch-up before any fill ran")
	}
	if got := listed(); !slices.Equal(got, []string{"ses_alice", "ses_pub"}) {
		t.Fatalf("after the fill alice sees the listed sessions %v, want her own and ses_pub, and not ses_priv", got)
	}
}
