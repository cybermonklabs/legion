package wake

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/listenerconn"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
)

type Envoy struct {
	URL     string
	Account ciphertoken.Account
	HTTP    *http.Client
}

// NewHTTPClient returns the client that sends a wake to the listener. It closes an idle connection
// after listenerconn.ClientIdleLimit, since a wake whose send fails is not sent again.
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
	body, err := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source:  "envoy",
			Message: "secret request " + state,
			Payload: &payloadText,
		},
		TargetSession: sessionID,
	})
	if err != nil {
		slog.Warn("wake envoy: marshal body", "session", sessionID, "request", requestID, "error", err)
		return
	}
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
	resp, err := e.HTTP.Do(req)
	if err != nil {
		slog.Warn("wake envoy: send", "session", sessionID, "request", requestID, "error", redact.Error(err, e.URL))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.Warn("wake envoy: send", "session", sessionID, "request", requestID, "status", resp.StatusCode, "error", fmt.Sprintf("unexpected status %d", resp.StatusCode))
	}
}
