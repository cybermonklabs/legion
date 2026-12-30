//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func MadeUpRow() api.RouteRowForTest {
	return api.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/widgets", Caller: api.CallerRuleForTest{Kind: api.CallerSignedInForTest}, Description: "A made-up row.",
		Handler:  func(http.ResponseWriter, *http.Request) {},
		Resource: "widgets", Kind: api.KindCollectionForTest, List: api.ListBoundsForTest{Default: 50, Max: 200},
		Shape: api.RouteShapeForTest{Status: http.StatusOK, Response: []string{}},
	}
}
