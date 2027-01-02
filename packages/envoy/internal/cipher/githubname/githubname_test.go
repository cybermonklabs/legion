package githubname_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname/githubnametest"
)

func TestValidLoginHoldsWhatAGitHubLoginCanBe(t *testing.T) {
	for login, want := range githubnametest.Logins {
		if got := githubname.ValidLogin(login); got != want {
			t.Errorf("ValidLogin(%q) = %t; want %t", login, got, want)
		}
	}
}

func TestValidRepositoryNameHoldsWhatGitHubCanHold(t *testing.T) {
	for name, want := range githubnametest.RepositoryNames {
		if got := githubname.ValidRepositoryName(name); got != want {
			t.Errorf("ValidRepositoryName(%q) = %t; want %t", name, got, want)
		}
	}
}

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
