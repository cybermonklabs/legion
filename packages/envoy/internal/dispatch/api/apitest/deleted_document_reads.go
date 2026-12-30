//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func RequireDeletedAnswer(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	var body core.ArtifactDeletedBody
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusGone || body.Code != "ARTIFACT_DELETED" || body.DeletedAt.IsZero() ||
		body.DeletedBy.Kind != "user" || body.DeletedBy.ID != "alice" ||
		!strings.HasSuffix(body.Error, "; this Dispatch does not restore documents yet") {
		t.Errorf("%s: status=%d body=%s, want 410 ARTIFACT_DELETED naming user alice, when, and that this Dispatch does not restore documents yet",
			what, response.Code, response.Body.String())
	}
}
