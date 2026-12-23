//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func init() { registerEngineContractCase("request-answer", testEngineRequestAnswer) }

func testEngineRequestAnswer(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_LOSE_ANSWER_KINDS=architect_authority")
	tap := r.startTap(true)
	key := createScratchDispatchIssue(t, d.base)
	daemon, architect, worker := r.token("daemon", "LEGION"), r.token("architect", "LEGION"), r.token("worker", "LEGION")
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set mode='a2',status='in_progress' where key=$1`, key); err != nil {
		t.Fatal(err)
	}
	base := "/api/v2/issues/" + key
	send := func(method, path string, body any, actor func(*http.Request), want int) []byte {
		t.Helper()
		status, wire := dispatchAnswerWith(t, d.base, method, base+path, body, actor)
		if status != want {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, status, want, wire)
		}
		return wire
	}
	send(http.MethodPut, "/claim", map[string]any{"actor": map[string]string{"kind": "session", "id": r.caller(architect).Session}}, architect, http.StatusOK)
	var revision int64
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	request := engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: revision, AuthorityEpoch: 1, SessionAttempt: uuid.NewString()}
	const endpoint = "/architect-authority"
	send(http.MethodPost, endpoint, request, worker, http.StatusForbidden)
	wire, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	lost, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+base+endpoint, bytes.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	lost.Header.Set("Content-Type", "application/json")
	daemon(lost)
	if response, err := scratchDispatchClient.Do(lost); err == nil {
		response.Body.Close()
		t.Fatalf("the drop-answer control returned HTTP %d instead of EOF", response.StatusCode)
	} else if !errors.Is(err, io.EOF) {
		t.Fatalf("drop-answer control: %v", err)
	}
	first := send(http.MethodPost, endpoint, request, daemon, http.StatusOK)
	if !bytes.Equal(first, send(http.MethodPost, endpoint, request, daemon, http.StatusOK)) {
		t.Fatal("retry did not return the saved answer")
	}
	var eventID string
	if err := db.QueryRow(t.Context(), `select engine_payload->>'event_id' from events where issue_key=$1
		and type='request.answered' and engine_payload->'payload'->>'request_id'=$2`, key, request.RequestID).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	subject := "notifications.dispatch.engine.LEGION." + key + ".request.answered"
	tap.await(subject, eventID)
	var count int
	if err := db.QueryRow(t.Context(), `select count(*) from events where issue_key=$1
		and type='request.answered' and engine_payload->'payload'->>'request_id'=$2`, key, request.RequestID).Scan(&count); err != nil || count != 1 || tap.count(subject, eventID) != 1 {
		t.Fatalf("authority request wrote %d answers (read: %v)", count, err)
	}
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	request.RequestID, request.SessionAttempt, request.AuthorityEpoch, request.ExpectedRevision = uuid.NewString(), uuid.NewString(), 2, revision
	send(http.MethodPost, endpoint, request, daemon, http.StatusOK)
	decision := engineevent.EngineWorkDecisionRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: revision, AuthorityEpoch: new(int64(1)), ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{}, Actions: []json.RawMessage{}}
	refused := send(http.MethodPost, "/work-record/decisions", decision, architect, http.StatusConflict)
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(refused, &answer); err != nil || answer.Reason == nil || *answer.Reason != "authority_stale" || answer.CurrentRevision <= revision {
		t.Fatalf("the old architect was not fenced: %s (%v)", refused, err)
	}
	decision.RequestID, decision.AuthorityEpoch = uuid.NewString(), new(int64(2))
	send(http.MethodPost, "/work-record/decisions", decision, architect, http.StatusOK)
}
