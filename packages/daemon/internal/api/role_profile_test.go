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
// file as the daemon read it, front matter included, which `legion controller start` reads and
// composes with the controller's role text, and the skills of the same repository at the same
// commit, which it writes where the controller's Oh My Pi finds them; on the legacy profile the
// daemon reads neither and the answer carries neither. A read that fails, which the daemon's
// reader answers only when it holds no earlier copy, refuses the request before the mint, naming
// what failed, so the incumbent controller keeps its capability.
func TestControllerSecretCarriesTheControllersRepositoryRoleFileUnderRebuilt(t *testing.T) {
	const file = "---\nmode: replace\n---\nthe controller's file\n"
	read := ControllerRepository{Role: file, Skills: goldenRepositorySkills}
	for _, tc := range []struct {
		name    string
		profile config.RoleProfile
		read    func(context.Context) (ControllerRepository, error)
		reads   int
		status  int
		answer  ControllerRepository
	}{
		{"rebuilt", config.RoleProfileRebuilt, func(context.Context) (ControllerRepository, error) { return read, nil }, 1, http.StatusOK, read},
		{"rebuilt, the repository holds none", config.RoleProfileRebuilt, func(context.Context) (ControllerRepository, error) { return ControllerRepository{}, nil }, 1, http.StatusOK, ControllerRepository{}},
		{"legacy", config.RoleProfileLegacy, func(context.Context) (ControllerRepository, error) { return read, nil }, 0, http.StatusOK, ControllerRepository{}},
		{"rebuilt, a read that fails", config.RoleProfileRebuilt, func(context.Context) (ControllerRepository, error) {
			return ControllerRepository{}, errors.New("read the controller's role file of acme/widgets, of which the daemon holds no earlier read: GitHub answered 502")
		}, 1, http.StatusServiceUnavailable, ControllerRepository{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			reads := 0
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(), RoleProfile: tc.profile,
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

// Under `role_profile: rebuilt` the daemon's own controller's registration answers the skills of
// its default repository that the daemon read with its launch's repository role file, from that
// read, since the controller works no checkout to find them in. The operator's controller, which
// `legion controller start` gave its skills before its Oh My Pi started, and a controller on the
// legacy profile are answered none.
func TestTheLaunchedControllersRegistrationCarriesItsRepositorysSkills(t *testing.T) {
	for _, tc := range []struct {
		name     string
		profile  config.RoleProfile
		launched bool
		want     []RepositorySkillFile
	}{
		{"the daemon's own controller, rebuilt", config.RoleProfileRebuilt, true, goldenRepositorySkills},
		{"the daemon's own controller, legacy", config.RoleProfileLegacy, true, nil},
		{"the operator's controller, rebuilt", config.RoleProfileRebuilt, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(), RoleProfile: tc.profile,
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
