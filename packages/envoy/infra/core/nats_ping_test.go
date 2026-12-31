package core_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
)

const calloutPingLines = "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s\n" +
	"ping_interval: \"20s\"\n" +
	"ping_max: 2\n"

func pingSettings(t *testing.T, config string) *natsserver.Options {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	opts, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	return opts
}

func deadClientIsHeldAtMost(opts *natsserver.Options) (longest time.Duration) {
	const latestFirstPing = 2 * time.Second * 6 / 5
	first := min(latestFirstPing, opts.PingInterval)
	for _, died := range []time.Duration{0, first + 1, first + opts.PingInterval + 1} {
		answeredBefore, unanswered := died > first, 0
		for tick := first; ; tick += opts.PingInterval {
			if tick < died || answeredBefore && tick-died < opts.PingInterval {
				continue
			}
			if unanswered == opts.MaxPingsOut {
				longest = max(longest, tick-died)
				break
			}
			unanswered++
		}
	}
	return longest
}

func TestTheHubDropsADeadReplicaOfTheReadServiceBeforeItsNextOneJoinsTheQueue(t *testing.T) {
	t.Parallel()
	config, err := withCallout().Render(hubHeader)
	require.NoError(t, err)
	opts := pingSettings(t, config)
	require.Less(t, deadClientIsHeldAtMost(opts), catchup.ApartFor,
		"with ping_interval %s and ping_max %d the hub gives a dead connection its share of the heartbeats for too long", opts.PingInterval, opts.MaxPingsOut)
}
