package writerhold

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
)

// prove names each --restored target that is no claim of the hub in one order, the targets'
// sorted, so its refusal, and the stop entry that records it, read the same on every run. The
// control is the loop over the --restored map as it stood, whose order Go varies from run to run.
func TestHoldProveNamesItsUnknownTargetsInOrder(t *testing.T) {
	read := map[string]string{holdtest.Claim(0): "7000000000000000000"}
	restored := map[string]string{holdtest.Claim(0): holdtest.Name(0)}
	var want []string
	for c := 'a'; c <= 'z'; c++ {
		target := fmt.Sprintf("claim-%c", c)
		restored[target] = "pvc-" + target
		want = append(want, "--restored names "+target+", which is no claim of the hub")
	}
	for range 10 {
		require.Equal(t, want, unclaimedRestored(restored, read))
	}
}

// TestHoldProveStopsOnAConfigurationReloadAfterProof shows that a configuration reload of one
// server after its proof (keeping the same server_id, for example adding a new static user) stops
// `hold prove` at the report step and writes a stop entry rather than done. Control: a subsequent
// `hold prove` without a reload after proof completes and writes done.
func TestHoldProveStopsOnAConfigurationReloadAfterProof(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	id := h.hubRestoreHold()
	h.disks.Remake(0)

	_, extraKey := testnats.User(t)
	origConfig := h.s.Cluster.Servers[0].Config(t)
	extraUser := fmt.Sprintf("    { nkey: %q, permissions: { publish: [ \"example.>\" ], subscribe: [ \"_INBOX.>\" ] } }\n", extraKey)
	reloadedConfig := strings.Replace(origConfig, "  users = [\n", "  users = [\n"+extraUser, 1)
	require.NotEqual(t, origConfig, reloadedConfig)

	var once sync.Once
	var reloadErr error
	h.s.Kube.WhileDown(func(i int) {
		if i == 1 {
			once.Do(func() {
				reloadErr = h.s.Cluster.Servers[0].Reload(t, reloadedConfig)
			})
		}
	})

	code, _, stderr := h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
	require.NoError(t, reloadErr, "setup: reload server 0 after its proof")
	require.Equal(t, 1, code, "hold prove must stop when a server reloads after its proof: %s", stderr)
	require.Contains(t, stderr, "report: pod "+holdtest.Pod(0)+"'s server ")
	require.Contains(t, stderr, "reloaded its configuration")
	require.Equal(t, holdrecord.StateStop, latestState(h.journal(id), holdrecord.CommandProve))

	h.s.Kube.WhileDown(nil)
	code, _, stderr = h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
	require.Zero(t, code, "control: hold prove without a reload after proof: %s", stderr)
	require.Equal(t, holdrecord.StateDone, latestState(h.journal(id), holdrecord.CommandProve))
}
