//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func SightReadHeaders(route core.ApiRouteForTest) []map[string]string {
	return []map[string]string{{texttrees.Header: "1"}}
}
