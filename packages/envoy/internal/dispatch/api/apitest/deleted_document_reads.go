//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const DeletedSearchWord = "quollsurvey"

func DeletedDocumentText(title, block string) string {
	return "# " + title + "\n\nThe second version of the design, which the review reads: the marbled " + DeletedSearchWord +
		" counts.\n\n:::ask{#" + block + " urgency=\"med\" multiple=\"false\"}\nWhich store keeps the records of " + title +
		"?\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
}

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
