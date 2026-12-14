// Package wake is the broker's best-effort side channel to Envoy. Notify is a POST to Envoy's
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
// authority, this is only a nudge to check sooner. Title is a GET of one session's registry entry,
// whose title a refusal that names the session repeats; it too answers nothing on a failure.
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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire"
)

// maxSessionEntryBytes bounds the registry entry Title reads: an entry holds a session's title,
// its roles and topics, far below this.
const maxSessionEntryBytes = 1 << 20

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

// Notify tells sessionID that requestID reached state. Any failure — building the request,
// reaching Envoy, or a non-2xx response (including a 404 for a session that is no longer live) —
// is logged with slog.Warn and otherwise ignored: the caller has already applied the decision
// and this is only a best-effort nudge.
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

// Title answers the title the listener's registry holds for sessionID (GET
// /v1/registry/<sessionID>, listenerwire.SessionInfo's title), presenting the broker's own
// platform identity as Notify does. Any failure — building the request, reading the account token,
// reaching Envoy, ctx ending, a non-200 answer (a 404 for a session Envoy does not hold among
// them) or a body it cannot read — answers "", and every failure but the 404 is logged with
// slog.Warn: the title only names the session beside its id, which the caller names either way.
func (e Envoy) Title(ctx context.Context, sessionID string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.URL+"/v1/registry/"+url.PathEscape(sessionID), nil)
	if err != nil {
		slog.Warn("wake envoy: build title request", "session", sessionID, "error", redact.Error(err, e.URL))
		return ""
	}
	bearer, err := e.Account.Read()
	if err != nil {
		slog.Warn("wake envoy: read the broker's account token", "session", sessionID, "error", err)
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := e.HTTP.Do(req)
	if err != nil {
		slog.Warn("wake envoy: read session title", "session", sessionID, "error", redact.Error(err, e.URL))
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ""
	}
	if resp.StatusCode != http.StatusOK {
		slog.Warn("wake envoy: read session title", "session", sessionID, "status", resp.StatusCode, "error", fmt.Sprintf("unexpected status %d", resp.StatusCode))
		return ""
	}
	var entry listenerwire.SessionInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSessionEntryBytes)).Decode(&entry); err != nil {
		slog.Warn("wake envoy: read session title", "session", sessionID, "error", err)
		return ""
	}
	return entry.Title
}
