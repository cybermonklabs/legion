package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestARosterWriteRefusesAnIsolationAboveReadCommitted(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		statement string
		first     bool
		stores    bool
	}{
		{name: "the first answered roster", statement: frozenStoreRoster, first: true, stores: true},
		{name: "a newer answered roster", statement: frozenStoreRoster, stores: true},
		{name: "a delete of the roster row", statement: `delete from route_roster`},
		{name: "a truncate of the roster row", statement: `truncate route_roster cascade`},
	}
	for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					database, corpus := rosterTemplate.open(t)
					if row.first {
						deleteStoredRoster(t, database)
					}
					before := readStoredRoster(t, database)
					newer := changedRoster(corpus.Sessions, "isolated")
					var arguments []any
					if row.stores {
						arguments = []any{true, []byte(listenerAnswer(t, newer)), databaseNow(t, database.Pool),
							routeRosterTTL.Seconds(), routeRosterSilenceTTL.Seconds(), "", ""}
					}
					err := pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{IsoLevel: level}, func(tx pgx.Tx) error {
						_, err := tx.Exec(ctx, row.statement, arguments...)
						return err
					})
					what := row.name + " at " + string(level)
					if level == pgx.ReadCommitted {
						if err != nil {
							t.Fatalf("%s: %v", what, err)
						}
						if !row.stores {
							requireRosterEmpty(t, database, what)
							return
						}
						requireRosterKept(t, database, requireStoredAnswer(t, database, newer, before.sentAt), what)
						return
					}
					if !store.ReadSQLState(err).Is("55000") {
						t.Fatalf("%s answered %v, want SQLSTATE 55000", what, err)
					}
					after := readStoredRoster(t, database)
					if after.present != before.present || !after.sentAt.Equal(before.sentAt) {
						t.Fatalf("the refused %s left the stored roster present=%t sent at %s, want present=%t sent at %s",
							what, after.present, after.sentAt, before.present, before.sentAt)
					}
					if !before.present {
						requireRosterEmpty(t, database, what)
						return
					}
					requireRosterKept(t, database, before, what)
				})
			}
		})
	}
}

func writeWithAnEmptySearchPath(t *testing.T, database *store.Store, statement string, arguments ...any) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local search_path = ''`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, arguments...)
		return err
	}); err != nil {
		t.Fatalf("%s with an empty search_path: %v", oneLine(statement), err)
	}
}

// The triggers that keep issue_last_event name their tables unqualified, so with them on every write
// of events with an empty search_path is refused before the agents' triggers can be judged.
func withoutTheIssueListsEventTriggers(t *testing.T, database *store.Store) {
	t.Helper()
	for _, trigger := range []string{"events_issue_last_event_insert", "events_issue_last_event_delete", "events_issue_last_event_truncate"} {
		if _, err := database.Pool.Exec(context.Background(), "alter table events disable trigger "+trigger); err != nil {
			t.Fatalf("turn %s off: %v", trigger, err)
		}
	}
}

// pg_dump's data-only restore empties search_path, so a trigger on a restored table finds only the
// names it qualifies.
func TestTheKeptValuesFollowWritesWithAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	t.Run("a newer answered roster", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		before := readStoredRoster(t, database)
		newer := changedRoster(corpus.Sessions, "unqualified")
		writeWithAnEmptySearchPath(t, database, `
			insert into public.route_roster (answered, sessions, sent_at, expires_at)
			values (true, $1::jsonb, now(), now() + interval '1 minute')
			on conflict (id) do update
			set answered = excluded.answered, sessions = excluded.sessions,
			    sent_at = excluded.sent_at, expires_at = excluded.expires_at`, []byte(listenerAnswer(t, newer)))
		requireRosterKept(t, database, requireStoredAnswer(t, database, newer, before.sentAt), "a newer answered roster")
	})
	for _, row := range []struct{ name, statement string }{
		{"a delete of the roster row", `delete from public.route_roster`},
		{"a truncate of the roster row", `truncate public.route_roster cascade`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, _ := rosterTemplate.open(t)
			writeWithAnEmptySearchPath(t, database, row.statement)
			requireRosterEmpty(t, database, row.name)
		})
	}

	const insertEvent = `
		insert into public.events (seq, type, actor, payload, notify)
		values (0, 'child.status', $1::jsonb, '{"seeded":true}', false)`
	for _, row := range []struct {
		name      string
		session   string
		statement string
		arguments []any
	}{
		{"a session's first event", projectionQuiet, insertEvent, []any{sessionActorJSON(projectionQuiet)}},
		{"a later event of a session", projectionActive, insertEvent, []any{sessionActorJSON(projectionActive)}},
		{"an earlier time for a session's event", projectionActive, `
			update public.events set created_at = created_at - interval '1 hour'
			where actor->>'kind' = 'session' and actor->>'id' = $1`, []any{projectionActive}},
		{"a delete of a session's event", projectionActive, `
			delete from public.events where actor->>'kind' = 'session' and actor->>'id' = $1`, []any{projectionActive}},
		{"a truncate of events", projectionActive, `truncate public.events cascade`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, _ := rosterTemplate.open(t)
			withoutTheIssueListsEventTriggers(t, database)
			before := liveActivity(t, database)
			writeWithAnEmptySearchPath(t, database, row.statement, row.arguments...)
			requireMoved(t, before, liveActivity(t, database), sameActivity, []string{row.session})
			requireActivityKept(t, database, row.name)
		})
	}

	for _, row := range []struct {
		name      string
		marked    bool
		statement string
		arguments []any
	}{
		{"a read mark", false, `
			insert into public.user_agent_read (login, session_id, read_through) values ('alice', $1, now())
			on conflict (login, session_id) do update set read_through = excluded.read_through`, []any{counterSession}},
		{"a truncate of the read marks", true, `truncate public.user_agent_read`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCounterRig(t)
			if row.marked {
				execNamed(t, rig.database.Pool, "mark s1's reply read", frozenReadMark, "alice", counterSession, rig.now(t))
			}
			before := liveUnread(t, rig.database)
			writeWithAnEmptySearchPath(t, rig.database, row.statement, row.arguments...)
			requireMoved(t, before, liveUnread(t, rig.database), sameCount, movedPairs("alice", counterSession))
			requireUnreadKept(t, rig.database, row.name)
		})
	}
}
