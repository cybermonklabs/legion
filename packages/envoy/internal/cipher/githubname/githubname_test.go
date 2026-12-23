package githubname_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/githubname/githubnametest"
)

// TestValidLoginHoldsWhatAGitHubLoginCanBe: up to 39 ASCII letters, digits, hyphens and
// underscores, starting with a letter or digit, read as written, so a capital is a login's and a
// rune that lowercases onto an ASCII letter is not (githubnametest.Logins).
func TestValidLoginHoldsWhatAGitHubLoginCanBe(t *testing.T) {
	for login, want := range githubnametest.Logins {
		if got := githubname.ValidLogin(login); got != want {
			t.Errorf("ValidLogin(%q) = %t; want %t", login, got, want)
		}
	}
}

// TestValidRepositoryNameHoldsWhatGitHubCanHold: 1 to 100 ASCII letters, digits, '.', '-' and
// '_', and neither . nor .., which name no repository in a path (githubnametest.RepositoryNames).
func TestValidRepositoryNameHoldsWhatGitHubCanHold(t *testing.T) {
	for name, want := range githubnametest.RepositoryNames {
		if got := githubname.ValidRepositoryName(name); got != want {
			t.Errorf("ValidRepositoryName(%q) = %t; want %t", name, got, want)
		}
	}
}

// TestValidPermissionNameHoldsWhatAPermissionIsNamed: lowercase letters and underscores.
func TestValidPermissionNameHoldsWhatAPermissionIsNamed(t *testing.T) {
	for name, want := range map[string]bool{
		"contents": true, "pull_requests": true, "organization_administration": true,
		"": false, "Contents": false, "pull-requests": false, "issues2": false, "contents:read": false,
	} {
		if got := githubname.ValidPermissionName(name); got != want {
			t.Errorf("ValidPermissionName(%q) = %t; want %t", name, got, want)
		}
	}
}
