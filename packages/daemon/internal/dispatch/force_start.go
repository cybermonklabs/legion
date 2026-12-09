package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// ForceStartActor preserves Dispatch's canonical Actor and ActorAct. No credential
// material is read into this shape. Origin is retained without interpreting it.
type ForceStartActor struct {
	Kind    string          `json:"kind"`
	ID      string          `json:"id"`
	Origin  json.RawMessage `json:"origin,omitempty"`
	Owner   *string         `json:"owner,omitempty"`
	Service *string         `json:"service,omitempty"`
	Project *string         `json:"project,omitempty"`
	Act     *ForceStartAct  `json:"act,omitempty"`
	Proven  bool            `json:"proven,omitempty"`
}

type ForceStartAct struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	TokenID       string   `json:"token_id,omitempty"`
	TokenName     string   `json:"token_name,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
}

// ForceStartRequest is an authorization read from Dispatch, never from the bus.
type ForceStartRequest struct {
	RequestID      string          `json:"request_id"`
	Project        string          `json:"project"`
	Issue          string          `json:"issue"`
	LastSeq        int64           `json:"last_seq"`
	Labels         []string        `json:"labels"`
	Actor          ForceStartActor `json:"actor"`
	CredentialKind string          `json:"credential_kind"`
	Scopes         []string        `json:"scopes"`
	CreatedAt      time.Time       `json:"created_at"`
	Deadline       time.Time       `json:"deadline"`
}

// ForceStartResult is the immutable terminal decision, including its recovery id.
type ForceStartResult struct {
	RequestID  string  `json:"request_id"`
	Issue      string  `json:"issue"`
	State      string  `json:"state"`
	Generation *uint64 `json:"generation,omitempty"`
	Code       string  `json:"code,omitempty"`
	Message    string  `json:"message,omitempty"`
}

type ForceStartRequestState struct {
	Request ForceStartRequest `json:"request"`
	Result  *ForceStartResult `json:"result"`
}

// ForceStartRequest reads the authorized persisted resource under ordinary issue access.
func (c *HTTPClient) ForceStartRequest(ctx context.Context, key, requestID string) (ForceStartRequestState, error) {
	var state ForceStartRequestState
	err := c.request(ctx, http.MethodGet, forceStartPath(key, requestID), nil, &state)
	return state, err
}

// PutForceStartState publishes a stored decision as this client's broker-proven daemon.
func (c *HTTPClient) PutForceStartState(ctx context.Context, result ForceStartResult) error {
	body := struct {
		State      string  `json:"state"`
		Generation *uint64 `json:"generation,omitempty"`
		Code       string  `json:"code,omitempty"`
		Message    string  `json:"message,omitempty"`
		Actor      actor   `json:"actor"`
	}{result.State, result.Generation, result.Code, result.Message, c.actor(result.Issue)}
	return c.requestKeyed(ctx, http.MethodPut, forceStartPath(result.Issue, result.RequestID)+"/state", "legion-force-start:"+result.RequestID, body, nil)
}

func forceStartPath(key, requestID string) string {
	return "/api/v2/issues/" + url.PathEscape(key) + "/force-start-requests/" + url.PathEscape(requestID)
}
