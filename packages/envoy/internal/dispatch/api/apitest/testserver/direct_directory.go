//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// ServeThroughDirect makes served read sessions through an envoy.Direct that asks sessions, on top of the
// client that served was built with.
func ServeThroughDirect(t *testing.T, served *api.ServerForTest, sessions envoy.SessionsClient, publisher envoy.PublisherClient) {
	t.Helper()
	client, built := served.Deps.Envoy.(*envoy.Client)
	if !built {
		t.Fatalf("the server reads sessions through a %T, want the client it was built with", served.Deps.Envoy)
	}
	served.Deps.Envoy = envoy.NewDirect(client, sessions, publisher)
}
