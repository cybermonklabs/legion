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
	if options.SessionsAtListener {
		return nil
	}
	return directoryAt(options.EnvoyURL, clk)
}

// DirectoryAt is the directory of a server whose EnvoyURL is envoyURL, for a test that builds its own
// dependencies.
func DirectoryAt(envoyURL string) envoy.Directory {
	client := envoy.New(envoyURL)
	if direct := directoryAt(envoyURL, nil); direct != nil {
		return direct(client)
	}
	return client
}

func directoryAt(envoyURL string, clk clock.Clock) func(*envoy.Client) envoy.Directory {
	if stand, found := envoytest.At(envoyURL); found {
		return stand.Directory(clk)
	}
	return nil
}
