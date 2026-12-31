//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"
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
		if rows = append(rows, page.Items...); len(rows) >= *page.Total {
			return rows
		}
	}
}
