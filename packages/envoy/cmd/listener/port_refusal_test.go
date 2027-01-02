package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestARegistrationWithAPortIsAnswered400NamingThePortField(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)

	for index, port := range []int{1, 4242, 65535} {
		t.Run(fmt.Sprintf("port %d", port), func(t *testing.T) {
			sessionID := fmt.Sprintf("ses_a1_refused_%d", index)
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
				strings.NewReader(fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":["notifications.team.example"],"port":%d}`, sessionID, port))))

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
			}
			var refusal listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
			}
			if !reflect.DeepEqual(refusal.Expected, []string{"port"}) {
				t.Fatalf("the refusal expects %v, want [port]: body %s", refusal.Expected, recorder.Body.String())
			}
			if !strings.Contains(refusal.Error, "port") {
				t.Fatalf("the refusal reads %q, want it naming the port field", refusal.Error)
			}
			if interest, err := rig.harness.registry.Get(context.Background(), sessionID); err == nil {
				t.Fatalf("the refused registration wrote interests %+v", interest)
			}
			if _, err := rig.harness.sessions.Get(sessionID); err == nil {
				t.Fatalf("the refused registration wrote a session entry for %s", sessionID)
			}
		})
	}
}

func TestARegistrationWithNoPortIsAcceptedAndListedAtPortZero(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	waitForRegistry(t, rig.harness.registry)
	waitForSessions(t, rig.harness.sessions)
	const sessionID = "ses_a1_accepted"
	const host = "example-host:80"

	registration, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          []string{},
		"host":            host,
		"delivery":        map[string]any{"consumer": true, "epoch": "epoch-1"},
	})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	answer := rig.subscribe(t, string(registration))
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	entry, err := rig.harness.sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the stored entry of %s: %v", sessionID, err)
	}
	if entry.Port != 0 {
		t.Fatalf("the stored entry records port %d, want none: no registration carries one", entry.Port)
	}
	if entry.Host != host {
		t.Fatalf("the stored entry records host %q, want %q as it came", entry.Host, host)
	}

	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	var listed []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode the session list %s: %v", recorder.Body.String(), err)
	}
	var found bool
	for _, info := range listed {
		if info.SessionID != sessionID {
			continue
		}
		found = true
		if info.Port != 0 {
			t.Fatalf("the list answers port %d for %s, want 0", info.Port, sessionID)
		}
	}
	if !found {
		t.Fatalf("the session list %s does not hold %s", recorder.Body.String(), sessionID)
	}
}
