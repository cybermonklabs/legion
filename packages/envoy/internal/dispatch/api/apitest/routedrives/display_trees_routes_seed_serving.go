//go:build testhooks

package routedrives

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (w *DriveWorld) seedServingCheck(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
	below string,
) {
	t.Helper()
	issue := w.Values["issue"]
	node := func(what, on string, op map[string]any) string {
		t.Helper()
		written := apitest.DecodeBody[core.NodeOperationsWritten](t, write(what, http.MethodPost,
			"/api/v2/issues/"+on+"/node-operations", map[string]any{"ops": []map[string]any{op}}, http.StatusOK))
		if len(written.Nodes) == 0 {
			t.Fatalf("seed %s: the write answered no node", what)
		}
		return written.Nodes[0].Address
	}
	source := apitest.DecodeBody[model.Comment](t, write("the comment the drive issue's requirement stands under", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The **statement** an issue under it proves."}, http.StatusCreated))
	statement := node("a requirement of the drive issue", issue, map[string]any{
		"op": "create", "kind": "requirement", "text": "Every read draws the **statement** a check below it serves.",
		"under": "dispatch://" + issue + "/comment/" + source.ID,
	})
	w.Values["requirement"] = statement
	under := apitest.DecodeBody[model.Comment](t, write("the comment the check of the issue below stands under", http.MethodPost,
		"/api/v1/issues/"+below+"/comments", map[string]any{"body": "The **check** of the issue below."}, http.StatusCreated))
	w.Values["servingCheck"] = node("a check of the issue below serving the drive issue's requirement", below, map[string]any{
		"op": "create", "kind": "check", "text": "Read the page and count the **statements** it draws.",
		"under": "dispatch://" + below + "/comment/" + under.ID, "serves": []string{statement},
		"fields": map[string]string{"when": "after_merge"},
	})
}
