//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func RequireDeletedAnswer(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	var body struct {
		Code      string       `json:"code"`
		Error     string       `json:"error"`
		DeletedAt *time.Time   `json:"deleted_at"`
		DeletedBy *model.Actor `json:"deleted_by"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusGone || body.Code != "ARTIFACT_DELETED" || body.DeletedAt == nil ||
		body.DeletedBy == nil || body.DeletedBy.Kind != "user" || body.DeletedBy.ID != "alice" ||
		!strings.HasSuffix(body.Error, "; this Dispatch does not restore documents yet") {
		t.Errorf("%s: status=%d body=%s, want 410 ARTIFACT_DELETED naming user alice, when, and that this Dispatch does not restore documents yet",
			what, response.Code, response.Body.String())
	}
}

func DeletedReferenceTargets(t *testing.T, handler http.Handler, version string, trees bool, references ...string) []displaymodel.ReferenceTarget {
	t.Helper()
	query := url.Values{"ref": references}
	response := ListRead(t, handler, "/api/"+version+"/reference-targets?"+query.Encode(), ListReadOptions{Trees: trees})
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/%s/reference-targets (trees %t): status=%d body=%s", version, trees, response.Code, response.Body.String())
	}
	answer := DecodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}
