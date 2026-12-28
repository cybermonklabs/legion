//go:build natslive

package natscallout

import (
	"cmp"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testbridge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheHubHoldsTheAdmittedUsersCappedExpiry(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := startHubImage(t, testnats.CalloutConfig(keys, wire.static))
	wire.listen(t, url)

	anchor := time.Now().Truncate(time.Second)
	tokens := map[string]platformToken{"daemon-token": {account: daemonAccount, issued: anchor, expiry: anchor.Add(3660 * time.Second)}}
	startService(t, url, keys, Deps{ServiceToken: serviceTokens(tokens), Now: func() time.Time { return anchor }}, Decide)
	nc, err := connectWithServiceToken(t, url, "daemon-token")
	require.NoError(t, err, "the hub did not admit the daemon")

	user := wire.admitted(t, nc)
	require.Equal(t, anchor.Add(900*time.Second).Unix(), user.Expires, "the hub accepted a user that expires %s after its decision began, not 900 s",
		time.Unix(user.Expires, 0).Sub(anchor))
	require.NoError(t, nc.FlushTimeout(5*time.Second), "the hub did not keep the accepted connection open")
}

func startHubImage(t *testing.T, config string) string {
	t.Helper()
	testbridge.RequireReaperOff(t)
	const configPath = "/etc/nats/nats-server.conf"
	ctx := testwait.Context(t)
	ready := testwait.Remaining(t, testwait.Margin())
	image := cmp.Or(os.Getenv("LEGION_TEST_NATS_IMAGE_2_15_4"), testnats.HubImage)
	hub, err := tcnats.Run(ctx, image,
		testcontainers.WithCmd("-c", configPath, "-js"),
		testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(config), ContainerFilePath: configPath, FileMode: 0o644}),
		testcontainers.WithHostConfigModifier(func(host *container.HostConfig) {
			host.NanoCPUs = 1_000_000_000
			host.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	)
	testcontainers.CleanupContainer(t, hub)
	require.NoError(t, err, "start NATS on %s", image)
	address, err := testbridge.Address(ctx, hub, testbridge.DefaultBridge)
	require.NoError(t, err)
	return "nats://" + net.JoinHostPort(address, "4222")
}
