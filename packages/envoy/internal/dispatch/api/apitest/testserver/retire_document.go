//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func IssueDocumentIDs(t *testing.T, handler http.Handler, key string) []string {
	t.Helper()
	var ids []string
	for _, listed := range apitest.EveryRow[model.Artifact](t, handler, "/api/v2/issues/"+key+"/artifacts", "alice") {
		ids = append(ids, listed.ID)
	}
	return ids
}
