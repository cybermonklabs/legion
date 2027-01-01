//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// EveryRow is every row of the /api/v2 list at target, read page after page, in the order of the list.
func EveryRow[T any](t testing.TB, handler http.Handler, target, login string) []T {
	t.Helper()
	const pageSize = 200
	rows := []T{}
	for {
		path := WithQuery(target, fmt.Sprintf("limit=%d&offset=%d", pageSize, len(rows)))
		response := DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		page := DecodeBody[struct {
			Items []T  `json:"items"`
			Total *int `json:"total"`
		}](t, response)
		if response.Code != http.StatusOK || page.Total == nil || (len(page.Items) == 0 && len(rows) != *page.Total) {
			t.Fatalf("GET %s: status=%d body=%s, want 200 with the next rows and the total", path, response.Code, response.Body.String())
		}
		if rows = append(rows, page.Items...); len(rows) >= *page.Total {
			return rows
		}
	}
}

// DocumentBlocks is every block of the live document, in the order of the document.
func DocumentBlocks(t testing.TB, handler http.Handler, artifactID, login string) []model.ArtifactBlock {
	t.Helper()
	path := "/api/v2/artifacts/" + artifactID + "?include=blocks"
	response := DispatchRequest(t, handler, http.MethodGet, path, nil, login)
	read := DecodeBody[core.ArtifactV2](t, response)
	if response.Code != http.StatusOK || read.ID != artifactID || read.Blocks == nil {
		t.Fatalf("GET %s: status=%d body=%s, want 200 with the document and its blocks", path, response.Code, response.Body.String())
	}
	return *read.Blocks
}
