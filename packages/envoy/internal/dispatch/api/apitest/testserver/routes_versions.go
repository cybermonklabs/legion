//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func MadeUpRow() core.RouteRowForTest {
	return core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/widgets", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Description: "A made-up row.",
		Handler:  func(http.ResponseWriter, *http.Request) {},
		Resource: "widgets", Kind: core.KindCollectionForTest, List: core.ListBoundsForTest{Default: 50, Max: 200},
		Shape: core.RouteShapeForTest{Status: http.StatusOK, Response: []string{}},
	}
}
