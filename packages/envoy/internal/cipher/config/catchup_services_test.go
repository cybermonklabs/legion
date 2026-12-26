package config

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscred"
)

// BROKER_NATS_SERVICES takes an entry of each of catch-up's two kinds, each with its own CONNECT
// user and the answering one with the identity its grant names, and none of catch-up's census,
// which the layout places and no auth service admits.
func TestBrokerNATSServicesAcceptsBothCatchupKindsAndNoCensus(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-catchup"
	services, err := ParseNATSServices("catchup-store/-/*="+account+" catchup-answer/catchup-a/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 2)
	for i, want := range []struct {
		kind            NATSServiceKind
		machineID, user string
	}{
		{NATSCatchupStore, "", natscred.CatchupStoreUser},
		{NATSCatchupAnswer, "catchup-a", natscred.CatchupAnswerUser},
	} {
		require.Equal(t, want.kind, services[i].Kind)
		require.Equal(t, want.machineID, services[i].MachineID)
		require.True(t, services[i].AllProjects)
		require.Equal(t, account, services[i].Account.Address)
		require.Equal(t, want.user, services[i].User())
	}
	for _, raw := range []string{"catchup-census/-/*=" + account, "catchup-census/catchup-a/*=" + account} {
		_, err := ParseNATSServices(raw, noIssuers)
		require.ErrorContains(t, err, strconv.Quote(raw), "ParseNATSServices(%q)", raw)
		require.ErrorContains(t, err, "the kind one of", "ParseNATSServices(%q)", raw)
	}
}
