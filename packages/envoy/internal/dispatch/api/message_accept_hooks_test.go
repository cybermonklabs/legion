//go:build testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
				own := decodeBody[model.Message](t, answered)
				if retry := retryDelivery(t, handler, own.ID, "steer", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's retry of the session's reply: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return own.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_WRITTEN_BY_PERSON",
		},
		{
			name: "a person's BTW retry",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if retry := retryDelivery(t, handler, root.ID, "btw", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's BTW retry: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 2
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_NOT_ASIDE_OR_STEER",
		},
		{
			name: "an attempt the session reported failed",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				failed := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "the host refused the message",
				})
				if failed.Code != http.StatusOK || decodeBody[acceptedAttempt](t, failed).State != "failed" {
					t.Fatalf("session's error report: status=%d body=%s", failed.Code, failed.Body.String())
				}
				return root.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_FAILED",
		},
		{
			name: "an attempt a later one superseded",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if retry := retryDelivery(t, handler, root.ID, "steer", "alice"); retry.Code != http.StatusCreated {
					t.Fatalf("person's retry: status=%d body=%s", retry.Code, retry.Body.String())
				}
				return root.ID, 1
			},
			session: "s1", status: http.StatusConflict, code: "ACCEPT_SUPERSEDED",
		},
		{
			name: "a message the session already took",
			prepare: func(t *testing.T, handler http.Handler, _ *store.Store, root model.Message, _ func(string) *httptest.ResponseRecorder) (string, int) {
				if accepted := acceptDelivery(t, handler, root.ID, 1, "s1"); accepted.Code != http.StatusOK {
					t.Fatalf("first accept: status=%d body=%s", accepted.Code, accepted.Body.String())
				}
				if retry := retryDelivery(t, handler, root.ID, "steer", "alice"); retry.Code != http.StatusCreated {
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
				if retry := retryDelivery(t, handler, root.ID, "steer", "bob"); retry.Code != http.StatusCreated {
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
			handler, database, root, reply, _ := directConversationFrom(t, "alice")
			messageID, attempt := test.prepare(t, handler, database, root, reply)
			before := len(acceptedEvents(t, database, messageID))

			refused := acceptDelivery(t, handler, messageID, attempt, test.session)
			if refused.Code != test.status || responseCode(t, refused) != test.code {
				t.Fatalf("accept: status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), test.status, test.code)
			}
			assertNothingAccepted(t, database, messageID, attempt, before)
		})
	}
	t.Run("the stale receipt is separate from the ordinary guards", testAcceptDirectSendReceipt)
}

type acceptReceiptSeam struct {
	AgentPublisher
	read func(context.Context, string, string, int, string, string) (time.Time, string, error)
}

func (s acceptReceiptSeam) DirectSendReceivedAt(ctx context.Context, sessionID, messageID string, attempt int, key, token string) (time.Time, string, error) {
	return s.read(ctx, sessionID, messageID, attempt, key, token)
}

func testAcceptDirectSendReceipt(t *testing.T) {
	const key = "50ea8ecd-8c18-4e56-a11a-c8a13aba3364"
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	for _, row := range []struct {
		name, code                       string
		status, reads                    int
		fresh, connectedOnly, v2, quoted bool
		promise                          bool
		receiptAge                       time.Duration
		change                           string
	}{
		{name: "fresh bypasses the bus", status: http.StatusOK, fresh: true},
		{name: "stale with first handling", status: http.StatusOK, reads: 1},
		{name: "v2 stale with first handling", status: http.StatusOK, reads: 1, v2: true},
		{name: "stale with a receipt promised", status: http.StatusOK, reads: 1, promise: true},
		{name: "v2 stale with a receipt promised", status: http.StatusOK, reads: 1, v2: true, promise: true},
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
			var database *store.Store
			var root model.Message
			var readAt time.Time
			var envelope string
			reads := 0
			seam := acceptReceiptSeam{
				AgentPublisher: NewAgentPublishRecorder(),
				read: func(ctx context.Context, sessionID, messageID string, attempt int, gotKey, gotToken string) (time.Time, string, error) {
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
				},
			}
			handler, db, message, _, _ := directConversationOn(t, "alice", testServerOptions{agentPublisher: seam})
			database, root = db, message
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
			if row.promise {
				body["write_receipt"] = writeReceiptRequired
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
			if answer.Code != row.status || responseCode(t, answer) != row.code || reads != row.reads {
				t.Fatalf("accept = %d %s with %d proof reads; want %d %s with %d reads",
					answer.Code, answer.Body.String(), reads, row.status, row.code, row.reads)
			}
			if row.status != http.StatusOK {
				assertNothingAccepted(t, database, root.ID, 1, 0)
			}
			if row.promise {
				var receipt *string
				if err := database.Pool.QueryRow(t.Context(), `select write_receipt from message_deliveries where message_id = $1 and attempt = 1`, root.ID).Scan(&receipt); err != nil || deref(receipt) != model.WriteReceiptPending {
					t.Fatalf("the late accept that promised a receipt stored %v (%v), want pending", deref(receipt), err)
				}
			}
		})
	}
}
