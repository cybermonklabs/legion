//go:build testhooks

package testserver

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

// Direct is the EnvoyDirectory of a server at DISPATCH_SESSION_DELIVERY=envoy, over sessions and publisher.
func Direct(sessions envoy.SessionsClient, publisher envoy.PublisherClient) func(*envoy.Client) envoy.Directory {
	return func(client *envoy.Client) envoy.Directory { return envoy.NewDirect(client, sessions, publisher) }
}

func directoryOf(t testing.TB, options TestServerOptions, clk clock.Clock) func(*envoy.Client) envoy.Directory {
	t.Helper()
	if options.EnvoyDirectory != nil || options.SessionsAtListener {
		return options.EnvoyDirectory
	}
	return directoryAt(t, options.EnvoyURL, clk)
}

// DirectoryAt is the directory of a server whose EnvoyURL is envoyURL, for a test that builds its own
// dependencies.
func DirectoryAt(t testing.TB, envoyURL string) envoy.Directory {
	t.Helper()
	client := envoy.New(envoyURL)
	if direct := directoryAt(t, envoyURL, nil); direct != nil {
		return direct(client)
	}
	return client
}

// directoryAt refuses a URL that is no envoytest.Envoy: a server of it would ask the listener's HTTP routes of
// sessions, which SessionsAtListener has to say.
func directoryAt(t testing.TB, envoyURL string, clk clock.Clock) func(*envoy.Client) envoy.Directory {
	t.Helper()
	if strings.TrimSpace(envoyURL) == "" {
		return nil
	}
	stand, found := envoytest.At(envoyURL)
	if !found {
		t.Fatalf("no envoytest.Envoy is at the EnvoyURL %s, and the server has no EnvoyDirectory and no SessionsAtListener", envoyURL)
	}
	return stand.Directory(clk)
}
