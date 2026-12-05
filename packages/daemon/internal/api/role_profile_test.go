package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
)

func TestControllerSecretCarriesTheProjectsRoleProfile(t *testing.T) {
	for _, profile := range []config.RoleProfile{"", config.RoleProfileLegacy, config.RoleProfileRebuilt} {
		t.Run(profile.Word(), func(t *testing.T) {
			h := newHarness(t)
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(), RoleProfile: profile,
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil),
			}).Handler
			response := h.controllerSecret(testOperatorToken)
			if response.Code != http.StatusOK {
				t.Fatalf("controller secret = %d: %s", response.Code, response.Body)
			}
			var answer ControllerSecretResponse
			decodeInto(t, response, &answer)
			if answer.RoleProfile != profile.Word() {
				t.Fatalf("controller launch profile = %q, want daemon selection %q", answer.RoleProfile, profile.Word())
			}
		})
	}
}
