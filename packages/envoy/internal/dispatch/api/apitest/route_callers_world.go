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
	}).Handler(t)
}
