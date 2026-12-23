package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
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
		insert into events (id, issue_key, seq, type, actor, payload, engine_payload, notify)
		overriding system value
		values ($1, $2, $3, 'issue.labels_changed', '{"kind":"user","id":"alice"}',
			'{"legion":true,"labels":["legion"]}',
			'{"run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}', false)
	`, low, older.Key, older.LastSeq+1)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after=0&limit=2", nil)
	requireTaken(t, "replay across both commits", response, http.StatusOK)
	page := decodeBody[struct {
		Events []struct {
			IssueKey string `json:"issue_key"`
			EventSeq int64  `json:"event_seq"`
		} `json:"events"`
		NextAfter int64 `json:"next_after"`
	}](t, response)
	if len(page.Events) != 2 || page.Events[0].IssueKey != newer.Key || page.Events[0].EventSeq != 1 ||
		page.Events[1].IssueKey != older.Key || page.Events[1].EventSeq != 2 || page.NextAfter != 2 {
		t.Fatalf("commit-ordered replay: %+v; want %s then %s, cursor 2", page, newer.Key, older.Key)
	}
}
