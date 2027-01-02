package api

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func secretHash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func TestRegisterRefusesABootTokenNoLaunchMinted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch("LEGION-208", claim.RoleArchitect)

	wantRefusal(t, h.register("a token nothing minted", "ses_architect"), http.StatusForbidden, "Invalid boot token")
}

func TestRegisterRefusesABodyItDoesNotRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, testCase := range []struct{ name, body, wantFragment string }{
		{"not JSON", `{"bootToken":`, "invalid request body"},
		{"an unknown member", `{"bootToken":"b","workerSecret":"y"}`, "workerSecret"},
		{"no session", `{"bootToken":"b","ompSessionFile":"f","agentId":"a","pluginContract":1}`, "sessionId is required"},
		{"no transcript", `{"bootToken":"b","sessionId":"s","agentId":"a","pluginContract":1}`, "ompSessionFile is required"},
		{"two bodies", `{"bootToken":"b","sessionId":"s","ompSessionFile":"f","agentId":"a","pluginContract":1}{}`, "invalid request body"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := h.request(http.MethodPost, "/legion/v1/claims/register", testCase.body, nil)
			if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), testCase.wantFragment) {
				t.Fatalf("register = %d %s, want 400 naming %q", recorder.Code, recorder.Body, testCase.wantFragment)
			}
		})
	}
}

func TestRegisterRefusesTheBootTokenOfAnAgentThatTheDaemonStarted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)

	wantRefusal(t, h.register(boot, "ses_architect"), http.StatusForbidden, "Invalid boot token")
	if stored := h.stored(token); stored.Session != "" || stored.CapabilityHash != nil {
		t.Errorf("the refused registration was recorded: %+v", stored)
	}
}
