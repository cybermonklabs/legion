package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
)

func TestControllerSecretAlwaysCarriesTheRebuiltProfile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil),
	}).Handler
	response := h.controllerSecret(testOperatorToken)
	if response.Code != http.StatusOK {
		t.Fatalf("controller secret = %d: %s", response.Code, response.Body)
	}
	var answer ControllerSecretResponse
	decodeInto(t, response, &answer)
	if answer.RoleProfile != "rebuilt" {
		t.Fatalf("controller launch profile = %q, want rebuilt", answer.RoleProfile)
	}
}

// The controller secret answers its repository's role file and skills from the same commit.
// A failed read refuses minting, so the incumbent controller keeps its capability.
func TestControllerSecretCarriesTheControllersRepositoryRoleFileUnderRebuilt(t *testing.T) {
	t.Parallel()
	const file = "---\nmode: replace\n---\nthe controller's file\n"
	read := ControllerRepository{Role: file, Skills: goldenRepositorySkills}
	for _, tc := range []struct {
		name   string
		read   func(context.Context) (ControllerRepository, error)
		reads  int
		status int
		answer ControllerRepository
	}{
		{"repository role and skills", func(context.Context) (ControllerRepository, error) { return read, nil }, 1, http.StatusOK, read},
		{"the repository holds none", func(context.Context) (ControllerRepository, error) { return ControllerRepository{}, nil }, 1, http.StatusOK, ControllerRepository{}},
		{"a read that fails", func(context.Context) (ControllerRepository, error) {
			return ControllerRepository{}, errors.New("read the controller's role file of acme/widgets, of which the daemon holds no earlier read: GitHub answered 502")
		}, 1, http.StatusServiceUnavailable, ControllerRepository{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			reads := 0
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(),
				ControllerRepository: func(ctx context.Context) (ControllerRepository, error) {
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
			if answer.RepositoryRole != tc.answer.Role || !reflect.DeepEqual(answer.RepositorySkills, tc.answer.Skills) {
				t.Fatalf("repositoryRole = %q and repositorySkills = %+v, want %q and %+v", answer.RepositoryRole, answer.RepositorySkills, tc.answer.Role, tc.answer.Skills)
			}
			for key, absent := range map[string]bool{"repositoryRole": tc.answer.Role == "", "repositorySkills": tc.answer.Skills == nil} {
				if absent && strings.Contains(response.Body.String(), key) {
					t.Fatalf("answer %s names %s, want it absent for none", response.Body, key)
				}
			}
		})
	}
}

// The daemon's controller receives repository skills at registration because it has no checkout.
// The operator's CLI writes its repository skills before the session starts.
func TestTheLaunchedControllersRegistrationCarriesItsRepositorysSkills(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		launched bool
		want     []RepositorySkillFile
	}{
		{"the daemon's own controller", true, goldenRepositorySkills},
		{"the operator's controller", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(),
				ControllerRepository: func(context.Context) (ControllerRepository, error) {
					return ControllerRepository{Skills: goldenRepositorySkills}, nil
				},
				ControllerSkills: func() []RepositorySkillFile { return goldenRepositorySkills },
				Supervisor:       h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
				Controller: h.store, Grants: credential.New(nil), ControllerLaunched: tc.launched,
			}).Handler
			body := h.controllerRegistration(tc.launched, "ses_skills")
			var answer ControllerRegisterResponse
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatalf("decode the registration %s: %v", body, err)
			}
			if !reflect.DeepEqual(answer.RepositorySkills, tc.want) {
				t.Fatalf("the registration answered repositorySkills %+v, want %+v", answer.RepositorySkills, tc.want)
			}
		})
	}
}
