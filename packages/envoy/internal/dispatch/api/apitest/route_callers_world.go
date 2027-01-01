//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func GrantedArchitecture(t *testing.T, repo string) http.Handler {
	return (&FakeGitHubApp{
		Installations: map[string]string{repo: "read"},
		Repos:         map[string]*FakeArchitectureRepo{repo: {Commit: ShaArch, Files: ArchFiles()}},
		Workflows: map[string]string{
			".github/workflows/deploy.yml":    ".github/workflows/deploy.yml",
			".github/workflows/pr-checks.yml": ".github/workflows/pr-checks.yml",
		},
	}).Handler(t)
}
