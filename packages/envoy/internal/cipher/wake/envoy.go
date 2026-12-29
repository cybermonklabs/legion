package wake

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerconn"
	"github.com/sjawhar/envoy/listenerwire"
)

type Envoy struct {
	URL     string
	Account ciphertoken.Account
	HTTP    *http.Client
}

// NewHTTPClient returns the client that sends a wake to the listener. It closes an idle connection
// after listenerconn.ClientIdleLimit, so a wake seldom meets a connection that the listener has just
// closed.
func NewHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.IdleConnTimeout = listenerconn.ClientIdleLimit
	return &http.Client{Timeout: 10 * time.Second, Transport: transport}
}

type secretRequestPayload struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	State     string `json:"state"`
}

const (
	notifyTries = 3
	notifyPause = time.Second
)

func (e Envoy) Notify(ctx context.Context, sessionID, requestID, state string) {
	payload, err := json.Marshal(secretRequestPayload{
		Type:      "secret-request",
		RequestID: requestID,
		State:     state,
	})
	if err != nil {
		slog.Warn("wake envoy: marshal payload", "session", sessionID, "request", requestID, "error", err)
		return
	}
	payloadText := string(payload)
	// The listener keeps one message for each session and key, whoever sent it. A key that another
	// sender could guess would let its message take the notice's place.
	key := "secret-request:" + requestID + ":" + state + ":" + rand.Text()
	body, err := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source:         "envoy",
			Message:        "secret request " + state,
			Payload:        &payloadText,
			IdempotencyKey: key,
		},
		TargetSession: sessionID,
	})
	if err != nil {
		slog.Warn("wake envoy: marshal body", "session", sessionID, "request", requestID, "error", err)
		return
	}
	for try := 1; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.URL+"/v1/messages/send", bytes.NewReader(body))
		if err != nil {
			slog.Warn("wake envoy: build request", "session", sessionID, "request", requestID, "error", redact.Error(err, e.URL))
			return
		}
		bearer, err := e.Account.Read()
		if err != nil {
			slog.Warn("wake envoy: read the broker's account token", "session", sessionID, "request", requestID, "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		status, err := e.send(req)
		if err == nil {
			return
		}
		answered := status != 0
		final := answered && status < http.StatusInternalServerError
		if final || try == notifyTries || clock.Real().Sleep(ctx, notifyPause) != nil {
			attrs := []any{"session", sessionID, "request", requestID}
			if answered {
				attrs = append(attrs, "status", status)
			}
			slog.Warn("wake envoy: send", append(attrs, "error", redact.Error(err, e.URL))...)
			return
		}
	}
}

func (e Envoy) send(req *http.Request) (status int, err error) {
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
