//go:build unix

package topology_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyJudgesTheLogsDenialsBesideItsReaders(t *testing.T) {
	h := startNamedHub(t, "envoy-test")
	alone := []string{"--stores", topology.MeasureStream}
	require.Equal(t, 0, h.run(t, "apply", alone...).code)
	testnats.AwaitStreamCopies(t, h.admin, topology.MeasureStream, 3)
	log := nats.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.agent.>"}, Storage: nats.FileStorage, Replicas: 3, MaxBytes: 1 << 20}
	_, err := h.admin.AddStream(&log)
	require.NoError(t, err)
	testnats.AwaitStreamCopies(t, h.admin, log.Name, 3)
	_, _, err = reconcile.ApplyReaders(testwait.Context(t), h.adminConn, topology.FanoutLogReaders())
	require.NoError(t, err)
	for _, reader := range topology.FanoutLogReaders() {
		testnats.AwaitConsumerCopies(t, h.admin, reader.Stream, reader.Consumer.Config.Durable, 3)
	}
	watch := h.watchWrites(t)
	withReaders := append(alone, "--set", "today")

	require.Equal(t, setRun{code: 1, stdout: []string{
		"stream ENVOY_NOTIFICATIONS: deny_delete is false, declared true",
		"stream ENVOY_NOTIFICATIONS: deny_purge is false, declared true",
	}}, h.run(t, "check", withReaders...))
	require.Equal(t, setRun{}, h.run(t, "check", alone...))
	require.Equal(t, setRun{}, h.run(t, "apply", alone...))
	require.Empty(t, watch.take(t))

	log.DenyDelete = true
	testnats.UpdateStream(t, h.admin, log)
	require.Equal(t, setRun{code: 1, stdout: []string{"stream ENVOY_NOTIFICATIONS: deny_purge is false, declared true"}}, h.run(t, "check", withReaders...))
	log.DenyPurge = true
	testnats.UpdateStream(t, h.admin, log)
	watch.take(t)
	require.Equal(t, setRun{}, h.run(t, "check", withReaders...))
	require.Equal(t, setRun{stdout: []string{logHolds}}, h.run(t, "apply", withReaders...))
	require.Empty(t, watch.take(t))
}
