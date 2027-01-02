//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func SightReadHeaders(route core.ApiRouteForTest) []map[string]string {
	trees := map[string]string{texttrees.Header: "1"}
	if !route.VariesOnAsks {
		return []map[string]string{trees}
	}
	return []map[string]string{trees, {texttrees.Header: "1", "Dispatch-Asks": "1"}}
}
