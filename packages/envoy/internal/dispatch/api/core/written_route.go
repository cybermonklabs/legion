package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WrittenRoute is the route that a caller writes as s. It refuses with code, in the words of form
// where s is no route, and names the bound where its session id is longer than store.MaxSessionIDBytes:
// no session has such an id, and a post to it would wait for one.
func WrittenRoute(s string, code apicode.Code, form string) (model.Route, error) {
	route, err := model.ParseRoute(s)
	if err != nil {
		return model.Route{}, Errorf(code, "%s", form)
	}
	if route.Kind == "session" && len(route.ID) > store.MaxSessionIDBytes {
		return model.Route{}, Errorf(code, "a session id has at most %d bytes, and this one has %d", store.MaxSessionIDBytes, len(route.ID))
	}
	return route, nil
}
