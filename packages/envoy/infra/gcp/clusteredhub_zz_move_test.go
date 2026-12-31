//go:build hubkind

package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/natschart"
)

// TestZZTesterMove takes a running hub with accounts from the input kubeconfig to gkeCluster of the same cluster and back.
func TestZZTesterMove(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	gke := scratchCluster
	require.NotNil(t, gke)
	scratchCluster = nil
	h := newKindHub(t, kindNamespace)
	step := zzSteps(t, h)
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	fileB := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.b") }
	var before [3]kindServer
	var old map[string]string

	step("1 a hub that took its accounts under the input kubeconfig", func(t *testing.T) {
		h.deploy(t, "flat", 0, flatHub())
		h.servers(t, "flat", "flat", "flat")
		h.deploy(t, "a", 0, fileA())
		before, old = h.servers(t, "a", "a", "a"), h.shared(t)
	})
	step("2 the same file under gkeCluster restarts and reloads nothing", func(t *testing.T) {
		scratchCluster = gke
		h.deploy(t, "a", 0, fileA())
		require.Equal(t, before, h.settled(t, "a", "a", "a"))
		require.Equal(t, old, h.shared(t))
	})
	step("3 another file under gkeCluster comes by a restart", func(t *testing.T) {
		h.deploy(t, "b", 0, fileB())
		after := h.servers(t, "b", "b", "b")
		for i := range after {
			require.NotEqual(t, before[i].Pod, after[i].Pod)
		}
		require.Equal(t, old, h.shared(t))
	})
	step("4 back to the input kubeconfig and to the first file", func(t *testing.T) {
		scratchCluster = nil
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		require.Equal(t, old, h.shared(t))
	})
}
