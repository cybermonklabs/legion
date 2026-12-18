package api

import (
	"net/http"
	"testing"
)

// layerRefusal is one request a layer the mount wraps a /api/v2 route in refuses before the
// route's handler runs (routeHandler): the layer, the route, the code it answers, and the request.
type layerRefusal struct {
	layer   string
	method  string
	pattern string
	code    string
	request func(t *testing.T) *http.Request
}
