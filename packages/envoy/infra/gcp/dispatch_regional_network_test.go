package gcp_test

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

type dispatchResourceName struct{ typ, name string }

var (
	dispatchNetworkKept = []dispatchResourceName{
		{networkType, "example-dispatch-network"},
		{globalAddressType, "example-dispatch-services"},
		{connectionType, "example-dispatch-services"},
	}
	dispatchNetworkRegional = []dispatchResourceName{
		{subnetworkType, "example-dispatch"},
		{routerType, "example-dispatch"},
		{routerNatType, "example-dispatch"},
	}
)

func existingClusterRegionalNetworkArgs(value bool) *gcp.DispatchArgs {
	args := existingClusterArgs()
	args.RegionalNetwork = pulumi.BoolRef(value)
	return args
}

// If this test fails because it is brittle, delete it.
func TestDispatchRegionalNetworkFalseRegistersNoRegionalNetwork(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, existingClusterRegionalNetworkArgs(false), true)
	require.NoError(t, err)
	dropped := slices.Concat([]dispatchResourceName{{clusterType, "example-dispatch"}}, dispatchNetworkRegional)
	require.Equal(t, dispatchGoldenWithout(t, dropped...), dispatchRegistrations(m))
}

func TestDispatchRegionalNetworkTrueKeepsRegionalResourcesWithAnExistingCluster(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, existingClusterRegionalNetworkArgs(true), true)
	require.NoError(t, err)
	for _, r := range slices.Concat(dispatchNetworkKept, dispatchNetworkRegional) {
		m.Named(t, r.typ, r.name)
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchRefusesRegionalNetworkFalseWithoutAnExistingCluster(t *testing.T) {
	t.Parallel()
	const refusal = "regionalNetwork false leaves the component's own cluster no subnetwork: set existingCluster, or unset regionalNetwork"
	args := dispatchArgs()
	args.RegionalNetwork = pulumi.BoolRef(false)
	_, err := gcp.ResolveDispatch(args)
	require.EqualError(t, err, refusal)
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "regionalNetwork", refused.Input)

	m, err := runDispatch(t, args, true)
	require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+refusal)
	require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
		"the program's own three providers registered and nothing of the component's")

	args.RegionalNetwork = pulumi.BoolRef(true)
	m, err = runDispatch(t, args, true)
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "dispatch-registrations.golden"), dispatchRegistrations(m))
}
