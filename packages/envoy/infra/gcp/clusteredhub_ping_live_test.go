//go:build natslive

package gcp_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"
)

//nolint:paralleltest // NATS reads SERVER_NAME from the test process's environment.
func TestClusteredNatsHubRoutesKeepTheirPingBesideACallout(t *testing.T) {
	keys := newLiveHubKeys(t)
	args := withoutTailnet(liveHubArgs(keys))
	args.Users = append(args.Users, authServiceUser())
	args.AuthCallout = authCallout()
	r := renderClusteredHubArgs(t, keys, args)

	// Read the chart's mounted ConfigMap as the broker does, including auth.conf.
	dir := t.TempDir()
	config := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(config, []byte(r.natsConf), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, clusteredHubAuthConfKey), []byte(r.authConf), 0o600))
	t.Setenv("SERVER_NAME", r.release+"-0")
	opts, err := natsserver.ProcessConfigFile(config)
	require.NoError(t, err)
	require.NotNil(t, opts.AuthCallout, "the broker enables the auth callout")

	require.Equal(t, 20*time.Second, opts.PingInterval, "client ping interval")
	require.Equal(t, 2, opts.MaxPingsOut, "unanswered client pings")
	// A route without its own policy would inherit the faster client interval.
	require.Equal(t, 30*time.Second, opts.Cluster.PingInterval, "route ping interval")
	require.Equal(t, 2, opts.Cluster.MaxPingsOut, "unanswered route pings")
}
