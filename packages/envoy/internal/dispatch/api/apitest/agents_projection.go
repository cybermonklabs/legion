//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	ProjectionQuiet  = listseed.SessionID(4)
	ProjectionActive = listseed.SessionID(0)
)

const (
	FrozenAppendEvent = `
		with appended as (
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify)
			values ($1, $2, $3, coalesce(
				(select last_seq from issues where key = $1) + 1,
				(select last_seq from artifacts where id = $2) + 1,
				(select last_seq from projects where key = $3) + 1,
				0), $4, $5, $6, $7)
			returning id, seq, created_at, null::jsonb as thread_logins, null::timestamptz as closed_at
		), issue as (
			update issues set last_seq = appended.seq, last_event_at = appended.created_at, last_event_at_seq = appended.seq,
				updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = $1
		), artifact as (
			update artifacts set last_seq = appended.seq from appended where artifacts.id = $2
		), project as (
			update projects set last_seq = appended.seq from appended where projects.key = $3
		)
		select id, seq, created_at, thread_logins, closed_at from appended
	`
	FrozenInsertAsk = `
		insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, created_at, node_kind, node_address)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	`
	FrozenSettleAsk = `
		update asks
		set state = $2,
		    answer = case when $3 then answer else $4::jsonb end,
		    resolution = case when $5 then resolution else $6::jsonb end
		where id = $1::uuid and ($7::text = '' or state = $7::text)
	`
)

const (
	frozenResetClosure = `
        WITH RECURSIVE truncated(rel) AS (
          SELECT unnest($1::text[]::regclass[])
          UNION
          SELECT c.conrelid::regclass
            FROM pg_constraint c JOIN truncated ON c.confrelid = truncated.rel
            WHERE c.contype = 'f'
        )
        SELECT array_agg(rel::text ORDER BY rel::text) FROM truncated`
)

func ResetDelete(t *testing.T, database *store.Store, tables ...string) {
	t.Helper()
	ctx := context.Background()
	var closure []string
	if err := database.Pool.QueryRow(ctx, frozenResetClosure, tables).Scan(&closure); err != nil {
		t.Fatalf("read the reset's closure of %v: %v", tables, err)
	}
	deletes := make([]string, len(closure))
	for index, table := range closure {
		deletes[index] = fmt.Sprintf("d%d AS (DELETE FROM %s)", index, table)
	}
	if _, err := database.Pool.Exec(ctx, "WITH "+strings.Join(deletes, ", ")+" SELECT 1"); err != nil {
		t.Fatalf("delete %v as the end-to-end reset does: %v", closure, err)
	}
}

func SessionActorJSON(id string) []byte {
	return []byte(fmt.Sprintf(`{"kind":"session","id":%q}`, id))
}

type FrozenRunner interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func AppendEventAs(t *testing.T, runner FrozenRunner, issue, project, session string) int64 {
	t.Helper()
	var id, seq int64
	var at time.Time
	var logins []byte
	var closed *time.Time
	if err := runner.QueryRow(context.Background(), FrozenAppendEvent, nilIfEmpty(issue), nil, nilIfEmpty(project), "child.status",
		SessionActorJSON(session), []byte(`{"seeded":true}`), false).Scan(&id, &seq, &at, &logins, &closed); err != nil {
		t.Fatalf("append an event by %s in the base build's statement text: %v", session, err)
	}
	return id
}

func InsertAskAs(t *testing.T, runner FrozenRunner, issue, session string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := runner.Exec(context.Background(), FrozenInsertAsk, id, issue, nil, SessionActorJSON(session),
		"Asked as the base build asks?", []byte(`[]`), false, "med", nil, "question", time.Now().UTC(), nil, nil); err != nil {
		t.Fatalf("insert an ask by %s in the base build's statement text: %v", session, err)
	}
	return id
}

type SettleBinds struct {
	State          string
	KeepAnswer     bool
	Answer         []byte
	KeepResolution bool
	Resolution     []byte
	From           string
}

func WithdrawnBinds(t *testing.T) SettleBinds {
	t.Helper()
	resolution, err := json.Marshal(model.AskResolution{Kind: "withdrawn", Reason: "The issue closed.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode a withdrawal: %v", err)
	}
	return SettleBinds{State: "resolved", KeepAnswer: true, Resolution: resolution, From: "open"}
}

func SettleAsk(t *testing.T, runner FrozenRunner, ask string, binds SettleBinds) {
	t.Helper()
	tag, err := runner.Exec(context.Background(), FrozenSettleAsk, ask, binds.State, binds.KeepAnswer, binds.Answer,
		binds.KeepResolution, binds.Resolution, binds.From)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("settle ask %s %s in the base build's statement text: %d rows, %v", ask, binds.State, tag.RowsAffected(), err)
	}
}

func Immediately(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `set constraints all immediate`); err != nil {
		t.Fatalf("run the transaction's deferred triggers now: %v", err)
	}
}

func BeginRowTx(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func CommitTx(t *testing.T, tx pgx.Tx, what string) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

func RaceBehind(t *testing.T, database *store.Store, holder pgx.Tx, what string, call func(ctx context.Context, conn *pgx.Conn) error) <-chan error {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for %s: %v", what, err)
	}
	pid := conn.Conn().PgConn().PID()
	done := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		done <- call(ctx, conn.Conn())
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, what+" to return before its connection goes back", returned)
		conn.Release()
	})
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("%s answered (%v) without queuing behind the held transaction: the row raced nothing", what, answer)
	}
	return done
}

func RequireMoved[K comparable, V any](t *testing.T, before, after map[K]V, equal func(V, V) bool, moved []K) {
	t.Helper()
	var zero V
	at := func(reading map[K]V, key K) V {
		if value, held := reading[key]; held {
			return value
		}
		return zero
	}
	if len(moved) > 0 {
		for _, key := range moved {
			if equal(at(before, key), at(after, key)) {
				t.Fatalf("the row's write left the live answer of %v at %v: the write did not do what the row names", key, at(after, key))
			}
		}
		return
	}
	for _, key := range keyUnion(before, after) {
		if !equal(at(before, key), at(after, key)) {
			t.Fatalf("the row's write, which moves no live answer, moved %v's from %v to %v", key, at(before, key), at(after, key))
		}
	}
}

func keyUnion[K comparable, V any](left, right map[K]V) []K {
	keys := slices.Collect(maps.Keys(left))
	for key := range right {
		if _, held := left[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b K) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return keys
}

func RequireKeptEqualsLive[K comparable, V any](t *testing.T, what, table string, kept, live map[K]V, equal func(V, V) bool) {
	t.Helper()
	var zero V
	var differ []string
	for _, key := range keyUnion(kept, live) {
		got, want := zero, zero
		if value, held := kept[key]; held {
			got = value
		}
		if value, held := live[key]; held {
			want = value
		}
		if !equal(got, want) {
			differ = append(differ, fmt.Sprintf("%v: %s holds %v, the live read answers %v", key, table, got, want))
		}
	}
	if len(differ) > 0 {
		shown := differ[:min(len(differ), 10)]
		t.Fatalf("after %s, %s differs from the live read for %d of %d keys: %s", what, table, len(differ), len(keyUnion(kept, live)), strings.Join(shown, "; "))
	}
	t.Logf("after %s, %s holds every one of the %d keys the live read answers", what, table, len(live))
}

type sessionActivity struct {
	OpenAsks     int
	LastActivity *time.Time
}

func (a sessionActivity) String() string {
	if a.LastActivity == nil {
		return fmt.Sprintf("open_asks=%d last_activity=null", a.OpenAsks)
	}
	return fmt.Sprintf("open_asks=%d last_activity=%s", a.OpenAsks, a.LastActivity.UTC().Format(time.RFC3339Nano))
}

func SameActivity(a, b sessionActivity) bool {
	if a.OpenAsks != b.OpenAsks || (a.LastActivity == nil) != (b.LastActivity == nil) {
		return false
	}
	return a.LastActivity == nil || a.LastActivity.Equal(*b.LastActivity)
}

func LiveActivity(t *testing.T, database *store.Store) map[string]sessionActivity {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select actor->>'id' from events where actor->>'kind' = 'session'
		union
		select author->>'id' from asks where author->>'kind' = 'session'`)
	if err != nil {
		t.Fatalf("list the sessions with events or asks: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the sessions with events or asks: %v", err)
	}
	live := map[string]sessionActivity{}
	counts, err := database.Pool.Query(ctx, frozenAgentOpenAskCounts, ids)
	if err != nil {
		t.Fatalf("run the frozen open-ask count: %v", err)
	}
	for counts.Next() {
		var session string
		var count int
		if err := counts.Scan(&session, &count); err != nil {
			t.Fatalf("read the frozen open-ask count: %v", err)
		}
		live[session] = sessionActivity{OpenAsks: count}
	}
	if counts.Close(); counts.Err() != nil {
		t.Fatalf("read the frozen open-ask count: %v", counts.Err())
	}
	activity, err := database.Pool.Query(ctx, frozenAgentLastActivity, ids)
	if err != nil {
		t.Fatalf("run the frozen last activity: %v", err)
	}
	for activity.Next() {
		var session string
		var at time.Time
		if err := activity.Scan(&session, &at); err != nil {
			t.Fatalf("read the frozen last activity: %v", err)
		}
		counted := live[session]
		counted.LastActivity = &at
		live[session] = counted
	}
	if activity.Close(); activity.Err() != nil {
		t.Fatalf("read the frozen last activity: %v", activity.Err())
	}
	return live
}

func RequireActivityKept(t *testing.T, database *store.Store, what string) {
	t.Helper()
	live := LiveActivity(t, database)
	rows, err := database.Pool.Query(context.Background(), `select session_id, open_asks, last_activity from agent_activity`)
	if err != nil {
		t.Fatalf("after %s, read agent_activity, each session's kept counts: %v", what, err)
	}
	kept := map[string]sessionActivity{}
	for rows.Next() {
		var session string
		var counted sessionActivity
		if err := rows.Scan(&session, &counted.OpenAsks, &counted.LastActivity); err != nil {
			t.Fatalf("after %s, read agent_activity: %v", what, err)
		}
		kept[session] = counted
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("after %s, read agent_activity: %v", what, rows.Err())
	}
	RequireKeptEqualsLive(t, what, AgentActivityTable, kept, live, SameActivity)
}

func ExecAll(t *testing.T, runner FrozenRunner, what string, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := runner.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %s: %v", what, OneLine(statement), err)
		}
	}
}

func ExecNamed(t *testing.T, runner FrozenRunner, what, statement string, arguments ...any) {
	t.Helper()
	if _, err := runner.Exec(context.Background(), statement, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

type StoredRoster struct {
	Present, Answered bool
	Reason            string
	Sessions          []byte
	SentAt            time.Time
}

func ReadStoredRoster(t *testing.T, database *store.Store) StoredRoster {
	t.Helper()
	var stored StoredRoster
	err := database.Pool.QueryRow(context.Background(), `select answered, coalesce(reason, ''), sessions, sent_at from route_roster`).
		Scan(&stored.Answered, &stored.Reason, &stored.Sessions, &stored.SentAt)
	switch {
	case err == nil:
		stored.Present = true
	case err != pgx.ErrNoRows:
		t.Fatalf("read the stored roster: %v", err)
	}
	return stored
}

func RosterSignature(t *testing.T, encoded []byte) []string {
	t.Helper()
	var sessions []envoy.Session
	if err := json.Unmarshal(encoded, &sessions); err != nil {
		t.Fatalf("decode a roster: %v", err)
	}
	slices.SortStableFunc(sessions, func(left, right envoy.Session) int { return strings.Compare(left.SessionID, right.SessionID) })
	signature := make([]string, len(sessions))
	for index, session := range sessions {
		signature[index] = fmt.Sprintf("%s last_seen=%d state=%s title=%q roles=%v", session.SessionID, session.LastSeen, session.State, session.Title, session.Roles)
	}
	return signature
}

func RequireStoredAnswer(t *testing.T, database *store.Store, listened []envoy.Session, after time.Time) StoredRoster {
	t.Helper()
	stored := ReadStoredRoster(t, database)
	if !stored.Present || !stored.Answered || !stored.SentAt.After(after) {
		t.Fatalf("the stored roster is present=%t answered=%t sent at %s, want an answer sent after %s", stored.Present, stored.Answered, stored.SentAt, after)
	}
	if got, want := RosterSignature(t, stored.Sessions), RosterSignature(t, []byte(ListenerAnswer(t, listened))); !slices.Equal(got, want) {
		t.Fatalf("the stored roster is not the answer the row stored: %s", FirstItemDifference(got, want))
	}
	return stored
}

func RequireRosterKept(t *testing.T, database *store.Store, kept StoredRoster, what string) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		with want as (
			select listed->>'session_id' as session_id, (listed->>'last_seen')::bigint as last_seen,
			       listed->>'state' as state, listed as session
			from jsonb_array_elements($1::jsonb) listed
		)
		select coalesce(w.session_id, k.session_id) || ': ' || case
			when k.session_id is null then 'the roster lists it and agent_roster holds no row'
			when w.session_id is null then 'agent_roster holds it and the roster does not list it'
			else format('agent_roster holds last_seen %s, state %s, session %s; the roster lists last_seen %s, state %s, session %s',
			            k.last_seen, k.state, k.session, w.last_seen, w.state, w.session) end
		from want w full join agent_roster k on k.session_id = w.session_id
		where w.session_id is null or k.session_id is null or k.last_seen is distinct from w.last_seen
		   or k.state is distinct from w.state or k.session is distinct from w.session
		order by 1`, kept.Sessions)
	if err != nil {
		t.Fatalf("after %s, compare agent_roster with the newest answered roster: %v", what, err)
	}
	differ, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("after %s, compare agent_roster with the newest answered roster: %v", what, err)
	}
	if len(differ) > 0 {
		t.Fatalf("after %s, agent_roster differs from the newest answered roster (sent %s) on %d sessions: %s",
			what, kept.SentAt.UTC().Format(time.RFC3339Nano), len(differ), strings.Join(differ[:min(len(differ), 10)], "; "))
	}
	var listed []struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(kept.Sessions, &listed); err != nil {
		t.Fatalf("after %s, decode the newest answered roster: %v", what, err)
	}
	distinct := map[string]bool{}
	for _, session := range listed {
		distinct[session.SessionID] = true
	}
	var sent []time.Time
	var counted []int
	var held int
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(sent_at), '{}'), coalesce(array_agg(sessions), '{}'), (select count(*) from agent_roster)
		from agent_roster_state`).Scan(&sent, &counted, &held); err != nil {
		t.Fatalf("after %s, read agent_roster_state: %v", what, err)
	}
	if len(sent) != 1 || !sent[0].Equal(kept.SentAt) {
		t.Fatalf("after %s, agent_roster_state holds %v, want one row naming the roster agent_roster holds, sent %s", what, sent, kept.SentAt.UTC().Format(time.RFC3339Nano))
	}
	if counted[0] != held || counted[0] != len(distinct) {
		t.Fatalf("after %s, agent_roster_state counts %d sessions, want the %d rows agent_roster holds and the %d distinct sessions of the %d the roster sent %s lists",
			what, counted[0], held, len(distinct), len(listed), kept.SentAt.UTC().Format(time.RFC3339Nano))
	}
	t.Logf("after %s, agent_roster holds the %d sessions of the roster sent %s", what, held, kept.SentAt.UTC().Format(time.RFC3339Nano))
}

func RequireRosterEmpty(t *testing.T, database *store.Store, what string) {
	t.Helper()
	var held, states int
	if err := database.Pool.QueryRow(context.Background(), `select (select count(*) from agent_roster), (select count(*) from agent_roster_state)`).
		Scan(&held, &states); err != nil {
		t.Fatalf("after %s, count agent_roster's and agent_roster_state's rows: %v", what, err)
	}
	if held != 0 || states != 0 {
		t.Fatalf("after %s, agent_roster holds %d sessions and agent_roster_state %d rows, want neither: no roster is kept", what, held, states)
	}
}

func DeleteStoredRoster(t *testing.T, database *store.Store) {
	t.Helper()
	ExecAll(t, database.Pool, "delete the seed's roster row", `delete from route_roster`)
	RequireRosterEmpty(t, database, "a delete of the seed's roster row")
}
