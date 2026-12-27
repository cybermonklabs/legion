package api

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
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
// on a direct-conversation read is not read, so the person stays charged; and a body actor naming
// another session than the one a broker token proved is not accepted, so the proven session stays
// charged, on a write it refuses and on an unchanged repeat it answers.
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

	t.Run("both calls of a keyed write with its session parameter that the run refuses", func(t *testing.T) {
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
		rig.options.store = storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, databaseTimeFloor{}, settleNeverLands{})
		})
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
