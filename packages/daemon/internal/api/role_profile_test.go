package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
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

// Under `role_profile: rebuilt` the controller secret answers the controller's repository role
// file as the daemon read it, which `legion controller start` composes after the controller's role
// text; on the legacy profile the daemon reads no file and the answer carries none. A read that
// fails, which the daemon's reader answers only when it holds no earlier copy, refuses the request
// before the mint, naming what failed, so the incumbent controller keeps its capability.
func TestControllerSecretCarriesTheControllersRepositoryRoleFileUnderRebuilt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile config.RoleProfile
		read    func(context.Context) (string, error)
		reads   int
		status  int
		answer  string
	}{
		{"rebuilt", config.RoleProfileRebuilt, func(context.Context) (string, error) { return "the controller's file\n", nil }, 1, http.StatusOK, "the controller's file\n"},
		{"rebuilt, the repository holds none", config.RoleProfileRebuilt, func(context.Context) (string, error) { return "", nil }, 1, http.StatusOK, ""},
		{"legacy", config.RoleProfileLegacy, func(context.Context) (string, error) { return "the controller's file\n", nil }, 0, http.StatusOK, ""},
		{"rebuilt, a read that fails", config.RoleProfileRebuilt, func(context.Context) (string, error) {
			return "", errors.New("read the controller's role file of acme/widgets, of which the daemon holds no earlier read: GitHub answered 502")
		}, 1, http.StatusServiceUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			reads := 0
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(), RoleProfile: tc.profile,
				ControllerRoleFile: func(ctx context.Context) (string, error) {
					reads++
					return tc.read(ctx)
				},
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil),
			}).Handler
			response := h.controllerSecret(testOperatorToken)
			if response.Code != tc.status || reads != tc.reads {
				t.Fatalf("controller secret = %d after %d reads: %s; want %d after %d", response.Code, reads, response.Body, tc.status, tc.reads)
			}
			if tc.status != http.StatusOK {
				if !strings.Contains(response.Body.String(), "acme/widgets") {
					t.Errorf("refusal %s, want it to name the repository", response.Body)
				}
				if _, found, err := h.store.Controller(context.Background(), testProject); err != nil || found {
					t.Fatalf("controller record found %t, %v; want nothing minted", found, err)
				}
				return
			}
			var answer ControllerSecretResponse
			decodeInto(t, response, &answer)
			if answer.RepositoryRole != tc.answer {
				t.Fatalf("repositoryRole = %q, want %q", answer.RepositoryRole, tc.answer)
			}
			if tc.answer == "" && strings.Contains(response.Body.String(), "repositoryRole") {
				t.Fatalf("answer %s names repositoryRole, want it absent for no file", response.Body)
			}
		})
	}
}
