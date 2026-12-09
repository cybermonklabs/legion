package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// The direct send route returns the stream's final refusal, not a retryable outage, when a sealed
// stream refuses its message. The session record remains readable: it is the message's write,
// rather than its recipient's lookup, that the stream refuses.
func TestASendTheStreamRefusesIsAnsweredStreamRefused(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const target = "ses_sealed_send"
	if err := harness.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register the recipient: %v", err)
	}
	info, err := harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the message stream: %v", err)
	}
	config := info.Config
	config.Sealed = true
	if _, err := harness.client.JS().UpdateStream(&config); err != nil {
		t.Fatalf("seal the message stream: %v", err)
	}

	recorder := httptest.NewRecorder()
	sendHandler(harness.publishDeps(t), logging.New("test")).ServeHTTP(recorder,
		httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(
			`{"target_session":"`+target+`","message":"a sealed stream stores nothing","idempotency_key":"sealed-send"}`)))
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the refusal: %v; body %s", err, recorder.Body.String())
	}
	if recorder.Code != http.StatusConflict || recorder.Header().Get("Retry-After") != "" ||
		answer.Code != listenerwire.CodeStreamRefused || !strings.HasPrefix(answer.Error, streamRefusedPrefix) {
		t.Fatalf("send: status %d, Retry-After %q, body %s; want 409 stream_refused with no Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
}
