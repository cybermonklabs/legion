package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

type ListedSession struct {
	Session  string
	State    string
	LastSeen time.Time
	Roles    []string
}

func (s ListedSession) Live() bool { return s.State == StateLive }

func (s ListedSession) HoldsRole(role string) bool { return slices.Contains(s.Roles, role) }

// The list includes every session's topics and roles, so it needs more room than a single
// registration. A partial list cannot establish that any claim's session is absent.
const sessionListBodyLimit = 64 << 20

func (p *HTTPPublisher) ListSessions(ctx context.Context) ([]ListedSession, error) {
	target := p.baseURL + "/v1/sessions?include=unresponsive"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("build the session list read: %w", redact.RequestError(listenerServer, target, err))
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("read Envoy's session list: %w", redact.RequestError(listenerServer, target, err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, cut, _ := redact.ReadBounded(response.Body, refusalBodyLimit)
		return nil, fmt.Errorf("read Envoy's session list: listener returned %s: %s", response.Status, excerpt(body, cut))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, sessionListBodyLimit+1))
	if err != nil {
		return nil, unreadAnswer("read Envoy's session list", response.Status, err)
	}
	if len(body) > sessionListBodyLimit {
		return nil, errors.New("read Envoy's session list: the answer exceeds the whole-list body bound")
	}
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, fmt.Errorf("read Envoy's session list: %w", err)
	}
	if rows == nil {
		return nil, errors.New("read Envoy's session list: the answer is not a list")
	}
	sessions := make([]ListedSession, 0, len(rows))
	for _, row := range rows {
		if row.SessionID == "" {
			continue
		}
		sessions = append(sessions, ListedSession{
			Session: row.SessionID, State: string(row.State), LastSeen: time.UnixMilli(row.LastSeen), Roles: row.Roles,
		})
	}
	return sessions, nil
}
