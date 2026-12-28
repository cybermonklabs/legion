// Package register gives composedtest the server that package app composes. It is imported for that
// effect alone.
package register

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/composedtest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func init() { composedtest.Register(compose) }

func compose(t testing.TB, testHooks bool) composedtest.Server {
	t.Helper()
	var options []apptest.Option
	if !testHooks {
		options = append(options, apptest.WithoutTestHooks())
	}
	server := apptest.New(t, options...)
	routes := make([]api.Route, len(server.Composed))
	for index, route := range server.Composed {
		routes[index] = route.Route
	}
	return composedtest.Server{Routes: routes, Mux: server.Mux, WriteRouteIndex: app.WriteRouteIndex}
}
