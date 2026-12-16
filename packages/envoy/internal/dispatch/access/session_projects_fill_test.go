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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// fillSessionProjects runs the start fill in a transaction of its own and commits it, and answers
// its pairs and whether it found the marker written.
func fillSessionProjects(t *testing.T, database *store.Store) (int64, bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fill: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pairs, alreadyFilled, err := FillSessionProjects(ctx, tx)
	if err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fill: %v", err)
	}
	return pairs, alreadyFilled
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
// with no mark places nothing, as a session a body named does not, however old it is. The fill
// removes nothing: a pair a trigger placed before it ran stays, though no stored act or record
// shows it any more. The marker is written, and a second fill finds it and writes nothing. The
// events here are stored with the trigger in place, so the test empties the pairs the trigger
// wrote, as events stored before the trigger have none, and the fill's own work is what places
// them.
//
// Control: a fill that reads no act's session_proven mark, and ses_person loses its OTHER pair.
func TestAFillPlacesEverySessionInTheProjectsItActedIn(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issues: %v", err)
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
	at := time.Now().UTC().Add(-10 * 24 * time.Hour).Truncate(time.Microsecond)
	storeSessionAct(t, database, "PUB-1", "", "", 1, session("ses_issue", true), at)
	storeSessionAct(t, database, "PUB-1", "", "", 2, session("ses_issue", true), at.Add(time.Hour))
	storeSessionAct(t, database, "PRIV-1", "", "", 1, session("ses_issue", true), at.Add(2*time.Hour))
	storeSessionAct(t, database, "", document, "", 1, forPerson("ses_person", true), at.Add(3*time.Hour))
	storeSessionAct(t, database, "", "", "PUB", 1, session("ses_project", true), at.Add(4*time.Hour))
	storeSessionAct(t, database, "PRIV-1", "", "", 2, session("ses_named", false), at.Add(-time.Hour))
	storeSessionAct(t, database, "PUB-1", "", "", 3, forPerson("ses_named_person", false), at.Add(time.Hour))

	want := map[string]time.Time{
		"ses_issue PUB":    at,
		"ses_issue PRIV":   at.Add(2 * time.Hour),
		"ses_person OTHER": at.Add(3 * time.Hour),
		"ses_project PUB":  at.Add(4 * time.Hour),
	}
	// The events trigger has placed the pairs; take them away, as events stored before the trigger
	// have none, and hold one pair no stored act shows, as a trigger placed for a record changed
	// since.
	held := at.Add(-5 * time.Hour)
	if _, err := database.Pool.Exec(ctx, `delete from session_projects`); err != nil {
		t.Fatalf("empty the pairs the trigger placed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into session_projects (session_id, project_key, first_at) values ('ses_held', 'PRIV', $1)`, held); err != nil {
		t.Fatalf("hold a pair no stored act shows: %v", err)
	}
	pairs, alreadyFilled := fillSessionProjects(t, database)
	want["ses_held PRIV"] = held
	if alreadyFilled {
		t.Fatalf("the fill found session_projects filled before any fill ran")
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
	if pairs != int64(len(want)-1) {
		t.Errorf("the fill answered %d pairs, want %d: every pair but the one held before it", pairs, len(want)-1)
	}
	var markers int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_projects_filled`).Scan(&markers); err != nil {
		t.Fatalf("read the marker: %v", err)
	}
	if markers != 1 {
		t.Fatalf("session_projects_filled holds %d rows after the fill, want its one marker", markers)
	}
	if pairs, alreadyFilled = fillSessionProjects(t, database); !alreadyFilled || pairs != 0 {
		t.Fatalf("a second fill answered %d pairs, already filled %t; want it to find the marker and write nothing", pairs, alreadyFilled)
	}
}

// fillAnswer is what one FillSessionProjects call answered.
type fillAnswer struct {
	pairs         int64
	alreadyFilled bool
	err           error
}

// TestTwoBootsAtOnceFillOnce: two processes that boot at once each run the fill. The second
// waits at the fill's lock while the first's transaction is open, then finds the marker the first
// committed, writes nothing and answers alreadyFilled: one marker, and the first fill's pairs.
//
// Control: drop the fill's advisory lock, and the second fill answers before it queues: it reads
// no marker, since the first has not committed, and fills again.
func TestTwoBootsAtOnceFillOnce(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U')
	`); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	storeSessionAct(t, database, "PUB-1", "", "", 1, map[string]any{"kind": "session", "id": "ses_pub", "proven": true}, time.Now().UTC())
	// The events trigger placed ses_pub's pair; take it away, as an event stored before the trigger
	// has none, so the first fill has its one pair to write.
	if _, err := database.Pool.Exec(ctx, `delete from session_projects`); err != nil {
		t.Fatalf("empty the pair the trigger placed: %v", err)
	}

	first, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first fill: %v", err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if pairs, alreadyFilled, err := FillSessionProjects(ctx, first); err != nil || alreadyFilled || pairs != 1 {
		t.Fatalf("the first fill answered %d pairs, already filled %t, error %v; want its 1 pair", pairs, alreadyFilled, err)
	}
	second, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the second fill: %v", err)
	}
	defer func() { _ = second.Rollback(ctx) }()
	secondPID := second.Conn().PgConn().PID()
	answered := make(chan fillAnswer, 1)
	go func() {
		pairs, alreadyFilled, err := FillSessionProjects(ctx, second)
		answered <- fillAnswer{pairs: pairs, alreadyFilled: alreadyFilled, err: err}
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, first, secondPID, answered); early {
		t.Fatalf("the second fill answered %+v before it queued behind the first's open transaction", answer)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the first fill: %v", err)
	}
	answer := <-answered
	if answer.err != nil || !answer.alreadyFilled || answer.pairs != 0 {
		t.Fatalf("the second fill answered %+v once the first committed; want it to find the marker and write nothing", answer)
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("commit the second fill: %v", err)
	}
	var markers int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_projects_filled`).Scan(&markers); err != nil {
		t.Fatalf("read the marker: %v", err)
	}
	if got := slices.Sorted(maps.Keys(sessionPairs(t, database))); markers != 1 || !slices.Equal(got, []string{"ses_pub PUB"}) {
		t.Fatalf("after both fills session_projects_filled holds %d rows and session_projects %v; want one marker and the pair ses_pub PUB", markers, got)
	}
}

// TestWithAPrivateProjectTheSessionRuleShowsOtherPublicSessionsAfterTheFill: the stored listener
// answer lists alice's own session; ses_pub, which acted in PUB alone and whose projects the
// listener does not know, so only a pair can place it; and ses_priv, which acted in PRIV, a
// private project alice does not see, and whose credential the listener lists with PUB alone, so
// only its PRIV pair keeps it from her. Before the start fill has written its marker,
// SessionClause shows alice her own session alone. Once the real fill has run over their stored
// acts, it shows her ses_pub beside her own, and still not ses_priv. Then ses_pub acts in PRIV
// through the release before, a plain insert with no word of session_projects, and with no boot
// between, the session rule keeps ses_pub from her too: the trigger on events placed it.
//
// Control: drop the trigger, and ses_pub still shows after its private act.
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
	if _, alreadyFilled := fillSessionProjects(t, database); alreadyFilled {
		t.Fatalf("the fill found session_projects filled before any fill ran")
	}
	if got := listed(); !slices.Equal(got, []string{"ses_alice", "ses_pub"}) {
		t.Fatalf("after the fill alice sees the listed sessions %v, want her own and ses_pub, and not ses_priv", got)
	}
	storeSessionAct(t, database, "PRIV-1", "", "", 2, map[string]any{"kind": "session", "id": "ses_pub", "proven": true}, time.Now().UTC())
	if got := listed(); !slices.Equal(got, []string{"ses_alice"}) {
		t.Fatalf("after ses_pub acted in PRIV through the release before, alice sees the listed sessions %v, want her own alone", got)
	}
}
