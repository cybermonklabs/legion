//go:build natslive

package core_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// nats-server reserves each stream's byte limit, which can exceed one test server's store.
const liveTopologyCapacity = 64 << 20

// Production keeps table creation outside every serving grant.
func liveTopologyUser(t *testing.T) (string, core.User) {
	t.Helper()
	seed, key := testnats.User(t)
	grant := natsgrant.Topology()
	return seed, core.User{
		Name: "example-topology", NKey: key, HasSeed: true,
		Publish:   &core.Rules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: &core.Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// The serving programs compare the declared behavior, so a single-server copy changes capacity
// fields only.
func applyLiveTopology(t *testing.T, uri, seed string) {
	t.Helper()
	conn, _ := connect(t, uri, seed, natsgo.CustomInboxPrefix(natsgrant.TopologyInbox))
	defer conn.Close()
	rows := topology.Declared()
	for i := range rows {
		row := &rows[i]
		if row.Stream != nil {
			row.Stream.Replicas = 1
			row.Stream.MaxBytes = min(row.Stream.MaxBytes, liveTopologyCapacity)
		}
		if row.Bucket != nil {
			row.Bucket.Replicas = 1
			row.Bucket.MaxBytes = min(row.Bucket.MaxBytes, liveTopologyCapacity)
		}
		for j := range row.Consumers {
			row.Consumers[j].Config.Replicas = 1
		}
	}
	_, err := reconcile.Apply(t.Context(), conn, rows, reconcile.FixedNames)
	require.NoError(t, err, "apply the declared topology as the topology service")
}
