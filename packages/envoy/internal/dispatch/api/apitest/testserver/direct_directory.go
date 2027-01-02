//go:build testhooks

package testserver

import (
	"cmp"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

// Direct is the EnvoyDirectory of a server over sessions, publisher and roles.
func Direct(sessions envoy.SessionsClient, publisher envoy.PublisherClient, roles *envoy.RoleReader) envoy.Directory {
	return envoy.NewDirect(sessions, publisher, roles, clock.Real(), slog.New(slog.DiscardHandler))
}

func standInDirectory(stand *envoytest.Envoy) envoy.Directory {
	if stand == nil {
		return nil
	}
	return stand.Direct()
}

func directoryOf(options TestServerOptions, clk clock.Clock) envoy.Directory {
	if options.EnvoyDirectory != nil || options.Envoy == nil {
		return options.EnvoyDirectory
	}
	return options.Envoy.DirectoryWithin(clk, options.RoleHolders, cmp.Or(options.EnvoyTimeout, envoy.CallWindow))
}
