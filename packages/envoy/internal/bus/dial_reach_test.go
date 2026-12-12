package bus_test

import (
	"errors"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/stretchr/testify/require"
)

func TestADialRequiresExplicitAuthorizationForRemoteNATS(t *testing.T) {
	t.Parallel()
	// The proxy makes a remote name reach only this test's local NATS. A proxy is
	// remote reach under the existing policy, even if the URL itself is loopback.
	parsed, err := url.Parse(testnats.URL(t))
	require.NoError(t, err)
	proxy := testsocks5.Start(t, parsed.Host)
	parsed.Host = "configured.example.invalid:4222"
	lookup := func(name string) (string, bool) {
		if name == bus.SOCKS5ProxyEnvVar {
			return proxy.Addr, true
		}
		return "", false
	}
	_, err = bus.Dial(t.Name(), []string{parsed.String()}, lookup)
	require.ErrorIs(t, err, bus.ErrRemoteNATS)
	_, err = bus.Dial(t.Name(), []string{parsed.String()}, lookup, bus.WithRemoteNATSAuthorization(false))
	require.ErrorIs(t, err, bus.ErrRemoteNATS)
	conn, err := bus.Dial(t.Name(), []string{parsed.String()}, lookup, bus.WithRemoteNATSAuthorization(true))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.True(t, conn.IsConnected())
	legacy, err := bus.Dial(t.Name()+"-environment", []string{parsed.String()}, func(name string) (string, bool) {
		if name == bus.AllowRemoteEnvVar {
			return "1", true
		}
		return lookup(name)
	})
	require.NoError(t, err)
	t.Cleanup(legacy.Close)
	require.Len(t, proxy.Requests(), 2)
	for _, entry := range []string{"nats://%", "nats://user:password/part@host:4222"} {
		_, err = bus.Dial(t.Name(), []string{entry}, lookup, bus.WithRemoteNATSAuthorization(true))
		require.Error(t, err)
		require.False(t, errors.Is(err, bus.ErrRemoteNATS), "URL checks still precede the reach decision")
	}
	_, err = bus.Dial(t.Name(), []string{parsed.String()}, func(name string) (string, bool) {
		if name == bus.NkeySeedEnvVar {
			return "invalid", true
		}
		return "", false
	}, bus.WithRemoteNATSAuthorization(true))
	require.ErrorContains(t, err, bus.NkeySeedEnvVar)
}

// Connect takes the same typed authorization as Dial (WithRemoteNATSAuthorization): without it a
// remote server is refused as before, with it the client reaches the servers it was given, and the
// URL and credential checks still refuse what they refused.
func TestAConnectRequiresExplicitAuthorizationForRemoteNATS(t *testing.T) {
	t.Parallel()
	parsed, err := url.Parse(testnats.URL(t))
	require.NoError(t, err)
	proxy := testsocks5.Start(t, parsed.Host)
	parsed.Host = "configured.example.invalid:4222"
	lookup := func(name string) (string, bool) {
		if name == bus.SOCKS5ProxyEnvVar {
			return proxy.Addr, true
		}
		return "", false
	}
	_, err = bus.Connect([]string{parsed.String()}, bus.WithEnvironment(lookup))
	require.ErrorIs(t, err, bus.ErrRemoteNATS)
	_, err = bus.Connect([]string{parsed.String()}, bus.WithEnvironment(lookup), bus.WithRemoteNATSAuthorization(false))
	require.ErrorIs(t, err, bus.ErrRemoteNATS)
	client, err := bus.Connect([]string{parsed.String()}, bus.WithName(t.Name()), bus.WithEnvironment(lookup), bus.WithRemoteNATSAuthorization(true))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	require.True(t, client.Connected())
	require.NotEmpty(t, proxy.Requests(), "the authorized client did not reach the server through the configured proxy")
	for _, entry := range []string{"nats://%", "nats://user:password/part@host:4222"} {
		_, err = bus.Connect([]string{entry}, bus.WithEnvironment(lookup), bus.WithRemoteNATSAuthorization(true))
		require.Error(t, err)
		require.False(t, errors.Is(err, bus.ErrRemoteNATS), "URL checks still precede the reach decision")
	}
	_, err = bus.Connect([]string{parsed.String()}, bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.NkeySeedEnvVar {
			return "invalid", true
		}
		return "", false
	}), bus.WithRemoteNATSAuthorization(true))
	require.ErrorContains(t, err, bus.NkeySeedEnvVar)
}
