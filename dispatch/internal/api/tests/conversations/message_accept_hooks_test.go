//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/conversations"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/google/uuid"
)

// Every attempt that is not a person's fresh, latest, never-accepted Send or Aside of a message
// that person wrote, to this session, is refused, naming the check it failed, and nothing is
// recorded. The bearer's retry and the stale attempt are the two ways a session could otherwise
// make a person's earlier message a fresh turn in another session: a retry any bearer can
// request, and a frame forged later naming an attempt a person asked for long ago. The session's
// own reply a person retried, a person's BTW retry and a failed attempt are each a message pi-envoy
// never takes as a turn, so the page must never say one reached the conversation. Another
// person's retry is refused too: only the author's own Send or Aside becomes their turn.
func TestAcceptRefusesEveryAttemptThatIsNotAPersonsFreshLatestDeliveryToThisSession(t *testing.T) {
	t.Parallel()
	handler, database, _, _, _ := testserver.DirectConversationFrom(t, "alice")
	for _, test := range []struct {
		name    string
		prepare func(t *testing.T, handler http.Handler, database *store.Store, root model.Message,
			reply func(string) *httptest.ResponseRecorder) (string, int)
		session string
		status  int
		code    string
	}{
		{
			name: "another session's attempt",
			prepare: func(_ *testing.T, _ http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				return root.ID, 1
			},
			session: "s2", status: http.StatusForbidden, code: "ACCEPT_FORBIDDEN",
		},
		{
			name: "an attempt that does not exist",
			prepare: func(_ *testing.T, _ http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				return root.ID, 9
			},
			session: "s1", status: http.StatusNotFound, code: "MESSAGE_NOT_FOUND",
		},
		{
			name: "the session's own reply, which a person retried",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, _ model.Message, reply func(string) *httptest.ResponseRecorder) (string, int) {
				answered := reply("On it.")
				if answered.Code != http.StatusCreated {
					t.Fatalf("session's reply: status=%d body=%s", answered.Code, answered.Body.String())
				}
				own := apitest.DecodeBody[model.Message](t, answered)
				if retry := apitest.RetryDelivery(t, handler, own.ID, "steer", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's retry of the session's reply: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return own.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_WRITTEN_BY_PERSON",
		},
		{
			name: "a person's BTW retry",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if retry := apitest.RetryDelivery(t, handler, root.ID, "btw", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's BTW retry: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 2
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_ASIDE_OR_STEER",
		},
		{
			name: "an attempt the session reported failed",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				failed := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+root.ID+"/replies", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "the host refused the message",
				})
				if failed.Code != http.StatusOK || apitest.DecodeBody[apitest.AcceptedAttempt](t, failed).State != "failed" {
					t.Fatalf("session's error report: status=%d body=%s", failed.Code, failed.Body.String())
				}
				return root.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_FAILED",
		},
		{
			name: "an attempt a later one superseded",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if retry := apitest.RetryDelivery(t, handler, root.ID, "steer", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's retry: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_SUPERSEDED",
		},
		{
			name: "a message the session already took",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if accepted := apitest.AcceptDelivery(t, handler, root.ID, 1, "s1"); accepted.Code != http.StatusOK {
					t.Fatalf("first accept: status=%d body=%s", accepted.Code, accepted.Body.String())
				}
				if retry := apitest.RetryDelivery(t, handler, root.ID, "steer", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's retry: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 2
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_ALREADY_ACCEPTED",
		},
		{
			name: "a retry a session requested",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if retry := bearerRetryDelivery(t, handler, root.ID, "steer", "s-attacker"); retry.Code != http.StatusCreated {
					t.Fatalf("bearer retry: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 2
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_REQUESTED_BY_PERSON",
		},
		{
			name: "another person's retry",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if retry := apitest.RetryDelivery(t, handler, root.ID, "steer", "bob"); retry.Code != http.StatusCreated {
					t.Fatalf("bob's retry of alice's message: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 2
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_REQUESTED_BY_AUTHOR",
		},
		{
			name: "an attempt that records no requester",
			prepare: func(t *testing.T, _ http.Handler, database *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if _, err := database.Pool.Exec(context.Background(), `
					update message_deliveries set requested_by = null where message_id = $1 and attempt = 1
				`, root.ID); err != nil {
					t.Fatalf("clear the requester: %v", err)
				}
				return root.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_REQUESTED_BY_PERSON",
		},
		{
			name: "an attempt older than a minute",
			prepare: func(t *testing.T, _ http.Handler, database *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if _, err := database.Pool.Exec(context.Background(), `
					update message_deliveries set created_at = now() - interval '61 seconds'
					where message_id = $1 and attempt = 1
				`, root.ID); err != nil {
					t.Fatalf("age the attempt: %v", err)
				}
				return root.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_STALE",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := testserver.SettledDirectMessage(t, handler, database, "alice")
			reply := func(body string) *httptest.ResponseRecorder { return apitest.ReplyTo(t, handler, root.ID, body) }
			messageID, attempt := test.prepare(t, handler, database, root, reply)
			before := len(apitest.AcceptedEvents(t, database, messageID))

			refused := apitest.AcceptDelivery(t, handler, messageID, attempt, test.session)
			if refused.Code != test.status || apitest.ResponseCode(t, refused) != test.code {
				t.Fatalf("accept: status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), test.status, test.code)
			}
			assertNothingAccepted(t, database, messageID, attempt, before)

			saved := reportSaved(t, handler, messageID, attempt, test.session)
			switch test.code {
			case "ACCEPT_STALE":
				if saved.Code != http.StatusOK {
					t.Errorf("saved: status=%d body=%s, want 200 for an attempt of any age", saved.Code, saved.Body.String())
				}
				return
			case "MESSAGE_NOT_FOUND":
				test.code = "DELIVERY_NOT_FOUND"
			}
			if saved.Code != test.status || apitest.ResponseCode(t, saved) != test.code {
				t.Errorf("saved: status=%d body=%s, want %d %s", saved.Code, saved.Body.String(), test.status, test.code)
			}
			assertNothingAccepted(t, database, messageID, attempt, before)
		})
	}
	t.Run("the stale receipt is separate from the ordinary guards", testAcceptDirectSendReceipt)
}

func testAcceptDirectSendReceipt(t *testing.T) {
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var read func(ctx context.Context, sessionID, messageID string, attempt int, gotKey, gotToken string) (time.Time, string, error)
	handler, database, _, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{AgentPublisher: testserver.AcceptReceiptSeam{
		AgentPublisher: conversations.NewAgentPublishRecorder(),
		Read: func(ctx context.Context, sessionID, messageID string, attempt int, gotKey, gotToken string) (time.Time, string, error) {
			return read(ctx, sessionID, messageID, attempt, gotKey, gotToken)
		},
	}})
	for _, row := range []struct {
		name, code                       string
		status, reads                    int
		fresh, connectedOnly, v2, quoted bool
		receiptAge                       time.Duration
		change                           string
	}{
		{name: "fresh bypasses the bus", status: http.StatusOK, fresh: true},
		{name: "stale with first handling", status: http.StatusOK, reads: 1},
		{name: "v2 stale with first handling", status: http.StatusOK, reads: 1, v2: true},
		{name: "stale with a quoted request key", status: http.StatusOK, reads: 1, quoted: true},
		{name: "v2 stale with a quoted request key", status: http.StatusOK, reads: 1, v2: true, quoted: true},
		{name: "old receipt", status: http.StatusConflict, code: "ACCEPT_STALE", reads: 1, receiptAge: 61 * time.Second},
		{name: "future receipt", status: http.StatusConflict, code: "ACCEPT_STALE", reads: 1, receiptAge: -time.Minute},
		{name: "connected only stays expired", status: http.StatusConflict, code: "ACCEPT_STALE", connectedOnly: true},
		{name: "failed during lookup", status: http.StatusConflict, code: "ACCEPT_FAILED", reads: 1, change: "failed"},
		{name: "superseded during lookup", status: http.StatusConflict, code: "ACCEPT_SUPERSEDED", reads: 1, change: "superseded"},
		{name: "different settled envelope", status: http.StatusConflict, code: "ACCEPT_STALE", reads: 1, change: "different"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var readAt time.Time
			var envelope string
			reads, key := 0, uuid.NewString()
			root := testserver.SettledDirectMessage(t, handler, database, "alice")
			read = func(ctx context.Context, sessionID, messageID string, attempt int, gotKey, gotToken string) (time.Time, string, error) {
				reads++
				if sessionID != "s1" || messageID != root.ID || attempt != 1 || gotKey != key || gotToken != token {
					t.Error("Dispatch did not read proof for the exact accepted attempt and request")
				}
				switch row.change {
				case "failed":
					if _, err := database.Pool.Exec(ctx, `update message_deliveries set state = 'failed', error = 'test failure' where message_id = $1 and attempt = 1`, root.ID); err != nil {
						t.Errorf("fail the attempt while Dispatch reads proof: %v", err)
						return time.Time{}, "", err
					}
				case "superseded":
					if _, err := database.Pool.Exec(ctx, `
						with locked as (select id from messages where id = $1 for no key update)
						insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
						select d.message_id, 2, 'steer', d.session_id, 'pending', d.requested_by
						from message_deliveries d join locked on locked.id = d.message_id where d.attempt = 1
					`, root.ID); err != nil {
						t.Errorf("supersede the attempt while Dispatch reads proof: %v", err)
						return time.Time{}, "", err
					}
				case "different":
					return readAt, "another-publication", nil
				}
				return readAt.Add(-row.receiptAge), envelope, nil
			}
			age := 61
			if row.fresh {
				age = 0
			}
			if err := database.Pool.QueryRow(t.Context(), `
				update message_deliveries set created_at = now() - $2::integer * interval '1 second', connected_only = $3
				where message_id = $1 and attempt = 1 returning now(), envelope_id
			`, root.ID, age, model.ConnectedOnlyColumn(row.connectedOnly)).Scan(&readAt, &envelope); err != nil {
				t.Fatalf("prepare the pinned Send: %v", err)
			}
			body := map[string]any{"actor": map[string]string{"kind": "session", "id": "s1"}, "first_handling": token}
			method, path := http.MethodPost, "/api/v1/messages/"+root.ID+"/deliveries/1/accept"
			if row.v2 {
				method, path = http.MethodPut, "/api/v2/messages/"+root.ID+"/deliveries/1/state"
				body["state"] = "accepted"
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(method, path, bytes.NewReader(raw))
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set("Content-Type", "application/json")
			header := key
			if row.quoted {
				header = `"` + header + `"`
			}
			request.Header.Set(contracts.IdempotencyKeyHeader, header)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if answer.Code != row.status || apitest.ResponseCode(t, answer) != row.code || reads != row.reads {
				t.Fatalf("accept = %d %s with %d proof reads; want %d %s with %d reads",
					answer.Code, answer.Body.String(), reads, row.status, row.code, row.reads)
			}
			if row.status != http.StatusOK {
				assertNothingAccepted(t, database, root.ID, 1, 0)
			}
		})
	}
}

type slowBody struct {
	io.Reader
	before func()
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.before != nil {
		b.before()
		b.before = nil
	}
	return b.Reader.Read(p)
}

func TestAnOlderAcceptWaitsForItsRecordUntilASecondBeforeItsSessionGivesUp(t *testing.T) {
	t.Parallel()
	const key = "50ea8ecd-8c18-4e56-a11a-c8a13aba3364"
	const bodyTook = 3 * time.Second
	for _, row := range []struct {
		name    string
		prefer  []string
		v2      bool
		end     time.Duration
		early   bool
		refused bool
	}{
		{name: "it says ten seconds, and the record is read before they end", prefer: []string{"wait=10"}, end: 9 * time.Second, early: true},
		{name: "it says ten seconds", prefer: []string{"wait=10"}, end: 9 * time.Second, refused: true},
		{name: "it says more than any session waits", prefer: []string{core.RecipientPreference + ", Wait=600"}, v2: true, end: contracts.UserTurnAcceptLongest - time.Second, refused: true},
		{name: "it says nothing", end: bodyTook + conversations.DirectSendReceiptWait},
		{name: "it says what cannot be read", prefer: []string{"wait=soon"}, v2: true, end: bodyTook + conversations.DirectSendReceiptWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			var arrived, readAt time.Time
			var envelope string
			handler, database, root, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{Clock: fake, AgentPublisher: testserver.AcceptReceiptSeam{
				AgentPublisher: conversations.NewAgentPublishRecorder(),
				Read: func(ctx context.Context, _, _ string, _ int, _, _ string) (time.Time, string, error) {
					fake.Set(arrived.Add(row.end - time.Nanosecond))
					if ctx.Err() != nil {
						t.Errorf("Dispatch stopped waiting for the record before %s after the request came", row.end)
					}
					if !row.early {
						fake.Advance(time.Nanosecond)
						if ctx.Err() == nil {
							t.Errorf("Dispatch still waits for the record %s after the request came", row.end)
						}
					}
					return readAt, envelope, nil
				},
			}})
			if err := database.Pool.QueryRow(t.Context(), `
				update message_deliveries set created_at = now() - interval '61 seconds'
				where message_id = $1 and attempt = 1 returning now(), envelope_id
			`, root.ID).Scan(&readAt, &envelope); err != nil {
				t.Fatalf("age the Send: %v", err)
			}
			method, path, state := http.MethodPost, "/api/v1/messages/"+root.ID+"/deliveries/1/accept", ""
			if row.v2 {
				method, path, state = http.MethodPut, "/api/v2/messages/"+root.ID+"/deliveries/1/state", `"state":"accepted",`
			}
			request := httptest.NewRequest(method, path, &slowBody{
				Reader: strings.NewReader(`{` + state + `"actor":{"kind":"session","id":"s1"},"first_handling":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`),
				before: func() { fake.Advance(bodyTook) },
			})
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			request.Header["Prefer"] = row.prefer
			arrived = fake.Now()
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if row.refused {
				if answer.Code != http.StatusConflict || apitest.ResponseCode(t, answer) != "ACCEPT_STALE" {
					t.Fatalf("accept = %d %s, want 409 ACCEPT_STALE", answer.Code, answer.Body.String())
				}
				assertNothingAccepted(t, database, root.ID, 1, 0)
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("accept = %d %s, want 200", answer.Code, answer.Body.String())
			}
		})
	}
}

func TestAnOlderAcceptWhoseConnectionIsLostAnswersItsRepeatWhatItDecided(t *testing.T) {
	t.Parallel()
	const key = "50ea8ecd-8c18-4e56-a11a-c8a13aba3364"
	reading, stored := make(chan struct{}), make(chan struct{})
	var readAt time.Time
	var envelope string
	handler, database, root, _, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{AgentPublisher: testserver.AcceptReceiptSeam{
		AgentPublisher: conversations.NewAgentPublishRecorder(),
		Read: func(ctx context.Context, _, _ string, _ int, _, _ string) (time.Time, string, error) {
			close(reading)
			testwait.Receive(t, "the listener to store the record", stored)
			return readAt, envelope, ctx.Err()
		},
	}})
	if err := database.Pool.QueryRow(t.Context(), `
		update message_deliveries set created_at = now() - interval '61 seconds'
		where message_id = $1 and attempt = 1 returning now(), envelope_id
	`, root.ID).Scan(&readAt, &envelope); err != nil {
		t.Fatalf("age the Send: %v", err)
	}
	accept := func(ctx context.Context, left string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/messages/"+root.ID+"/deliveries/1/accept",
			strings.NewReader(`{"actor":{"kind":"session","id":"s1"},"first_handling":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`))
		request.Header.Set("Authorization", "Bearer agent-token")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set("Prefer", "wait="+left)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	connection, lose := context.WithCancel(t.Context())
	first := make(chan struct{})
	go func() {
		defer close(first)
		accept(connection, "18")
	}()
	testwait.Receive(t, "Dispatch to wait for the record", reading)
	lose()
	if running := accept(t.Context(), "12"); running.Code != http.StatusConflict || apitest.ResponseCode(t, running) != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat while the first accept waits = %d %s, want 409 %s", running.Code, running.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	close(stored)
	testwait.Receive(t, "the first accept to end", first)
	if repeat := accept(t.Context(), "3"); repeat.Code != http.StatusOK || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the repeat after the first accept = %d %s, want its 200 again", repeat.Code, repeat.Body.String())
	}
	if events := len(apitest.AcceptedEvents(t, database, root.ID)); events != 1 {
		t.Fatalf("message.accepted events = %d, want 1", events)
	}
}
