//go:build testhooks

package resttest

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func CliInputRow() core.RouteRowForTest {
	return core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/comments/{id}", Shape: core.RouteShapeForTest{Status: http.StatusNoContent},
		Query: struct {
			Limit int `query:"limit"`
		}{},
		Body: core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: struct {
			Body string `json:"body"`
		}{}},
		CLI: []core.CliBindingForTest{{Path: "comment update", Examples: []string{"comment update first", "comment update second"}}},
	}
}
