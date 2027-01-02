//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

// Direct is the EnvoyDirectory of a server at DISPATCH_SESSION_DELIVERY=envoy, over sessions and publisher.
func Direct(sessions envoy.SessionsClient, publisher envoy.PublisherClient) func(*envoy.Client) envoy.Directory {
	return func(client *envoy.Client) envoy.Directory { return envoy.NewDirect(client, sessions, publisher) }
}

func directoryOf(options TestServerOptions, clk clock.Clock) func(*envoy.Client) envoy.Directory {
	if options.EnvoyDirectory != nil {
		return options.EnvoyDirectory
	}
	if stand, found := envoytest.At(options.EnvoyURL); found {
		return stand.Directory(clk)
	}
	return nil
}
