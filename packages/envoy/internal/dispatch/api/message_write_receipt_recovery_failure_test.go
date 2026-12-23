package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWriteReceiptRecoveryDistinguishesMissingMessageFromUnavailableRead(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	actor := model.Actor{Kind: "session", ID: "s1"}
	request := func(id string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.SetPathValue("id", id)
		r.SetPathValue("attempt", "1")
		return r
	}
	missing := httptest.NewRecorder()
	world.server.acceptDeliveryAs(missing, request("11111111-1111-4111-8111-111111111111"), actor, recoverAcceptedDelivery, false, time.Time{}, 0)
	if missing.Code != http.StatusNotFound || decodeBody[struct {
		Code string `json:"code"`
	}](t, missing).Code != "MESSAGE_NOT_FOUND" {
		t.Fatalf("missing recovery message: %d %s", missing.Code, missing.Body.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	unavailable := httptest.NewRecorder()
	// Reach the database read itself, rather than the keyed route middleware's earlier read.
	world.server.acceptDeliveryAs(unavailable, request(world.message.ID).WithContext(ctx), actor, recoverAcceptedDelivery, false, time.Time{}, 0)
	if unavailable.Code < http.StatusInternalServerError {
		t.Fatalf("an unavailable recovery read became a final refusal: %d %s", unavailable.Code, unavailable.Body.String())
	}
}

func TestWriteReceiptListenerFailureDoesNotBecomeAHostRefusal(t *testing.T) {
	t.Parallel()
	received := make(chan string, 1)
	release := make(chan struct{})
	releaseSend := sync.OnceFunc(func() { close(release) })
	var notify sync.Once
	live, sent := true, []map[string]any{}
	base := sessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			base(w, r)
			return
		}
		var request struct {
			Payload string `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var frame struct {
			Event struct {
				Payload struct {
					ID string `json:"id"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		notify.Do(func() { received <- frame.Event.Payload.ID })
		select {
		case <-release:
			// The listener's own 500, which the relay settles at once; an outage status such as a
			// 503 it tries again (retryableDeliveryFailure).
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "listener could not take the Send"})
		case <-r.Context().Done():
		}
	}))
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, releaseSend)
	world := &writeReceiptWorld{}
	world.handler, world.database, _, world.server = newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, relay: true})
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		finished <- postAgentMessage(t, world.handler, "s1", map[string]any{"body": "Recover after a failed listener answer.", "delivery": "steer"}, "alice")
	}()
	id := testwait.Receive(t, "the host to receive the pending Send", received)
	world.message = model.Message{ID: id, Deliveries: []model.MessageDelivery{{SessionID: "s1"}}}
	world.accept(t, "required")
	releaseSend()
	response := testwait.Receive(t, "the failed listener answer to settle", finished)
	if response.Code != http.StatusCreated {
		t.Fatalf("create Send: %d %s", response.Code, response.Body.String())
	}
	settledMessageDelivery(t, world.database, id, 1)
	if recovered := world.accept(t, "recover"); recovered.Answered {
		t.Fatalf("a listener failure became a host refusal and suppressed the unwritten Send: %+v", recovered)
	}
}
