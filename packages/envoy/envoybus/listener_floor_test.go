//go:build unix

package envoybus_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func serviceTokenEnvironment(t *testing.T, token string) func(string) (string, bool) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "service-token")
	require.NoError(t, os.WriteFile(path, []byte(token), 0o600))
	return func(name string) (string, bool) {
		if name == natscred.ServiceTokenFileEnvVar {
			return path, true
		}
		return "", false
	}
}

func TestProbeListenerFloorMakesOneBelowFloorConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hubPassword string
		admitted          bool
	}{
		{"the hub admits it", "example-service-token", true},
		{"the hub refuses it", "another-token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.StartConfig(t,
				`authorization { user: "service", password: "`+tc.hubPassword+`" }`, nil, false)

			admitted, err := envoybus.ProbeListenerFloor("example-floor-probe", []string{url}, serviceTokenEnvironment(t, "example-service-token"))
			require.Equal(t, tc.admitted, admitted)
			require.Equal(t, tc.admitted, err == nil, "the probe's error: %v", err)

			probes := testwait.Until(t, "the probe's connection to close", func() ([]*natsserver.ConnInfo, bool) {
				marked := slices.DeleteFunc(server.Connections(t), func(connection *natsserver.ConnInfo) bool {
					return !slices.Contains(strings.Fields(connection.Name), "listener-protocol@0")
				})
				return marked, len(marked) != 0 && !slices.ContainsFunc(marked, func(connection *natsserver.ConnInfo) bool {
					return connection.Stop == nil
				})
			})
			require.Len(t, probes, 1, "one probe is one connection")
		})
	}
}

func TestProbeListenerFloorReportsAHubItCannotReach(t *testing.T) {
	t.Parallel()
	admitted, err := envoybus.ProbeListenerFloor("example-floor-probe", []string{"nats://" + testport.Refused(t)}, serviceTokenEnvironment(t, "example-service-token"))
	require.False(t, admitted)
	require.Error(t, err)
}
