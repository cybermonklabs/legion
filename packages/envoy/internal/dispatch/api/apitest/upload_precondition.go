//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func UploadBase(t testing.TB, handler http.Handler, artifactID string) map[string]string {
	t.Helper()
	return map[string]string{"document": ReadDocumentPrecondition(t, handler, artifactID).Token}
}

func EncodeUploadBase(t testing.TB, base map[string]string) string {
	t.Helper()
	encoded, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("encode the token the upload replaces: %v", err)
	}
	return string(encoded)
}

func UploadBaseField(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	return EncodeUploadBase(t, UploadBase(t, handler, artifactID))
}

func UploadBaseNamed(t testing.TB, handler http.Handler, ownerPath, name string) map[string]string {
	t.Helper()
	artifactID := ArtifactIDNamed(t, handler, ownerPath, name)
	if artifactID == "" {
		return nil
	}
	return UploadBase(t, handler, artifactID)
}

func ArtifactIDNamed(tb testing.TB, handler http.Handler, ownerPath, name string) string {
	tb.Helper()
	listed := DispatchRequest(tb, handler, http.MethodGet, ownerPath, nil, "alice")
	if listed.Code != http.StatusOK {
		tb.Fatalf("list %s: status=%d body=%s", ownerPath, listed.Code, listed.Body.String())
	}
	ofTheProject := strings.Contains(ownerPath, "/projects/")
	for _, artifact := range DecodeBody[[]model.Artifact](tb, listed) {
		if ofTheProject == (artifact.IssueKey != nil) {
			continue
		}
		if artifact.Name == name || artifact.Slug == name {
			return artifact.ID
		}
	}
	return ""
}

type UploadPreconditionConflict struct {
	Error   string `json:"error"`
	Code    string `json:"code"`
	Current struct {
		Document string `json:"document"`
		Version  *int   `json:"version"`
	} `json:"current"`
	Mismatches []DocumentPreconditionMismatch `json:"mismatches"`
}

func UploadedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	_, versions, _ := DocumentMutationCounts(t, database, artifactID)
	return versions
}

func PostUpload(t *testing.T, handler http.Handler, issueKey string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", body, "alice")
}

func CounterSampleLine(t *testing.T, registry *metrics.Registry, name string) string {
	t.Helper()
	for line := range strings.Lines(Scrape(t, registry)) {
		if strings.HasPrefix(line, name+" ") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}
