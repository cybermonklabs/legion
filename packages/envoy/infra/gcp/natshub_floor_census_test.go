package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

const floorCensusUnit = "/etc/systemd/system/envoy-floor-census.service"

func hubFloorCensus() *gcp.HubFloorCensusArgs {
	return &gcp.HubFloorCensusArgs{Image: listenerImage, Hub: "example-hub:4222"}
}

// The census runs on the hub's VM and reads the monitoring port there, so that port stays open to
// Google's health checks alone, in the VPC's firewall and in the VM's own. The one port it opens is
// that of its series, to the tailnet.
func TestTheFloorCensusRunsOnTheHubsVMAndOpensItsMonitoringPortToNobody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args func() *gcp.NatsHubArgs
	}{
		{"with privateProjects", privateNatsHub},
		{"without privateProjects", exampleArgs},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			args.FloorCensus = hubFloorCensus()
			with, _, err := gcp.CloudConfigOf(args)
			require.NoError(t, err)
			require.Equal(t, `[Unit]
Description=Envoy's floor census, which reads NATS's monitoring port here and serves its series to the tailnet
Requires=docker.service
Wants=network-online.target nats.service
After=docker.service network-online.target nats.service
RequiresMountsFor=/mnt/disks/data
AssertPathIsMountPoint=/mnt/disks/data

[Service]
ExecStart=/usr/bin/docker run --rm --name envoy-floor-census --network host --entrypoint /usr/local/bin/envoy-floor-census -e ENVOY_FLOOR_CENSUS_HUB=example-hub:4222 -e ENVOY_FLOOR_CENSUS_SERVERS=http://127.0.0.1:8222 -e ENVOY_FLOOR_CENSUS_METRICS_ADDR=:9090 `+listenerImage+`
ExecStartPre=/bin/sh -c '/sbin/iptables -w -C INPUT -i tailscale0 -p tcp --dport 9090 -j ACCEPT || /sbin/iptables -w -A INPUT -i tailscale0 -p tcp --dport 9090 -j ACCEPT'
Restart=always
RestartSec=10
`, fileOf(t, with, floorCensusUnit))

			for _, file := range with.WriteFiles {
				for line := range strings.Lines(file.Content) {
					if strings.Contains(line, "--dport 8222") {
						require.Contains(t, line, "INPUT -p tcp -s 130.211.0.0/22,35.191.0.0/16 --dport 8222", "%s opens the monitoring port to more than the health checks", file.Path)
					}
				}
			}

			kept := with.WriteFiles[:0]
			for _, file := range with.WriteFiles {
				if file.Path != floorCensusUnit {
					kept = append(kept, file)
				}
			}
			with.WriteFiles = kept
			require.Equal(t, "systemctl start envoy-floor-census.service", with.Runcmd[len(with.Runcmd)-1], "the census starts after NATS")
			with.Runcmd = with.Runcmd[:len(with.Runcmd)-1]
			without, _, err := gcp.CloudConfigOf(row.args())
			require.NoError(t, err)
			require.Equal(t, without, with, "floorCensus adds its unit to the VM and changes nothing else")

			m, err := run(t, args, nil, true)
			require.NoError(t, err)
			plain, err := run(t, row.args(), nil, true)
			require.NoError(t, err)
			require.ElementsMatch(t, plain.Types(), m.Types(), "floorCensus registers no resource of its own")
			firewall := m.One(t, firewallType).Inputs.Mappable()
			require.Equal(t, []any{map[string]any{"protocol": "tcp", "ports": []any{"8222"}}}, firewall["allows"])
			require.Equal(t, []any{"130.211.0.0/22", "35.191.0.0/16"}, firewall["sourceRanges"])
		})
	}
}
