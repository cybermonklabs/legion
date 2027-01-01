//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func NewComponentTreeServer(t *testing.T) (http.Handler, *apitest.FakeGitHubApp) {
	t.Helper()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ComponentTreeFiles()}},
	}
	handler, _ := NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	PutSource(t, handler, "CORE", "legion/arch", "main")
	SyncComponentTree(t, handler, "legion/arch")
	return handler, fake
}

func SyncComponentTree(t *testing.T, handler http.Handler, repo string) {
	t.Helper()
	if synced := SyncSource(t, handler, "CORE", repo); synced.LastError != nil {
		t.Fatalf("sync rejected the model: %s", *synced.LastError)
	}
}
