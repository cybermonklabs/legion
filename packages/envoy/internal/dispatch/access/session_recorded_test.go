//go:build testhooks

package access

import (
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARowThatOnlyAMigrationMadeShowsNoAgent runs the two migrations that give each agent of the listener's list a row, and
// then the key fill, over agents with and without a trace in Dispatch. While a project is private, each form of the session
// rule passes to a full member the agents with a trace, and one without as soon as it uses Dispatch. The first use gives
// the agent its person, by whom the copies of events that go to it are judged.
func TestARowThatOnlyAMigrationMadeShowsNoAgent(t *testing.T) {
	t.Parallel()
	const (
		liveSessionRows       = 20261229080511
		historicalSessionRows = 20261229080512

		byNobody, byPerson, inPublic, inPrivate = "listed-used-by-nobody", "listed-used-by-a-person", "listed-used-in-public", "listed-used-in-private"
		withLostList                            = "listed-used-with-a-lost-list"
		byOutsider, byTwo                       = "listed-used-by-an-outsider", "listed-used-by-two-people"
	)
	ctx := testwait.Context(t)
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, liveSessionRows))
	exec := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	list := func(sessions ...string) {
		t.Helper()
		roster := make([]map[string]any, len(sessions))
		for at, session := range sessions {
			roster[at] = map[string]any{"session_id": session, "title": session}
		}
		stored, err := json.Marshal(roster)
		if err != nil {
			t.Fatal(err)
		}
		exec(`insert into route_roster (answered, sessions, sent_at, expires_at) values (true, $1::text::jsonb, now(), now() + interval '1 hour')
			on conflict (id) do update set sessions = excluded.sessions`, string(stored))
	}
	exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('carol@example.com', 'full')`)
	exec(`insert into projects (key, name, default_assignee, owner) values
		('PUB', 'A public project', 'alice@example.com', 'alice@example.com'), ('PRIV', 'A private project', 'alice@example.com', 'alice@example.com')`)
	exec(`insert into events (seq, type, actor, payload, notify) values
		(0, 'user_state.updated', '{"kind":"session","id":"listed-wrote"}', '{}', false),
		(0, 'user_state.updated', '{"kind":"session","id":"unlisted-wrote"}', '{}', false),
		(0, 'user_state.updated', '{"kind":"user","id":"alice@example.com","act":{"session":"listed-acted"}}', '{}', false)`)
	exec(`insert into session_owners (session_id, login) values ('listed-tied', 'alice@example.com')`)
	early := []string{"listed-unused", byNobody, byPerson, inPublic, inPrivate, withLostList, byOutsider, byTwo, "listed-wrote", "listed-acted", "listed-tied"}
	list(early...)
	if err := storetest.MigrateThrough(ctx, database, liveSessionRows); err != nil {
		t.Fatalf("make the rows of the live sessions: %v", err)
	}
	list(append(early, "listed-late")...)
	if err := storetest.MigrateThrough(ctx, database, historicalSessionRows); err != nil {
		t.Fatalf("make the rows of the other listed sessions: %v", err)
	}
	if err := storetest.MigrateOlderEvents(ctx, database); err != nil {
		t.Fatalf("apply the later migrations: %v", err)
	}
	exec(`update key_fill_control set paused = false`)
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	exec(`insert into session_projects_filled default values on conflict do nothing`)

	agents := append([]string{"listed-late", "unlisted-wrote", "unknown"}, early...)
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from agent_sessions where id = any($1)`, agents).Scan(&rows); err != nil || rows != len(agents)-1 {
		t.Fatalf("%d agents have a row (%v), want each but the unknown one of %d", rows, err, len(agents))
	}
	passed := func(viewer model.Viewer) map[string][]string {
		t.Helper()
		argument := VisibilityArgument(viewer)
		answers := map[string][]string{}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := store.SetViewer(ctx, tx, store.Viewer{Person: viewer.Person, Sees: viewer.Sees, Open: true}); err != nil {
				return err
			}
			for form, query := range map[string]struct {
				statement string
				arguments []any
			}{
				"the list of agents":             {RosterSessionsSQL, []any{agents, argument}},
				"the rule for one agent":         {`select id from unnest($1::text[]) asked (id) where ` + SessionClause("id", "$2"), []any{agents, argument}},
				"the rule for its conversation":  {`select id from unnest($1::text[]) asked (id) where ` + SessionContentClause("id", "$2"), []any{agents, argument}},
				"the policy of its conversation": {`select id from unnest($1::text[]) asked (id) where public.dispatch_session_content_visible(id)`, []any{agents}},
			} {
				found, err := tx.Query(ctx, query.statement, query.arguments...)
				if err != nil {
					return err
				}
				if answers[form], err = pgx.CollectRows(found, pgx.RowTo[string]); err != nil {
					return err
				}
				slices.Sort(answers[form])
			}
			return nil
		}); err != nil {
			t.Fatalf("read which agents %+v is passed: %v", viewer, err)
		}
		return answers
	}
	want := func(when string, sees []string, sessions ...string) {
		t.Helper()
		slices.Sort(sessions)
		for form, got := range passed(model.Viewer{Person: "carol@example.com", Open: true, AnyPrivate: true, Sees: sees}) {
			if !slices.Equal(got, sessions) {
				t.Errorf("%s, %s passes %q to a full member who sees %v, want %q", when, form, got, sees, sessions)
			}
		}
	}

	everyRow := slices.DeleteFunc(slices.Sorted(slices.Values(agents)), func(agent string) bool { return agent == "unknown" })
	for form, got := range passed(model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PRIV", "PUB"}}) {
		if got = slices.DeleteFunc(got, func(agent string) bool { return agent == "unknown" }); !slices.Equal(got, everyRow) {
			t.Errorf("while every project is public, %s passes %q, want %q", form, got, everyRow)
		}
	}

	exec(`update projects set visibility = 'private' where key = 'PRIV'`)
	outside, inside := []string{"PUB"}, []string{"PRIV", "PUB"}
	traced := []string{"listed-wrote", "listed-acted", "listed-tied", "unlisted-wrote"}
	with := func(sessions ...string) []string { return append(slices.Clone(traced), sessions...) }
	want("before a use", outside, with()...)
	want("before a use", inside, with()...)
	list()
	want("once the agents ended", outside, with()...)
	want("once the agents ended", inside, with()...)
	for _, use := range []store.SessionUse{
		{Session: byNobody},
		{Session: byPerson, Person: "alice@example.com"},
		{Session: inPublic, Projects: []string{"PUB"}},
		{Session: inPrivate, Projects: []string{"PRIV", "PUB"}},
		{Session: withLostList, Person: "carol@example.com", Lost: []string{"PRIV"}},
		{Session: byOutsider, Person: "carol@example.com"},
		{Session: byTwo, Person: "carol@example.com"},
		{Session: byTwo, Person: "alice@example.com"},
		{Session: byTwo, Person: "carol@example.com"},
	} {
		if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
			t.Fatalf("record the use %+v: %v", use, err)
		}
	}
	want("after a use", outside, with(byNobody, byPerson, inPublic, byOutsider, byTwo)...)
	want("after a use", inside, with(byNobody, byPerson, inPublic, inPrivate, withLostList, byOutsider, byTwo)...)

	outOfSight, err := CopiesOutOfSight(ctx, database.Pool, []SessionCopy{
		{Session: byOutsider, Project: "PRIV"}, {Session: byOutsider, Project: "PUB"}, {Session: withLostList, Project: "PRIV"},
		{Session: byTwo, Project: "PRIV"}, {Session: byPerson, Project: "PRIV"}, {Session: byNobody, Project: "PRIV"},
	})
	unseen := map[SessionCopy]bool{{Session: byOutsider, Project: "PRIV"}: true, {Session: withLostList, Project: "PRIV"}: true}
	if err != nil || !maps.Equal(outOfSight, unseen) {
		t.Errorf("after a use, the copies whose agent's person may not see the project are %v (%v), want %v", outOfSight, err, unseen)
	}
}

// TestALimitedMemberReadsWholeOnlyAnAgentThatTheyAloneUsed records who used an agent as the server does. A token that Dispatch
// made names its agent and ties nobody to it. The function that takes its reader from the transaction gives the same answers.
func TestALimitedMemberReadsWholeOnlyAnAgentThatTheyAloneUsed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into agent_sessions (id, person, seen_before) values ('used before its row', '`+bob+`', true);
		insert into session_owners (session_id, login) values ('used before its row', '`+bob+`'), ('without a row', '`+bob+`')`); err != nil {
		t.Fatalf("seed the agents of older releases: %v", err)
	}
	viewer, err := Resolve(ctx, database.Pool, cookie(bob))
	if err != nil || viewer.Open || len(viewer.Sees) == 0 {
		t.Fatalf("bob resolves as %+v (%v), want a limited member with a project", viewer, err)
	}
	seen, unseen := viewer.Sees[0], "PUB"
	if slices.Contains(viewer.Sees, unseen) {
		t.Fatalf("bob sees %s, want a project that he does not see", unseen)
	}
	by := func(person string, projects ...string) store.SessionUse {
		return store.SessionUse{Person: person, Projects: projects}
	}
	proved := func(use store.SessionUse) store.SessionUse {
		use.Broker = true
		return use
	}
	want := map[string]bool{"used before its row": false, "without a row": false}
	for _, agent := range []struct {
		name  string
		uses  []store.SessionUse
		ties  []string
		reads bool
	}{
		{"with a token that Dispatch made", []store.SessionUse{by(bob, seen)}, nil, false},
		{"with a token of the sign-in service", []store.SessionUse{by(bob, seen)}, []string{bob}, true},
		{"used by a colleague too", []store.SessionUse{by(bob, seen), proved(by(alice, seen))}, []string{bob}, false},
		{"with a token that named another project", []store.SessionUse{by(bob, seen, unseen)}, []string{bob}, false},
		{"that a colleague used first", []store.SessionUse{by(alice, seen), proved(by(bob, seen))}, []string{bob}, false},
	} {
		for _, use := range agent.uses {
			use.Session = agent.name
			if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
				t.Fatalf("%s: record a use: %v", agent.name, err)
			}
		}
		for _, login := range agent.ties {
			if _, err := database.Pool.Exec(ctx, `insert into session_owners (session_id, login) values ($1, $2)`, agent.name, login); err != nil {
				t.Fatalf("%s: tie it to %s: %v", agent.name, login, err)
			}
		}
		want[agent.name] = agent.reads
	}
	read := func(what string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := store.SetViewer(ctx, tx, store.Viewer{Person: viewer.Person, Sees: viewer.Sees}); err != nil {
				return err
			}
			for name, reads := range want {
				var byArgument, byTransaction bool
				if err := tx.QueryRow(ctx, `select `+SessionContentClause("$2", "$1")+`, public.dispatch_session_content_visible($2)`, viewerArg(t, viewer), name).Scan(&byArgument, &byTransaction); err != nil {
					return err
				}
				if byArgument != reads || byTransaction != reads {
					t.Errorf("%s: an agent %s: bob reads it whole: %t, and by the transaction's reader %t, want %t", what, name, byArgument, byTransaction, reads)
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	read("with PRIV private")
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	read("with every project public")
}
