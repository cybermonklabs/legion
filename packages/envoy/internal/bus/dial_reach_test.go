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
	require.Empty(t, proxy.Requests(), "a refused Dial reached the proxy")
	// A handshake a loaded machine cuts at connectTimeout makes a Dial try again, one request
	// more, so each Dial through the proxy is read as one request at least.
	conn, err := bus.Dial(t.Name(), []string{parsed.String()}, lookup, bus.StartDeadline(t), bus.WithRemoteNATSAuthorization(true))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.True(t, conn.IsConnected())
	authorized := len(proxy.Requests())
	require.NotZero(t, authorized, "the Dial authorized by its option reached NATS through no request of the proxy")
	legacy, err := bus.Dial(t.Name()+"-environment", []string{parsed.String()}, func(name string) (string, bool) {
		if name == bus.AllowRemoteEnvVar {
			return "1", true
		}
		return lookup(name)
	}, bus.StartDeadline(t))
	require.NoError(t, err)
	t.Cleanup(legacy.Close)
	require.Greater(t, len(proxy.Requests()), authorized, "the Dial authorized by the environment reached NATS through no request of the proxy")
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
