package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	projectionAsker  = listseed.SessionID(1)
	projectionQuiet  = listseed.SessionID(4)
	projectionActive = listseed.SessionID(0)
)

const projectionOther = "ses-projection-other"

const (
	frozenAppendEvent = `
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
	frozenInsertAsk = `
		insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, created_at, node_kind, node_address)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	`
	frozenSettleAsk = `
		update asks
		set state = $2,
		    answer = case when $3 then answer else $4::jsonb end,
		    resolution = case when $5 then resolution else $6::jsonb end
		where id = $1::uuid and ($7::text = '' or state = $7::text)
	`
	frozenSetIssueStatus  = `update issues set status = $2, closed_at = case when $2 = 'done' then now() else null end, updated_at = greatest(updated_at, clock_timestamp()) where key = $1`
	frozenRestampClosedAt = `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`
	frozenAskWording = `
	update asks a
	set (question, options, multiple, urgency) = ($2, $3::jsonb, $4, $5)
	where a.id = $1::uuid`
)

const (
	frozenSetEventCreatedAt = `UPDATE events SET created_at = $1::timestamptz WHERE id = $2`
	frozenDateEventsBack    = `UPDATE events SET created_at = created_at - $1::interval WHERE issue_key = $2`
	frozenDateIssueBack     = `UPDATE issues SET created_at = created_at - $1::interval, updated_at = updated_at - $1::interval, last_event_at = last_event_at - $1::interval WHERE key = $2`
	frozenSetMessageCreated = `UPDATE messages SET created_at = $1::timestamptz WHERE id = $2::uuid`
	frozenResetClosure      = `
        WITH RECURSIVE truncated(rel) AS (
          SELECT unnest($1::text[]::regclass[])
          UNION
          SELECT c.conrelid::regclass
            FROM pg_constraint c JOIN truncated ON c.confrelid = truncated.rel
            WHERE c.contype = 'f'
        )
        SELECT array_agg(rel::text ORDER BY rel::text) FROM truncated`
)

func resetDelete(t *testing.T, database *store.Store, tables ...string) {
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

func sessionActorJSON(id string) []byte {
	return []byte(fmt.Sprintf(`{"kind":"session","id":%q}`, id))
}

type frozenRunner interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func appendEventAs(t *testing.T, runner frozenRunner, issue, project, session string) int64 {
	t.Helper()
	var id, seq int64
	var at time.Time
	var logins []byte
	var closed *time.Time
	if err := runner.QueryRow(context.Background(), frozenAppendEvent, nilIfEmpty(issue), nil, nilIfEmpty(project), "child.status",
		sessionActorJSON(session), []byte(`{"seeded":true}`), false).Scan(&id, &seq, &at, &logins, &closed); err != nil {
		t.Fatalf("append an event by %s in the base build's statement text: %v", session, err)
	}
	return id
}

func insertAskAs(t *testing.T, runner frozenRunner, issue, session string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := runner.Exec(context.Background(), frozenInsertAsk, id, issue, nil, sessionActorJSON(session),
		"Asked as the base build asks?", []byte(`[]`), false, "med", nil, "question", time.Now().UTC(), nil, nil); err != nil {
		t.Fatalf("insert an ask by %s in the base build's statement text: %v", session, err)
	}
	return id
}

type settleBinds struct {
	state          string
	keepAnswer     bool
	answer         []byte
	keepResolution bool
	resolution     []byte
	from           string
}

func answeredBinds(t *testing.T) settleBinds {
	t.Helper()
	answer, err := json.Marshal(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	return settleBinds{state: "answered", answer: answer, keepResolution: true, from: "open"}
}

func withdrawnBinds(t *testing.T) settleBinds {
	t.Helper()
	resolution, err := json.Marshal(model.AskResolution{Kind: "withdrawn", Reason: "The issue closed.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode a withdrawal: %v", err)
	}
	return settleBinds{state: "resolved", keepAnswer: true, resolution: resolution, from: "open"}
}

func recordedBinds(t *testing.T) settleBinds {
	t.Helper()
	binds := answeredBinds(t)
	binds.keepResolution, binds.from = false, ""
	return binds
}

func settleAsk(t *testing.T, runner frozenRunner, ask string, binds settleBinds) {
	t.Helper()
	tag, err := runner.Exec(context.Background(), frozenSettleAsk, ask, binds.state, binds.keepAnswer, binds.answer,
		binds.keepResolution, binds.resolution, binds.from)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("settle ask %s %s in the base build's statement text: %d rows, %v", ask, binds.state, tag.RowsAffected(), err)
	}
}

func setIssueStatusAsBase(t *testing.T, runner frozenRunner, issue, status string) {
	t.Helper()
	ctx := context.Background()
	if tag, err := runner.Exec(ctx, frozenSetIssueStatus, issue, status); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set issue %s's status to %s in the base build's statement text: %d rows, %v", issue, status, tag.RowsAffected(), err)
	}
	if status != "done" {
		return
	}
	var closed time.Time
	if err := runner.QueryRow(ctx, frozenRestampClosedAt, issue).Scan(&closed); err != nil {
		t.Fatalf("stamp issue %s's closed_at again in the base build's statement text: %v", issue, err)
	}
}

func immediately(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `set constraints all immediate`); err != nil {
		t.Fatalf("run the transaction's deferred triggers now: %v", err)
	}
}

func beginRowTx(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func commitTx(t *testing.T, tx pgx.Tx, what string) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

func raceBehind(t *testing.T, database *store.Store, holder pgx.Tx, what string, call func(ctx context.Context, conn *pgx.Conn) error) <-chan error {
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

func requireMoved[K comparable, V any](t *testing.T, before, after map[K]V, equal func(V, V) bool, moved []K) {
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

func requireKeptEqualsLive[K comparable, V any](t *testing.T, what, table string, kept, live map[K]V, equal func(V, V) bool) {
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
	openAsks     int
	lastActivity *time.Time
}

func (a sessionActivity) String() string {
	if a.lastActivity == nil {
		return fmt.Sprintf("open_asks=%d last_activity=null", a.openAsks)
	}
	return fmt.Sprintf("open_asks=%d last_activity=%s", a.openAsks, a.lastActivity.UTC().Format(time.RFC3339Nano))
}

func sameActivity(a, b sessionActivity) bool {
	if a.openAsks != b.openAsks || (a.lastActivity == nil) != (b.lastActivity == nil) {
		return false
	}
	return a.lastActivity == nil || a.lastActivity.Equal(*b.lastActivity)
}

func liveActivity(t *testing.T, database *store.Store) map[string]sessionActivity {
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
		live[session] = sessionActivity{openAsks: count}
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
		counted.lastActivity = &at
		live[session] = counted
	}
	if activity.Close(); activity.Err() != nil {
		t.Fatalf("read the frozen last activity: %v", activity.Err())
	}
	return live
}

func requireActivityKept(t *testing.T, database *store.Store, what string) {
	t.Helper()
	live := liveActivity(t, database)
	rows, err := database.Pool.Query(context.Background(), `select session_id, open_asks, last_activity from agent_activity`)
	if err != nil {
		t.Fatalf("after %s, read agent_activity, each session's kept counts: %v", what, err)
	}
	kept := map[string]sessionActivity{}
	for rows.Next() {
		var session string
		var counted sessionActivity
		if err := rows.Scan(&session, &counted.openAsks, &counted.lastActivity); err != nil {
			t.Fatalf("after %s, read agent_activity: %v", what, err)
		}
		kept[session] = counted
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("after %s, read agent_activity: %v", what, rows.Err())
	}
	requireKeptEqualsLive(t, what, agentActivityTable, kept, live, sameActivity)
}

type projectionRig struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	issue     string
	spec      string
	document  string
	askerAsks []string
	otherAsk  string
}

func newProjectionRig(t *testing.T) *projectionRig {
	t.Helper()
	database, _ := rosterTemplate.open(t)
	handler, _, deps := newTestServer(t, testServerOptions{store: database, documentSocket: true})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is a %T, not a *docs.Service", deps.Docs)
	}
	issue := createInteractionIssue(t, handler, "TEST", "The agents projection's issue", "Context\n")
	return &projectionRig{
		handler: handler, database: database, documents: documents,
		issue: issue.Key, spec: issue.PrimaryArtifactID,
		askerAsks: []string{
			openAskAs(t, handler, issue.Key, projectionAsker, "The asker's first?"),
			openAskAs(t, handler, issue.Key, projectionAsker, "The asker's second?"),
		},
		otherAsk: openAskAs(t, handler, issue.Key, projectionOther, "The other session's?"),
	}
}

func (rig *projectionRig) patchIssueStatus(t *testing.T, status string) {
	t.Helper()
	wantStatus(t, "PATCH the issue's status to "+status, dispatchRequest(t, rig.handler, http.MethodPatch,
		"/api/v1/issues/"+rig.issue, map[string]string{"status": status}, "alice"), http.StatusOK)
}

func (rig *projectionRig) writeBlockAsk(t *testing.T) string {
	t.Helper()
	wantStatus(t, "write the ask block", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/edits", map[string]any{
		"actor": map[string]any{"kind": "session", "id": projectionQuiet},
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
	}), http.StatusOK)
	return rig.awaitBlockAsk(t, "decision", "open")
}

func (rig *projectionRig) awaitBlockAsk(t *testing.T, blockID, state string) string {
	t.Helper()
	type reading struct{ ID, State string }
	return testwait.Until(t, fmt.Sprintf("the ask of block %q to stand %s (the ask last read)", blockID, state), func() (reading, bool) {
		var read reading
		err := rig.database.Pool.QueryRow(context.Background(), `
			select id::text, state from asks where block_artifact_id = $1::uuid and block_id = $2
		`, rig.spec, blockID).Scan(&read.ID, &read.State)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatalf("read the ask of block %q: %v", blockID, err)
		}
		return read, err == nil && read.State == state
	}).ID
}

func (rig *projectionRig) settleSpec(t *testing.T, marker string) {
	t.Helper()
	wantStatus(t, "insert the marker block "+marker, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/edits", map[string]any{
		"ops": []map[string]string{{
			"op": "insert", "after": "end", "markdown": ":::ask{#" + marker + " urgency=\"low\" multiple=\"false\"}\nMarker " + marker + "?\n:::\n",
		}},
	}, "alice"), http.StatusOK)
	rig.awaitBlockAsk(t, marker, "open")
}

func (rig *projectionRig) retractBlockAsk(t *testing.T) {
	t.Helper()
	removeBlockAsABrowserDoes(t, rig.documents, rig.spec, "decision")
	rig.settleSpec(t, "after-delete")
	rig.awaitBlockAsk(t, "decision", "resolved")
}

func newestEventOf(t *testing.T, database *store.Store, session string) (newest, oldest int64, newestAt, oldestAt time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (array_agg(id order by created_at desc, id desc))[1], (array_agg(id order by created_at, id))[1],
		       max(created_at), min(created_at)
		from events where actor->>'kind' = 'session' and actor->>'id' = $1
		having count(*) > 1
	`, session).Scan(&newest, &oldest, &newestAt, &oldestAt); err != nil {
		t.Fatalf("read %s's newest and oldest events, at least two of them: %v", session, err)
	}
	return newest, oldest, newestAt, oldestAt
}

func execAll(t *testing.T, runner frozenRunner, what string, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := runner.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %s: %v", what, oneLine(statement), err)
		}
	}
}

func execNamed(t *testing.T, runner frozenRunner, what, statement string, arguments ...any) {
	t.Helper()
	if _, err := runner.Exec(context.Background(), statement, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

type projectionRow struct {
	name  string
	moves []string
	setup func(t *testing.T, rig *projectionRig)
	write func(t *testing.T, rig *projectionRig)
}

func projectionEventRows() []projectionRow {
	ctx := context.Background()
	return []projectionRow{
		{
			name:  "events.Broker.Append: the event of a session's comment",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "the asker's comment", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
					"body": "A session's comment appends its event.", "actor": map[string]any{"kind": "session", "id": projectionAsker},
				}), http.StatusCreated)
			},
		},
		{
			name:  "the base build's append of a session's first event (frozen events.Broker statement)",
			moves: []string{projectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				appendEventAs(t, rig.database.Pool, "", listseed.SecondProject, projectionQuiet)
			},
		},
		{
			name:  "the end-to-end seed's setEventCreatedAt moving a session's newest event before its others",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				newest, _, _, oldestAt := newestEventOf(t, rig.database, projectionAsker)
				if _, err := rig.database.Pool.Exec(ctx, frozenSetEventCreatedAt, oldestAt.Add(-time.Hour).UTC().Format(time.RFC3339Nano), newest); err != nil {
					t.Fatalf("date the asker's newest event before its oldest: %v", err)
				}
			},
		},
		{
			name:  "the end-to-end seed's setEventCreatedAt moving a session's oldest event past its newest",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				_, oldest, newestAt, _ := newestEventOf(t, rig.database, projectionAsker)
				if _, err := rig.database.Pool.Exec(ctx, frozenSetEventCreatedAt, newestAt.Add(time.Hour).UTC().Format(time.RFC3339Nano), oldest); err != nil {
					t.Fatalf("date the asker's oldest event past its newest: %v", err)
				}
			},
		},
		{
			name:  "the end-to-end seed's dateIssueBack dating every event of an issue back",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				for _, statement := range []string{frozenDateEventsBack, frozenDateIssueBack} {
					if _, err := rig.database.Pool.Exec(ctx, statement, "12 minutes", rig.issue); err != nil {
						t.Fatalf("date issue %s back: %v", rig.issue, err)
					}
				}
			},
		},
		{
			name:  "an update of an event's actor, from one session to another",
			moves: []string{projectionAsker, projectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				newest, _, _, _ := newestEventOf(t, rig.database, projectionAsker)
				if tag, err := rig.database.Pool.Exec(ctx, `update events set actor = $2::jsonb where id = $1`, newest, sessionActorJSON(projectionQuiet)); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("give the asker's newest event to the quiet session: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a delete of a session's one event",
			moves: []string{projectionActive},
			write: func(t *testing.T, rig *projectionRig) {
				if tag, err := rig.database.Pool.Exec(ctx, `delete from events where actor->>'kind' = 'session' and actor->>'id' = $1`, projectionActive); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the active session's one event: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "the end-to-end reset's delete of every event and ask (seed.ts)",
			moves: []string{projectionAsker, projectionOther, projectionActive},
			write: func(t *testing.T, rig *projectionRig) { resetDelete(t, rig.database, "events", "asks") },
		},
		{
			name:  "a truncate of events",
			moves: []string{projectionAsker, projectionOther, projectionActive},
			write: func(t *testing.T, rig *projectionRig) {
				execAll(t, rig.database.Pool, "truncate events", `truncate events cascade`)
			},
		},
		{
			name:  "a truncate of asks",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				execAll(t, rig.database.Pool, "truncate asks", `truncate asks cascade`)
			},
		},
	}
}

func projectionAskRows() []projectionRow {
	ctx := context.Background()
	return []projectionRow{
		{
			name:  "an ordinary ask (api/asks.go)",
			moves: []string{projectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				openAskAs(t, rig.handler, rig.issue, projectionQuiet, "An ordinary ask?")
			},
		},
		{
			name:  "an ask on a project document (api/asks.go)",
			moves: []string{projectionQuiet},
			setup: func(t *testing.T, rig *projectionRig) {
				rig.document = createProjectDocument(t, rig.handler, "TEST", "Notes", "# Notes\n").ID
			},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "an ask on the project document", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/asks", map[string]any{
					"question": "Is the document ready?", "actor": map[string]any{"kind": "session", "id": projectionQuiet},
				}), http.StatusCreated)
			},
		},
		{
			name:  "an approval request (api/reviews.go)",
			moves: []string{projectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "request approval of the spec", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{
					"actor": map[string]any{"kind": "session", "id": projectionQuiet},
				}), http.StatusCreated)
			},
		},
		{
			name:  "a document's ask block, which settlement opens (docs/ask_blocks.go)",
			moves: []string{projectionQuiet},
			write: func(t *testing.T, rig *projectionRig) { rig.writeBlockAsk(t) },
		},
		{
			name:  "the base build's insert of an ask and its event (frozen api/asks.go and events.Broker statements)",
			moves: []string{projectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				tx := beginRowTx(t, rig.database)
				insertAskAs(t, tx, rig.issue, projectionQuiet)
				appendEventAs(t, tx, rig.issue, "", projectionQuiet)
				commitTx(t, tx, "the base build's ask")
			},
		},
		{
			name:  "an answer (asks.Settle, through the answer route)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "answer the asker's first ask", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+rig.askerAsks[0]+"/answer", map[string]any{
					"selected": []string{"Yes"},
				}, "alice"), http.StatusOK)
			},
		},
		{
			name:  "a retraction by its asker (asks.Settle, through the resolve route)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "retract the asker's first ask", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+rig.askerAsks[0]+"/resolve", map[string]any{
					"kind": "retracted", "reason": "No longer needed.", "actor": map[string]any{"kind": "session", "id": projectionAsker},
				}), http.StatusOK)
			},
		},
		{
			name:  "the base build's settle of an answer (frozen asks.Settle statement)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				settleAsk(t, rig.database.Pool, rig.askerAsks[0], answeredBinds(t))
			},
		},
		{
			name:  "the catch-up's write of the answer state another build's event recorded (asks.Recorded through asks.Settle's statement)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				settleAsk(t, rig.database.Pool, rig.askerAsks[1], recordedBinds(t))
			},
		},
		{
			name:  "settlement's retraction of an ask whose block left its document (docs/ask_blocks.go)",
			moves: []string{projectionQuiet},
			setup: func(t *testing.T, rig *projectionRig) { rig.writeBlockAsk(t) },
			write: func(t *testing.T, rig *projectionRig) { rig.retractBlockAsk(t) },
		},
		{
			name:  "settlement's restoration of the ask when its block comes back (asks.Restored)",
			moves: []string{projectionQuiet},
			setup: func(t *testing.T, rig *projectionRig) {
				rig.writeBlockAsk(t)
				rig.retractBlockAsk(t)
			},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "restore the ask block", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
				}, "alice"), http.StatusOK)
				rig.settleSpec(t, "after-restore")
				rig.awaitBlockAsk(t, "decision", "open")
			},
		},
		{
			name: "the asked-of write (api/ask_asked_of.go)",
			write: func(t *testing.T, rig *projectionRig) {
				handAskOn(t, rig.handler, rig.askerAsks[0], "bob", "alice")
			},
		},
		{
			name:  "an edit of an ask's wording by its asker (api/asks.go)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				wantStatus(t, "reword the asker's first ask", sessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/asks/"+rig.askerAsks[0], map[string]any{
					"question": "The asker's first, reworded?", "actor": map[string]any{"kind": "session", "id": projectionAsker},
				}), http.StatusOK)
			},
		},
		{
			name: "the decided-wording restoration's write of an ask's wording (docs/decided_wording.go)",
			write: func(t *testing.T, rig *projectionRig) {
				if tag, err := rig.database.Pool.Exec(ctx, frozenAskWording, rig.askerAsks[0], "The decided wording?", []byte(`[]`), false, "high"); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("restore the decided wording: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name: "the graph census' backfill, which marks every ask row of the release before (graphcensus.BackfillAsks)",
			write: func(t *testing.T, rig *projectionRig) {
				if _, err := graphcensus.BackfillAsks(ctx, rig.database); err != nil {
					t.Fatalf("backfill the asks' nodes: %v", err)
				}
			},
		},
		{
			name:  "a delete of a session's open ask on a document",
			moves: []string{listseed.SessionID(23)},
			write: func(t *testing.T, rig *projectionRig) {
				if tag, err := rig.database.Pool.Exec(ctx, `delete from asks where id = $1::uuid`, listseed.ID("ask", 4)); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the seed's ask 4: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
	}
}

func projectionIssueRows() []projectionRow {
	return []projectionRow{
		{
			name:  "an issue's close, withdrawing its open asks in the transaction that stamps closed_at (api/issue_patch.go)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) { rig.patchIssueStatus(t, "done") },
		},
		{
			name:  "an issue's reopen, opening the asks its close withdrew (api/issue_patch.go)",
			moves: []string{projectionAsker, projectionOther},
			setup: func(t *testing.T, rig *projectionRig) { rig.patchIssueStatus(t, "done") },
			write: func(t *testing.T, rig *projectionRig) { rig.patchIssueStatus(t, "todo") },
		},
		{
			name:  "the base build's close of an issue, its status, its withdrawals and its stamp in one transaction (frozen issue_patch.go and asks.Settle statements)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				tx := beginRowTx(t, rig.database)
				setIssueStatusAsBase(t, tx, rig.issue, "done")
				for _, ask := range append(slices.Clone(rig.askerAsks), rig.otherAsk) {
					settleAsk(t, tx, ask, withdrawnBinds(t))
				}
				commitTx(t, tx, "the base build's close")
			},
		},
		{
			name:  "the issue patch's update of status and closed_at alone, leaving its asks open on a closed issue (frozen issue_patch.go statement)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) { setIssueStatusAsBase(t, rig.database.Pool, rig.issue, "done") },
		},
		{
			name:  "the issue patch's update reopening an issue whose asks stayed open (frozen issue_patch.go statement)",
			moves: []string{projectionAsker, projectionOther},
			setup: func(t *testing.T, rig *projectionRig) { setIssueStatusAsBase(t, rig.database.Pool, rig.issue, "done") },
			write: func(t *testing.T, rig *projectionRig) { setIssueStatusAsBase(t, rig.database.Pool, rig.issue, "todo") },
		},
		{
			name:  "an ask answered and its issue closed in one transaction (frozen asks.Settle and issue_patch.go statements)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				tx := beginRowTx(t, rig.database)
				settleAsk(t, tx, rig.askerAsks[0], answeredBinds(t))
				setIssueStatusAsBase(t, tx, rig.issue, "done")
				commitTx(t, tx, "the answer and the close")
			},
		},
	}
}

func projectionRaceRows() []projectionRow {
	return []projectionRow{
		{
			name: "a rolled-back ask and event, whose triggers ran before the rollback",
			write: func(t *testing.T, rig *projectionRig) {
				tx := beginRowTx(t, rig.database)
				insertAskAs(t, tx, rig.issue, projectionQuiet)
				appendEventAs(t, tx, rig.issue, "", projectionQuiet)
				immediately(t, tx)
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatalf("roll the ask back: %v", err)
				}
			},
		},
		{
			name:  "two transactions settling two asks of one session at once (frozen asks.Settle statement)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				holder := beginRowTx(t, rig.database)
				settleAsk(t, holder, rig.askerAsks[0], answeredBinds(t))
				immediately(t, holder)
				var second pgx.Tx
				answered := raceBehind(t, rig.database, holder, "the second settle", func(ctx context.Context, conn *pgx.Conn) error {
					tx, err := conn.Begin(ctx)
					if err != nil {
						return err
					}
					second = tx
					if _, err := tx.Exec(ctx, frozenSettleAsk, rig.askerAsks[1], "resolved", true, nil, false,
						[]byte(`{"kind":"retracted","reason":"","actor":{"kind":"session","id":"`+projectionAsker+`"},"at":"2026-12-01T00:00:00Z"}`), "open"); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `set constraints all immediate`)
					return err
				})
				commitTx(t, holder, "the first settle")
				if err := testwait.Receive(t, "the second settle", answered); err != nil {
					t.Fatalf("the second settle: %v", err)
				}
				commitTx(t, second, "the second settle")
			},
		},
		{
			name:  "a write racing the fill (agent_activity_fill_batch)",
			moves: []string{projectionQuiet, projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				ctx := context.Background()
				execAll(t, rig.database.Pool, "owe the fill every session", `delete from agent_activity`)
				var taken int
				if err := rig.database.Pool.QueryRow(ctx, `select agent_activity_fill_batch(1)`).Scan(&taken); err != nil {
					t.Fatalf("run the fill's first batch: %v", err)
				}
				wantStatus(t, "the quiet session's comment", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
					"body": "Written between two batches of the fill.", "actor": map[string]any{"kind": "session", "id": projectionQuiet},
				}), http.StatusCreated)
				holder := beginRowTx(t, rig.database)
				insertAskAs(t, holder, rig.issue, projectionAsker)
				appendEventAs(t, holder, rig.issue, "", projectionAsker)
				immediately(t, holder)
				answered := raceBehind(t, rig.database, holder, "a batch of the fill", func(ctx context.Context, conn *pgx.Conn) error {
					var taken int
					return conn.QueryRow(ctx, `select agent_activity_fill_batch(100000)`).Scan(&taken)
				})
				commitTx(t, holder, "the write racing the fill")
				if err := testwait.Receive(t, "the batch of the fill that raced the write", answered); err != nil {
					t.Fatalf("the batch of the fill that raced the write: %v", err)
				}
				if _, err := rig.database.FillAgentProjection(ctx); err != nil {
					t.Fatalf("run the boot's fill of the agents projection: %v", err)
				}
			},
		},
	}
}

// TestTheAgentsProjectionAnswersWhatTheLiveReadAnswersAfterEachWrite: after each writer of
// agent_activity's inputs, a pod of the older build, a rollback, two writers at once and the fill
// among them, every session's kept open-ask count and last activity are what the base's live
// reads answer (frozenAgentOpenAskCounts, frozenAgentLastActivity), a session with neither
// holding no row or a row of zeros.
func TestTheAgentsProjectionAnswersWhatTheLiveReadAnswersAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run(asOfCorpusDeriveRowName, func(t *testing.T) {
		t.Parallel()
		database := deriveSmallAsOfCorpus(t)
		live := liveActivity(t, database)
		if live["ses-corpus-1"].openAsks != 1 || live["ses-corpus-1"].lastActivity == nil || live["ses-corpus-2"].lastActivity == nil {
			t.Fatalf("derived corpus live activity = %v, want ses-corpus-1 with 1 open ask and activity and ses-corpus-2 with activity", live)
		}
		requireActivityKept(t, database, asOfCorpusDeriveRowName)
		requireFillCursorEmpty(t, database, "agent_activity_fill")
	})
	rows := slices.Concat(projectionEventRows(), projectionAskRows(), projectionIssueRows(), projectionRaceRows())
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newProjectionRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			before := liveActivity(t, rig.database)
			row.write(t, rig)
			requireMoved(t, before, liveActivity(t, rig.database), sameActivity, row.moves)
			requireActivityKept(t, rig.database, row.name)
		})
	}
}

type rosterListener struct {
	url    string
	answer atomic.Pointer[func(http.ResponseWriter)]
	calls  atomic.Int32
}

func newRosterListener(t *testing.T) *rosterListener {
	t.Helper()
	listener := &rosterListener{}
	listener.fail()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		listener.calls.Add(1)
		(*listener.answer.Load())(w)
	}))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

func (l *rosterListener) answers(t *testing.T, roster []envoy.Session) {
	t.Helper()
	encoded := []byte(listenerAnswer(t, roster))
	answer := func(w http.ResponseWriter) { _, _ = w.Write(encoded) }
	l.answer.Store(&answer)
}

func (l *rosterListener) fail() {
	answer := func(w http.ResponseWriter) { http.Error(w, "the listener is down", http.StatusInternalServerError) }
	l.answer.Store(&answer)
}

func (l *rosterListener) refill() {
	answer := func(w http.ResponseWriter) { answerListRefilling(w, "7") }
	l.answer.Store(&answer)
}

type storedRoster struct {
	present, answered bool
	reason            string
	sessions          []byte
	sentAt            time.Time
}

func readStoredRoster(t *testing.T, database *store.Store) storedRoster {
	t.Helper()
	var stored storedRoster
	err := database.Pool.QueryRow(context.Background(), `select answered, coalesce(reason, ''), sessions, sent_at from route_roster`).
		Scan(&stored.answered, &stored.reason, &stored.sessions, &stored.sentAt)
	switch {
	case err == nil:
		stored.present = true
	case err != pgx.ErrNoRows:
		t.Fatalf("read the stored roster: %v", err)
	}
	return stored
}

func rosterSignature(t *testing.T, encoded []byte) []string {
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

func requireStoredAnswer(t *testing.T, database *store.Store, listened []envoy.Session, after time.Time) storedRoster {
	t.Helper()
	stored := readStoredRoster(t, database)
	if !stored.present || !stored.answered || !stored.sentAt.After(after) {
		t.Fatalf("the stored roster is present=%t answered=%t sent at %s, want an answer sent after %s", stored.present, stored.answered, stored.sentAt, after)
	}
	if got, want := rosterSignature(t, stored.sessions), rosterSignature(t, []byte(listenerAnswer(t, listened))); !slices.Equal(got, want) {
		t.Fatalf("the stored roster is not the answer the row stored: %s", firstItemDifference(got, want))
	}
	return stored
}

func listThrough(t *testing.T, database *store.Store, handler http.Handler) int {
	t.Helper()
	execAll(t, database.Pool, "let the stored roster go stale", `update route_roster set expires_at = now() - interval '1 second'`)
	return dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice").Code
}

func requireRosterKept(t *testing.T, database *store.Store, kept storedRoster, what string) {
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
		order by 1`, kept.sessions)
	if err != nil {
		t.Fatalf("after %s, compare agent_roster with the newest answered roster: %v", what, err)
	}
	differ, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("after %s, compare agent_roster with the newest answered roster: %v", what, err)
	}
	if len(differ) > 0 {
		t.Fatalf("after %s, agent_roster differs from the newest answered roster (sent %s) on %d sessions: %s",
			what, kept.sentAt.UTC().Format(time.RFC3339Nano), len(differ), strings.Join(differ[:min(len(differ), 10)], "; "))
	}
	var listed []struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(kept.sessions, &listed); err != nil {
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
	if len(sent) != 1 || !sent[0].Equal(kept.sentAt) {
		t.Fatalf("after %s, agent_roster_state holds %v, want one row naming the roster agent_roster holds, sent %s", what, sent, kept.sentAt.UTC().Format(time.RFC3339Nano))
	}
	if counted[0] != held || counted[0] != len(distinct) {
		t.Fatalf("after %s, agent_roster_state counts %d sessions, want the %d rows agent_roster holds and the %d distinct sessions of the %d the roster sent %s lists",
			what, counted[0], held, len(distinct), len(listed), kept.sentAt.UTC().Format(time.RFC3339Nano))
	}
	t.Logf("after %s, agent_roster holds the %d sessions of the roster sent %s", what, held, kept.sentAt.UTC().Format(time.RFC3339Nano))
}

func requireRosterEmpty(t *testing.T, database *store.Store, what string) {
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

func rosterWith(roster []envoy.Session, index int, change func(*envoy.Session)) []envoy.Session {
	changed := slices.Clone(roster)
	change(&changed[index])
	return changed
}

// The steps run in turn on one database, each storing over the one before it, as one roster row
// is stored over through a deployment's life.
func TestTheAgentRosterEqualsEachAnsweredRosterStored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, corpus := rosterTemplate.open(t)
	first, second := newRosterListener(t), newRosterListener(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, envoyURL: first.url})
	otherHandler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: second.url})

	kept := readStoredRoster(t, database)
	t.Run("the seed's store, in the base build's statement text (listseed)", func(t *testing.T) {
		if !kept.present || !kept.answered {
			t.Fatalf("the seed stored no answered roster: %+v", kept)
		}
		requireRosterKept(t, database, kept, "the seed's store")
	})
	roster := slices.Clone(corpus.Sessions)
	newest := slices.MaxFunc(roster, func(left, right envoy.Session) int { return cmp.Compare(left.LastSeen, right.LastSeen) }).LastSeen
	answered := func(name string, listener *rosterListener, through http.Handler, listened []envoy.Session) {
		t.Run(name, func(t *testing.T) {
			listener.answers(t, listened)
			if status := listThrough(t, database, through); status != http.StatusOK {
				t.Fatalf("GET /api/v1/agents with the listener answering: status %d, want 200", status)
			}
			kept = requireStoredAnswer(t, database, listened, kept.sentAt)
			requireRosterKept(t, database, kept, name)
		})
		roster = listened
	}
	silent := func(name, reason string, quiet func()) {
		t.Run(name, func(t *testing.T) {
			quiet()
			if status := listThrough(t, database, handler); status != http.StatusServiceUnavailable {
				t.Fatalf("GET /api/v1/agents with the listener silent: status %d, want 503", status)
			}
			if stored := readStoredRoster(t, database); !stored.present || stored.answered || stored.reason != reason || !stored.sentAt.After(kept.sentAt) {
				t.Fatalf("the stored roster is present=%t answered=%t reason=%q sent at %s, want a silence naming %q sent after %s",
					stored.present, stored.answered, stored.reason, stored.sentAt, reason, kept.sentAt)
			}
			requireRosterKept(t, database, kept, name)
		})
	}

	answered("a session joins", first, handler, append(slices.Clone(roster), envoy.Session{
		SessionID: "ses-roster-joined", Title: "Joined", Dir: "/work/joined", MachineID: "machine-joined", Host: "host-joined",
		Roles: []string{}, Capabilities: []string{"btw"}, LastSeen: newest + 1000, State: envoy.StateLive,
	}))
	answered("a session leaves", first, handler, slices.Delete(slices.Clone(roster), 10, 11))
	answered("a heartbeat moves a session's last_seen", first, handler, rosterWith(roster, 20, func(session *envoy.Session) {
		session.LastSeen += int64(90 * time.Second / time.Millisecond)
	}))
	answered("a session turns unresponsive", first, handler, rosterWith(roster, 30, func(session *envoy.Session) {
		session.State = envoy.StateUnresponsive
	}))
	answered("a session's title and roles change", first, handler, rosterWith(roster, 40, func(session *envoy.Session) {
		session.Title, session.Roles = "Retitled", []string{"role-retitled"}
	}))
	silent("a silence", model.RouteReasonUnreachable, first.fail)
	t.Run("the boot's fill over the silence (store.FillAgentProjection)", func(t *testing.T) {
		fillAgentProjection(t, database)
		requireRosterKept(t, database, kept, "the boot's fill over a stored silence")
	})
	silent("a refill", model.RouteReasonRefilling, first.refill)
	answered("the answer after a refill", first, handler, rosterWith(roster, 50, func(session *envoy.Session) {
		session.LastSeen += 1000
	}))
	t.Run("an older call's answer, stored after a newer one (storeRouteRoster)", func(t *testing.T) {
		older := rosterWith(slices.Delete(slices.Clone(roster), 0, 5), 0, func(session *envoy.Session) { session.Title = "From an older call" })
		served.storeRouteRoster(ctx, kept.sentAt.Add(-time.Minute), buildRouteRoster(older))
		if stored := readStoredRoster(t, database); !stored.answered || !stored.sentAt.Equal(kept.sentAt) ||
			!slices.Equal(rosterSignature(t, stored.sessions), rosterSignature(t, kept.sessions)) {
			t.Fatalf("the older call's answer replaced the newer one stored: sent at %s, want %s", stored.sentAt, kept.sentAt)
		}
		requireRosterKept(t, database, kept, "an older call's answer")
	})
	answered("a second process's store", second, otherHandler, rosterWith(slices.Delete(slices.Clone(roster), 60, 62), 70, func(session *envoy.Session) {
		session.LastSeen += 2000
	}))
	answered("the first process's store after the second's", first, handler, rosterWith(roster, 80, func(session *envoy.Session) {
		session.State = envoy.StateUnresponsive
	}))
	t.Run("a store in the base build's statement text", func(t *testing.T) {
		listened := rosterWith(roster, 90, func(session *envoy.Session) { session.LastSeen += 3000 })
		var stored bool
		if err := database.Pool.QueryRow(ctx, frozenStoreRoster, true, []byte(listenerAnswer(t, listened)), databaseNow(t, database.Pool),
			routeRosterTTL.Seconds(), routeRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the roster in the base build's statement text: stored %t, %v", stored, err)
		}
		kept = requireStoredAnswer(t, database, listened, kept.sentAt)
		roster = listened
		requireRosterKept(t, database, kept, "a store in the base build's statement text")
	})
	t.Run("a roster that lists a session twice, in the base build's statement text", func(t *testing.T) {
		listened := append(slices.Clone(roster), roster[100])
		var stored bool
		if err := database.Pool.QueryRow(ctx, frozenStoreRoster, true, []byte(listenerAnswer(t, listened)), databaseNow(t, database.Pool),
			routeRosterTTL.Seconds(), routeRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the roster in the base build's statement text: stored %t, %v", stored, err)
		}
		kept = requireStoredAnswer(t, database, listened, kept.sentAt)
		requireRosterKept(t, database, kept, "a roster that lists a session twice")
	})
	warmRecovers := func(name, remove string) {
		t.Run(name, func(t *testing.T) {
			execAll(t, database.Pool, name, remove)
			requireRosterEmpty(t, database, name)
			before := first.calls.Load()
			first.answers(t, roster)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=1", nil, "alice")
			if got := first.calls.Load() - before; got != 1 {
				t.Errorf("the same warm server made %d listener calls after %s, want 1", got, name)
			}
			if response.Code != http.StatusOK {
				t.Errorf("GET /api/v2/agents after %s: status %d: %s, want 200", name, response.Code, response.Body.String())
			}
			kept = requireStoredAnswer(t, database, roster, kept.sentAt)
			requireRosterKept(t, database, kept, "the same warm server's recovery after "+name)
		})
	}
	warmRecovers("a delete of the roster row, read by a warm process", `delete from route_roster`)
	t.Run("a delete of the roster row", func(t *testing.T) {
		execAll(t, database.Pool, "delete the roster row", `delete from route_roster`)
		kept = storedRoster{}
		requireRosterEmpty(t, database, "a delete of the roster row")
	})
	third := newRosterListener(t)
	newHandler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: third.url})
	answered("a new process's first store after the delete", third, newHandler, roster)
	warmRecovers("a truncate of the roster row, read by a warm process", `truncate route_roster cascade`)
}

func fillAgentProjection(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.FillAgentProjection(context.Background()); err != nil {
		t.Fatalf("run the boot's fill of the agents projection: %v", err)
	}
}

func deleteStoredRoster(t *testing.T, database *store.Store) {
	t.Helper()
	execAll(t, database.Pool, "delete the seed's roster row", `delete from route_roster`)
	requireRosterEmpty(t, database, "a delete of the seed's roster row")
}

func storeRosterBeforeItsTrigger(t *testing.T, database *store.Store, answered bool, roster []envoy.Session) time.Time {
	t.Helper()
	sessions, reason := []byte("[]"), model.RouteReasonUnreachable
	if answered {
		sessions, reason = []byte(listenerAnswer(t, roster)), ""
	}
	sent := databaseNow(t, database.Pool)
	tx := beginRowTx(t, database)
	execAll(t, tx, "turn the roster's trigger off", `alter table route_roster disable trigger agent_roster_kept`)
	var stored bool
	if err := tx.QueryRow(context.Background(), frozenStoreRoster, answered, sessions, sent,
		routeRosterTTL.Seconds(), routeRosterSilenceTTL.Seconds(), reason, "").Scan(&stored); err != nil || !stored {
		t.Fatalf("store the roster (answered %t) with its trigger off: stored %t, %v", answered, stored, err)
	}
	execAll(t, tx, "turn the roster's trigger on", `alter table route_roster enable trigger agent_roster_kept`)
	commitTx(t, tx, "the roster stored with its trigger off")
	return sent
}

func rosterStateVersion(t *testing.T, database *store.Store) string {
	t.Helper()
	var version string
	if err := database.Pool.QueryRow(context.Background(), `select xmin::text from agent_roster_state`).Scan(&version); err != nil {
		t.Fatalf("read agent_roster_state's row version: %v", err)
	}
	return version
}

func fillBehind(t *testing.T, database *store.Store, holder pgx.Tx) (uint32, <-chan error) {
	t.Helper()
	ctx := context.Background()
	filled := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, err := database.FillAgentProjection(ctx)
		filled <- err
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the boot's fill to return before its database goes", returned)
	})
	type reading struct {
		Running []uint32
		Queued  uint32
	}
	var answer error
	answered := false
	queued := testwait.Until(t, "the boot's copy of the roster to queue behind the held transaction, or the fill to answer (the sessions running the copy)", func() (reading, bool) {
		select {
		case answer = <-filled:
			answered = true
			return reading{}, true
		default:
		}
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity where datname = current_database() and query = 'select agent_roster_fill()'`)
		if err != nil {
			t.Fatalf("read the sessions copying the roster: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions copying the roster: %v", err)
		}
		for _, pid := range pids {
			behind, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if behind {
				return reading{Running: pids, Queued: pid}, true
			}
		}
		return reading{Running: pids}, false
	}).Queued
	if answered {
		t.Fatalf("the boot's fill answered (%v) without queuing behind the held transaction: it raced nothing", answer)
	}
	return queued, filled
}

// TestTheBootsFillKeepsTheRosterStoredBeforeTheTrigger: over a roster row stored before the
// trigger on route_roster existed, the boot's fill (store.FillAgentProjection) makes agent_roster
// that row's sessions and agent_roster_state its sent_at and the number of those sessions; over no
// roster row, or a silence, it keeps nothing; and a second run writes nothing. A newer store races
// the fill in both orders: when the store holds the roster row as the fill starts, and when the
// fill holds the roster row as the store starts. In each, both tables hold the newer roster and its
// count once both have ended, never the older roster the fill found.
func TestTheBootsFillKeepsTheRosterStoredBeforeTheTrigger(t *testing.T) {
	t.Parallel()
	t.Run("no roster, a silence, an answer and a second run, in turn", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		deleteStoredRoster(t, database)
		t.Run("no roster stored", func(t *testing.T) {
			fillAgentProjection(t, database)
			requireRosterEmpty(t, database, "the boot's fill over no stored roster")
		})
		var silenceSent time.Time
		t.Run("a silence stored before the trigger", func(t *testing.T) {
			silenceSent = storeRosterBeforeItsTrigger(t, database, false, nil)
			fillAgentProjection(t, database)
			requireRosterEmpty(t, database, "the boot's fill over a silence stored before the trigger")
		})
		var kept storedRoster
		t.Run("an answer stored before the trigger", func(t *testing.T) {
			storeRosterBeforeItsTrigger(t, database, true, corpus.Sessions)
			kept = requireStoredAnswer(t, database, corpus.Sessions, silenceSent)
			requireRosterEmpty(t, database, "an answer stored with the trigger off")
			fillAgentProjection(t, database)
			requireRosterKept(t, database, kept, "the boot's fill over an answer stored before the trigger")
		})
		t.Run("a second run of the fill", func(t *testing.T) {
			before := rosterStateVersion(t, database)
			fillAgentProjection(t, database)
			requireRosterKept(t, database, kept, "a second run of the boot's fill")
			if after := rosterStateVersion(t, database); after != before {
				t.Fatalf("a second run of the boot's fill wrote agent_roster_state again (row version %s, was %s), want no write: it already holds the stored roster", after, before)
			}
		})
	})
	t.Run("a newer store holding the roster row as the fill starts", func(t *testing.T) {
		t.Parallel()
		database, corpus := rosterTemplate.open(t)
		deleteStoredRoster(t, database)
		olderSent := storeRosterBeforeItsTrigger(t, database, true, corpus.Sessions)
		newer := changedRoster(corpus.Sessions, "newer")
		holder := beginRowTx(t, database)
		var stored bool
		if err := holder.QueryRow(context.Background(), storeRouteRosterQuery, true, []byte(listenerAnswer(t, newer)), olderSent.Add(time.Second),
			routeRosterTTL.Seconds(), routeRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the newer roster in the held transaction: stored %t, %v", stored, err)
		}
		_, filled := fillBehind(t, database, holder)
		commitTx(t, holder, "the newer store")
		if err := testwait.Receive(t, "the boot's fill that waited for the newer store", filled); err != nil {
			t.Fatalf("run the boot's fill of the agents projection: %v", err)
		}
		kept := requireStoredAnswer(t, database, newer, olderSent)
		requireRosterKept(t, database, kept, "the boot's fill that waited for a newer store")
	})
	t.Run("the fill holding the roster row as a newer store starts", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database, corpus := rosterTemplate.open(t)
		seed := readStoredRoster(t, database)
		olderSent := storeRosterBeforeItsTrigger(t, database, true, changedRoster(corpus.Sessions, "older"))
		requireRosterKept(t, database, seed, "an older roster stored with the trigger off over the seed's")
		newer := changedRoster(corpus.Sessions, "newer")
		encoded := []byte(listenerAnswer(t, newer))
		holder := beginRowTx(t, database)
		execAll(t, holder, "lock agent_roster_state's row", `select sent_at from agent_roster_state for update`)
		fillPID, filled := fillBehind(t, database, holder)
		pids := make(chan uint32, 1)
		stored := raceBehind(t, database, holder, "the newer store", func(ctx context.Context, conn *pgx.Conn) error {
			pids <- conn.PgConn().PID()
			var ok bool
			return conn.QueryRow(ctx, storeRouteRosterQuery, true, encoded, olderSent.Add(time.Second),
				routeRosterTTL.Seconds(), routeRosterSilenceTTL.Seconds(), "", "").Scan(&ok)
		})
		storePID := testwait.Receive(t, "the newer store's backend", pids)
		var tuples []string
		var behindFill bool
		if err := holder.QueryRow(ctx, `
			select coalesce(array_agg(relation::regclass::text) filter (where locktype = 'tuple'), '{}'), $2 = any(pg_blocking_pids($1))
			from pg_locks where pid = $1`, storePID, fillPID).Scan(&tuples, &behindFill); err != nil {
			t.Fatalf("read the newer store's locks: %v", err)
		}
		if !behindFill || !slices.Equal(tuples, []string{"route_roster"}) {
			t.Errorf("the newer store waits behind the fill: %t, for rows of %v; want it to wait behind the fill for the roster row the fill holds", behindFill, tuples)
		}
		commitTx(t, holder, "the lock on agent_roster_state's row")
		if err := testwait.Receive(t, "the boot's fill the newer store waited for", filled); err != nil {
			t.Fatalf("run the boot's fill of the agents projection: %v", err)
		}
		if err := testwait.Receive(t, "the newer store that waited for the fill", stored); err != nil {
			t.Fatalf("store the newer roster: %v", err)
		}
		kept := requireStoredAnswer(t, database, newer, olderSent)
		requireRosterKept(t, database, kept, "a newer store that waited for the boot's fill")
	})
}
