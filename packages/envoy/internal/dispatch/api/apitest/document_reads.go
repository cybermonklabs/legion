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
		page := answered(t, handler, http.MethodGet, WithQuery(target, fmt.Sprintf("limit=%d&offset=%d", pageSize, len(rows))), nil, login, http.StatusOK,
			func(page struct {
				Items []T  `json:"items"`
				Total *int `json:"total"`
			}) bool {
				return page.Total != nil && (len(page.Items) > 0 || len(rows) == *page.Total)
			})
		if rows = append(rows, page.Items...); len(rows) > 0 || *page.Total == 0 {
			return rows
		}
	}
}

// DocumentBlocks is every block of the live document, in the order of the document.
func DocumentBlocks(t testing.TB, handler http.Handler, artifactID, login string) []model.ArtifactBlock {
	t.Helper()
	return *answered(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"?include=blocks", nil, login, http.StatusOK,
		func(read core.ArtifactV2) bool { return read.ID == artifactID && read.Blocks != nil }).Blocks
}
