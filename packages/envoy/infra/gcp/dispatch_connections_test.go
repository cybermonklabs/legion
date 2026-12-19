package gcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

// The component sizes the app pod's connections by envoy-dispatch's own count: a pool of the
// server's that grows without dispatchConnectionsPerPod following it fails here.
func TestDispatchConnectionsPerPodIsTheServers(t *testing.T) {
	t.Parallel()
	require.Equal(t, testlimits.ConnectionsPerProcess, dispatchConnectionsPerPod,
		"dispatchConnectionsPerPod must be envoy-dispatch's testlimits.ConnectionsPerProcess")
}
