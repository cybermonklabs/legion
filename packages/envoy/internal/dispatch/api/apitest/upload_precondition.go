//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

var ownerAddress = regexp.MustCompile(`^/api/v[12]/(issue|project|agent)s/([^/?]+)(?:/artifacts)?$`)

// ArtifactsOf is the address that lists the artifacts of owner and takes its uploads, such as
// /api/v2/artifacts?issue=<key>. owner is that address or the owner's own, /api/v1/issues/<key>.
func ArtifactsOf(owner string) string {
	return ownerAddress.ReplaceAllString(owner, "/api/v2/artifacts?$1=$2")
}

// VersionBase is the precondition of an upload that replaces version, as the answer to the upload of
// version states it.
func VersionBase(t testing.TB, version model.Version) map[string]string {
	t.Helper()
	if version.Token == nil {
		t.Fatalf("the answer states no token of version %d", version.Number)
	}
	return map[string]string{"document": *version.Token}
}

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

func UploadBaseNamed(t testing.TB, handler http.Handler, owner, name string) map[string]string {
	t.Helper()
	artifactID := ArtifactIDNamed(t, handler, owner, name)
	if artifactID == "" {
		return nil
	}
	return UploadBase(t, handler, artifactID)
}

// ArtifactIDNamed is the id of the standing artifact that owner holds under name, its slug or its file
// name, or "" where owner holds none. A project holds what no issue of it does.
func ArtifactIDNamed(tb testing.TB, handler http.Handler, owner, name string) string {
	tb.Helper()
	query := url.Values{"slug": {name}}
	artifacts := ArtifactsOf(owner)
	if strings.Contains(artifacts, "?project=") {
		query.Set("issue", "none")
	}
	target := WithQuery(artifacts, query.Encode())
	listed := DispatchRequest(tb, handler, http.MethodGet, target, nil, "alice")
	if listed.Code != http.StatusOK {
		tb.Fatalf("list %s: status=%d body=%s", target, listed.Code, listed.Body.String())
	}
	return DecodeBody[addressedDocuments](tb, listed).at(name)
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
	return DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts?issue="+issueKey, body, "alice")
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
