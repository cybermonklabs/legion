//go:build testhooks

package testserver

import "github.com/sjawhar/envoy/internal/dispatch/envoy"

// Direct is the EnvoyDirectory of a server at DISPATCH_SESSION_DELIVERY=envoy, over sessions and publisher.
// roles is nil where DISPATCH_ROLE_DELIVERY=listener.
func Direct(sessions envoy.SessionsClient, publisher envoy.PublisherClient, roles *envoy.RoleReader, options ...envoy.DirectOption) func(*envoy.Client) envoy.Directory {
	return func(client *envoy.Client) envoy.Directory {
		return envoy.NewDirect(client, sessions, publisher, roles, options...)
	}
}
