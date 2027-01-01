//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/fixtureenv"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateArtifactIssue(t *testing.T, handler http.Handler) model.Issue {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	return CreateIssue(t, handler, map[string]string{
		"project": "TEST", "title": "Artifact issue",
	}, "alice")
}

func PngBytes(body string) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), body...)
}

type UnrecordedPeople struct{ auth.PeopleStore }

func (UnrecordedPeople) Record(context.Context, string) error { return nil }

func Unspooled(t *testing.T, send func()) {
	t.Helper()
	previous, had := os.LookupEnv("TMPDIR")
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	send()
	if had {
		t.Setenv("TMPDIR", previous)
		return
	}
	fixtureenv.Unset(t, "TMPDIR")
}

func CloseArtifactIssue(t *testing.T, handler http.Handler, issueKey string) {
	t.Helper()
	ChangeIssue(t, handler, issueKey, map[string]string{"status": "done"}, "alice")
}
