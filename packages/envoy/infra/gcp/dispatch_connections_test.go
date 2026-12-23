package gcp

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

func TestTheMigrateJobsConnectionsCountInTheBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		step bool
		want int
	}{
		{"off", false, 0},
		{"on", true, testlimits.ConnectionsPerProcess},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, err := newDispatchSettings(&DispatchArgs{
				Hostname:           "example-dispatch",
				Region:             "us-central1",
				EnvoyImage:         "example.invalid/envoy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				CloudSqlProxyImage: "example.invalid/cloud-sql-proxy@sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
				NatsInCluster:      new(true),
				NatsUrl:            pulumi.String("nats://envoy-hub.envoy.svc.cluster.local:4222"),
				NatsSeedSecret:     pulumi.String("projects/example-project/secrets/example-nats-seed"),
				AllowedNamespaces:  []string{"envoy"},
				MigrateStep:        row.step,
			})
			require.NoError(t, err)
			require.Equal(t, row.want, s.migrateJobConnections)
		})
	}
}
