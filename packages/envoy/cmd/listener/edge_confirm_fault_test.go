//go:build natslive && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func edgeConfirmRequest(ctx context.Context, outside string, projects []string, method, path, body string) *http.Request {
	caller := ciphertoken.Caller{Session: outside, Person: "outside@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	return httptest.NewRequest(method, path, reader).WithContext(withEdgeHold(withBrokerCaller(ctx, caller), logging.New("test")))
}

func TestAnEdgeBusFaultConfirmingASessionAnswersBusUnavailable(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const outside, peer = "ses_confirm_fault_outside", "ses_confirm_fault_peer"
	rig.placeElsewhere(t, peer, "PRIV")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	sendBody := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"from the edge","source":"agent"}`, peer, outside)

	for _, tc := range []struct {
		name    string
		method  string
		path    string
		body    string
		handler http.Handler
		seam    bool
	}{
		{"the full registry view", http.MethodGet, "/v1/registry/" + peer, "", sessionEntryHandler(rig.deps), false},
		{"the registration view", http.MethodGet, "/v1/registry/" + peer + "?view=registration", "", sessionEntryHandler(rig.deps), true},
		{"the session list", http.MethodGet, "/v1/sessions", "", sessionsHandler(rig.deps.clk(), rig.deps.registry, rig.deps.sessions, rig.deps.repositories, nil), false},
		{"the send route", http.MethodPost, "/v1/messages/send", sendBody, sendHandler(rig.deps, logging.New("test")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok := httptest.NewRecorder()
			tc.handler.ServeHTTP(ok, edgeConfirmRequest(testwait.Context(t), outside, []string{"PRIV"}, tc.method, tc.path, tc.body))
			if ok.Code != http.StatusOK {
				t.Fatalf("with a working leader read: status %d (%s), want 200", ok.Code, ok.Body.String())
			}
			if tc.name == "the session list" && !strings.Contains(ok.Body.String(), peer) {
				t.Fatalf("with a working leader read the list leaves out %s: %s", peer, ok.Body.String())
			}

			fault := httptest.NewRecorder()
			faultCtx := cancelled
			if tc.seam {
				restore := rig.deps.sessions.SetStoredByWriterSeamForTest(peer, session.SessionEntry{}, false, leaderReadUnanswered(peer))
				defer restore()
				faultCtx = testwait.Context(t)
			}
			tc.handler.ServeHTTP(fault, edgeConfirmRequest(faultCtx, outside, []string{"PRIV"}, tc.method, tc.path, tc.body))
			if fault.Code != http.StatusServiceUnavailable {
				t.Fatalf("with the leader read failing: status %d (%s), want 503: a bus that did not answer is not a session the edge does not show", fault.Code, fault.Body.String())
			}
			if retry := fault.Header().Get("Retry-After"); retry != "1" {
				t.Errorf("the 503 carries Retry-After %q, want 1", retry)
			}
			var refusal listenerwire.APIError
			_ = json.Unmarshal(fault.Body.Bytes(), &refusal)
			if !strings.HasPrefix(refusal.Error, busUnansweredPrefix) {
				t.Errorf("the 503 body is %q, want the bus's own unanswered wording %q", refusal.Error, busUnansweredPrefix)
			}
			if strings.Contains(fault.Body.String(), peer) {
				t.Errorf("the 503 body is %s, which names %s: an unanswered confirmation names no session", fault.Body.String(), peer)
			}
		})
	}
}
