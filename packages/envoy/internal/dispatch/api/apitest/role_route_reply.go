//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RoleRouteListener is an Envoy on which every session that it is asked about is live, but for one that Claim
// says is not.
type RoleRouteListener struct {
	*envoytest.Envoy
	silent     atomic.Bool
	mu         sync.Mutex
	successors map[string][]string
}

func roleRouteSession(id string) envoytest.Session {
	return envoytest.Live(id, id, "btw", "steer", "aside")
}

func NewRoleRouteListener(t *testing.T) *RoleRouteListener {
	t.Helper()
	listener := &RoleRouteListener{Envoy: envoytest.New(t), successors: map[string][]string{}}
	listener.Anyone(roleRouteSession)
	listener.Before(func(_ context.Context, call envoytest.Call) error {
		if listener.silent.Load() && (call.Ask == envoytest.AskRole || call.Ask == envoytest.AskSuccessors) {
			return envoytest.Unavailable("envoy: the message bus did not answer: timeout")
		}
		return nil
	})
	return listener
}

func (l *RoleRouteListener) Claim(role, session string, live bool) {
	row := roleRouteSession(session)
	if !live {
		row = envoytest.Away(session, session, time.Now().Add(-10*time.Minute), row.Capabilities...)
	}
	l.Set(row)
	l.Hold(role, session)
}

// Replace names successor as one more session that replaced previous.
func (l *RoleRouteListener) Replace(previous, successor string) { l.ReplaceAs(previous, successor, "") }

// ReplaceAs is Replace where the last registration of previous was principal's.
func (l *RoleRouteListener) ReplaceAs(previous, successor, principal string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successors[previous] = append(l.successors[previous], successor)
	l.Envoy.Replace(previous, principal, l.successors[previous]...)
}

// Silence ends each answer about who holds a role and who replaced a session.
func (l *RoleRouteListener) Silence() { l.silent.Store(true) }

func ReplyRefused(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("%s: status=%d body=%s, want 403 REPLY_FORBIDDEN", what, response.Code, response.Body.String())
	}
}

type RoleRouteMessageReply struct {
	ID        string      `json:"id"`
	Body      string      `json:"body"`
	Author    model.Actor `json:"author"`
	InReplyTo *string     `json:"in_reply_to"`
	Duplicate bool        `json:"duplicate"`
}
