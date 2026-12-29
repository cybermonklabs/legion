package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASessionTheServerAcceptsIsChargedOnEveryPathThatAcceptsIt: a session that a credential
// proving none names, and that the server accepts by the request's own rule, is charged its
// request's database time on each path that answers it: both calls of a keyed write that names
// it in ?session=, whether the run writes or refuses it, both calls of a keyed upload by the
// shared token whose v1 form or v2 body names it as the actor, the replay of such an upload whose
// run committed and never stored its answer, both calls of a keyed unchanged v2 answer, which
// commits nothing, the unchanged repeat of a v2 answer and of a v2 decline whose body actor names
// it, and a direct-conversation read by the shared token or by a personal token without the person
// scope that names it in ?session=. Controls: a keyed replay is charged as its first call was, so
// a keyed v2 write whose body carries an actor its route does not declare, and a keyed v1 request
// whose route ignores ?session=, stay on the token at both calls, and a key stored with no session,
// as the release before stored every key, replays charged to its credential; a person's ?session=
// on a direct-conversation read is not read, so the person stays charged; a body actor naming
// another session than the one a broker token proved is not accepted, so the proven session stays
// charged, on a write it refuses and on an unchanged repeat it answers; and on a keyed follower
// write and subscriber removal by a person's token, a body actor naming another session than the
// path's is charged where the server takes it as the actor; where the server refuses it for naming
// another session than ?session=, the session ?session= names, which the server took, is charged,
// as on a keyed resolve or reword of an ask, where a resolve by the session that asked, or by a
// token without the person scope, is charged to the body's session whatever ?session= names; and a
// token without the person scope that names another session than the path is refused at the caller
// gate and charged as itself, on the list and the report of unsubscribe requests too, whose gate
// admits the path's own session, which is charged; a session that a credential proves is charged
// for that list, and for the list of another session, which it may not read. A session id
// longer than the line keeps is stored with its key, and charged at both calls, cut as the line
// cuts it. A keyed role-holder write by the shared token and a keyed
// controller write by a token without the person scope, each naming a session its gate refuses,
// are charged as the credential at both calls: the shared token to its address, the token to
// itself. A keyed write that a broker token's session sent, repeated by a personal token of the
// same person, is charged to that session where the request names it, in its actor or in the
// session parameter its route reads, and to the personal token where the request names none. Every
// answer to a repeat that the key matched, once the run committed, is charged to the session the run
// stored as it committed: KEY_IN_FLIGHT, KEY_COMMITTED, RECOVERY_UNREADABLE, a replay that fails,
// and, on the status change, which a repeat resumes, a key freed while the repeat's body arrives, a take-over that other
// repeats win each time, one that fails, a claim or a read of the key that fails after a lost
// take-over, the 404 of a repeat whose own run has ended, and the 404 of a repeat whose person may
// no longer read the row. A repeat answered
// KEY_IN_FLIGHT before the run committed is charged to its own token, and one that the token's
// person sends signed in is charged to the person.
//
//nolint:paralleltest // it swaps the default logger (captureLog).
func TestASessionTheServerAcceptsIsChargedOnEveryPathThatAcceptsIt(t *testing.T) {
	type sharesRig struct {
		logged  *logBuffer
		charged *chargeLog
		options testServerOptions
	}
	newRig := func(t *testing.T) sharesRig {
		t.Helper()
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		return sharesRig{logged: logged, charged: charged,
			options: testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares}}
	}
	jsonRequest := func(t *testing.T, method, target, token string, body any) *http.Request {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode %s %s: %v", method, target, err)
			}
			reader = bytes.NewReader(encoded)
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, reader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		return req
	}
	const named = "session-the-request-names"
	namedActor := map[string]any{"kind": "session", "id": named}
	multipartUpload := func(t *testing.T, target string) *http.Request {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary("a-keyed-upload-boundary"); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("name", "notes.bin"); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("actor", `{"kind":"session","id":"`+named+`"}`); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("file", "notes.bin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte("the notes of a keyed upload")); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("Authorization", "Bearer agent-token")
		req.Header.Set("Idempotency-Key", "a-keyed-multipart-upload")
		return req
	}

	t.Run("both calls of a keyed write with its session parameter", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed review names its session", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+named, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", "keyed-write-with-a-named-session")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		measured.send(t, write(), named)
		measured.send(t, write(), named)
	})

	t.Run("both calls of a refused keyed write whose session parameter names the session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed answer to a question it misread names its session", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		answer := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer?session="+named, token.Token,
				map[string]any{"selected": []string{"Yes"}, "expected_edited_at": "2000-01-01T00:00:00Z"})
			req.Header.Set("Idempotency-Key", "a-keyed-refused-answer")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusConflict)
		measured.send(t, answer(), named)
		measured.send(t, answer(), named)
	})

	const pathSession, bodySession = "session-the-path-names", "session-the-body-names"
	for _, route := range []struct {
		name     string
		method   string
		accepted int
		listener bool
		target   func(issueKey, askID string) string
	}{
		{"follower write", http.MethodPut, http.StatusOK, false, func(_, askID string) string {
			return "/api/v2/asks/" + askID + "/followers/" + pathSession
		}},
		{"subscriber removal", http.MethodDelete, http.StatusAccepted, true, func(issueKey, _ string) string {
			return "/api/v2/issues/" + issueKey + "/subscribers/" + pathSession
		}},
	} {
		key := strings.ReplaceAll(route.name, " ", "-")
		pathWrite := func(t *testing.T, target, token, idempotencyKey string) *http.Request {
			t.Helper()
			req := jsonRequest(t, route.method, target, token, map[string]any{"actor": map[string]any{"kind": "session", "id": bodySession}})
			req.Header.Set("Idempotency-Key", idempotencyKey)
			return req
		}
		t.Run("both calls of a refused keyed "+route.name+" whose body names another session than its session parameter", func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+route.name+" names two sessions", "A spec")
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			target := route.target(issue.Key, askID) + "?session=" + named
			measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusForbidden)
			measured.send(t, pathWrite(t, target, token.Token, "a-refused-"+key), named)
			measured.send(t, pathWrite(t, target, token.Token, "a-refused-"+key), named)
		})
		t.Run("both calls of a keyed "+route.name+" whose body names another session than its path", func(t *testing.T) {
			rig := newRig(t)
			var listener *fakeListener
			if route.listener {
				rig.options.envoyURL, listener = newFakeListener(t, nil, nil)
			}
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+route.name+" acts as its body's session", "A spec")
			if listener != nil {
				listener.mu.Lock()
				listener.interests[pathSession] = []string{issueSubscriberBase(issue.Key) + ".>"}
				listener.mu.Unlock()
			}
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			target := route.target(issue.Key, askID)
			measured := measureCharges(handler, rig.logged, rig.charged, "session", route.accepted)
			measured.send(t, pathWrite(t, target, token.Token, "an-accepted-"+key), bodySession)
			measured.send(t, pathWrite(t, target, token.Token, "an-accepted-"+key), bodySession)
		})
		t.Run("both calls of a refused keyed "+route.name+" by a token without the person scope whose body names another session than its path", func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+route.name+" its gate refuses", "A spec")
			token := mintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			target := route.target(issue.Key, askID)
			measured := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
			measured.send(t, pathWrite(t, target, token.Token, "a-gated-"+key), token.ID)
			measured.send(t, pathWrite(t, target, token.Token, "a-gated-"+key), token.ID)
		})
	}

	t.Run("both calls of a keyed unsubscribe report by a token without the person scope", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		token := mintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
		report := func(actor, idempotencyKey string) *http.Request {
			req := jsonRequest(t, http.MethodPut, "/api/v2/agents/"+pathSession+"/unsubscribe-requests/no-such-request/report", token.Token,
				map[string]any{"actor": map[string]any{"kind": "session", "id": actor}})
			req.Header.Set("Idempotency-Key", idempotencyKey)
			return req
		}
		refused := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
		refused.send(t, report(bodySession, "a-gated-report"), token.ID)
		refused.send(t, report(bodySession, "a-gated-report"), token.ID)
		accepted := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusNotFound)
		accepted.send(t, report(pathSession, "an-accepted-report"), pathSession)
		accepted.send(t, report(pathSession, "an-accepted-report"), pathSession)
	})

	const unsubscribeRequests = "/api/v2/agents/%s/unsubscribe-requests"

	t.Run("the list of unsubscribe requests read by a token without the person scope", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		token := mintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
		target := fmt.Sprintf(unsubscribeRequests, pathSession)
		accepted := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		accepted.send(t, jsonRequest(t, http.MethodGet, target, token.Token, nil), pathSession)
		refused := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
		refused.send(t, jsonRequest(t, http.MethodGet, target+"?session="+named, token.Token, nil), token.ID)
	})

	t.Run("the list of unsubscribe requests read by a credential that proves its session", func(t *testing.T) {
		rig := newRig(t)
		broker := newBrokerTokenRigOn(t, rig.options)
		caller := newBrokerCaller(t)
		const token = "a-dev-box-token-that-lists-its-unsubscribe-requests"
		broker.broker.Says(token, personScopedTokenAnswer(caller.jkt))
		list := func(session string) *http.Request {
			return caller.presenting(t, http.MethodGet, fmt.Sprintf(unsubscribeRequests, session), token, nil)
		}
		accepted := measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusOK)
		accepted.send(t, list(brokerTestSession), brokerTestSession)
		refused := measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusForbidden)
		refused.send(t, list(pathSession), brokerTestSession)
	})

	for _, route := range []struct {
		name       string
		method     string
		target     string
		askerWrite bool
		body       map[string]any
	}{
		{"v2 resolve", http.MethodPut, "/api/v2/asks/{id}/state", true, map[string]any{"state": "resolved", "reason": "Settled in the thread."}},
		{"v1 resolve", http.MethodPost, "/api/v1/asks/{id}/resolve", true, map[string]any{"kind": "resolved", "reason": "Settled in the thread."}},
		{"v2 reword", http.MethodPatch, "/api/v2/asks/{id}", false, map[string]any{"question": "Which of the two options?"}},
		{"v1 reword", http.MethodPatch, "/api/v1/asks/{id}", false, map[string]any{"question": "Which of the two options?"}},
	} {
		askWrite := func(t *testing.T, askID, token, actor string) *http.Request {
			t.Helper()
			body := maps.Clone(route.body)
			body["actor"] = map[string]any{"kind": "session", "id": actor}
			req := jsonRequest(t, route.method, strings.Replace(route.target, "{id}", askID, 1)+"?session="+named, token, body)
			req.Header.Set("Idempotency-Key", "a-keyed-ask-write")
			return req
		}
		t.Run("both calls of a refused keyed "+route.name+" whose body names another session than its session parameter", func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+route.name+" names two sessions", "A spec")
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusForbidden)
			measured.send(t, askWrite(t, askID, token.Token, bodySession), named)
			measured.send(t, askWrite(t, askID, token.Token, bodySession), named)
		})
		if !route.askerWrite {
			continue
		}
		t.Run("both calls of a keyed "+route.name+" by a token without the person scope whose body names another session than its session parameter", func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+route.name+" acts as its body's session", "A spec")
			token := mintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			measured.send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
			measured.send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
		})
		t.Run("both calls of a keyed "+route.name+" by the asking session its body names beside another session parameter", func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+route.name+" by the session that asked", "A spec")
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, issue.Key, bodySession, "Which option?")
			measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			measured.send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
			measured.send(t, askWrite(t, askID, token.Token, bodySession), bodySession)
		})
	}

	t.Run("both calls of a refused keyed upload whose body names a session longer than the line keeps", func(t *testing.T) {
		rig := newRig(t)
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed upload names an overlong session", "A spec")
		overlong := strings.Repeat("s", 1<<20)
		upload := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", "agent-token",
				map[string]any{"name": "", "content": "# Notes\n", "actor": map[string]any{"kind": "session", "id": overlong}})
			req.Header.Set("Idempotency-Key", "a-keyed-upload-by-an-overlong-session")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusBadRequest)
		measured.send(t, upload(), accesslog.Clip(overlong))
		var kept string
		if err := stored.Pool.QueryRow(context.Background(),
			`select left(charged_session, 1000) from request_keys where idempotency_key = $1`, "a-keyed-upload-by-an-overlong-session").Scan(&kept); err != nil {
			t.Fatalf("read the session stored with the key: %v", err)
		}
		if kept != accesslog.Clip(overlong) {
			t.Fatalf("the key keeps %d or more bytes of the session it was charged to, want the %d the line and the share keep", len(kept), len(accesslog.Clip(overlong)))
		}
		measured.send(t, upload(), accesslog.Clip(overlong))
	})

	t.Run("both calls of a keyed role-holder write its daemon gate refuses, by the shared token naming a session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A role-holder write by a session that is not its daemon", "A spec")
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-set", "agent-token",
				map[string]any{"holders": []any{}, "actor": map[string]any{"kind": "session", "id": bodySession}})
			req.Header.Set("Idempotency-Key", "a-gated-role-holder-write")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "address", http.StatusForbidden)
		measured.send(t, write(), "192.0.2.1")
		measured.send(t, write(), "192.0.2.1")
	})

	for _, plan := range []struct {
		form string
		task map[string]any
	}{
		{"positional plan", map[string]any{"id": "work", "steps": []string{"implementer"}}},
		{"task plan", map[string]any{"id": "work", "role": "implementer"}},
	} {
		t.Run("both calls of a keyed "+plan.form+" its gate refuses, by a token without the person scope naming a session", func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A "+plan.form+" by a session that is not its daemon", "A spec")
			token := mintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
			write := func() *http.Request {
				req := jsonRequest(t, http.MethodPut, "/api/v2/issues/"+issue.Key+"/plans/6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d12", token.Token, map[string]any{
					"generation": 1, "source": "default", "tasks": []any{plan.task},
					"actor": map[string]any{"kind": "session", "id": bodySession},
				})
				req.Header.Set("Idempotency-Key", "a-gated-plan")
				return req
			}
			measured := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
			measured.send(t, write(), token.ID)
			measured.send(t, write(), token.ID)
		})
	}

	t.Run("both calls of a keyed controller write its gate refuses, by a token without the person scope naming a session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		createInteractionIssue(t, handler, "ACT", "A project whose controller a session cannot name", "A spec")
		token := mintPersonalToken(t, handler, "alice", "session-only", []string{model.ScopeIssueCreate})
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPut, "/api/v2/projects/ACT/controller", token.Token,
				map[string]any{"session": "controller-session", "actor": map[string]any{"kind": "session", "id": bodySession}})
			req.Header.Set("Idempotency-Key", "a-gated-controller-write")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusForbidden)
		measured.send(t, write(), token.ID)
		measured.send(t, write(), token.ID)
	})

	t.Run("both calls of a keyed v1 multipart upload whose form names the session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed upload names its session in its form", "A spec")
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		measured.send(t, multipartUpload(t, "/api/v1/issues/"+issue.Key+"/artifacts"), named)
		measured.send(t, multipartUpload(t, "/api/v1/issues/"+issue.Key+"/artifacts"), named)
	})

	t.Run("the replay of a keyed upload whose run committed and never stored its answer", func(t *testing.T) {
		rig := newRig(t)
		rig.options.store = tracedStore(t, settleNeverLands{})
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed upload whose answer was never stored", "A spec")
		target := "/api/v1/issues/" + issue.Key + "/artifacts"
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		measured.send(t, multipartUpload(t, target), named)
		lapsed, err := stored.Pool.Exec(context.Background(), `
			update request_keys set leased_at = now() - interval '2 minutes'
			where idempotency_key = $1 and status is null and committed_at is not null and recovery is not null
		`, "a-keyed-multipart-upload")
		if err != nil || lapsed.RowsAffected() != 1 {
			t.Fatalf("lapse the key of a run that committed and stored no answer: %d rows, %v; want its one row", lapsed.RowsAffected(), err)
		}
		measured.send(t, multipartUpload(t, target), named)
	})

	t.Run("both calls of a keyed v2 upload whose body names the session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed upload names its session in its body", "A spec")
		upload := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", "agent-token",
				map[string]any{"name": "notes.md", "content": "# Notes\n", "actor": namedActor})
			req.Header.Set("Idempotency-Key", "a-keyed-v2-upload")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		measured.send(t, upload(), named)
		measured.send(t, upload(), named)
	})

	t.Run("both calls of a keyed unchanged v2 answer whose body actor names the session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A named session answers again under a key", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		answer := func(key string) *http.Request {
			req := jsonRequest(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token.Token, map[string]any{
				"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": namedActor,
			})
			if key != "" {
				req.Header.Set("Idempotency-Key", key)
			}
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		measured.send(t, answer(""), named)
		measured.send(t, answer("a-keyed-unchanged-answer"), named)
		measured.send(t, answer("a-keyed-unchanged-answer"), named)
	})

	t.Run("control: a keyed v2 write whose body carries an actor its route does not declare", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed mark carries an undeclared actor", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		mark := func() *http.Request {
			req := jsonRequest(t, http.MethodPatch, "/api/v2/me/marks", token.Token, map[string]any{
				"items": []map[string]any{{"kind": "issue", "id": issue.Key, "pinned": true}},
				"actor": namedActor,
			})
			req.Header.Set("Idempotency-Key", "a-keyed-write-with-an-undeclared-actor")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusOK)
		measured.send(t, mark(), token.ID)
		measured.send(t, mark(), token.ID)
	})

	t.Run("control: a keyed v1 request whose route ignores its session parameter", func(t *testing.T) {
		rig := newRig(t)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		roundTrip := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/markdown/round-trip?session="+named, token.Token,
				map[string]any{"markdown": "# Notes\n"})
			req.Header.Set("Idempotency-Key", "a-keyed-request-that-ignores-its-session")
			return req
		}
		measured := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusOK)
		measured.send(t, roundTrip(), token.ID)
		measured.send(t, roundTrip(), token.ID)
	})

	t.Run("control: a key stored with no session replays charged to its credential", func(t *testing.T) {
		rig := newRig(t)
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A key the release before stored", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		const key = "a-key-stored-with-no-session"
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+named, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		first := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated)
		first.send(t, write(), named)
		cleared, err := stored.Pool.Exec(context.Background(),
			`update request_keys set charged_session = null where idempotency_key = $1 and charged_session = $2`, key, named)
		if err != nil || cleared.RowsAffected() != 1 {
			t.Fatalf("clear the session stored with the key: %d rows, %v; want the one row the first call stored with %q", cleared.RowsAffected(), err, named)
		}
		replayed := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusCreated)
		replayed.send(t, write(), token.ID)
	})

	for _, unchanged := range []struct {
		name string
		body map[string]any
	}{
		{"an unchanged v2 answer with a body actor", map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
		{"an unchanged v2 decline with a body actor", map[string]any{"state": "declined", "reason": "Not now."}},
	} {
		t.Run(unchanged.name, func(t *testing.T) {
			rig := newRig(t)
			handler, _, _, _ := newRegisteredTestServer(t, rig.options)
			issue := createInteractionIssue(t, handler, "ACT", "A named session answers twice", "A spec")
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
			state := func() *http.Request {
				body := map[string]any{"actor": map[string]any{"kind": "session", "id": named}}
				for field, value := range unchanged.body {
					body[field] = value
				}
				return jsonRequest(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token.Token, body)
			}
			measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
			measured.send(t, state(), named)
			measured.send(t, state(), named)
		})
	}

	t.Run("the shared token reading a direct conversation as its session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, root, _, _ := directConversationOn(t, "alice", rig.options)
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		measured.send(t, jsonRequest(t, http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", "agent-token", nil), "s1")
	})

	t.Run("a personal token without the person scope reading a direct conversation as its session", func(t *testing.T) {
		rig := newRig(t)
		handler, _, root, _, _ := directConversationOn(t, "alice", rig.options)
		token := mintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeIssueCreate})
		measured := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK)
		measured.send(t, jsonRequest(t, http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", token.Token, nil), "s1")
	})

	t.Run("control: a person's session parameter on a direct-conversation read is not read", func(t *testing.T) {
		rig := newRig(t)
		handler, _, root, _, _ := directConversationOn(t, "alice", rig.options)
		read := httptest.NewRequest(http.MethodGet, "/api/v1/messages/"+root.ID+"?session=s1", nil)
		read.Header.Set("X-Dispatch-User", "alice")
		measured := measureCharges(handler, rig.logged, rig.charged, "person", http.StatusOK)
		measured.send(t, read, "alice")
	})

	t.Run("control: a body actor naming another session than a broker token proved", func(t *testing.T) {
		rig := newRig(t)
		broker := newBrokerTokenRigOn(t, rig.options)
		issue := createInteractionIssue(t, broker.handler, "ACT", "A body names a session the credential did not prove", "A spec")
		caller := newBrokerCaller(t)
		const token = "a-dev-box-token-whose-body-names-another-session"
		broker.broker.Says(token, personScopedTokenAnswer(caller.jkt))
		askID := openAskAs(t, broker.handler, issue.Key, "session-asking", "Which option?")
		answer := func(actor string) *http.Request {
			body := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}
			if actor != "" {
				body["actor"] = map[string]any{"kind": "session", "id": actor}
			}
			return caller.presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, body)
		}
		refused := measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusForbidden)
		refused.send(t, answer(named), brokerTestSession)
		answered := measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusOK)
		answered.send(t, answer(""), brokerTestSession)
		answered.send(t, answer(named), brokerTestSession)
	})

	provenActor := map[string]any{"kind": "session", "id": brokerTestSession}
	for _, repeated := range []struct {
		name   string
		asker  string
		method string
		path   func(issueKey, askID string) string
		body   map[string]any
		status int
		named  bool
	}{
		{
			name: "a v2 answer whose actor names the session", method: http.MethodPut, status: http.StatusOK, named: true,
			path: func(_, askID string) string { return "/api/v2/asks/" + askID + "/state" },
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": provenActor},
		},
		{
			name: "a comment whose actor names the session", method: http.MethodPost, status: http.StatusCreated, named: true,
			path: func(issueKey, _ string) string { return "/api/v1/issues/" + issueKey + "/comments" },
			body: map[string]any{"body": "The harbor opens at noon.", "actor": provenActor},
		},
		{
			name: "a decline whose session parameter names the session", method: http.MethodPost, status: http.StatusOK, named: true,
			path: func(_, askID string) string {
				return "/api/v1/asks/" + askID + "/decline?session=" + brokerTestSession
			},
			body: map[string]any{"note": "Not now."},
		},
		{
			name: "a resolve of the session's own ask whose session parameter names the session", asker: brokerTestSession,
			method: http.MethodPost, status: http.StatusOK, named: true,
			path: func(_, askID string) string {
				return "/api/v1/asks/" + askID + "/resolve?session=" + brokerTestSession
			},
			body: map[string]any{"kind": "resolved", "reason": "Settled on the thread."},
		},
		{
			name: "control: a v2 answer that names no session", method: http.MethodPut, status: http.StatusOK,
			path: func(_, askID string) string { return "/api/v2/asks/" + askID + "/state" },
			body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
		},
	} {
		t.Run("a personal token repeats what a broker token's session sent: "+repeated.name, func(t *testing.T) {
			rig := newRig(t)
			broker := newBrokerTokenRigOn(t, rig.options)
			issue := createInteractionIssue(t, broker.handler, "ACT", "Two credentials of one person send one keyed write", "A spec")
			caller := newBrokerCaller(t)
			const token = "a-dev-box-token-whose-keyed-write-is-repeated"
			broker.broker.Says(token, personScopedTokenAnswer(caller.jkt))
			personal := mintPersonalToken(t, broker.handler, brokerTestPerson, actingTokenName, nil)
			askID := openAskAs(t, broker.handler, issue.Key, cmp.Or(repeated.asker, "session-asking"), "Which option?")
			path := repeated.path(issue.Key, askID)
			const key = "a-keyed-write-that-two-credentials-send"
			first := caller.presenting(t, repeated.method, path, token, repeated.body)
			first.Header.Set("Idempotency-Key", key)
			measureCharges(broker.handler, rig.logged, rig.charged, "session", repeated.status).send(t, first, brokerTestSession)
			repeat := jsonRequest(t, repeated.method, path, personal.Token, repeated.body)
			repeat.Header.Set("Idempotency-Key", key)
			kind, charged := "token", personal.ID
			if repeated.named {
				kind, charged = "session", brokerTestSession
			}
			measureCharges(broker.handler, rig.logged, rig.charged, kind, repeated.status).send(t, repeat, charged)
		})
	}

	t.Run("a repeat answered KEY_IN_FLIGHT after its run committed, and KEY_COMMITTED once the lease lapsed", func(t *testing.T) {
		rig := newRig(t)
		rig.options.store = tracedStore(t, settleNeverLands{})
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed review whose answer was never stored", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		const key = "a-keyed-review-whose-answer-was-lost"
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews?session="+named, token.Token,
				map[string]any{"state": "changes_requested", "reason": "Keep the reason"})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).send(t, write(), named)
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusConflict).send(t, write(), named)
		byThePerson := write()
		byThePerson.Header.Del("Authorization")
		byThePerson.Header.Set("X-Dispatch-User", "alice")
		measureCharges(handler, rig.logged, rig.charged, "person", http.StatusConflict).send(t, byThePerson, "alice")
		lapsed, err := stored.Pool.Exec(context.Background(), `
			update request_keys set leased_at = now() - interval '2 minutes'
			where idempotency_key = $1 and status is null and committed_at is not null
		`, key)
		if err != nil || lapsed.RowsAffected() != 1 {
			t.Fatalf("lapse the key of a run that committed and stored no answer: %d rows, %v; want its one row", lapsed.RowsAffected(), err)
		}
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusConflict).send(t, write(), named)
	})

	for _, unsettled := range []struct {
		name  string
		body  map[string]any
		named bool
	}{
		{"names the session", map[string]any{"body": "The harbor opens at noon.", "actor": provenActor}, true},
		{"control: names no session", map[string]any{"body": "The harbor opens at noon."}, false},
	} {
		t.Run("a personal token repeats a broker token's write that committed and is still in flight: "+unsettled.name, func(t *testing.T) {
			rig := newRig(t)
			rig.options.store = tracedStore(t, settleNeverLands{})
			broker := newBrokerTokenRigOn(t, rig.options)
			issue := createInteractionIssue(t, broker.handler, "ACT", "A run that has not stored its answer", "A spec")
			caller := newBrokerCaller(t)
			const token = "a-dev-box-token-whose-run-stores-no-answer"
			broker.broker.Says(token, personScopedTokenAnswer(caller.jkt))
			personal := mintPersonalToken(t, broker.handler, brokerTestPerson, actingTokenName, nil)
			const key = "a-keyed-comment-still-in-flight"
			path := "/api/v1/issues/" + issue.Key + "/comments"
			first := caller.presenting(t, http.MethodPost, path, token, unsettled.body)
			first.Header.Set("Idempotency-Key", key)
			measureCharges(broker.handler, rig.logged, rig.charged, "session", http.StatusCreated).send(t, first, brokerTestSession)
			repeat := jsonRequest(t, http.MethodPost, path, personal.Token, unsettled.body)
			repeat.Header.Set("Idempotency-Key", key)
			kind, charged := "token", personal.ID
			if unsettled.named {
				kind, charged = "session", brokerTestSession
			}
			measureCharges(broker.handler, rig.logged, rig.charged, kind, http.StatusConflict).send(t, repeat, charged)
		})
	}

	t.Run("control: a repeat answered KEY_IN_FLIGHT before its run committed", func(t *testing.T) {
		rig := newRig(t)
		held := &heldQuery{sql: "update request_keys set committed_at", reached: make(chan struct{}), release: make(chan struct{})}
		rig.options.store = tracedStore(t, held)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A run that has not committed", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", token.Token,
				map[string]any{"body": "The harbor opens at noon.", "actor": namedActor})
			req.Header.Set("Idempotency-Key", "a-keyed-comment-not-committed")
			return req
		}
		held.armed.Store(true)
		release := sync.OnceFunc(func() { close(held.release) })
		testcleanup.Add(t, release)
		first, answered := httptest.NewRecorder(), make(chan struct{})
		go func() {
			defer close(answered)
			handler.ServeHTTP(first, write())
		}()
		testwait.Receive(t, "the first run to reach its commit", held.reached)
		measureCharges(handler, rig.logged, rig.charged, "token", http.StatusConflict).send(t, write(), token.ID)
		release()
		testwait.Receive(t, "the first run's answer", answered)
		if first.Code != http.StatusCreated {
			t.Fatalf("the first run answered %d %s, want 201", first.Code, first.Body.String())
		}
	})

	t.Run("a repeat of a message whose recovery point this build cannot read, answered RECOVERY_UNREADABLE", func(t *testing.T) {
		rig := newRig(t)
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A message of a later build", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		const key = "a-keyed-message-of-a-later-build"
		write := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", token.Token,
				map[string]any{"body": "A post on the issue.", "actor": namedActor})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		change := func(query string) {
			t.Helper()
			if tag, err := stored.Pool.Exec(context.Background(), query, key); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows, %v; want one", query, tag.RowsAffected(), err)
			}
		}
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).send(t, write(), named)
		change(`update request_keys set recovery = jsonb_set(recovery, '{message_id}', to_jsonb(gen_random_uuid()::text))
			where idempotency_key = $1 and status = 201`)
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusServiceUnavailable).send(t, write(), named)
		change(`update request_keys set charged_session = null where idempotency_key = $1`)
		measureCharges(handler, rig.logged, rig.charged, "token", http.StatusServiceUnavailable).send(t, write(), token.ID)
	})

	t.Run("a repeat of a resolve whose person may no longer read the ask, and a first resolve there", func(t *testing.T) {
		rig := newRig(t)
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A project that turns private between two calls", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		resolved := openAskAs(t, handler, issue.Key, "session-asking", "Which option?")
		open := openAskAs(t, handler, issue.Key, "session-asking", "Which color?")
		resolve := func(askID, idempotencyKey string) *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", token.Token,
				map[string]any{"kind": "resolved", "reason": "Settled in the thread.", "actor": namedActor})
			req.Header.Set("Idempotency-Key", idempotencyKey)
			return req
		}
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK).send(t, resolve(resolved, "a-resolve-then-hidden"), named)
		seedExec(t, stored, "ACT made private", `update projects set owner = 'bob', visibility = 'private' where key = 'ACT'`)
		hidden := measureCharges(handler, rig.logged, rig.charged, "session", http.StatusNotFound)
		hidden.send(t, resolve(resolved, "a-resolve-then-hidden"), named)
		hidden.send(t, resolve(resolved, "a-resolve-then-hidden"), named)
		hidden.send(t, resolve(open, "a-first-resolve-of-a-hidden-ask"), named)
	})

	t.Run("a replay that cannot read whether a delete ended its answer", func(t *testing.T) {
		rig := newRig(t)
		ended := &failedQuery{sql: answerEndedQuery}
		rig.options.store = tracedStore(t, ended)
		handler, _, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A keyed upload whose replay fails", "A spec")
		upload := func() *http.Request { return multipartUpload(t, "/api/v1/issues/"+issue.Key+"/artifacts") }
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusCreated).send(t, upload(), named)
		ended.armed.Store(true)
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusInternalServerError).send(t, upload(), named)
	})

	t.Run("a repeat of a status change whose run committed a step and stopped", func(t *testing.T) {
		rig := newRig(t)
		takeOver := &failedQuery{sql: "update request_keys set attempt = attempt + 1"}
		claimAgain := &failedQuery{sql: "insert into request_keys (login"}
		readAgain := &failedQuery{sql: "select request_digest, method, path, attempt"}
		lost := &lostTakeOver{}
		rig.options.store = tracedStore(t, settleNeverLands{}, takeOver, claimAgain, readAgain, lost)
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		lost.pool = stored.Pool
		issue := createInteractionIssue(t, handler, "ACT", "A status change that stopped", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		var run string
		if err := stored.Pool.QueryRow(context.Background(), `
			insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"session","owner":"alice"}'::jsonb, 'ACT', 'Start the issue.', now() + interval '1 hour') returning id::text
		`).Scan(&run); err != nil {
			t.Fatalf("record the run that the status change names: %v", err)
		}
		const key = "a-keyed-status-change-that-stopped"
		change := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/status-change", token.Token,
				map[string]any{"status": "todo", "actor": namedActor})
			req.Header.Set("Idempotency-Key", key)
			req.Header.Set(contracts.GoingRunHeader, run)
			return req
		}
		write := func(t *testing.T, what, query, row string) {
			t.Helper()
			if tag, err := stored.Pool.Exec(context.Background(), query, row); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows, %v; want one", what, tag.RowsAffected(), err)
			}
		}
		measureCharges(handler, rig.logged, rig.charged, "session", http.StatusOK).send(t, change(), named)
		write(t, "leave the run's changes unfinished", `
			update request_keys set recovery = jsonb_set(recovery, '{finished}', 'false')
			where idempotency_key = $1 and status is null and committed_at is not null`, key)
		repeat := func(t *testing.T, request *http.Request, status int) {
			t.Helper()
			measureCharges(handler, rig.logged, rig.charged, "session", status).send(t, request, named)
		}

		t.Run("its key freed while the repeat's body arrives", func(t *testing.T) {
			drained := change()
			drained.Body = &lapsingBody{ReadCloser: drained.Body, lapse: func() {
				write(t, "lapse the key while the repeat's body arrives", `
					update request_keys set leased_at = now() - interval '2 minutes'
					where idempotency_key = $1 and status is null`, key)
			}}
			repeat(t, drained, http.StatusConflict)
		})
		t.Run("every take-over lost to another repeat", func(t *testing.T) {
			lost.armed.Store(true)
			defer lost.armed.Store(false)
			repeat(t, change(), http.StatusConflict)
			if got := lost.taken.Load(); got != keyedClaimTries {
				t.Errorf("the repeat lost %d take-overs, want all its %d tries", got, keyedClaimTries)
			}
		})
		for _, next := range []struct {
			name  string
			fails *failedQuery
		}{
			{"a take-over lost and the next claim failed", claimAgain},
			{"a take-over lost and the next read of the key failed", readAgain},
		} {
			t.Run(next.name, func(t *testing.T) {
				lost.then = next.fails
				lost.armed.Store(true)
				defer func() {
					lost.armed.Store(false)
					next.fails.armed.Store(false)
				}()
				repeat(t, change(), http.StatusInternalServerError)
			})
		}
		t.Run("a take-over whose statement fails", func(t *testing.T) {
			takeOver.armed.Store(true)
			defer takeOver.armed.Store(false)
			repeat(t, change(), http.StatusInternalServerError)
		})
		t.Run("its own run ended", func(t *testing.T) {
			write(t, "end the run that the status change names", `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, run)
			repeat(t, change(), http.StatusNotFound)
		})
	})

	t.Run("a take-over of a key that holds a session, whose own run is refused for naming none", func(t *testing.T) {
		rig := newRig(t)
		rig.options.store = tracedStore(t, settleNeverLands{})
		handler, stored, _, _ := newRegisteredTestServer(t, rig.options)
		issue := createInteractionIssue(t, handler, "ACT", "A status change that a session began", "A spec")
		token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
		const key = "a-keyed-status-change-taken-over"
		change := func() *http.Request {
			req := jsonRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/status-change", token.Token, map[string]any{"status": "todo"})
			req.Header.Set("Idempotency-Key", key)
			return req
		}
		attempt := func() (attempt int) {
			t.Helper()
			if err := stored.Pool.QueryRow(context.Background(), `select attempt from request_keys where idempotency_key = $1`, key).Scan(&attempt); err != nil {
				t.Fatalf("read the key's attempt: %v", err)
			}
			return attempt
		}
		charged := measureCharges(handler, rig.logged, rig.charged, "token", http.StatusBadRequest)
		charged.send(t, change(), token.ID)
		if tag, err := stored.Pool.Exec(context.Background(), `
			update request_keys set charged_session = $2, leased_at = now() - interval '2 minutes'
			where idempotency_key = $1 and status is null`, key, named); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("lapse the key and leave it the session of an earlier run: %d rows, %v; want one", tag.RowsAffected(), err)
		}
		first := attempt()
		charged.send(t, change(), token.ID)
		if again := attempt(); again != first+1 {
			t.Fatalf("the repeat left the key at attempt %d, want %d: it took nothing over", again, first+1)
		}
	})
}

func TestAnAcceptedPlanWriteIsChargedToTheSessionItNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, key string }{
		{"under a key, and its repeat", "a-key-of-an-accepted-plan"},
		{"with no key, and once more unchanged", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := serverLog()
			shares, charged := newObservedShares(metrics.New(), clock.Real())
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), logger: logger, shares: shares})
			issue := createInteractionIssue(t, handler, "ACT", "A plan that its daemon writes", "A spec")
			body, err := json.Marshal(map[string]any{
				"actor": daemonSessionOf("ACT"), "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": 1,
				"tasks": []map[string]any{{"id": "a", "block_id": uuid.NewString(), "steps": []string{"implementer"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			target := "/api/v1/issues/" + issue.Key + "/plans/" + uuid.NewString()
			write := func() *http.Request {
				request := httptest.NewRequest(http.MethodPut, target, bytes.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer agent-token")
				if row.key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, row.key)
				}
				return request
			}
			accepted := measureCharges(handler, logged, charged, "session", http.StatusOK)
			accepted.send(t, write(), "legion-daemon:ACT")
			accepted.send(t, write(), "legion-daemon:ACT")
		})
	}
}

// A run's report is charged to the session that the worker's token proves: at its first call, at a
// repeat that its key answers, and once more after the key was swept, when the run's own record
// answers it.
func TestARunReportRepeatedPastItsKeyIsChargedToTheSessionItsTokenProves(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	shares, charged := newObservedShares(metrics.New(), clock.Real())
	rig := newLegionStatusRigOn(t, testServerOptions{testHooks: true, store: flooredStore(t), logger: logger, shares: shares})
	issue := rig.issue(t, nil, "", "")
	daemon := rig.credential(t, legionDaemonToken)
	const session, run = "ses-reporting-worker", "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	worker := newBrokerCaller(t)
	token := liveNamedToken(worker.jkt)
	token.Session = session
	rig.broker.Says("reporting-worker", token)
	prefix := "/api/v2/issues/" + issue
	wantStatus(t, "start the step", daemon.send(t, http.MethodPut, prefix+"/steps/"+run, implementerStart(daemonSessionOf(brokerTestProject))), http.StatusOK)
	binding := uuid.NewString()
	wantStatus(t, "bind the launch", daemon.send(t, http.MethodPut, prefix+"/runs/"+run+"/launches/1"+durableReportBind,
		map[string]any{"session": session, "start": 1, "binding_id": binding}), http.StatusOK)
	report := map[string]any{"launch": 1, "binding_id": binding, "summary": "Ready for review", "commit": "0123456789abcdef0123456789abcdef01234567", "body": "{}"}
	for _, row := range []struct {
		name   string
		body   map[string]any
		status int
	}{
		{"a refused report", withFields(report, map[string]any{"binding_id": uuid.NewString()}), http.StatusConflict},
		{"an accepted report", report, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := uuid.NewString()
			write := func() *http.Request {
				return signedRunReport(t, worker, "reporting-worker", prefix+"/runs/"+run+"/reports", row.body, key)
			}
			measured := measureCharges(rig.handler, logged, charged, "session", row.status)
			measured.send(t, write(), session)
			measured.send(t, write(), session)
			if swept, err := rig.database.Pool.Exec(t.Context(), `delete from request_keys where idempotency_key = $1`, key); err != nil || swept.RowsAffected() != 1 {
				t.Fatalf("sweep the report's key: %d rows, %v; want its one", swept.RowsAffected(), err)
			}
			measured.send(t, write(), session)
		})
	}
}

func tracedStore(t *testing.T, tracers ...pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(append([]pgx.QueryTracer{config.ConnConfig.Tracer, databaseTimeFloor{}}, tracers...)...)
	})
}

type failedQuery struct {
	sql   string
	armed atomic.Bool
}

func (failed *failedQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !failed.armed.Load() || !strings.Contains(data.SQL, failed.sql) {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (*failedQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type heldQuery struct {
	sql              string
	armed            atomic.Bool
	reached, release chan struct{}
}

func (held *heldQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, held.sql) && held.armed.CompareAndSwap(true, false) {
		close(held.reached)
		<-held.release
	}
	return ctx
}

func (*heldQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type lostTakeOver struct {
	pool  *store.Pool
	armed atomic.Bool
	taken atomic.Int64
	then  *failedQuery
}

func (lost *lostTakeOver) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if lost.armed.Load() && strings.Contains(data.SQL, "update request_keys set attempt = attempt + 1") {
		if tag, err := lost.pool.Exec(context.Background(), `update request_keys set attempt = 1 + attempt where status is null`); err == nil {
			lost.taken.Add(tag.RowsAffected())
		}
		if lost.then != nil {
			lost.then.armed.Store(true)
		}
	}
	return ctx
}

func (*lostTakeOver) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type lapsingBody struct {
	io.ReadCloser
	lapse func()
}

func (body *lapsingBody) Read(p []byte) (int, error) {
	if body.lapse != nil {
		body.lapse()
		body.lapse = nil
	}
	return body.ReadCloser.Read(p)
}

type settleNeverLands struct{}

func (settleNeverLands) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "update request_keys set status = $4") {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (settleNeverLands) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
