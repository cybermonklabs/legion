package core_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// hubHeader is the header the hub-shaped goldens were rendered with.
var hubHeader = []string{"Rendered by envoy-infra from hub-shaped placeholder inputs.", "Public keys only."}

// hubShaped is an authorization in the shape a hub renders (gcp authorization): keyed users with a
// seed for the hub's own listener, Dispatch and a daemon, a pending user, and a session user with
// no seed whom a client presenting no credential becomes. Its keys are public keys only; their
// seeds were discarded when they were made.
func hubShaped() core.Authorization {
	return core.Authorization{
		Users: []core.User{
			{
				Name:    "example-hub",
				NKey:    "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV",
				Publish: &core.Rules{Allow: []string{"notifications.>", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"}, Deny: []string{"notifications.envoy.deliver.>"}},
				Subscribe: &core.Rules{Allow: []string{
					"_INBOX.>", "notifications.role.> notifications-role", "notifications.café.>",
				}},
				HasSeed: true,
			},
			{
				Name:      "example-dispatch",
				NKey:      "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ",
				Publish:   &core.Rules{Allow: []string{"notifications.dispatch.>", "$JS.API.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
				HasSeed:   true,
			},
			{
				Name:      "example-daemon",
				NKey:      "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF",
				Publish:   &core.Rules{Allow: []string{"$JS.API.CONSUMER.>", "$JS.ACK.ENVOY_NOTIFICATIONS.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
				HasSeed:   true,
			},
			{Name: "example-pending", HasSeed: true},
			{
				Name:      "example-sessions",
				NKey:      "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5",
				Publish:   &core.Rules{Allow: []string{"notifications.agent.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>", "notifications.envoy.deliver.*"}},
			},
		},
		NoAuthUser: "example-sessions",
	}
}

// requireSameText fails the test unless got is want byte for byte, naming the first line that
// differs (1-based) with both texts' line there, so a failure says where the rendering moved.
func requireSameText(t *testing.T, want, got string) {
	t.Helper()
	if got == want {
		return
	}
	wantLines, gotLines := strings.SplitAfter(want, "\n"), strings.SplitAfter(got, "\n")
	for i := range max(len(wantLines), len(gotLines)) {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			t.Fatalf("the rendered text differs from the golden first at line %d:\n  golden:   %q\n  rendered: %q", i+1, w, g)
		}
	}
}

func TestCalloutUsesShortPingsOnlyWhenConfigured(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, config string) *natsserver.Options {
		t.Helper()
		path := filepath.Join(t.TempDir(), "nats.conf")
		require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
		opts, err := natsserver.ProcessConfigFile(path)
		require.NoError(t, err)
		return opts
	}
	defaults := parse(t, "port: -1\n")
	const sessionKey = "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5"
	for _, tc := range []struct {
		name      string
		auth      core.Authorization
		callout   bool
		noAuthKey string
	}{
		{"without callout", hubShaped(), false, sessionKey},
		{"public callout", withCallout(), true, sessionKey},
		{"private callout", privateOnly(), true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config, err := tc.auth.Render(hubHeader)
			require.NoError(t, err)
			opts := parse(t, config)
			require.Equal(t, tc.callout, opts.AuthCallout != nil)
			require.Equal(t, tc.noAuthKey, opts.NoAuthUser)
			if tc.callout {
				require.Equal(t, 20*time.Second, opts.PingInterval)
				require.Equal(t, 2, opts.MaxPingsOut)
				return
			}
			require.Equal(t, defaults.PingInterval, opts.PingInterval)
			require.Equal(t, defaults.MaxPingsOut, opts.MaxPingsOut)
		})
	}
}
