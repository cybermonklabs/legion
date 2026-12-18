package api

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// baseBrokerAppendSQL is the append statement of this change's base build, the head at
// ce147575 (internal/dispatch/events/broker.go, QueueAppendWithLogins, for an event that carries
// no thread logins, no owner sequence and no closed_at), frozen as a pod of that build sends it
// during a roll: it advances issues.last_seq, last_event_at, last_event_at_seq and updated_at, and
// writes nothing to issue_last_event, which migration 20261203094525's insert trigger then keeps.
//
//go:embed testdata/broker-append-ce147575.sql
var baseBrokerAppendSQL string

// TestTheIssuesLastEventIDIsTheNewestEventOfEachWriter holds issue_last_event to its contract
// after every kind of write: for every issue, its row's last_event_id equals
// max(id) of its events and its row's project_key is the issue's, or the issue has no
// row when it has no event. The writes are the API's create, comment, status change, priority
// change and parent change, the broker's append, the base build's append statement (an older
// build during a roll, through the insert trigger), a bare insert, a COPY of explicit ids out of
// order, several events of one issue in one transaction, a rolled-back append, two owners at once,
// ownerless and project events, a delete of an issue's newest event and of its only event, and a
// truncate of the log.
func TestTheIssuesLastEventIDIsTheNewestEventOfEachWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := newTestServer(t, testServerOptions{})

	createTestProject(t, handler, "PA")

	createIssue := func(title string) model.Issue {
		t.Helper()
		return createdIssue(t, fmt.Sprintf("create issue %q", title), createIssueUnder(t, handler, "PA", title, "", nil))
	}
	patchIssue := func(t *testing.T, key string, body map[string]any) {
		t.Helper()
		succeeded(t, fmt.Sprintf("PATCH %s %v", key, body), dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"))
	}

	issueA := createIssue("Issue A")
	issueB := createIssue("Issue B")
	parent1 := createIssue("Parent 1")
	parent2 := createIssue("Parent 2")
	onlyOneEvent := createIssue("Single event issue")

	// One issue with no events at all, so every row verifies null for issues with no event.
	const noEventKey = "PA-999"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'PA', 999, 'Issue with no events', '{"kind":"user","id":"alice"}', 'z')
	`, noEventKey); err != nil {
		t.Fatalf("insert eventless issue: %v", err)
	}

	alice := model.Actor{Kind: "user", ID: "alice"}

	appendViaBroker := func(t *testing.T, tx pgx.Tx, e model.Event) model.Event {
		t.Helper()
		if err := deps.Events.LockOwners(ctx, tx, e); err != nil {
			t.Fatalf("lock owners: %v", err)
		}
		appended, err := deps.Events.Append(ctx, tx, e)
		if err != nil {
			t.Fatalf("broker append: %v", err)
		}
		return appended
	}

	readLastEventIDs := func(t *testing.T) map[string]*int64 {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select i.key, l.last_event_id
			from issues i
			left join issue_last_event l on l.key = i.key
		`)
		if err != nil {
			t.Fatalf("read issue_last_event: %v", err)
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct {
			key string
			id  *int64
		}, error) {
			var read struct {
				key string
				id  *int64
			}
			err := row.Scan(&read.key, &read.id)
			return read, err
		})
		if err != nil {
			t.Fatalf("scan issue_last_event: %v", err)
		}
		ids := map[string]*int64{}
		for _, read := range got {
			ids[read.key] = read.id
		}
		return ids
	}
	newest := func(t *testing.T, key string) int64 {
		t.Helper()
		id := readLastEventIDs(t)[key]
		if id == nil {
			t.Fatalf("%s has no row of issue_last_event", key)
		}
		return *id
	}

	assertAllIssuesMatchEvents := func(t *testing.T) {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select i.key, l.last_event_id,
			       (select max(e.id) from events e where e.issue_key = i.key) as want_id,
			       l.key is null or l.project_key = i.project_key as project_holds
			from issues i
			left join issue_last_event l on l.key = i.key
			order by i.key
		`)
		if err != nil {
			t.Fatalf("compare issue_last_event with events: %v", err)
		}
		defer rows.Close()
		var checked int
		for rows.Next() {
			var key string
			var got, want *int64
			var projectHolds bool
			if err := rows.Scan(&key, &got, &want, &projectHolds); err != nil {
				t.Fatalf("scan comparison row: %v", err)
			}
			checked++
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("issue %s: last_event_id = %s, want %s", key, formatNullableInt64(got), formatNullableInt64(want))
			}
			if !projectHolds {
				t.Fatalf("issue %s: its row of issue_last_event names another project than the issue's", key)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate comparison rows: %v", err)
		}
		if checked == 0 {
			t.Fatal("checked 0 issues")
		}
	}

	assertEqualSnapshots := func(t *testing.T, what string, before, after map[string]*int64) {
		t.Helper()
		if len(before) != len(after) {
			t.Fatalf("%s: issue count changed from %d to %d", what, len(before), len(after))
		}
		for key, want := range before {
			got := after[key]
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("%s: issue %s moved from %s to %s", what, key, formatNullableInt64(want), formatNullableInt64(got))
			}
		}
	}

	rows := []struct {
		name string
		act  func(t *testing.T)
	}{
		{
			name: "create",
			act: func(t *testing.T) {
				created := createIssue("Created issue")
				if got, want := newest(t, created.Key), newestEventOf(t, ctx, database.Pool, created.Key); got != want {
					t.Fatalf("after create, %s last_event_id = %d, want %d", created.Key, got, want)
				}
			},
		},
		{
			name: "status change",
			act: func(t *testing.T) {
				before := newest(t, issueB.Key)
				patchIssue(t, issueB.Key, map[string]any{"status": "in_progress"})
				if got := newest(t, issueB.Key); got <= before {
					t.Fatalf("after a status change, %s last_event_id = %d, want > %d", issueB.Key, got, before)
				}
			},
		},
		{
			name: "priority change",
			act: func(t *testing.T) {
				before := newest(t, issueB.Key)
				patchIssue(t, issueB.Key, map[string]any{"priority": 1})
				if got := newest(t, issueB.Key); got <= before {
					t.Fatalf("after a priority change, %s last_event_id = %d, want > %d", issueB.Key, got, before)
				}
			},
		},
		{
			name: "broker append",
			act: func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				key := issueA.Key
				appended := appendViaBroker(t, tx, model.Event{
					IssueKey: &key,
					Type:     "issue.updated",
					Actor:    alice,
					Payload:  map[string]any{"title": "Broker append"},
				})
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				if got := newest(t, issueA.Key); got != appended.ID {
					t.Fatalf("after broker append, %s last_event_id = %d, want %d", issueA.Key, got, appended.ID)
				}
			},
		},
		{
			name: "base build append statement",
			act: func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				var id int64
				var seq int
				var createdAt time.Time
				var threadLogins, issueList []byte
				var closedAt *time.Time
				if err := tx.QueryRow(ctx, baseBrokerAppendSQL,
					issueA.Key, nil, nil,
					"issue.updated", `{"kind":"user","id":"alice"}`, `{"title":"Older pod"}`, false, false,
				).Scan(&id, &seq, &createdAt, &threadLogins, &closedAt, &issueList); err != nil {
					t.Fatalf("run frozen base append: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				if got := newest(t, issueA.Key); got != id {
					t.Fatalf("after base build append, %s last_event_id = %d, want %d", issueA.Key, got, id)
				}
			},
		},
		{
			name: "bare insert",
			act: func(t *testing.T) {
				var id int64
				if err := database.Pool.QueryRow(ctx, `
					insert into events (issue_key, seq, type, actor, payload, notify)
					values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
					        'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
					returning id
				`, issueB.Key).Scan(&id); err != nil {
					t.Fatalf("bare insert: %v", err)
				}
				if _, err := database.Pool.Exec(ctx, `
					update issues set last_seq = (select max(seq) from events where issue_key = $1)
					where key = $1
				`, issueB.Key); err != nil {
					t.Fatalf("sync last_seq: %v", err)
				}
				if got := newest(t, issueB.Key); got != id {
					t.Fatalf("after bare insert, %s last_event_id = %d, want %d", issueB.Key, got, id)
				}
			},
		},
		{
			name: "COPY with explicit ids out of order",
			act: func(t *testing.T) {
				var headID int64
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&headID); err != nil {
					t.Fatalf("read max event id: %v", err)
				}
				var seqA, seqB int
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from events where issue_key = $1`, issueA.Key).Scan(&seqA); err != nil {
					t.Fatalf("read max seq A: %v", err)
				}
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from events where issue_key = $1`, issueB.Key).Scan(&seqB); err != nil {
					t.Fatalf("read max seq B: %v", err)
				}
				highA, lowA, lowB, highB := headID+200, headID+150, headID+110, headID+250
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin copy tx: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"},
					[]string{"id", "issue_key", "seq", "type", "actor", "payload", "notify"},
					pgx.CopyFromRows([][]any{
						{highA, issueA.Key, seqA + 1, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
						{lowA, issueA.Key, seqA + 2, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
						{lowB, issueB.Key, seqB + 1, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
						{highB, issueB.Key, seqB + 2, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
					})); err != nil {
					t.Fatalf("copy events: %v", err)
				}
				if _, err := tx.Exec(ctx, `
					update issues set last_seq = greatest(last_seq, (select max(seq) from events where issue_key = issues.key))
					where key = any($1::text[])
				`, []string{issueA.Key, issueB.Key}); err != nil {
					t.Fatalf("sync last_seq after copy: %v", err)
				}
				if _, err := tx.Exec(ctx, `select setval('events_id_seq', (select max(id) from events))`); err != nil {
					t.Fatalf("advance events_id_seq: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit copy tx: %v", err)
				}
				if got := newest(t, issueA.Key); got != highA {
					t.Fatalf("after out-of-order COPY, %s last_event_id = %d, want %d", issueA.Key, got, highA)
				}
				if got := newest(t, issueB.Key); got != highB {
					t.Fatalf("after out-of-order COPY, %s last_event_id = %d, want %d", issueB.Key, got, highB)
				}
			},
		},
		{
			name: "several events of one issue in one transaction",
			act: func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				key := issueA.Key
				var last model.Event
				for i := range 3 {
					last = appendViaBroker(t, tx, model.Event{IssueKey: &key, Type: "issue.updated", Actor: alice, Payload: map[string]any{"step": i}})
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				if got := newest(t, issueA.Key); got != last.ID {
					t.Fatalf("after 3 events in one tx, %s last_event_id = %d, want %d", issueA.Key, got, last.ID)
				}
			},
		},
		{
			name: "rolled-back append",
			act: func(t *testing.T) {
				before := readLastEventIDs(t)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				key := issueA.Key
				_ = appendViaBroker(t, tx, model.Event{IssueKey: &key, Type: "issue.updated", Actor: alice, Payload: map[string]any{"rolled_back": true}})
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("rollback: %v", err)
				}
				assertEqualSnapshots(t, "rolled-back append", before, readLastEventIDs(t))
			},
		},
		{
			name: "two owners appending at once",
			act: func(t *testing.T) {
				txA, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin txA: %v", err)
				}
				defer func() { _ = txA.Rollback(ctx) }()
				keyA := issueA.Key
				eventA := appendViaBroker(t, txA, model.Event{IssueKey: &keyA, Type: "issue.updated", Actor: alice, Payload: map[string]any{"owner": "A"}})

				bDone := make(chan model.Event, 1)
				bErr := make(chan error, 1)
				go func() {
					txB, err := database.Pool.Begin(ctx)
					if err != nil {
						bErr <- err
						return
					}
					defer func() { _ = txB.Rollback(ctx) }()
					keyB := issueB.Key
					ev := model.Event{IssueKey: &keyB, Type: "issue.updated", Actor: alice, Payload: map[string]any{"owner": "B"}}
					if err := deps.Events.LockOwners(ctx, txB, ev); err != nil {
						bErr <- err
						return
					}
					appended, err := deps.Events.Append(ctx, txB, ev)
					if err != nil {
						bErr <- err
						return
					}
					if err := txB.Commit(ctx); err != nil {
						bErr <- err
						return
					}
					bDone <- appended
				}()

				select {
				case err := <-bErr:
					t.Fatalf("concurrent owner B append: %v", err)
				case eventB := <-bDone:
					if eventB.ID <= eventA.ID {
						t.Fatalf("expected owner B event id (%d) > owner A event id (%d)", eventB.ID, eventA.ID)
					}
					if err := txA.Commit(ctx); err != nil {
						t.Fatalf("commit txA: %v", err)
					}
					if got := newest(t, issueA.Key); got != eventA.ID {
						t.Fatalf("owner A last_event_id = %d, want %d", got, eventA.ID)
					}
					if got := newest(t, issueB.Key); got != eventB.ID {
						t.Fatalf("owner B last_event_id = %d, want %d", got, eventB.ID)
					}
				case <-testwait.Context(t).Done():
					t.Fatal("timed out waiting for concurrent owner B append")
				}
			},
		},
		{
			name: "issue-owned document, comment, ask and message",
			act: func(t *testing.T) {
				prev := newest(t, issueA.Key)
				for _, write := range []struct {
					name     string
					response func() *httptest.ResponseRecorder
				}{
					{"document upload", func() *httptest.ResponseRecorder {
						return multipartRequest(t, handler, "/api/v1/issues/"+issueA.Key+"/artifacts",
							map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("# Notes"), "alice")
					}},
					{"comment", func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueA.Key+"/comments", map[string]string{"body": "A comment"}, "alice")
					}},
					{"ask", func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueA.Key+"/asks", map[string]string{"question": "Proceed?"}, "alice")
					}},
					{"message", func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueA.Key+"/messages", map[string]string{"body": "A message"}, "alice")
					}},
				} {
					if resp := write.response(); resp.Code != http.StatusCreated {
						t.Fatalf("%s: status=%d body=%s", write.name, resp.Code, resp.Body.String())
					}
					got := newest(t, issueA.Key)
					if got <= prev {
						t.Fatalf("after the %s, %s last_event_id = %d, want > %d", write.name, issueA.Key, got, prev)
					}
					prev = got
				}
			},
		},
		{
			name: "parent change: child.added and child.removed on parent",
			act: func(t *testing.T) {
				beforeP1, beforeP2 := newest(t, parent1.Key), newest(t, parent2.Key)
				child := createIssue("Child")
				patchIssue(t, child.Key, map[string]any{"parent": parent1.Key})
				afterAddP1 := newest(t, parent1.Key)
				if afterAddP1 <= beforeP1 {
					t.Fatalf("after child.added, %s last_event_id = %d, want > %d", parent1.Key, afterAddP1, beforeP1)
				}
				patchIssue(t, child.Key, map[string]any{"parent": parent2.Key})
				afterRemoveP1, afterAddP2 := newest(t, parent1.Key), newest(t, parent2.Key)
				if afterRemoveP1 <= afterAddP1 || afterAddP2 <= beforeP2 {
					t.Fatalf("after a reparent, %s last_event_id = %d (want > %d), %s = %d (want > %d)",
						parent1.Key, afterRemoveP1, afterAddP1, parent2.Key, afterAddP2, beforeP2)
				}
				patchIssue(t, child.Key, map[string]any{"parent": nil})
				if got := newest(t, parent2.Key); got <= afterAddP2 {
					t.Fatalf("after child.removed on clear, %s last_event_id = %d, want > %d", parent2.Key, got, afterAddP2)
				}
			},
		},
		{
			name: "ownerless and project-owned events move no issue",
			act: func(t *testing.T) {
				before := readLastEventIDs(t)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				projectKey := "PA"
				_ = appendViaBroker(t, tx, model.Event{ProjectKey: &projectKey, Type: "project.updated", Actor: alice, Payload: map[string]any{"name": "Project A"}})
				_ = appendViaBroker(t, tx, model.Event{Type: "priority.updated", Actor: alice, Payload: model.PriorityEventPayload{ID: "p-ownerless", Change: model.PriorityChanged}})
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into events (project_key, seq, type, actor, payload, notify)
					values ('PA', (select coalesce(max(seq), 0) + 1 from events where project_key = 'PA'),
					        'project.updated', '{"kind":"user","id":"alice"}', '{}', false),
					       (null, 0, 'priority.updated', '{"kind":"user","id":"alice"}', '{"id":"p-bare","change":"changed"}', false)
				`); err != nil {
					t.Fatalf("bare insert ownerless/project events: %v", err)
				}
				assertEqualSnapshots(t, "ownerless and project-owned events", before, readLastEventIDs(t))
			},
		},
		{
			name: "delete of newest event moves value to prior event or null",
			act: func(t *testing.T) {
				var priorID int64
				if err := database.Pool.QueryRow(ctx, `
					select id from events where issue_key = $1 order by id desc offset 1 limit 1
				`, issueA.Key).Scan(&priorID); err != nil {
					t.Fatalf("find prior event of %s: %v", issueA.Key, err)
				}
				if _, err := database.Pool.Exec(ctx, `
					delete from events where id = (select max(id) from events where issue_key = $1)
				`, issueA.Key); err != nil {
					t.Fatalf("delete newest event of %s: %v", issueA.Key, err)
				}
				if got := newest(t, issueA.Key); got != priorID {
					t.Fatalf("after deleting newest event of %s, last_event_id = %d, want %d", issueA.Key, got, priorID)
				}
				if _, err := database.Pool.Exec(ctx, `delete from events where issue_key = $1`, onlyOneEvent.Key); err != nil {
					t.Fatalf("delete only event of %s: %v", onlyOneEvent.Key, err)
				}
				if got := readLastEventIDs(t)[onlyOneEvent.Key]; got != nil {
					t.Fatalf("after deleting only event of %s, last_event_id = %s, want null", onlyOneEvent.Key, formatNullableInt64(got))
				}
			},
		},
		{
			name: "truncate events restart identity cascade",
			act: func(t *testing.T) {
				if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
					t.Fatalf("truncate events: %v", err)
				}
				for key, id := range readLastEventIDs(t) {
					if id != nil {
						t.Fatalf("after truncate, issue %s last_event_id = %d, want null", key, *id)
					}
				}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			row.act(t)
			assertAllIssuesMatchEvents(t)
		})
	}
}

// newestEventOf is the largest id of key's events, read from events.
func newestEventOf(t *testing.T, ctx context.Context, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(ctx, `select max(id) from events where issue_key = $1`, key).Scan(&id); err != nil {
		t.Fatalf("read the newest event of %s: %v", key, err)
	}
	return id
}

func formatNullableInt64(v *int64) string {
	if v == nil {
		return "null"
	}
	return strconv.FormatInt(*v, 10)
}

// lastUpdateRow is an issue of the lists' oracle (TestTheLastUpdateListsAnswerTheNewestEventOrder):
// its key, project and status, and the largest id of its events read from events, 0 for none.
type lastUpdateRow struct {
	key, project, status string
	newest               int64
}

// lastUpdateGroups are the four groupings of sort=-updated the web list sends.
var lastUpdateGroups = []string{"none", "project", "status", "priority"}

// TestTheLastUpdateListsAnswerTheNewestEventOrder holds the four sort=-updated lists of
// GET /api/v2/issues (no group, and grouped by project, status and priority) to the order of each
// issue's newest event read straight from events, with no read of issue_last_event, then the key
// in byte order, an issue with no event last in its group, and to the cut rule: a reader who may
// not see project CC gets no item of it, a total that counts none of it, and pages whose
// boundaries the issues of CC, newest of all, do not move. Every list is read whole by offset and
// by position, two issues a page, and each item's last_event_id is its issue's row of
// issue_last_event (null for none), whichever order the page read.
//
// The ungrouped and project lists walk issue_last_event and read the issues with no event after
// the walk, in every state: a process serves only once its boot filled the table. The status and
// priority lists read in each state their readiness can be in, told apart by a copy of
// last_event_id on issue_resolved that differs from its source:
//
//   - With the fill of issue_resolved's copies done (a fresh database's progress row reads done),
//     they walk the copies, which equal their sources.
//   - With its row owed, they sort the filtered rows by issue_last_event: a copy made wrong then
//     changes no answer.
//   - With its row done again, in the next statement, the status and priority lists walk the wrong
//     copy and place its issue by it, while the ungrouped and project lists still place it by its
//     row of issue_last_event; each list would place the issue elsewhere by the other value. A
//     position names the last_event_id an item answers, which the walk of a wrong copy does not
//     order by, so the status and priority lists are read by offset alone in this state.
//   - A new id in the issue's row of issue_last_event, unlike its copy, fires
//     issue_last_event_issue_resolved, which writes the copy at the statement's commit, and all
//     four lists place the issue by the new id.
//
// So the read of the progress row and of the page is one statement, and no process keeps an answer
// of it.
func TestTheLastUpdateListsAnswerTheNewestEventOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "AA", "BB", "CC")
	var keys []string
	for index := range 9 {
		project := []string{"AA", "BB", "CC"}[index%3]
		keys = append(keys, viewIssue(t, handler, project, fmt.Sprintf("%s issue %d", project, index), "bob"))
	}
	// Later writes move some issues ahead, the hidden project's among them, and set statuses.
	for _, key := range []string{keys[0], keys[2], keys[4], keys[8]} {
		if resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]string{"body": "Later"}, "alice"); resp.Code != http.StatusCreated {
			t.Fatalf("comment on %s: %d %s", key, resp.Code, resp.Body.String())
		}
	}
	for _, key := range []string{keys[1], keys[3], keys[5]} {
		if resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, "alice"); resp.Code != http.StatusOK {
			t.Fatalf("move %s: %d %s", key, resp.Code, resp.Body.String())
		}
	}
	// An issue with no event in a project the reader sees, and one in the project it does not.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, status)
		values ('AA-90', 'AA', 90, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo'),
		       ('CC-90', 'CC', 90, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo')
	`); err != nil {
		t.Fatalf("insert the issues with no event: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "CC", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// oracle reads the issues bob sees with each one's newest event straight from events.
	oracle := func(t *testing.T) []lastUpdateRow {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select i.key, i.project_key, i.status, coalesce((select max(e.id) from events e where e.issue_key = i.key), 0)
			from issues i where i.project_key in ('AA', 'BB')`)
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (lastUpdateRow, error) {
			var issue lastUpdateRow
			err := row.Scan(&issue.key, &issue.project, &issue.status, &issue.newest)
			return issue, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	ordered := func(rows []lastUpdateRow, group string) []lastUpdateRow {
		sorted := slices.Clone(rows)
		slices.SortFunc(sorted, func(a, b lastUpdateRow) int {
			switch group {
			case "project":
				if order := strings.Compare(a.project, b.project); order != 0 {
					return order
				}
			case "status":
				if order := cmp.Compare(slices.Index(model.IssueStatuses, a.status), slices.Index(model.IssueStatuses, b.status)); order != 0 {
					return order
				}
			}
			// No issue holds a priority, so group=priority is one group, none.
			return cmp.Or(cmp.Compare(b.newest, a.newest), strings.Compare(b.key, a.key))
		})
		return sorted
	}
	keysOf := func(rows []lastUpdateRow) []string {
		names := make([]string, len(rows))
		for index, row := range rows {
			names[index] = row.key
		}
		return names
	}
	newestByKey := func(rows []lastUpdateRow) map[string]int64 {
		ids := make(map[string]int64, len(rows))
		for _, row := range rows {
			ids[row.key] = row.newest
		}
		return ids
	}
	// withNewest is rows with key's newest event id set to id.
	withNewest := func(rows []lastUpdateRow, key string, id int64) []lastUpdateRow {
		changed := slices.Clone(rows)
		for index := range changed {
			if changed[index].key == key {
				changed[index].newest = id
			}
		}
		return changed
	}
	// requireList reads the sort=-updated list of group as bob, whole by offset and, where
	// positions holds, by position, and holds it to rows in the oracle's order, its total to their
	// count, and each item's last_event_id to answered's id of its key, null for 0.
	requireList := func(t *testing.T, state, group string, rows []lastUpdateRow, answered map[string]int64, positions bool) {
		t.Helper()
		want := ordered(rows, group)
		wantKeys := keysOf(want)
		check := func(how string, items []issueListItemV2, total int) {
			t.Helper()
			if total != len(want) {
				t.Errorf("%s, group=%s %s: total %d, want %d", state, group, how, total, len(want))
			}
			got := make([]string, len(items))
			for index, item := range items {
				got[index] = item.Key
				var wantID *int64
				if newest := answered[item.Key]; newest != 0 {
					wantID = &newest
				}
				if (item.LastEventID == nil) != (wantID == nil) || (wantID != nil && *item.LastEventID != *wantID) {
					t.Errorf("%s, group=%s %s: %s answers last_event_id %s, want %s", state, group, how, item.Key, formatNullableInt64(item.LastEventID), formatNullableInt64(wantID))
				}
			}
			if !slices.Equal(got, wantKeys) {
				t.Errorf("%s, group=%s %s: %v, want %v", state, group, how, got, wantKeys)
			}
		}
		var byOffset []issueListItemV2
		total := 0
		for offset := 0; offset <= len(want); offset += 2 {
			answer := readIssueView(t, handler, fmt.Sprintf("/api/v2/issues?sort=-updated&group=%s&limit=2&offset=%d", group, offset), "bob")
			if !slices.Equal(answer.VisibleProjects, []string{"AA", "BB"}) {
				t.Errorf("%s, group=%s: visible_projects %v, want [AA BB]", state, group, answer.VisibleProjects)
			}
			byOffset, total = append(byOffset, answer.Items...), answer.Total
		}
		check("by offset", byOffset, total)
		if !positions {
			return
		}
		var byPosition []issueListItemV2
		after := ""
		for range len(want) + 1 {
			target := "/api/v2/issues?sort=-updated&group=" + group + "&limit=2"
			if after != "" {
				target += "&after=" + url.QueryEscape(after)
			}
			answer := readIssueView(t, handler, target, "bob")
			byPosition, total = append(byPosition, answer.Items...), answer.Total
			if len(answer.Items) < 2 {
				break
			}
			after = issueRowPosition(t, answer.Items[len(answer.Items)-1], "-updated", group)
		}
		check("by position", byPosition, total)
	}
	requireLists := func(t *testing.T, state string, rows []lastUpdateRow) {
		t.Helper()
		for _, group := range lastUpdateGroups {
			requireList(t, state, group, rows, newestByKey(rows), true)
		}
	}

	rows := oracle(t)
	if !slices.ContainsFunc(rows, func(row lastUpdateRow) bool { return row.key == "AA-90" && row.newest == 0 }) {
		t.Fatalf("the oracle holds no AA-90 with no event: %+v", rows)
	}
	requireLists(t, "with the copies' fill done", rows)

	if _, err := database.Pool.Exec(ctx, `update issue_resolved_values_fill set done = false`); err != nil {
		t.Fatalf("owe the copies' fill: %v", err)
	}
	// A wrong copy of the issue the reader sees with the newest event: while the copies' fill is
	// owed no list reads it.
	top := ordered(rows, "none")[0]
	const wrongCopy = 1
	if _, err := database.Pool.Exec(ctx, `update issue_resolved set last_event_id = $2 where issue_key = $1`, top.key, wrongCopy); err != nil {
		t.Fatalf("make %s's copy wrong: %v", top.key, err)
	}
	requireLists(t, "with the copies' fill owed over a wrong copy", rows)

	// The fill done again over the wrong copy, whose source still holds top's newest event.
	if _, err := database.Pool.Exec(ctx, `update issue_resolved_values_fill set done = true`); err != nil {
		t.Fatalf("finish the copies' fill: %v", err)
	}
	var source, copied int64
	if err := database.Pool.QueryRow(ctx, `
		select l.last_event_id, r.last_event_id
		from issue_last_event l join issue_resolved r on r.issue_key = l.key
		where l.key = $1`, top.key).Scan(&source, &copied); err != nil {
		t.Fatalf("read %s's row of issue_last_event and its copy: %v", top.key, err)
	}
	if source != top.newest || copied != wrongCopy {
		t.Fatalf("%s's row of issue_last_event holds %d and its copy %d, want its newest event %d and the wrong copy %d", top.key, source, copied, top.newest, wrongCopy)
	}
	byCopy := withNewest(rows, top.key, wrongCopy)
	const walkedWrong = "with the copies' fill done over a wrong copy"
	for _, group := range lastUpdateGroups {
		if slices.Equal(keysOf(ordered(byCopy, group)), keysOf(ordered(rows, group))) {
			t.Fatalf("group=%s places %s alike by its copy and by its row of issue_last_event, so it cannot tell which it read", group, top.key)
		}
		switch group {
		case "status", "priority":
			requireList(t, walkedWrong, group, byCopy, newestByKey(rows), false)
		default:
			requireList(t, walkedWrong, group, rows, newestByKey(rows), true)
		}
	}

	// A new id in top's row of issue_last_event, unlike its copy: issue_last_event_issue_resolved
	// writes the copy at the statement's commit, and every list places top by the new id.
	const movedSource = 2
	if _, err := database.Pool.Exec(ctx, `update issue_last_event set last_event_id = $2 where key = $1`, top.key, movedSource); err != nil {
		t.Fatalf("move %s's row of issue_last_event: %v", top.key, err)
	}
	if err := database.Pool.QueryRow(ctx, `select last_event_id from issue_resolved where issue_key = $1`, top.key).Scan(&copied); err != nil || copied != movedSource {
		t.Fatalf("%s's copy of last_event_id reads %d (%v) after its source moved, want %d", top.key, copied, err, movedSource)
	}
	requireLists(t, "with the copies' fill done after the source moved", withNewest(rows, top.key, movedSource))
}

// The newest-update pages that walk issue_last_event (updatedIssueListsV2 and
// groupedIssueListsV2's group=project) read its index into their limit, under the plan made for
// their arguments and under the generic plan, and page selection runs no Sort (requirePageWalk):
// the first page across every project, a page at offset 5,000, the page after a position two thirds
// in, and the first page grouped by project. The corpus is seedIndexWalkCorpus's 30,000 issues,
// each with one event, so every issue has its row. Its terminal pages, ungrouped and grouped by
// project, return the last three issues with bounded reads of issues once the copies' fill is
// done. Issues with no event added afterwards still sort last, by key in byte order.
func TestTheNewestUpdatePagesWalkIssueLastEvent(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	const issues = 30000
	seedIndexWalkCorpus(t, handler, database, issues)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false, created_at
		from issues where project_key like 'WALK%' order by created_at, key`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FillIssueResolvedValues(t.Context()); err != nil {
		t.Fatalf("fill issue_resolved's copies: %v", err)
	}
	var filled bool
	if err := database.Pool.QueryRow(t.Context(), `select done from issue_resolved_values_fill`).Scan(&filled); err != nil || !filled {
		t.Fatalf("the copies' fill reads done=%t (%v), want true before measuring the pages", filled, err)
	}
	if _, err := database.Pool.Exec(context.Background(), `analyze issue_last_event; analyze issues; analyze events; analyze issue_resolved`); err != nil {
		t.Fatal(err)
	}
	deep := readIssueView(t, handler, fmt.Sprintf("/api/v2/issues?sort=-updated&limit=1&offset=%d", issues*2/3), "alice")
	if len(deep.Items) != 1 {
		t.Fatalf("the row two thirds into sort=-updated: %+v", deep)
	}
	for _, page := range []struct{ target, index string }{
		{"/api/v2/issues?sort=-updated&limit=7", "issue_last_event_last_event_id"},
		{"/api/v2/issues?sort=-updated&limit=7&offset=5000", "issue_last_event_last_event_id"},
		{"/api/v2/issues?sort=-updated&limit=7&after=" + url.QueryEscape(issueRowPosition(t, deep.Items[0], "-updated", "none")), "issue_last_event_last_event_id"},
		{"/api/v2/issues?sort=-updated&group=project&limit=7", "issue_last_event_project_last_event_id"},
	} {
		t.Run(page.target, func(t *testing.T) {
			response := tracedRead(t, handler, trace, page.target)
			if answer := decodeBody[issueViewPage](t, response); len(answer.Items) != 7 || answer.Total != issues {
				t.Fatalf("GET %s answered %d issues of %d, want 7 of %d", page.target, len(answer.Items), answer.Total, issues)
			}
			sent := tracedListing(t, trace, page.target)
			listing := storetest.TracedStatement{SQL: sent.sql, Args: sent.arguments}
			for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
				t.Run(mode, func(t *testing.T) {
					plan, raw := explainCrossRankPage(t, database, listing, mode)
					walked := false
					for _, node := range plan.everyNode() {
						walked = walked || (node.RelationName == "issue_last_event" && node.IndexName == page.index && node.Loops > 0)
					}
					if !walked {
						t.Errorf("no scan of issue_last_event using %s ran", page.index)
					}
					requirePageWalk(t, plan, page.index)
					if t.Failed() {
						t.Logf("the plan of %s under %s:\n%s", page.target, mode, raw)
					}
				})
			}
		})
	}

	lastEvents := map[string]issueListItemV2{}
	for _, group := range []string{"none", "project"} {
		t.Run("terminal/"+group, func(t *testing.T) {
			list := "/api/v2/issues?sort=-updated&group=" + group
			byOffset := readIssueView(t, handler, fmt.Sprintf("%s&limit=7&offset=%d", list, issues-4), "alice")
			if len(byOffset.Items) != 4 || byOffset.Total != issues {
				t.Fatalf("the last four rows of group=%s: %+v", group, byOffset)
			}
			lastEvents[group] = byOffset.Items[3]
			want := itemKeys(byOffset.Items[1:])
			target := list + "&limit=7&after=" + url.QueryEscape(issueRowPosition(t, byOffset.Items[0], "-updated", group))
			answer := decodeBody[issueViewPage](t, tracedRead(t, handler, trace, target))
			if got := itemKeys(answer.Items); !slices.Equal(got, want) || answer.Total != issues || answer.Offset != 0 {
				t.Fatalf("GET %s answered %v, total %d at offset %d, want the last three rows %v, total %d at offset 0",
					target, got, answer.Total, answer.Offset, want, issues)
			}
			sent := tracedListing(t, trace, target)
			listing := storetest.TracedStatement{SQL: sent.sql, Args: sent.arguments}
			for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
				t.Run(mode, func(t *testing.T) {
					plan, raw := explainCrossRankPage(t, database, listing, mode)
					requireBoundedLastEventTerminalPage(t, plan)
					if t.Failed() {
						t.Logf("the plan of %s under %s:\n%s", target, mode, raw)
					}
				})
			}
		})
	}

	// These keys sort differently by number and by bytes. Their priorities exercise all five
	// equality probes of the filled tail, and WALKD puts them in the last project group.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank, status, priority)
		values ('WALKD-9001', 'WALKD', 9001, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo', 0),
		       ('WALKD-10000', 'WALKD', 10000, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo', 1),
		       ('WALKD-9002', 'WALKD', 9002, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo', 2),
		       ('WALKD-10001', 'WALKD', 10001, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo', 3),
		       ('WALKD-9003', 'WALKD', 9003, 'No event', '{"kind":"user","id":"alice"}', 'U', 'todo', null)
	`); err != nil {
		t.Fatalf("insert the issues with no event: %v", err)
	}
	tailKeys := []string{"WALKD-9003", "WALKD-9002", "WALKD-9001", "WALKD-10001", "WALKD-10000"}
	for _, group := range []string{"none", "project"} {
		t.Run("terminal_with_no_events/"+group, func(t *testing.T) {
			list := "/api/v2/issues?sort=-updated&group=" + group + "&limit=7"
			after := issueRowPosition(t, lastEvents[group], "-updated", group)
			answer := readIssueView(t, handler, list+"&after="+url.QueryEscape(after), "alice")
			if got := itemKeys(answer.Items); !slices.Equal(got, tailKeys) || answer.Total != issues+len(tailKeys) || answer.Offset != 0 {
				t.Fatalf("the terminal page of group=%s answers %v, total %d at offset %d, want %v, total %d at offset 0",
					group, got, answer.Total, answer.Offset, tailKeys, issues+len(tailKeys))
			}
			for _, item := range answer.Items {
				if item.LastEventID != nil {
					t.Errorf("%s answers last_event_id %d, want null", item.Key, *item.LastEventID)
				}
			}
			// A position inside the tail still seeks its keys in byte order.
			after = issueRowPosition(t, answer.Items[1], "-updated", group)
			rest := readIssueView(t, handler, list+"&after="+url.QueryEscape(after), "alice")
			if got := itemKeys(rest.Items); !slices.Equal(got, tailKeys[2:]) || rest.Total != answer.Total || rest.Offset != 0 {
				t.Fatalf("the terminal page after %s answers %v, total %d at offset %d, want %v, total %d at offset 0",
					answer.Items[1].Key, got, rest.Total, rest.Offset, tailKeys[2:], answer.Total)
			}
		})
	}
}

// requireBoundedLastEventTerminalPage holds the reads of issues of the terms that choose the
// page, last_event_walked, last_event_tail and page, each term's own nodes (within), to a bound
// far below a scan of the corpus. The terms outside them are not the tail's: the total counts
// every issue by design, and the walk up the page rows' chains (subjects_chain), under the
// generic plan, hashes every issue whatever the order.
func requireBoundedLastEventTerminalPage(t *testing.T, plan analyzedNode) {
	t.Helper()
	terms := map[string]analyzedNode{}
	for _, node := range plan.everyNode() {
		if name, begins := node.term(); begins {
			terms[name] = node
		}
	}
	read := map[string]float64{}
	for _, name := range []string{"last_event_walked", "last_event_tail", "page"} {
		term, ok := terms[name]
		if !ok {
			t.Errorf("the plan computes no %s term", name)
			continue
		}
		term.within(func(node analyzedNode) {
			if node.RelationName == "issues" {
				read[name] += node.Rows * node.Loops
			}
		})
	}
	// The walk reads the issues of the last three events by key, and the page reads them again;
	// no issue lacks an event, so the tail reads none. 128 leaves room for repeated probes, and
	// the tail's scan of every issue reads 30,000.
	const bound = 128
	if total := read["last_event_walked"] + read["last_event_tail"] + read["page"]; total > bound {
		t.Errorf("the terminal page's terms read %.0f rows of issues (%v), want at most %d", total, read, bound)
	}
}
