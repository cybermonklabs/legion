package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Use the existing signed-DPoP/introspection authority fixture for the malformed
// daemon credential shapes the real broker intentionally never issues. The
// production route and authentication chain still decide each refusal.
func requirePrivacyDaemonCredentialRefusals(t *testing.T, returning bool) {
	t.Helper()
	for _, name := range []string{"anotherProjectsDaemon", "daemonWithoutLegionStatus"} {
		t.Run(name, func(t *testing.T) {
			rig := newBrokerTokenRig(t)
			createSuggestionProject(t, rig.handler, brokerTestProject)
			caller := newBrokerCaller(t)
			answer := liveDaemonToken(caller.jkt)
			if name == "anotherProjectsDaemon" {
				answer.Session = "legion-daemon:OTHER"
				answer.Projects = []string{"OTHER"}
			} else {
				answer.Scope = model.ScopePerson
			}
			token := "privacy-daemon-shape-" + name
			rig.broker.Says(token, answer)
			path := "/api/v2/projects/" + brokerTestProject + "/privacy/confirmations/daemon"
			field := "closing_since"
			if returning {
				path = "/api/v2/projects/" + brokerTestProject + "/privacy/return-confirmations/daemon"
				field = "public_since"
			}
			response := rig.serve(caller.presenting(t, http.MethodPut, path, token, map[string]any{field: time.Now().UTC()}))
			expectRefusal(t, name, response, http.StatusForbidden, "CLOSING_CONFIRMER_REQUIRED")
		})
	}
}
