//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func EditThreadComment(t *testing.T, handler http.Handler, id, body, login string) time.Time {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("edit comment %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	edited := DecodeBody[model.Comment](t, response)
	if edited.EditedAt == nil {
		t.Fatalf("the edit of comment %s answered no edited_at: %#v", id, edited)
	}
	at, err := time.Parse(time.RFC3339Nano, *edited.EditedAt)
	if err != nil {
		t.Fatalf("parse the edit time %q of comment %s: %v", *edited.EditedAt, id, err)
	}
	return at
}
