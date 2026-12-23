package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestALateCommittingLowIDIsAfterTheWatermark(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	older := rig.issue(t, project, "Earlier event ID", nil)
	newer := rig.issue(t, project, "First committed event", nil)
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
	change := rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+newer.Key, map[string]any{"status": "todo"})
	requireWorkEngineStatus(t, change, http.StatusOK)
	path := "/api/v2/engine/snapshot?project=" + project
	for _, caller := range []string{"missing", "daemon-" + otherControllerProject} {
		refused := rig.send(t, caller, http.MethodGet, path, nil)
		if refused.Code != http.StatusForbidden && refused.Code != http.StatusUnauthorized {
			t.Fatalf("%s read the project snapshot: HTTP %d: %s", caller, refused.Code, refused.Body)
		}
	}
	snapshot := rig.send(t, "daemon-"+project, http.MethodGet, path, nil)
	requireWorkEngineStatus(t, snapshot, http.StatusOK)
	view := decodeBody[engineevent.EngineSnapshot](t, snapshot)
	if view.Project != project || view.Watermark != 1 || len(view.Issues) != 2 ||
		view.Obligations == nil || view.SessionRequests == nil || view.Plans == nil || view.ArchitectAuthority == nil {
		t.Fatalf("snapshot did not describe the first commit: %s", snapshot.Body)
	}
	if _, err := tx.Exec(ctx, `insert into events (id, issue_key, seq, type, actor, payload, engine_payload, notify)
		overriding system value values ($1,$2,$3,'issue.labels_changed','{"kind":"user","id":"alice"}',
		'{"legion":true,"labels":["legion"]}', '{"run_epoch":1,"mode":"a1","mode_epoch":1,"payload":{"legion":true}}',false)`,
		low, older.Key, older.LastSeq+1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	page := rig.send(t, "daemon-"+project, http.MethodGet, "/api/v2/engine/events?project="+project+"&after="+strconv.FormatInt(view.Watermark, 10), nil)
	requireWorkEngineStatus(t, page, http.StatusOK)
	result := decodeBody[struct {
		Events    []engineevent.IssueLabelsChangedEngine `json:"events"`
		NextAfter int64                                  `json:"next_after"`
	}](t, page)
	if len(result.Events) != 1 || result.Events[0].IssueKey != older.Key || result.Events[0].EventSeq != 2 ||
		result.Events[0].EventID != "dispatch-"+strconv.FormatInt(low, 10) || result.NextAfter != 2 {
		t.Fatalf("late commit was skipped or replayed twice: %s", page.Body)
	}
}

func TestCurrentArchitectAuthorityAndRequestDigestAreFenced(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	rig.broker.Says("foreign-daemon", liveDaemonTokenOf(caller.jkt, "OTHER"))
	path := "/api/v2/issues/" + key
	authority := engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: revision, AuthorityEpoch: 2, SessionAttempt: uuid.NewString()}
	postAuthority := func(token string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/architect-authority", token, authority))
	}
	for _, token := range []string{"worker", "foreign-daemon"} {
		refused := postAuthority(token)
		if refused.Code != http.StatusForbidden && refused.Code != http.StatusNotFound {
			t.Fatalf("%s wrote architect authority: HTTP %d: %s", token, refused.Code, refused.Body)
		}
	}
	accepted := postAuthority("daemon")
	requireWorkEngineStatus(t, accepted, http.StatusOK)
	requireSameWorkAnswer(t, accepted, postAuthority("daemon"))
	post := func(body map[string]any) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", body))
	}
	assertRefused := func(response *httptest.ResponseRecorder, expected string) {
		t.Helper()
		requireWorkEngineStatus(t, response, http.StatusConflict)
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Reason == nil || *answer.Reason != expected {
			t.Fatalf("wanted %s, got %s", expected, response.Body)
		}
	}
	assertRefused(post(workLedgerBody(revision)), "authority_stale")
	active := workLedgerBody(revision)
	active["authority_epoch"] = 2
	committed := post(active)
	requireWorkEngineStatus(t, committed, http.StatusOK)
	requireSameWorkAnswer(t, committed, post(active))
	active["expected_record_revision"] = 1
	assertRefused(post(active), "request_id_reused")
}
