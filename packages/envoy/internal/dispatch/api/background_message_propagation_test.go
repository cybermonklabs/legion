package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const backgroundMessageID = "b5910000-0000-4000-8000-000000000001"
const backgroundMessageRole = "propagation-reviewer"

type backgroundMessageFixture struct {
	itemRowFixture
	message     model.SystemMessage
	sourceEvent int64
	events      []int64
	referenced  string
	reply       string
	nested      string
	plain       string
	plainRows   string
	ordinary    string
	publicRow   string
}

func newBackgroundMessageFixture(t *testing.T) backgroundMessageFixture {
	t.Helper()
	ctx := testwait.Context(t)
	f := backgroundMessageFixture{
		itemRowFixture: newItemRowFixture(t, testServerOptions{}, "Background message protection", "A public spec.\n"),
	}
	seedExec(t, f.database, "the additional source project", `insert into projects (key, name, default_assignee, visibility) values ('LATE', 'Late', 'alice', 'private')`)
	f.referenced = createReferenceAPIIssue(t, f.handler, "LOCK").Key
	if err := f.database.Pool.QueryRow(ctx, `with bumped as (
		update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
	) insert into events (issue_key, type, actor, payload, notify, seq)
		select $1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false, last_seq from bumped returning id`, f.issueKey).Scan(&f.sourceEvent); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "the verified source note", `insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, $2, $3, 'issue.updated', 1, 'expired', now())`, f.sourceEvent, backgroundMessageRole, f.issueKey)
	f.message = model.SystemMessage{
		ID: backgroundMessageID, IssueKey: f.issueKey, Body: "The verified summary. See dispatch://" + f.referenced + ".",
		UndeliveredRole: backgroundMessageRole, UndeliveredEventIDs: []int64{f.sourceEvent},
	}
	caller := directServer(f.deps)
	id, err := caller.postSystemMessage(ctx, model.Actor{Kind: "system", ID: "dispatch-outbox"}, f.message)
	if err != nil || id != f.message.ID {
		t.Fatalf("create the verified summary: id=%q err=%v", id, err)
	}
	seedExec(t, f.database, "the posted source identity", `update outbox_role_undelivered_notes
		set message_id = $3::uuid, posted_at = now() where event_id = $1 and role = $2`, f.sourceEvent, backgroundMessageRole, f.message.ID)
	if taken, repaired, err := f.database.DrainUndeliveredMarks(ctx); err != nil || taken != 1 || repaired != 0 {
		t.Fatalf("consume the initial verified mark: taken=%d repaired=%d err=%v", taken, repaired, err)
	}
	var created int64
	if err := f.database.Pool.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'message.created'
		and coalesce(payload ->> 'message_id', payload ->> 'id') = $2`, f.issueKey, f.message.ID).Scan(&created); err != nil {
		t.Fatal(err)
	}
	f.events = append(f.events, created)
	for _, event := range []struct {
		kind    string
		payload map[string]any
	}{
		{"message.updated", map[string]any{"message_id": f.message.ID}},
		{"role.undelivered", map[string]any{"event_id": f.sourceEvent, "role": backgroundMessageRole}},
	} {
		var id int64
		if err := f.database.Pool.QueryRow(ctx, `with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		) insert into events (issue_key, type, actor, payload, notify, seq)
			select $1, $2, '{"kind":"system","id":"dispatch-outbox"}', $3::jsonb, false, last_seq from bumped returning id`, f.issueKey, event.kind, event.payload).Scan(&id); err != nil {
			t.Fatal(err)
		}
		f.events = append(f.events, id)
	}
	f.reply = createIssueMessage(t, f.handler, f.issueKey, map[string]any{
		"body": "A reply quoting the summary.", "in_reply_to": f.message.ID, "in_reply_to_block": "b1",
	}, "alice").ID
	f.nested = createIssueMessage(t, f.handler, f.issueKey, map[string]any{
		"body": "A reply quoting the first reply.", "in_reply_to": f.reply, "in_reply_to_block": "b1",
	}, "alice").ID
	f.plain = createIssueMessage(t, f.handler, f.issueKey, map[string]any{
		"body": "A reply that quotes no summary words.", "in_reply_to": f.message.ID,
	}, "alice").ID
	rows, err := f.database.Pool.Query(ctx, `select id from events where type like 'message.%'
		and coalesce(payload ->> 'message_id', payload ->> 'id') = any($1::text[]) order by id`, []string{f.reply, f.nested})
	if err != nil {
		t.Fatal(err)
	}
	replyEvents, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(replyEvents) != 2 {
		t.Fatalf("the quoting replies have %d events: %v", len(replyEvents), err)
	}
	f.events = append(f.events, replyEvents...)
	for _, event := range f.events {
		seedExec(t, f.database, "the refreshed event's kept-copy record", `insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			values ($1, $2, 1, $1, $3, now(), now(), now(), 'undelivered')`, event, backgroundMessageRole, fmt.Sprintf("background-propagation-%d", event))
	}
	f.plainRows = f.plainSnapshot(t)
	f.ordinary = createIssueMessage(t, f.handler, f.issueKey, map[string]any{"body": "An unrelated public message."}, "alice").ID
	drainSearchItems(t, ctx, f.database)
	if err := f.database.Pool.QueryRow(ctx, `select to_jsonb(t)::text from messages t where id = $1::uuid`, f.ordinary).Scan(&f.publicRow); err != nil {
		t.Fatal(err)
	}
	f.requireClosure(t, []string{"LOCK"})
	f.requirePublicControl(t)
	f.seedReferenceReaders(t)
	f.requireReferenceVisibility(t, true)
	return f
}

func (f backgroundMessageFixture) addLateSourceProtection(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	seedExec(t, f.database, "the source event's additional protection", `update events
		set copied_project_keys = array_append(copied_project_keys, 'LATE') where id = $1`, f.sourceEvent)
	if err := pgx.BeginFunc(ctx, f.database.Pool, func(tx pgx.Tx) error {
		return store.RefreshCopiedRowSecurity(ctx, tx, "outbox_role_undelivered_notes", "t.event_id = $1 and t.role = $2", f.sourceEvent, backgroundMessageRole)
	}); err != nil {
		t.Fatalf("prepare the source note's copied protection: %v", err)
	}
	seedExec(t, f.database, "the source note's late mark", `update outbox_role_undelivered_notes
		set message_id = null, posted_at = null where event_id = $1 and role = $2`, f.sourceEvent, backgroundMessageRole)
	seedExec(t, f.database, "the reattached source note", `update outbox_role_undelivered_notes
		set message_id = $3::uuid, posted_at = now() where event_id = $1 and role = $2`, f.sourceEvent, backgroundMessageRole, f.message.ID)
	f.requireTargets(t, "the prepared source note", `select target_project_keys from outbox_role_undelivered_notes
		where event_id = $1 and role = $2`, []string{"LATE", "LOCK"}, f.sourceEvent, backgroundMessageRole)
	f.requireClosure(t, []string{"LOCK"})
}

func (f backgroundMessageFixture) requireTargets(t *testing.T, what, query string, want []string, args ...any) {
	t.Helper()
	rows, err := f.database.Pool.Query(testwait.Context(t), query, args...)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	count := 0
	for rows.Next() {
		var got []string
		if err := rows.Scan(&got); err != nil {
			rows.Close()
			t.Fatalf("read %s's protection: %v", what, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s's target projects = %v, want %v", what, got, want)
		}
		count++
	}
	rows.Close()
	if err := rows.Err(); err != nil || count == 0 {
		t.Fatalf("read %d rows for %s: %v", count, what, err)
	}
}

func (f backgroundMessageFixture) requireComplete(t *testing.T, table, where string, args ...any) {
	t.Helper()
	_, complete, ok := store.RowSecurityKeyCheck(store.RowSecurityClasses, table)
	if !ok {
		t.Fatalf("%s has no stored-key completeness rule", table)
	}
	var count, filled int
	if err := f.database.Pool.QueryRow(testwait.Context(t), "select count(*), count(*) filter (where ("+complete+") is true) from "+table+" where "+where, args...).Scan(&count, &filled); err != nil || count == 0 || count != filled {
		t.Fatalf("%s has %d complete rows out of %d: %v", table, filled, count, err)
	}
}

func (f backgroundMessageFixture) requireClosure(t *testing.T, want []string) {
	t.Helper()
	for _, id := range []string{f.message.ID, f.reply, f.nested} {
		f.requireTargets(t, "message "+id, `select target_project_keys from messages where id = $1::uuid`, want, id)
		f.requireComplete(t, "messages", "id = $1::uuid", id)
		f.requireComplete(t, "graph_nodes", "kind = 'message' and id = $1", id)
		f.requireComplete(t, "search_items", "kind = 'message' and id = $1", id)
		f.requireTargets(t, "message node "+id, `select target_project_keys from graph_nodes where kind = 'message' and id = $1`, want, id)
		f.requireTargets(t, "message search item "+id, `select target_project_keys from search_items where kind = 'message' and id = $1`, want, id)
	}
	f.requireTargets(t, "the refreshed message and role events", `select target_project_keys from events where id = any($1::bigint[])`, want, f.events)
	f.requireTargets(t, "the refreshed events' kept-copy records", `select target_project_keys from outbox_role_copy_expiries
		where event_id = any($1::bigint[]) and role = $2`, want, f.events, backgroundMessageRole)
	f.requireComplete(t, "events", "id = any($1::bigint[])", f.events)
	f.requireComplete(t, "outbox_role_copy_expiries", "event_id = any($1::bigint[]) and role = $2", f.events, backgroundMessageRole)
	var events, copies int
	if err := f.database.Pool.QueryRow(testwait.Context(t), `select
		(select count(*) from events where id = any($1::bigint[])),
		(select count(*) from outbox_role_copy_expiries where event_id = any($1::bigint[]) and role = $2)`,
		f.events, backgroundMessageRole).Scan(&events, &copies); err != nil || events != 5 || copies != 5 {
		t.Fatalf("the refreshed closure has %d events and %d kept-copy records, want 5 each: %v", events, copies, err)
	}
	f.requireTargets(t, "the nonquoting reply", `select target_project_keys from messages where id = $1::uuid`, []string{}, f.plain)
	if after := f.plainSnapshot(t); after != f.plainRows {
		t.Fatalf("the nonquoting reply or its events changed\nbefore %s\nafter %s", f.plainRows, after)
	}
}

func (f backgroundMessageFixture) plainSnapshot(t *testing.T) string {
	t.Helper()
	var snapshot string
	if err := f.database.Pool.QueryRow(testwait.Context(t), `select jsonb_build_object(
		'message', (select to_jsonb(m) from messages m where m.id = $1::uuid),
		'events', (select jsonb_agg(to_jsonb(e) order by e.id) from events e
			where e.type like 'message.%' and coalesce(e.payload ->> 'message_id', e.payload ->> 'id') = $1::text))::text`, f.plain).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func (f backgroundMessageFixture) requirePublicControl(t *testing.T) {
	t.Helper()
	var after string
	if err := f.database.Pool.QueryRow(testwait.Context(t), `select to_jsonb(t)::text from messages t where id = $1::uuid`, f.ordinary).Scan(&after); err != nil || after != f.publicRow {
		t.Fatalf("the unrelated public message changed: %v\nbefore %s\nafter %s", err, f.publicRow, after)
	}
	answer := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+f.issueKey+"/messages/"+f.ordinary, nil, "bob")
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "An unrelated public message.") {
		t.Fatalf("read the unrelated public message: status=%d body=%s", answer.Code, answer.Body.String())
	}
}

func (f backgroundMessageFixture) invertReplyTimestamps(t *testing.T) {
	t.Helper()
	seedExec(t, f.database, "quoting reply earlier than its summary", `update messages m
		set created_at = (select created_at - interval '1 minute' from messages where id = $2::uuid)
		where m.id = $1::uuid`, f.reply, f.message.ID)
	seedExec(t, f.database, "nested quoting reply earlier than its parent", `update messages m
		set created_at = (select created_at - interval '2 minutes' from messages where id = $2::uuid)
		where m.id = $1::uuid`, f.nested, f.message.ID)
}

func TestDrainUndeliveredMarksPropagatesLateMessageProtection(t *testing.T) {
	t.Parallel()
	for _, inverted := range []bool{false, true} {
		name := "normal_clock"
		if inverted {
			name = "inverted_reply_timestamps"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBackgroundMessageFixture(t)
			if inverted {
				f.invertReplyTimestamps(t)
			}
			f.addLateSourceProtection(t)
			if taken, repaired, err := f.database.DrainUndeliveredMarks(testwait.Context(t)); err != nil || taken != 1 || repaired != 0 {
				t.Fatalf("refresh the filled verified summary: taken=%d repaired=%d err=%v", taken, repaired, err)
			}
			f.requireClosure(t, []string{"LATE", "LOCK"})
			f.requirePublicControl(t)
			f.requireReferenceVisibility(t, false)
			if taken, repaired, err := f.database.DrainUndeliveredMarks(testwait.Context(t)); err != nil || taken != 0 || repaired != 0 {
				t.Fatalf("drain the completed mark again: taken=%d repaired=%d err=%v", taken, repaired, err)
			}
		})
	}
}

func TestSystemMessageRetryPropagatesLateMessageProtection(t *testing.T) {
	t.Parallel()
	for _, inverted := range []bool{false, true} {
		name := "normal_clock"
		if inverted {
			name = "inverted_reply_timestamps"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBackgroundMessageFixture(t)
			if inverted {
				f.invertReplyTimestamps(t)
			}
			f.addLateSourceProtection(t)
			caller := directServer(f.deps)
			id, err := caller.postSystemMessage(testwait.Context(t), model.Actor{Kind: "system", ID: "dispatch-outbox"}, f.message)
			if err != nil || id != f.message.ID {
				t.Fatalf("retry the stored summary: id=%q err=%v", id, err)
			}
			f.requireClosure(t, []string{"LATE", "LOCK"})
			f.requirePublicControl(t)
			f.requireReferenceVisibility(t, false)
		})
	}
}

func (f backgroundMessageFixture) crossingRequest(t *testing.T, handler http.Handler, citation bool) *httptest.ResponseRecorder {
	t.Helper()
	if citation {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/comments", map[string]any{
			"body": "A concurrent citation: dispatch://" + f.issueKey + "/message/" + f.message.ID,
		}, "alice")
	}
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issueKey+"/messages", map[string]any{
		"body": "A concurrent quoted reply.", "in_reply_to": f.message.ID, "in_reply_to_block": "b1",
	}, "alice")
}
