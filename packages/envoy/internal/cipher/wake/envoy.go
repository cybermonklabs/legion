// Package wake is the broker's one best-effort side channel: a POST to Envoy's
// notifications.agent.<sessionID> subject via /v1/messages/send so a session already watching
// for wake events knows a secret decision landed. /v1/messages/publish rejects any
// notifications.agent.* topic outright (cmd/listener/api.go's publishHandler:
// "cannot publish to agent topics; use /v1/messages/send for direct agent messages"), so this
// targets the session directly with target_session instead of publishing to that topic. The
// body is the listener's own (listenerwire.SendRequest). The envelope's source is "envoy" — the
// platform's own enum (contracts.Envelope.Validate) has no "agent-secrets" entry, and the broker
// is a backend service speaking on the platform's behalf here, not an agent session, so "agent"
// would misrepresent it. Notify never reports failure to its caller and never blocks the
// decision it announces on Envoy being reachable — the client's own status poll is always the
// authority, this is only a nudge to check sooner.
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

// Envoy sends a "secret request <state>" notification directly to the target session, presenting
// the broker's own platform identity (Account, read afresh for each notice) as its bearer: the
// listener admits the account that token names, as it admits every caller's, so no bearer is
// shared between the broker and the listener's other callers.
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

// ControllerClaim recognises exactly the project controller's claim, where the
// token came from a verified enrollment or the listener's role registry.
func ControllerClaim(claim string) bool {
	project := contracts.RoleProject(claim)
	return project != contracts.NoProject && claim == contracts.ControllerRoleToken(strings.ToLower(project))
}

// Notify reads the recipient's authenticated registration. The
// registration's preference stays on the known-session record after role
// release. The current role bridges old controllers that did not advertise it.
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
		// The listener may still hand a send to a stopped worker's daemon.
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

// notify tells sessionID that requestID reached state. Any failure — building the request,
// reaching Envoy, or a non-2xx response (including a 404 for a session that is no longer live) —
// is logged with slog.Warn and otherwise ignored: the caller has already applied the decision
// and this is only a best-effort nudge.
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
