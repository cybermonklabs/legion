package wake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerconn"
	"github.com/sjawhar/envoy/listenerwire"
)

// Envoy sends wakes through the listener at URL (POST /v1/messages/send), which stores each on its
// session's agent subject.
type Envoy struct {
	URL     string
	Account account
	HTTP    *http.Client
}

type account interface {
	ciphertoken.Account
	Forget()
}

// NewEnvoy returns the Envoy for the listener at url. It presents the broker's account token from
// tokenFile, the file that setting names, and drops a token that the listener answered 401, so the next
// send reads the file again.
func NewEnvoy(url, setting, tokenFile string) *Envoy {
	return &Envoy{URL: url, Account: ciphertoken.NewAccountToken(setting, tokenFile), HTTP: newHTTPClient()}
}

// newHTTPClient returns the client that sends a wake to the listener. It closes an idle connection
// after listenerconn.ClientIdleLimit, before the listener does, since a wake whose send fails waits for
// its repeat.
func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.IdleConnTimeout = listenerconn.ClientIdleLimit
	return &http.Client{Timeout: 10 * time.Second, Transport: transport}
}

type secretRequestPayload struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	State     string `json:"state"`
}

func (e *Envoy) send(ctx context.Context, owed owedWake) (eventID string, err error) {
	message, err := owed.message()
	if err != nil {
		return "", refusedError{err}
	}
	body, err := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source:         message.Source,
			Message:        message.Text,
			Payload:        message.Payload,
			IdempotencyKey: owed.Nonce,
		},
		TargetSession: owed.SessionID,
	})
	if err != nil {
		return "", refusedError{fmt.Errorf("encode the send: %w", err)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.URL+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build the send: %w", redact.Error(err, e.URL))
	}
	bearer, err := e.Account.Read()
	if err != nil {
		return "", fmt.Errorf("read the broker's account token: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	// arch: sends id=broker-listener-http-wake in="Secrets broker" to="Envoy listener" via="HTTP or HTTPS listener API" crosses="final credential-request state and request identifier sent to the waiting session" direction="two-way" when="BROKER_ENVOY_URL with BROKER_ENVOY_WAKE_LANE unset for new notices"
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("send to the listener: %w", redact.Error(err, e.URL))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		e.Account.Forget()
	}
	switch code := resp.StatusCode; {
	case code >= 400 && code < 500 && code != http.StatusUnauthorized && code != http.StatusForbidden && !listenerwire.Outage(code):
		return "", refusedError{fmt.Errorf("the listener answered status %d", code)}
	case code < 200 || code >= 300:
		return "", fmt.Errorf("the listener answered status %d", code)
	}
	var sent listenerwire.SendResponse
	if err := json.NewDecoder(resp.Body).Decode(&sent); err != nil {
		return "", fmt.Errorf("read the listener's answer: %w", err)
	}
	if sent.EventID == "" {
		return "", errors.New("the listener's answer names no event it stored")
	}
	return sent.EventID, nil
}
