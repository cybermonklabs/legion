package wake

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
)

type Envoy struct {
	URL     string
	Account ciphertoken.Account
	HTTP    *http.Client
}

type secretRequestPayload struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	State     string `json:"state"`
}

const noSecretRequestWake = "no-secret-request-wake"

func ControllerClaim(claim string) bool {
	project := contracts.RoleProject(claim)
	return project != contracts.NoProject && claim == contracts.ControllerRoleToken(strings.ToLower(project))
}

func (e Envoy) Notify(ctx context.Context, sessionID, requestID, state string) {
	bearer, err := e.Account.Read()
	if err != nil {
		slog.Warn("wake envoy: read the broker's account token", "session", sessionID, "request", requestID, "error", err)
		return
	}
	quiet, err := e.quiet(ctx, bearer, sessionID)
	if err != nil {
		slog.Warn("wake envoy: cannot read the recipient", "session", sessionID, "request", requestID, "error", redact.Error(err, e.URL))
		return
	}
	if !quiet {
		e.notify(ctx, bearer, sessionID, requestID, state)
	}
}

func (e Envoy) quiet(ctx context.Context, bearer, sessionID string) (bool, error) {
	targetURL := e.URL + "/v1/registry/" + url.PathEscape(sessionID) + "?include=unresponsive,stopped"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("registry returned status %d", resp.StatusCode)
	}
	var recipient listenerwire.SessionInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&recipient); err != nil {
		return false, err
	}
	if recipient.SessionID != sessionID {
		return false, fmt.Errorf("registry did not answer for the requested session")
	}
	return slices.Contains(recipient.Capabilities, noSecretRequestWake) || slices.ContainsFunc(recipient.Roles, ControllerClaim), nil
}

func (e Envoy) notify(ctx context.Context, bearer, sessionID, requestID, state string) {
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
