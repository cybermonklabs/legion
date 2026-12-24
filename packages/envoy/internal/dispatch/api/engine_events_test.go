package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEngineEventsRequiresTheProjectDaemon(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	issue := rig.issue(t, project, "Issue projected into the engine feed", nil)
	requireTaken(t, "set issue status", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "todo"}), http.StatusOK)
	path := "/api/v2/engine/events?project=" + project + "&after=0"
	for _, token := range []string{"missing", "daemon-" + otherControllerProject} {
		got := rig.send(t, token, http.MethodGet, path, nil)
		if got.Code != http.StatusUnauthorized && got.Code != http.StatusForbidden {
			t.Errorf("%s could see the feed: HTTP %d, %s", token, got.Code, got.Body)
		}
	}
	response := rig.send(t, "daemon-"+project, http.MethodGet, path, nil)
	requireTaken(t, "the owning daemon reads the engine feed", response, http.StatusOK)
	rows := decodeBody[struct {
		Events []engineevent.IssueStatusChangedEngine `json:"events"`
	}](t, response).Events
	if len(rows) != 1 || rows[0].IssueKey != issue.Key || rows[0].Type != "issue.status_changed" || rows[0].EventSeq != 1 || rows[0].RunEpoch != 1 || rows[0].Mode != "a1" || rows[0].Payload.NewStatus != "todo" {
		t.Fatalf("engine feed = %+v; want one sequenced issue status change for %s", rows, issue.Key)
	}
	after := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after=1", nil)
	requireTaken(t, "the owning daemon reads past the status change", after, http.StatusOK)
	if rows := decodeBody[struct {
		Events []engineevent.IssueStatusChangedEngine `json:"events"`
	}](t, after).Events; len(rows) != 0 {
		t.Fatalf("engine feed after 1 = %+v; want none", rows)
	}
}

func TestEngineEventsFollowCommitOrderNotEventID(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	older := rig.issue(t, project, "Lower allocated ID", nil)
	newer := rig.issue(t, project, "Higher allocated ID", nil)
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var low int64
	if err := tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('events','id'))`).Scan(&low); err != nil {
		t.Fatal(err)
	}
	change := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+newer.Key, map[string]any{"status": "todo"})
	requireTaken(t, "commit the higher event ID first", change, http.StatusOK)
	_, err = tx.Exec(ctx, `
		insert into events (id, issue_key, seq, type, actor, payload, notify)
		overriding system value
		values ($1, $2, $3, 'issue.labels_changed', '{"kind":"user","id":"alice"}',
			'{"legion":true,"labels":["legion"]}', false)
	`, low, older.Key, older.LastSeq+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select record_engine_event($1, $2, null, $3, 'issue.labels_changed',
		'{"run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}')`, low, older.Key, older.LastSeq+1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after=0&limit=2", nil)
	requireTaken(t, "replay across both commits", response, http.StatusOK)
	page := decodeBody[struct {
		Events []struct {
			EventID  string `json:"event_id"`
			IssueKey string `json:"issue_key"`
			EventSeq int64  `json:"event_seq"`
		} `json:"events"`
		NextAfter int64 `json:"next_after"`
	}](t, response)
	if len(page.Events) != 2 || page.Events[0].IssueKey != newer.Key || page.Events[0].EventSeq != 1 ||
		page.Events[1].IssueKey != older.Key || page.Events[1].EventSeq != 2 ||
		page.Events[1].EventID != fmt.Sprintf("dispatch-%d", low) || page.NextAfter != 2 {
		t.Fatalf("commit-ordered replay: %+v; want %s then %s, cursor 2", page, newer.Key, older.Key)
	}
}

func TestEngineLabelsTreatLegionCaseInsensitively(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Mixed-case Legion label", nil)
	requireTaken(t, "add mixed-case label", rig.asPerson(t, http.MethodPatch,
		"/api/v1/issues/"+issue.Key, map[string]any{"labels": []string{"Legion"}}), http.StatusOK)
	var legion bool
	err := rig.database.Pool.QueryRow(t.Context(), `select (payload->'payload'->>'legion')::boolean
		from engine_events where issue_key=$1 and owner_event_id is null and type='issue.labels_changed'`, issue.Key).Scan(&legion)
	if err != nil || !legion {
		t.Fatalf("engine fact recognized Legion=%t, error %v", legion, err)
	}
}

func TestAnUncommittedEngineFactDoesNotLetReplaySkipIt(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	first := rig.issue(t, project, "Pending engine write", nil)
	second := rig.issue(t, project, "Concurrent engine write", nil)
	ctx := t.Context()
	pool := rig.database.Pool
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	const insert = `select record_engine_event(null, $1, null, null, 'issue.labels_changed',
		'{"run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}')`
	if _, err := holder.Exec(ctx, insert, first.Key); err != nil {
		t.Fatal(err)
	}
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	pid := other.Conn().PgConn().PID()
	write := make(chan error, 1)
	go func() {
		_, err := other.Exec(ctx, insert, second.Key)
		write <- err
	}()
	joined := false
	defer func() {
		_ = holder.Rollback(ctx)
		if !joined {
			<-write
		}
	}()
	testwait.Until(t, "the second append queues behind the first issue's uncommitted project cursor", func() (bool, bool) {
		select {
		case err := <-write:
			joined = true
			t.Fatalf("the second append finished before the first committed: %v", err)
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	path := "/api/v2/engine/events?project=" + project + "&after=0"
	response := rig.send(t, "daemon-"+project, http.MethodGet, path, nil)
	requireTaken(t, "read while the first append is open", response, http.StatusOK)
	page := decodeBody[engineevent.EngineEventsPage](t, response)
	if len(page.Events) != 0 || page.NextAfter != 0 {
		t.Fatalf("cursor moved past an uncommitted fact: %s", response.Body)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = <-write
	joined = true
	if err != nil {
		t.Fatal(err)
	}
	response = rig.send(t, "daemon-"+project, http.MethodGet, path, nil)
	requireTaken(t, "read both commits", response, http.StatusOK)
	page = decodeBody[engineevent.EngineEventsPage](t, response)
	if len(page.Events) != 2 || page.NextAfter != 2 {
		t.Fatalf("replay did not reach both facts: %s", response.Body)
	}
	aborted, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer aborted.Rollback(ctx)
	if _, err := aborted.Exec(ctx, insert, first.Key); err != nil {
		t.Fatal(err)
	}
	if err := aborted.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, second.Key); err != nil {
		t.Fatal(err)
	}
	response = rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after=2", nil)
	requireTaken(t, "read past the aborted append", response, http.StatusOK)
	page = decodeBody[engineevent.EngineEventsPage](t, response)
	if len(page.Events) != 1 || page.NextAfter != 3 {
		t.Fatalf("the aborted fact escaped or spent a project sequence: %s", response.Body)
	}
}

func TestEngineStatusFactNamesTheControllerWithoutTheChildStatusRule(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project, controller = brokerTestProject, "engine-project-controller"
	rig.saySession("controller", project, controller)
	rig.publishRevision(t, project, new(controller), 1)
	twin := rig.issue(t, project, "A person writes the issue", nil)
	issue := rig.issue(t, project, "A controller writes the issue", nil)
	path := func(key string) string { return "/api/v1/issues/" + key }
	status := map[string]any{"status": "todo"}
	requireTaken(t, "the person moves its issue", rig.asPerson(t, http.MethodPatch, path(twin.Key), status), http.StatusOK)
	requireTaken(t, "the bound controller moves its issue", rig.send(t, "controller", http.MethodPatch, path(issue.Key), status), http.StatusOK)
	for key, want := range map[string]string{twin.Key: "person", issue.Key: "controller"} {
		var got string
		err := rig.database.Pool.QueryRow(t.Context(), `select payload->'payload'->>'writer_kind'
			from engine_events where issue_key=$1 and owner_event_id is null and type='issue.status_changed'`, key).Scan(&got)
		if err != nil || got != want {
			t.Errorf("%s writer_kind = %q, want %q (%v)", key, got, want, err)
		}
	}
}

func TestEngineControllerBindingDoesNotOverrideThePersonOrDaemonWriter(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project, personSession = brokerTestProject, "engine-person-session"
	person := personScopedTokenAnswer(rig.caller.jkt)
	person.Session, person.Projects = personSession, []string{project}
	rig.broker.Says("person-session", person)
	for i, writer := range []struct{ token, session, kind string }{
		{"person-session", personSession, "person"},
		{"daemon-" + project, "legion-daemon:" + project, "daemon"},
	} {
		rig.publishRevision(t, project, &writer.session, int64(i+1))
		issue := rig.issue(t, project, writer.kind+" writes its issue", nil)
		path := "/api/v1/issues/" + issue.Key
		requireTaken(t, "move the issue with its proven writer",
			rig.send(t, writer.token, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)
		var got string
		err := rig.database.Pool.QueryRow(t.Context(), `select payload->'payload'->>'writer_kind'
			from engine_events where issue_key=$1 and owner_event_id is null and type='issue.status_changed'`, issue.Key).Scan(&got)
		if err != nil || got != writer.kind {
			t.Errorf("%s writer_kind = %q, want %q (%v)", issue.Key, got, writer.kind, err)
		}
	}
}

func TestEngineCopiesDoNotChangeTheLegacyIssueCursor(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "An issue with a legacy cursor", nil)
	path := "/api/v1/issues/" + issue.Key
	requireTaken(t, "close the issue", rig.asPerson(t, http.MethodPatch, path, map[string]any{
		"status": "done", "labels": []string{"legion"},
	}), http.StatusOK)
	type legacyEvent struct {
		ID   int64  `json:"id"`
		Seq  int    `json:"seq"`
		Type string `json:"type"`
	}
	read := func(after int) []legacyEvent {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, fmt.Sprintf("%s/events?after=%d", path, after), nil)
		requireTaken(t, "read the legacy event cursor", response, http.StatusOK)
		return decodeBody[[]legacyEvent](t, response)
	}
	next := issue.LastSeq + 1
	first := read(issue.LastSeq)
	if len(first) != 1 || first[0].Seq != next || first[0].Type != "issue.closed" {
		t.Fatalf("legacy cursor after %d returned %+v; want just issue.closed at %d", issue.LastSeq, first, next)
	}
	requireTaken(t, "reopen the issue", rig.asPerson(t, http.MethodPatch, path, map[string]any{
		"status": "todo",
	}), http.StatusOK)
	second := read(next)
	if len(second) != 1 || second[0].Seq != next+1 || second[0].Type != "issue.updated" {
		t.Fatalf("legacy cursor after %d returned %+v; want just issue.updated at %d", next, second, next+1)
	}
	project := brokerTestProject
	replay := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after=0", nil)
	requireTaken(t, "read the independent engine cursor", replay, http.StatusOK)
	page := decodeBody[engineevent.EngineEventsPage](t, replay)
	if len(page.Events) != 3 || page.NextAfter != 3 {
		t.Fatalf("engine did not keep the three facts: %s", replay.Body)
	}
	var legacyRows int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
		where type in ('issue.status_changed', 'issue.labels_changed')`).Scan(&legacyRows); err != nil || legacyRows != 0 {
		t.Fatalf("old event readers can see %d engine-only rows, want none (%v)", legacyRows, err)
	}
	for i, want := range []string{"issue.status_changed", "issue.labels_changed", "issue.status_changed"} {
		var got struct {
			Type     string `json:"type"`
			IssueKey string `json:"issue_key"`
			Revision int64  `json:"revision"`
			EventSeq int64  `json:"event_seq"`
		}
		if err := json.Unmarshal(page.Events[i], &got); err != nil {
			t.Fatal(err)
		}
		revision := next
		if i == 2 {
			revision++
		}
		if got.Type != want || got.IssueKey != issue.Key || got.Revision != int64(revision) || got.EventSeq != int64(i+1) {
			t.Errorf("engine fact %d = %+v; want %s for %s at revision %d, event_seq %d", i, got, want, issue.Key, revision, i+1)
		}
	}
	after := first[0].ID - 1
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		var rows []legacyEvent
		testwait.UntilPolling(t, 10*time.Millisecond, "the global log to reach the reopen", func() ([]legacyEvent, bool) {
			got := rig.asPerson(t, http.MethodGet, fmt.Sprintf("%s?after=%d", route, after), nil)
			requireTaken(t, route, got, http.StatusOK)
			if route == "/api/v1/events/log" {
				rows = decodeBody[[]legacyEvent](t, got)
			} else {
				rows = decodeBody[struct {
					Items []legacyEvent `json:"items"`
				}](t, got).Items
			}
			return rows, len(rows) > 0 && rows[len(rows)-1].ID >= second[0].ID
		})
		if len(rows) != 2 || rows[0] != first[0] || rows[1] != second[0] {
			t.Errorf("%s returned %+v; want only %+v and %+v", route, rows, first[0], second[0])
		}
	}
}
