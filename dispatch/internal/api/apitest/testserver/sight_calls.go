//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func SightReadHeaders(route core.ApiRouteForTest) []map[string]string {
	trees := map[string]string{texttrees.Header: "1"}
	if !route.VariesOnAsks {
		return []map[string]string{trees}
	}
	return []map[string]string{trees, {texttrees.Header: "1", "Dispatch-Asks": "1"}}
}
