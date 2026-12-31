package accountgate_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/natsproof"
)

// A listener of the hub's own that makes the streams that it misses starts with accounts on a hub that
// had them before, with the proof that each server runs them, and on one whose servers all started on its
// file. A server that still runs the file without accounts would give it no stream of $G, so it would make an
// empty one. What the cluster does not say is a failure and no proof.
func TestAccountGateKindsRefusesAListenerThatWouldMakeTheStreamsOfNewAccounts(t *testing.T) {
	t.Parallel()
	hub := accountgatetest.Start(t)
	may := func() error {
		return accountgate.ListenerMayMakeStreams(testwait.Context(t), hub.Kubeconfig, accountgatetest.Namespace, accountgatetest.StatefulSet, clock.Real())
	}
	accounts, flat := hub.File(accountgatetest.Accounts), hub.WithoutAccounts(natslevel.MetadataKey, "1")
	refused := func(why string) {
		t.Helper()
		err := may()
		require.ErrorContains(t, err, "streamsOperatorMade", why)
		require.ErrorContains(t, err, bus.Stream, why)
	}
	hub.Write(accounts)
	refused("no key stands")
	hub.SetProof(natsproof.LayoutKey, hub.Digest(accounts))
	require.NoError(t, may())
	hub.SetProof(natsproof.LayoutKey, "example")
	refused("the key stands for another file")
	hub.SetProof(natsproof.LayoutKey, hub.Digest(accounts))

	hub.Refuse(http.MethodGet, "statefulsets", accountgatetest.Namespace, accountgatetest.StatefulSet, http.StatusForbidden)
	err := may()
	require.ErrorContains(t, err, accountgatetest.StatefulSet)
	require.NotContains(t, err.Error(), "streamsOperatorMade")
	hub.Refuse(http.MethodGet, "statefulsets", accountgatetest.Namespace, accountgatetest.StatefulSet, 0)

	hub.Write(flat)
	refused("the hub has no accounts yet")
	hub.SetProof(natsproof.LayoutKey, accountgate.NoAccounts)
	refused("a key that stands for no accounts is no proof of any")
	for _, text := range []string{accounts, flat} {
		hub.Delete("statefulsets", accountgatetest.Namespace, accountgatetest.StatefulSet)
		require.NoError(t, may(), "a new hub")
		hub.Write(text)
	}
	refused("each server started on a file without accounts")
	hub.Delete("statefulsets", accountgatetest.Namespace, accountgatetest.StatefulSet)
	hub.Delete("configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap)
	hub.Write(accounts)
	require.NoError(t, may(), "a new hub whose first deploy was cut off before the comparison")
	hub.Write(accounts)
	refused("nothing was ever proved")
}
