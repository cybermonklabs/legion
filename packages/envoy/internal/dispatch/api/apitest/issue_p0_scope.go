//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type P0Verdict int

const (
	P0Refused P0Verdict = iota
	P0Written
	P0RefusedFirst
)

type P0Credential struct {
	LegionCredential
	P0 P0Verdict
}

type P0IssueState struct {
	Priority  *int
	status    string
	title     string
	labels    []string
	LastSeq   int
	lastEvent int64
}

func ReadP0Issue(t *testing.T, database *store.Store, key string) P0IssueState {
	t.Helper()
	var state P0IssueState
	if err := database.Pool.QueryRow(context.Background(), `
		select i.priority, i.status, i.title, i.labels, i.last_seq,
		       coalesce((select max(e.id) from events e where e.issue_key = i.key), 0)
		from issues i where i.key = $1
	`, key).Scan(&state.Priority, &state.status, &state.title, &state.labels, &state.LastSeq, &state.lastEvent); err != nil {
		t.Fatalf("read issue %s: %v", key, err)
	}
	return state
}

func (s P0IssueState) String() string {
	return fmt.Sprintf("priority %s, status %s, title %q, labels %q, last_seq %d, newest event %d",
		PriorityName(s.Priority), s.status, s.title, s.labels, s.LastSeq, s.lastEvent)
}

func (s P0IssueState) equal(other P0IssueState) bool {
	return PriorityName(s.Priority) == PriorityName(other.Priority) && s.status == other.status && s.title == other.title &&
		slices.Equal(s.labels, other.labels) && s.LastSeq == other.LastSeq && s.lastEvent == other.lastEvent
}

func PriorityName(priority *int) string {
	if priority == nil {
		return "none"
	}
	return fmt.Sprint(*priority)
}

func IsP0(priority *int) bool {
	return priority != nil && *priority == 0
}

func RequireP0IssueKept(t *testing.T, database *store.Store, key string, before P0IssueState) {
	t.Helper()
	after := ReadP0Issue(t, database, key)
	if after.equal(before) {
		return
	}
	if IsP0(after.Priority) && !IsP0(before.Priority) {
		t.Errorf("%s after the refused write: %s; want it as it was: %s: a credential without p0 wrote priority 0", key, after, before)
		return
	}
	t.Errorf("%s after the refused write: %s; want it as it was: %s", key, after, before)
}

func RequireP0Refusal(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	RequireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
	if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`+model.ScopeP0+`"`; got != want {
		t.Errorf("the refusal's challenge = %q, want %q", got, want)
	}
	var refusal RefusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if !strings.Contains(refusal.Error, model.ScopeP0) {
		t.Errorf("the refusal's message %q names no %s scope", refusal.Error, model.ScopeP0)
	}
}
