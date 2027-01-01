//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func MadeUpRow() core.RouteRowForTest {
	return core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/widgets", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Description: "A made-up row.",
		Handler:  func(http.ResponseWriter, *http.Request) {},
		Resource: "widgets", Kind: routing.KindCollection, List: routing.ListBounds{Default: 50, Max: 200},
		Shape: core.RouteShapeForTest{Status: http.StatusOK, Response: []string{}},
	}
}
