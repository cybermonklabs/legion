package gcp_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	// exampleExistingNetwork is the name of a VPC network another program makes, and
	// exampleExistingNetworkPath its relative path, which a self link ends with and getCluster
	// reports a cluster's network as.
	exampleExistingNetwork     = "example-shared-network"
	exampleExistingNetworkPath = "projects/example-project/global/networks/" + exampleExistingNetwork
)

// existingNetworkArgs is dispatchArgs on a cluster and a Cloud SQL instance another program makes,
// on network, existingNetwork's value.
func existingNetworkArgs(network string) *gcp.DispatchArgs {
	args := existingClusterArgs()
	args.ExistingDatabaseInstance = pulumi.String(replicaConnectionName)
	args.ExistingNetwork = pulumi.StringRef(network)
	return args
}

// existingNetworkMocks is newMocks with getCluster answering the example existing cluster on
// network, a relative path as getCluster reports it.
func existingNetworkMocks(network string) *pulumitest.Mocks {
	return existingClusterMocks(func(c resource.PropertyMap) error {
		c["network"] = resource.NewProperty(network)
		return nil
	})
}

// With existingNetwork, beside the cluster and the Cloud SQL instance another program makes, the
// component registers no network of its own: no Network, Subnetwork, Router, RouterNat,
// GlobalAddress or Connection, since a Connection of the component's on that network would replace
// the peering ranges the network's own Connection holds. It registers exactly what the default
// inputs register less those six and its own Cluster, DatabaseInstance, Database and User. The
// lookup takes the cluster on that network, which the input names by its name or by its self link,
// with or without the API's prefix, and the kubeconfig is the one rendered from the lookup.
func TestDispatchExistingNetworkRegistersNoNetworkOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value, resolved string }{
		{"the network's name", exampleExistingNetwork, exampleExistingNetwork},
		{"the network's relative path", exampleExistingNetworkPath, exampleExistingNetworkPath},
		{"the network's self link", "https://www.googleapis.com/compute/v1/" + exampleExistingNetworkPath, exampleExistingNetworkPath},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := existingNetworkArgs(row.value)
			settings, err := gcp.ResolveDispatch(args)
			require.NoError(t, err)
			require.Equal(t, row.resolved, settings.ExistingNetwork)

			m := existingNetworkMocks(exampleExistingNetworkPath)
			require.NoError(t, runDispatchOnMocks(t, m, "example-dispatch", args, newGCPProvider, newRandomProvider, newTailscaleProvider))
			require.Equal(t, dispatchGoldenWithout(t, []dispatchResourceName{
				{networkType, "example-dispatch-network"},
				{subnetworkType, "example-dispatch"},
				{routerType, "example-dispatch"},
				{routerNatType, "example-dispatch"},
				{globalAddressType, "example-dispatch-services"},
				{connectionType, "example-dispatch-services"},
				{clusterType, "example-dispatch"},
				{sqlInstanceType, "example-dispatch"},
				{sqlDatabaseType, "example-dispatch"},
				{sqlUserType, "example-dispatch"},
			}...), dispatchRegistrations(m))
			kubeconfig := unwrappedProperty(m.Named(t, kubernetesProviderType, "example-dispatch-kubernetes").Inputs["kubeconfig"])
			require.True(t, kubeconfig.IsString(), "the kubeconfig is a known string, not %s", kubeconfig.TypeString())
			require.Equal(t, existingClusterKubeconfig(), kubeconfig.StringValue())
			require.Equal(t, replicaConnectionName, proxyConnectionName(t, m))
		})
	}
}

// The lookup refuses a cluster that runs on another network than the one existingNetwork names,
// before the component registers anything: the Cloud SQL proxy reaches the instance's private
// address on that network. A name is compared with the last element of the cluster's network, and
// a self link with its whole relative path, so a network of that name in another project is refused
// too.
func TestDispatchRefusesAnExistingClusterOffTheExistingNetwork(t *testing.T) {
	t.Parallel()
	const refused = "envoy-infra:gcp:Dispatch example-dispatch: existingCluster: cluster example-existing in us-central1 runs on network "
	const reason = ": the Cloud SQL proxy reaches the instance's private address on that network"
	for _, row := range []struct{ name, value, clusterNetwork, want string }{
		{"a name, and a cluster on another network", exampleExistingNetwork, "projects/example-project/global/networks/example-other-network",
			refused + "example-other-network, not on the network existingNetwork names, " + exampleExistingNetwork + reason},
		{"a self link, and a cluster on a network of that name in another project", exampleExistingNetworkPath, "projects/example-other-project/global/networks/" + exampleExistingNetwork,
			refused + "projects/example-other-project/global/networks/" + exampleExistingNetwork + ", not on the network existingNetwork names, " + exampleExistingNetworkPath + reason},
		{"a name, and a cluster on the component's own network", exampleExistingNetwork, "projects/example-project/global/networks/example-dispatch-network",
			refused + "example-dispatch-network, not on the network existingNetwork names, " + exampleExistingNetwork + reason},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := existingNetworkMocks(row.clusterNetwork)
			err := runDispatchOnMocks(t, m, "example-dispatch", existingNetworkArgs(row.value), newGCPProvider, newRandomProvider, newTailscaleProvider)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, "existingCluster")
			require.ElementsMatch(t, []string{gcpProviderType, randomProviderType, tailscaleProviderType}, m.Types(),
				"the program's own three providers registered and nothing of the component's")
		})
	}
}

// existingNetwork is taken only where the component makes neither a cluster nor a Cloud SQL
// instance, since both of its own run on the network it makes, and regionalNetwork, which shapes
// that network, is refused beside it set at all. A value that is no VPC network's name or self
// link is refused too, quoting it. Each refusal is the resolver's, a core.InputError naming the
// input, before anything registers.
func TestDispatchResolverRefusesAnExistingNetworkItCannotUse(t *testing.T) {
	t.Parallel()
	const shape = " must be a VPC network's name, or its self link, projects/<project>/global/networks/<name>, " +
		"which https://www.googleapis.com/compute/v1/ may start: a name is a lowercase letter, then lowercase letters, digits and hyphens, " +
		"ending in a letter or digit, at most 63 characters"
	for _, row := range []struct {
		name, input, want string
		args              func() *gcp.DispatchArgs
	}{
		{"without existingCluster", "existingNetwork",
			"existingNetwork is the network the cluster existingCluster names runs on, and the component's own cluster runs on the network the component makes: set existingCluster, or unset existingNetwork",
			func() *gcp.DispatchArgs {
				args := existingNetworkArgs(exampleExistingNetwork)
				args.ExistingCluster = nil
				return args
			}},
		{"without existingDatabaseInstance", "existingNetwork",
			"existingNetwork leaves the component's own Cloud SQL instance no private services Connection of the component's to take its private address through: set existingDatabaseInstance, or unset existingNetwork",
			func() *gcp.DispatchArgs {
				args := existingNetworkArgs(exampleExistingNetwork)
				args.ExistingDatabaseInstance = nil
				return args
			}},
		{"regionalNetwork true", "regionalNetwork",
			"regionalNetwork shapes the network the component makes, which existingNetwork replaces with a network the component does not make: unset regionalNetwork, or unset existingNetwork",
			func() *gcp.DispatchArgs {
				args := existingNetworkArgs(exampleExistingNetwork)
				args.RegionalNetwork = pulumi.BoolRef(true)
				return args
			}},
		{"regionalNetwork false", "regionalNetwork",
			"regionalNetwork shapes the network the component makes, which existingNetwork replaces with a network the component does not make: unset regionalNetwork, or unset existingNetwork",
			func() *gcp.DispatchArgs {
				args := existingNetworkArgs(exampleExistingNetwork)
				args.RegionalNetwork = pulumi.BoolRef(false)
				return args
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := gcp.ResolveDispatch(row.args())
			require.EqualError(t, err, row.want)
			requireInputError(t, err, row.input)
		})
	}
	for _, value := range []string{
		"",
		"Example-network",
		"1example",
		"example-network-",
		"example_network",
		"a" + strings.Repeat("b", 63),
		"projects/example-project/global/networks/",
		"projects/Example-Project/global/networks/" + exampleExistingNetwork,
		"projects/example-project/regions/us-central1/subnetworks/" + exampleExistingNetwork,
		"https://example.com/compute/v1/" + exampleExistingNetworkPath,
		"http://www.googleapis.com/compute/v1/" + exampleExistingNetworkPath,
		"/" + exampleExistingNetworkPath,
		// The API's prefix stands before a whole path alone: before a bare name, or before a path
		// cut short, it makes no self link.
		"https://www.googleapis.com/compute/v1/" + exampleExistingNetwork,
		"https://www.googleapis.com/compute/v1/networks/" + exampleExistingNetwork,
	} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			_, err := gcp.ResolveDispatch(existingNetworkArgs(value))
			require.EqualError(t, err, "existingNetwork "+strconv.Quote(value)+shape)
			requireInputError(t, err, "existingNetwork")
		})
	}
	for _, value := range []string{"a", "default", "a" + strings.Repeat("b", 62), "projects/example.com:example-project/global/networks/default"} {
		settings, err := gcp.ResolveDispatch(existingNetworkArgs(value))
		require.NoError(t, err, value)
		require.Equal(t, value, settings.ExistingNetwork)
	}
	settings, err := gcp.ResolveDispatch(dispatchArgs())
	require.NoError(t, err)
	require.Empty(t, settings.ExistingNetwork)
}
