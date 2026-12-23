package gcp

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/compute"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/container"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/organizations"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/secretmanager"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/servicenetworking"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/sql"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	random "github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/sjawhar/envoy/infra/core"
)

// dispatchNetwork is what the network half gives the rest of the component: the VPC and its
// regional subnetwork, the private services peering, and the project. The network half registers
// apart from the cluster half, so the network, its peering and the project lookup hang on no
// cluster: the cluster half takes the network, never the other way round.
type dispatchNetwork struct {
	// network is the VPC the cluster's nodes are on, the component's own cluster's or the one
	// existingCluster names (newDispatchExistingCluster refuses a cluster on another network), and
	// the component's own Cloud SQL instance takes its private IP on; subnetwork is the range in
	// region the component's own cluster takes its nodes' and pods' addresses from.
	// With regionalNetwork false the network half registers no subnetwork and subnetwork is nil:
	// the resolvers allow that only beside existingCluster, where the component makes no cluster.
	// With existingNetwork the network half registers nothing and both are nil: the network is the
	// other program's, the resolvers allow it only beside existingCluster and
	// existingDatabaseInstance, and the lookup compares the cluster's network with it.
	network    *compute.Network
	subnetwork *compute.Subnetwork
	// connection is the private services peering the component's own Cloud SQL instance takes its
	// private IP through. It registers beside existingDatabaseInstance too, unchanged, so naming an
	// instance the component does not make removes no peering. clusterOnly builds no database, so
	// it registers no peering and connection is nil, and so is it with
	// callerOwnsNetworkAdmissionAndSeedIam, where the consumer's other program owns the peering,
	// and with existingNetwork, where a peering of the component's would replace the peering
	// ranges that network's own holds.
	connection *servicenetworking.Connection
	// project is the project whose number and id name the principal and the issuer, and whose id
	// names the Workload Identity pool of the component's own cluster.
	project organizations.LookupProjectResultOutput
}

// dispatchCluster is what the cluster half gives the rest of the component: the cluster's name,
// service-account token issuer, kubeconfig and Workload Identity pool, each as an output, the
// resources a child that reaches the cluster waits for, and what the component's Kubernetes
// provider identifies the cluster by. The cluster is the component's own (newDispatchCluster) or
// the one existingCluster names (newDispatchExistingCluster). Both modes build the cluster half,
// clusterOnly always on the component's own cluster, so every field here is set in either mode,
// but waitFor, which holds nothing for a cluster existingCluster names, and clusterIdentifier,
// which is nil for the component's own.
type dispatchCluster struct {
	// name is the cluster's name, which the component exports as clusterName.
	name pulumi.StringOutput
	// issuer is the cluster's service-account token issuer, and kubeconfig the cluster's
	// exec-plugin kubeconfig, which the component exports and its Kubernetes provider takes.
	issuer     pulumi.StringOutput
	kubeconfig pulumi.StringOutput
	// pool is the Workload Identity pool as the cluster reports it, which names the pods'
	// principal. It is a *string the provider can leave nil, which the principal's apply refuses
	// (outputString).
	pool pulumi.StringPtrOutput
	// waitFor is the resources every Kubernetes child and every grant to the pool depends on: the
	// component's own Cluster, so none of them is made before the cluster exists, and none for a
	// cluster existingCluster names, which exists before the component runs.
	waitFor []pulumi.Resource
	// clusterIdentifier is the Kubernetes provider's clusterIdentifier: the issuer for a cluster
	// existingCluster names, and nil for the component's own cluster, whose provider keeps the
	// inputs it always had. pulumi-kubernetes replaces a provider that carries one only when the
	// identifier changes, not when the cluster's endpoint or CA rotates or the kubeconfig is
	// unknown in a preview, so a looked-up cluster's provider, and every Kubernetes child on it,
	// stays as long as the cluster does.
	clusterIdentifier pulumi.StringPtrInput
}

// dispatchDatabase is what the database half gives the rest of the component: the Cloud SQL
// instance the proxy connects to, the component's own or the one existingDatabaseInstance names,
// the generated secrets, and the pods' principals with the grants they hold: the app's
// (principal) and the listener's, each the Workload Identity principal of its own Kubernetes
// ServiceAccount. clusterOnly registers none of them, so that mode builds no dispatchDatabase at
// all.
type dispatchDatabase struct {
	// connectionName is the Cloud SQL instance's connection name, <project>:<region>:<instance>,
	// which the app pod's cloud-sql-proxy sidecar connects to and the component exports as
	// databaseInstance: the component's own instance's, or the one existingDatabaseInstance gives,
	// once it resolves and is checked (dispatchDatabaseConnectionName).
	connectionName pulumi.StringOutput
	// waitFor is the resources the Tailscale Service and the front door's Deployment depend on, so
	// that the name readers reach Dispatch at comes back only once the instance's in-place restart
	// is over: the component's own DatabaseInstance, and none for an instance
	// existingDatabaseInstance names, which the component neither makes nor changes.
	waitFor []pulumi.Resource
	// migrateWaitFor holds the database and login the migration Job needs on the first apply.
	migrateWaitFor []pulumi.Resource
	password       *random.RandomPassword
	// signing is the signing-key set, one generated key per generation of
	// signingKeyGenerations and in that order: the first signs every new cookie, every one
	// verifies.
	signing []*random.RandomPassword
	// agentToken is the shared agent token, DISPATCH_AGENT_TOKEN, and "" with sharedAgentToken
	// false.
	agentToken    pulumi.StringOutput
	listenerToken *random.RandomPassword
	principal     pulumi.StringOutput
	// poolRoot is the path every principal of the cluster's Workload Identity pool starts with,
	// principal://iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<pool>:
	// principal adds /subject/ns/<namespace>/sa/<hostname>, a ServiceAccount by its name, and
	// newDispatchSeedGrantByUID adds /kubernetes.serviceaccount.uid/<uid>, one by its uid.
	poolRoot pulumi.StringOutput
	// seedAccessor is the NATS seed's grant by name to the app's account, and listenerSeedAccessor
	// its grant to the listener's own account, ServiceAccount <hostname>-listener, the one grant
	// that account holds. Both are nil where dispatchSettings.natsSeedGrantsByName is false: with
	// natsAudience, where no pod mounts the seed (newDispatchNATSCredential), and with
	// callerOwnsNetworkAdmissionAndSeedIam, where the consumer's other program grants it.
	seedAccessor         *secretmanager.SecretIamMember
	listenerSeedAccessor *secretmanager.SecretIamMember
	// azureKeyAccessor is set only with azureEmbedKeySecret, and chatTokenAccessor only with
	// chatTokenSecret: each is the per-secret grant that one feature's mounted secret needs.
	// legionStateTokenAccessors are the grants of legionStateTokens' secrets, one each, in its order.
	azureKeyAccessor          *secretmanager.SecretIamMember
	chatTokenAccessor         *secretmanager.SecretIamMember
	legionStateTokenAccessors []*secretmanager.SecretIamMember
}

func providerFor(ctx context.Context, pkg string, opts ...pulumi.ResourceOption) (pulumi.ProviderResource, error) {
	resources, err := pulumi.NewResourceOptions(opts...)
	if err != nil {
		return nil, err
	}
	for _, provider := range resources.Providers {
		out, err := internals.UnsafeAwaitOutput(ctx, provider.URN())
		if err != nil {
			return nil, err
		}
		if urn, ok := out.Value.(pulumi.URN); ok && resource.URN(urn).Type().Name() == tokens.TypeName(pkg) {
			return provider, nil
		}
	}
	return nil, fmt.Errorf("missing %s provider", pkg)
}

// newDispatchNetwork is the network half: it registers the network the component runs on, apart
// from any cluster. That is the VPC, Network <hostname>-network; in region, unless regionalNetwork
// is false, its subnetwork and the router and Cloud NAT that private nodes reach the internet
// through, Subnetwork, Router and RouterNat <hostname>; and, outside clusterOnly, which builds no
// database, the private services range and its peering, GlobalAddress and Connection
// <hostname>-services, through which the component's own Cloud SQL instance takes its private IP.
// callerOwnsNetworkAdmissionAndSeedIam leaves out the Router, the RouterNat and the Connection,
// which the consumer's other program owns, and registers the rest of this half as it does without
// it. existingNetwork leaves out every one of them, the network being the other program's, so this
// half then registers nothing and only looks the project up.
// Each registers identically whether the component makes its cluster and its instance or runs on
// the ones existingCluster and existingDatabaseInstance name, and the Network, the GlobalAddress
// and the Connection whatever regionalNetwork says too, so turning it false deletes the regional
// three alone. It also looks the project up through gcpProvider, the consumer's gcp provider that
// NewDispatch found. The cluster half takes the network and the subnetwork from it, and the
// database half the network, the connection and the project.
func newDispatchNetwork(ctx *pulumi.Context, comp *Dispatch, s dispatchSettings, gcpProvider pulumi.ProviderResource) (*dispatchNetwork, error) {
	child := pulumi.Parent(comp)
	project := organizations.LookupProjectOutput(ctx, organizations.LookupProjectOutputArgs{}, pulumi.Provider(gcpProvider))
	if s.existingNetwork != "" {
		return &dispatchNetwork{project: project}, nil
	}
	network, err := compute.NewNetwork(ctx, s.hostname+"-network", &compute.NetworkArgs{AutoCreateSubnetworks: pulumi.Bool(false)}, child)
	if err != nil {
		return nil, err
	}
	vpc := &dispatchNetwork{network: network, project: project}
	// The regional part of the network, which only a cluster in region uses: the subnetwork the
	// component's own cluster takes its addresses from, and the router and Cloud NAT its private
	// nodes reach the internet through. regionalNetwork false, which the resolvers take only beside
	// existingCluster, registers none of the three, so a consumer whose cluster runs elsewhere can
	// empty the region once nothing uses the subnetwork. callerOwnsNetworkAdmissionAndSeedIam
	// registers the subnetwork alone, the router and Cloud NAT being the other program's.
	if s.regionalNetwork {
		subnetwork, err := compute.NewSubnetwork(ctx, s.hostname, &compute.SubnetworkArgs{
			Network: network.ID(), Region: pulumi.String(s.region), IpCidrRange: pulumi.String("10.64.0.0/20"), PrivateIpGoogleAccess: pulumi.Bool(true),
		}, child)
		if err != nil {
			return nil, err
		}
		if !s.callerOwnsNetworkAdmissionAndSeedIam {
			router, err := compute.NewRouter(ctx, s.hostname, &compute.RouterArgs{Network: network.ID(), Region: pulumi.String(s.region)}, child)
			if err != nil {
				return nil, err
			}
			// minPortsPerVm keeps each node at 1,024 ports at least, and dynamic port allocation
			// doubles a node's ports on demand up to 65,536. Google refuses dynamic port allocation
			// while endpoint-independent mapping is on, so the NAT turns that off.
			_, err = compute.NewRouterNat(ctx, s.hostname, &compute.RouterNatArgs{
				Router: router.Name, Region: pulumi.String(s.region), NatIpAllocateOption: pulumi.String("AUTO_ONLY"), SourceSubnetworkIpRangesToNat: pulumi.String("ALL_SUBNETWORKS_ALL_IP_RANGES"),
				MinPortsPerVm: pulumi.Int(1024), EnableDynamicPortAllocation: pulumi.Bool(true), MaxPortsPerVm: pulumi.Int(65536), EnableEndpointIndependentMapping: pulumi.Bool(false),
			}, child)
			if err != nil {
				return nil, err
			}
		}
		vpc.subnetwork = subnetwork
	}
	if s.clusterOnly {
		return vpc, nil
	}
	address, err := compute.NewGlobalAddress(ctx, s.hostname+"-services", &compute.GlobalAddressArgs{
		Purpose: pulumi.String("VPC_PEERING"), AddressType: pulumi.String("INTERNAL"), PrefixLength: pulumi.Int(16), Network: network.ID(),
	}, child)
	if err != nil {
		return nil, err
	}
	// The peering's reserved range stays the component's; the peering over it is the other
	// program's with callerOwnsNetworkAdmissionAndSeedIam.
	if s.callerOwnsNetworkAdmissionAndSeedIam {
		return vpc, nil
	}
	vpc.connection, err = servicenetworking.NewConnection(ctx, s.hostname+"-services", &servicenetworking.ConnectionArgs{
		Network: network.ID(), Service: pulumi.String("servicenetworking.googleapis.com"), ReservedPeeringRanges: pulumi.StringArray{address.Name},
	}, child)
	if err != nil {
		return nil, err
	}
	return vpc, nil
}

// newDispatchCluster is the cluster half of the component's own cluster: it registers the
// Autopilot cluster, Cluster <hostname> in region, on the network half's network and subnetwork,
// and computes what the rest of the component reads off it: the service-account token issuer, the
// kubeconfig and the Workload Identity pool. With the network half it is all clusterOnly builds.
func newDispatchCluster(ctx *pulumi.Context, comp *Dispatch, name string, s dispatchSettings, vpc *dispatchNetwork) (*dispatchCluster, error) {
	dispatch := dispatchType + " " + name
	child := pulumi.Parent(comp)
	// The cluster's Workload Identity pool; GKE accepts only the project's own, <project id>.svc.id.goog.
	workloadPool := vpc.project.ProjectId().Elem().ApplyT(func(id string) string { return id + ".svc.id.goog" }).(pulumi.StringOutput)
	clusterArgs := &container.ClusterArgs{
		Name: pulumi.String(s.hostname), Location: pulumi.String(s.region), EnableAutopilot: pulumi.Bool(true), Network: vpc.network.ID(), Subnetwork: vpc.subnetwork.ID(),
		IpAllocationPolicy:   &container.ClusterIpAllocationPolicyArgs{},
		PrivateClusterConfig: &container.ClusterPrivateClusterConfigArgs{EnablePrivateNodes: pulumi.Bool(true), EnablePrivateEndpoint: pulumi.Bool(false)},
		ReleaseChannel:       &container.ClusterReleaseChannelArgs{Channel: pulumi.String("REGULAR")},
		SecretManagerConfig:  &container.ClusterSecretManagerConfigArgs{Enabled: pulumi.Bool(true)},
		SecretSyncConfig: &container.ClusterSecretSyncConfigArgs{
			Enabled:        pulumi.Bool(true),
			RotationConfig: &container.ClusterSecretSyncConfigRotationConfigArgs{Enabled: pulumi.Bool(true)},
		},
		WorkloadIdentityConfig: &container.ClusterWorkloadIdentityConfigArgs{WorkloadPool: workloadPool},
		DeletionProtection:     pulumi.Bool(s.deletionProtection),
	}
	if s.rbacSecurityGroup != "" {
		clusterArgs.AuthenticatorGroupsConfig = &container.ClusterAuthenticatorGroupsConfigArgs{SecurityGroup: pulumi.String(s.rbacSecurityGroup)}
	}
	cluster, err := container.NewCluster(ctx, s.hostname, clusterArgs, child)
	if err != nil {
		return nil, err
	}
	// GKE signs a cluster's service-account tokens as the issuer gkeIssuer builds, the URL
	// Google's Workload Identity documentation names the cluster by (its kubernetes.cluster
	// principal set). It is built from the project, the location and the name rather than taken from
	// the cluster's selfLink, which the provider documents only as "the server-defined URL for the
	// resource", a form it does not promise.
	issuer := pulumi.All(vpc.project.ProjectId(), cluster.Location, cluster.Name).ApplyT(func(values []interface{}) (string, error) {
		parts, err := outputStrings(dispatch, values, "the project's id", "the cluster's location", "the cluster's name")
		if err != nil {
			return "", err
		}
		return gkeIssuer(parts[0], parts[1], parts[2]), nil
	}).(pulumi.StringOutput)
	return &dispatchCluster{
		name: cluster.Name, issuer: issuer, kubeconfig: dispatchKubeconfig(dispatch, cluster),
		pool: cluster.WorkloadIdentityConfig.WorkloadPool(), waitFor: []pulumi.Resource{cluster},
	}, nil
}

// gkeIssuer is the issuer GKE signs a cluster's service-account tokens as:
// https://container.googleapis.com/v1/projects/<project id>/locations/<location>/clusters/<name>.
// Both cluster halves build it, so the component's own cluster and a looked-up one are named alike.
func gkeIssuer(project, location, name string) string {
	return fmt.Sprintf("https://container.googleapis.com/v1/projects/%s/locations/%s/clusters/%s", project, location, name)
}

// dispatchLookedUpCluster is what the component reads off the cluster existingCluster names, as
// the gcp provider's getCluster reports it before the component registers anything. Every field is
// a plain value, so the kubeconfig built from them is known whenever the component's network's
// name is. name is the input's; location is the cluster's own as getCluster reports it, or the
// input's where it reports none; pool is the cluster's Workload Identity pool; and network is the
// name of the network the cluster runs on, the last element of the path getCluster reports.
type dispatchLookedUpCluster struct {
	name, location          string
	endpoint, caCertificate string
	pool, network           string
}

// advancedDatapath is the datapath provider of GKE Dataplane V2, which enforces NetworkPolicy
// whether or not the cluster's network policy setting is on.
const advancedDatapath = "ADVANCED_DATAPATH"

// lookupDispatchCluster looks s.existingCluster, the cluster existingCluster names, up with the
// plain getCluster invoke, through gcpProvider, the consumer's gcp provider, and refuses a cluster
// Dispatch cannot run in, each refusal a core.InputError naming existingCluster whose message
// names the cluster and its location: one the lookup fails for; one with no endpoint or no CA
// certificate, which the component's Kubernetes provider reaches and trusts it by; one with no
// Workload Identity pool, where the pods' principal lives, and without natsAudience the NATS seed's
// grant to it too; one with the Secret Manager add-on off while a pod mounts a Secret Manager
// secret through the add-on's CSI driver, which is exactly while mountedSecrets lists one, naming
// the NATS seed without natsAudience, as it always did, whatever else the list holds, and with
// natsAudience each input the list holds, in its order; and one that enforces no NetworkPolicy
// (neither Dataplane V2 nor network policy on), since the component's NetworkPolicies are its only
// fence. With existingNetwork it also refuses one on another network than that one, since the
// Cloud SQL proxy reaches the instance's private address there: a name is compared with the last
// element of the cluster's network, and a relative path with the whole of it, less
// computeAPIPrefix. NewDispatch calls it after the providers checks and before it registers
// anything, so a refused cluster leaves nothing registered. Without existingNetwork, whether the
// cluster runs on the component's own network can be judged only once that Network's name
// resolves, so newDispatchExistingCluster judges it.
func lookupDispatchCluster(ctx *pulumi.Context, s dispatchSettings, gcpProvider pulumi.ProviderResource) (*dispatchLookedUpCluster, error) {
	existing := s.existingCluster
	cluster, err := container.LookupCluster(ctx, &container.LookupClusterArgs{Name: existing.Name, Location: pulumi.StringRef(existing.Location)}, pulumi.Provider(gcpProvider))
	if err != nil {
		return nil, core.InputErrorf("existingCluster", "existingCluster: look up cluster %s in %s: %w", existing.Name, existing.Location, err)
	}
	refuse := func(why string) error {
		return core.InputErrorf("existingCluster", "existingCluster: cluster %s in %s %s", existing.Name, existing.Location, why)
	}
	// What the pool holds and what the add-on mounts, in the refusals' words. The add-on's CSI
	// driver mounts each secret mountedSecrets lists, the list newDispatchKubernetes registers a
	// SecretProviderClass for each of, so the add-on is needed, and the refusal applies, exactly
	// while it lists one. Without natsAudience the refusal names the NATS seed, as it always did,
	// whatever else the list holds; with natsAudience it names each input the list holds, in its
	// order. No SecretProviderClass syncs a Kubernetes Secret: the GitHub App's key is a Secret
	// GKE's Secret Sync makes, a feature of its own, which the lookup does not judge.
	secrets := s.mountedSecrets()
	pool := "the pods' principal, and the NATS seed's grant to it, live in that pool"
	mounted := "every pod mounts the NATS seed through it"
	if s.natsAudience != "" {
		pool = "the pods' principal lives in that pool"
		inputs := make([]string, 0, len(secrets))
		for _, secret := range secrets {
			inputs = append(inputs, secret.input)
		}
		mounted = "the app's pod mounts " + strings.Join(inputs, " and ") + " through it"
	}
	switch {
	case cluster.Endpoint == "":
		return nil, refuse("has no endpoint, which the component's Kubernetes provider reaches it at")
	case len(cluster.MasterAuths) == 0 || cluster.MasterAuths[0].ClusterCaCertificate == "":
		return nil, refuse("has no CA certificate, which the component's Kubernetes provider trusts its endpoint by")
	case len(cluster.WorkloadIdentityConfigs) == 0 || cluster.WorkloadIdentityConfigs[0].WorkloadPool == "":
		return nil, refuse("has no Workload Identity pool: " + pool)
	case len(secrets) > 0 && (len(cluster.SecretManagerConfigs) == 0 || !cluster.SecretManagerConfigs[0].Enabled):
		return nil, refuse("has the Secret Manager add-on off: " + mounted)
	case cluster.DatapathProvider != advancedDatapath && (len(cluster.NetworkPolicies) == 0 || !cluster.NetworkPolicies[0].Enabled):
		return nil, refuse(fmt.Sprintf("enforces no NetworkPolicy: its datapathProvider is %q, not %s, and its network policy is off; the component's NetworkPolicies are its only fence",
			cluster.DatapathProvider, advancedDatapath))
	}
	networkPath := strings.TrimPrefix(cluster.Network, computeAPIPrefix)
	network := networkPath[strings.LastIndex(networkPath, "/")+1:]
	if s.existingNetwork != "" {
		runsOn := network
		if strings.Contains(s.existingNetwork, "/") {
			runsOn = networkPath
		}
		if runsOn != s.existingNetwork {
			return nil, refuse(fmt.Sprintf("runs on network %s, not on the network existingNetwork names, %s: the Cloud SQL proxy reaches the instance's private address on that network",
				runsOn, s.existingNetwork))
		}
	}
	location := existing.Location
	if cluster.Location != nil && *cluster.Location != "" {
		location = *cluster.Location
	}
	return &dispatchLookedUpCluster{
		name: existing.Name, location: location,
		endpoint: cluster.Endpoint, caCertificate: cluster.MasterAuths[0].ClusterCaCertificate,
		pool: cluster.WorkloadIdentityConfigs[0].WorkloadPool, network: network,
	}, nil
}

// newDispatchExistingCluster is the cluster half for the cluster existingCluster names, which
// NewDispatch looked up (lookupDispatchCluster) and the component does not make: it registers
// nothing, and gives the rest of the component what newDispatchCluster gives for the component's
// own cluster, from the lookup's plain values. The name is the input's. Without existingNetwork the
// kubeconfig waits on the component's own Network's name alone, and refuses, as a core.InputError
// naming existingCluster, a cluster on another network, since the Cloud SQL proxy reaches the
// instance's private address on the component's network; with it the component registers no
// Network, the lookup has compared the cluster's network with the input's, and the kubeconfig is
// known at once. The issuer is gkeIssuer's, from the project's id and the looked-up
// location and name, and the Workload Identity pool is the cluster's. No child waits on anything
// of this half, since the cluster exists before the component runs, and the issuer is the
// Kubernetes provider's clusterIdentifier, which only this half sets.
func newDispatchExistingCluster(name string, vpc *dispatchNetwork, cluster *dispatchLookedUpCluster) *dispatchCluster {
	dispatch := dispatchType + " " + name
	kubeconfig := pulumi.String(renderKubeconfig(cluster.endpoint, cluster.caCertificate, cluster.name)).ToStringOutput()
	if vpc.network != nil {
		kubeconfig = vpc.network.Name.ApplyT(func(network string) (string, error) {
			if cluster.network != network {
				return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf("existingCluster",
					"existingCluster: cluster %s in %s runs on network %s, not on the component's own network %s: the Cloud SQL proxy reaches the instance's private address on the component's network",
					cluster.name, cluster.location, cluster.network, network))
			}
			return renderKubeconfig(cluster.endpoint, cluster.caCertificate, cluster.name), nil
		}).(pulumi.StringOutput)
	}
	issuer := vpc.project.ProjectId().ApplyT(func(id *string) (string, error) {
		parts, err := outputStrings(dispatch, []any{id}, "the project's id")
		if err != nil {
			return "", err
		}
		return gkeIssuer(parts[0], cluster.location, cluster.name), nil
	}).(pulumi.StringOutput)
	return &dispatchCluster{
		name: pulumi.String(cluster.name).ToStringOutput(), issuer: issuer, kubeconfig: kubeconfig,
		pool: pulumi.StringPtr(cluster.pool).ToStringPtrOutput(), clusterIdentifier: issuer.ToStringPtrOutput(),
	}
}

// dispatchKubeconfig renders the exec-plugin kubeconfig of the component's own cluster, which the
// component exports and its Kubernetes provider takes; newDispatchExistingCluster renders the one
// of a cluster existingCluster names from the lookup instead. The cluster half computes it, so a
// cluster-only component, which registers no Kubernetes provider and no Kubernetes object, still
// exports it.
func dispatchKubeconfig(dispatch string, cluster *container.Cluster) pulumi.StringOutput {
	return pulumi.All(cluster.Endpoint, cluster.MasterAuth.ClusterCaCertificate(), cluster.Name).ApplyT(func(values []interface{}) (string, error) {
		parts, err := outputStrings(dispatch, values, "the cluster's endpoint", "the cluster's CA certificate", "the cluster's name")
		if err != nil {
			return "", err
		}
		return renderKubeconfig(parts[0], parts[1], parts[2]), nil
	}).(pulumi.StringOutput)
}

// newDispatchDatabase registers what Dispatch itself runs on, which clusterOnly builds none of:
// the generated passwords, which it keeps whichever Cloud SQL instance the proxy connects to;
// that instance, which it decides once, from existingDatabaseInstance alone: the component's own,
// with its database and user (newDispatchOwnInstance), or else the one existingDatabaseInstance
// names, which the component does not make (dispatchDatabaseConnectionName); and the Secret
// Manager grants the pods' principal needs. It takes the network half's network and peering, which
// only the component's own instance reads, and its project, and the cluster half's Workload
// Identity pool and the resources its grants wait for, and answers with its own.
func newDispatchDatabase(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, s dispatchSettings, vpc *dispatchNetwork, cloud *dispatchCluster) (*dispatchDatabase, error) {
	dispatch := dispatchType + " " + name
	child := pulumi.Parent(comp)
	network, connection, project := vpc.network, vpc.connection, vpc.project
	password, err := random.NewRandomPassword(ctx, s.hostname+"-password", &random.RandomPasswordArgs{Length: pulumi.Int(32), Special: pulumi.Bool(false)}, child)
	if err != nil {
		return nil, err
	}
	// The instance the proxy connects to: the one existingDatabaseInstance names, for which the
	// component registers no DatabaseInstance, Database or User, since that instance holds the
	// database databaseName and the login databaseUser already, made by the program that owns it
	// or a promoted replica of the component's own instance, and which nothing waits for, since it
	// exists before the component runs and the component never restarts it; or else the
	// component's own, DatabaseInstance <hostname>, with its database and its login
	// (newDispatchOwnInstance).
	var (
		connectionName pulumi.StringOutput
		waitFor        []pulumi.Resource
		migrateWaitFor []pulumi.Resource
	)
	if s.existingDatabaseInstance {
		connectionName = dispatchDatabaseConnectionName(dispatch, args.ExistingDatabaseInstance)
	} else {
		instance, prerequisites, err := newDispatchOwnInstance(ctx, dispatch, args, s, child, network, connection, password)
		if err != nil {
			return nil, err
		}
		connectionName, waitFor, migrateWaitFor = instance.ConnectionName, []pulumi.Resource{instance}, prerequisites
	}
	// One key per generation the list names, in its order. Generation 0 keeps the name and the
	// arguments the single signing key always had, so the key a running deployment already has
	// is the one it is and no apply of this release replaces it; a generation above 0 is a key
	// of its own, which the operator adds and later drops by changing the list alone.
	signing := make([]*random.RandomPassword, 0, len(s.signingKeyGenerations))
	for _, generation := range s.signingKeyGenerations {
		keyName := s.hostname + "-signing-key"
		if generation > 0 {
			keyName += "-" + strconv.Itoa(generation)
		}
		key, err := random.NewRandomPassword(ctx, keyName, &random.RandomPasswordArgs{Length: pulumi.Int(64), Special: pulumi.Bool(false)}, child)
		if err != nil {
			return nil, err
		}
		signing = append(signing, key)
	}
	agentToken := pulumi.String("").ToStringOutput()
	if s.sharedAgentToken {
		token, err := random.NewRandomPassword(ctx, s.hostname+"-agent-token", &random.RandomPasswordArgs{Length: pulumi.Int(48), Special: pulumi.Bool(false)}, child)
		if err != nil {
			return nil, err
		}
		agentToken = token.Result
	}
	// The listener binds 0.0.0.0 in a pod of its own, where its API refuses to start without a
	// bearer, and its credential is its own, never a key of the Secret holding the database URL
	// and the signing key.
	listenerToken, err := random.NewRandomPassword(ctx, s.hostname+"-listener-token", &random.RandomPasswordArgs{Length: pulumi.Int(48), Special: pulumi.Bool(false)}, child)
	if err != nil {
		return nil, err
	}
	// The principal lives in the cluster's Workload Identity pool, which Google creates with the
	// cluster. It is built from the pool the cluster half reports, the cluster's own
	// WorkloadIdentityConfig, so it resolves only once the pool exists, and the component's own
	// seed grant below, built from it, waits for the cluster half's resources: the component's own
	// Cluster, since IAM may refuse a member of a pool that does not exist yet (unproven: the
	// plan's hardening ledger), and nothing for a cluster existingCluster names, whose pool exists
	// before the component runs. A consumer's grant taken from the `principal` output would
	// resolve later still, once every child has registered, the app Deployment's readiness wait
	// included, and that wait needs roles/cloudsql.client already granted, so the consumer grants
	// that role from the principal's known form, not from the output; whether IAM accepts it
	// before the pool exists is the same unproven question.
	poolRoot := pulumi.All(project.Number(), cloud.pool).ApplyT(func(values []interface{}) (string, error) {
		parts, err := outputStrings(dispatch, values, "the project's number", "the cluster's Workload Identity pool")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("principal://iam.googleapis.com/projects/%s/locations/global/workloadIdentityPools/%s", parts[0], parts[1]), nil
	}).(pulumi.StringOutput)
	principalOf := func(account string) pulumi.StringOutput {
		return pulumi.Sprintf("%s/subject/ns/%s/sa/%s", poolRoot, s.namespace, account)
	}
	principal := principalOf(s.hostname)
	// The NATS seed is granted only where the pods mount it and the component holds its IAM
	// (dispatchSettings.natsSeedGrantsByName): with natsAudience each pod presents its own account's
	// projected token instead (newDispatchNATSCredential), and nothing of the seed is mounted,
	// classed or granted; with callerOwnsNetworkAdmissionAndSeedIam the pods mount it and the
	// consumer's other program grants it.
	var seedAccessor, listenerSeedAccessor *secretmanager.SecretIamMember
	if s.natsSeedGrantsByName {
		seedAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-nats-seed-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.NatsSeedSecret, dispatch, "natsSeedSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
		// The listener runs as an account of its own, <hostname>-listener, so that no listener pod
		// can project a token naming the app's account, the one principal the listener takes a
		// send's role mark from (ENVOY_DISPATCH_PRINCIPAL). The NATS seed it mounts is granted to
		// that account too, and nothing else is.
		listenerSeedAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-listener-nats-seed-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.NatsSeedSecret, dispatch, "natsSeedSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principalOf(s.hostname + "-listener")}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
	var azureKeyAccessor *secretmanager.SecretIamMember
	if s.azure.key {
		// The Azure key is read by the app at run time through the CSI driver, so the pods'
		// principal needs the same per-secret accessor grant the NATS seed has.
		azureKeyAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-azure-embed-key-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.AzureEmbedKeySecret, dispatch, "azureEmbedKeySecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
	var chatTokenAccessor *secretmanager.SecretIamMember
	if s.answerer.place == dispatchAnswererEndpoint {
		// The endpoint answerer's bearer token is read by the app on every call through the CSI
		// driver, so the pods' principal needs the same per-secret accessor grant.
		chatTokenAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-chat-token-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.ChatTokenSecret, dispatch, "chatTokenSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
	// Each Legion state reader token is read by the app at each whole read through the CSI driver,
	// so the pods' principal needs a per-secret accessor grant on each, named by its project key.
	var legionStateTokenAccessors []*secretmanager.SecretIamMember
	for i, key := range s.legionStateTokens {
		accessor, err := secretmanager.NewSecretIamMember(ctx, s.hostname+"-legion-state-token-"+strings.ToLower(key)+"-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.LegionStateTokens[i].Secret, dispatch, "legionStateTokens"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
		legionStateTokenAccessors = append(legionStateTokenAccessors, accessor)
	}
	return &dispatchDatabase{
		connectionName: connectionName, waitFor: waitFor, migrateWaitFor: migrateWaitFor, password: password, signing: signing,
		agentToken: agentToken, listenerToken: listenerToken,
		principal: principal, poolRoot: poolRoot, seedAccessor: seedAccessor, listenerSeedAccessor: listenerSeedAccessor,
		azureKeyAccessor: azureKeyAccessor, chatTokenAccessor: chatTokenAccessor, legionStateTokenAccessors: legionStateTokenAccessors,
	}, nil
}

// dispatchServiceAccountUID is account's metadata.uid as the cluster's API server gave it, the
// one check of that value: the NATS seed's grants by uid and the serviceAccountUid and
// listenerServiceAccountUid outputs take it from here, the app's account's in either mode and the
// listener's only without natsAudience, where the listener's pods mount the seed, which a grant by
// uid may name them for. In an update an account with no uid fails the apply, naming it, since
// neither a grant by uid nor the component's output of its uid, which a consumer grants by, can
// name it. In a preview, pulumi-kubernetes' Create answers a ServiceAccount it cannot dry-run with
// the registered inputs alone, which hold metadata and no
// uid: a namespace the same update creates (turning Dispatch on after clusterOnly, the move onto
// existingCluster without existingNamespace, a change of namespace), a cluster the preview cannot
// reach, or server-side apply's AlreadyExists. There the uid is unknown, and so is everything built
// from it, rather than a refusal that would fail the preview and so `pulumi up`. A dry run that
// succeeds answers a dry-run uid, which the create replaces.
func dispatchServiceAccountUID(ctx *pulumi.Context, dispatch, accountName string, account *corev1.ServiceAccount) pulumi.StringOutput {
	return account.Metadata.Uid().ApplyT(func(uid *string) (pulumi.StringOutput, error) {
		switch {
		case uid != nil && *uid != "":
			return pulumi.String(*uid).ToStringOutput(), nil
		case ctx.DryRun():
			return pulumi.UnsafeUnknownOutput(nil).ApplyT(func(any) string { return "" }).(pulumi.StringOutput), nil
		}
		return pulumi.StringOutput{}, fmt.Errorf("%s: ServiceAccount %s has no uid, so neither a grant by uid nor the component's output of its uid can name it", dispatch, accountName)
	}).(pulumi.StringOutput)
}

// newDispatchSeedGrantByUID registers the NATS seed's grant that names ServiceAccount accountName
// by uid, SecretIamMember <accountName>-nats-seed-uid-accessor, roles/secretmanager.secretAccessor
// on natsSeedSecret alone, beside the grant by name that newDispatchDatabase registers; with
// natsAudience neither is registered, and with natsSeedGrantsByUid false or
// callerOwnsNetworkAdmissionAndSeedIam no grant by uid is (newDispatchNATSCredential). A member by name,
// <pool>/subject/ns/<namespace>/sa/<name>, is every pod that runs as a ServiceAccount of that
// namespace and name in any cluster of the project's pool, so whoever can make one in another
// cluster of the project reads the seed. A member by uid,
// <pool>/kubernetes.serviceaccount.uid/<uid>, is the one object the cluster's API server gave
// that uid; uid is dispatchServiceAccountUID's, so the grant registers after its account, and an
// account made again, which gets a new uid, replaces it. The grants by name stay in this release,
// so a pod mounts the seed through either while a consumer moves; a later release drops them. The
// grant waits for the cluster half's resources, as the grants by name do.
func newDispatchSeedGrantByUID(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, cloud *dispatchCluster, database *dispatchDatabase, accountName string, uid pulumi.StringOutput) (*secretmanager.SecretIamMember, error) {
	dispatch := dispatchType + " " + name
	member := pulumi.Sprintf("%s/kubernetes.serviceaccount.uid/%s", database.poolRoot, uid)
	return secretmanager.NewSecretIamMember(ctx, accountName+"-nats-seed-uid-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.NatsSeedSecret, dispatch, "natsSeedSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: member}, pulumi.Parent(comp), pulumi.DependsOn(cloud.waitFor))
}

// newDispatchOwnInstance registers the component's own Cloud SQL instance, which
// existingDatabaseInstance replaces: DatabaseInstance <hostname> in region, which takes its
// private IP on network through connection, the private services peering, and on it Database and
// User <hostname>, the database dispatch and the login dispatch with password, which hold
// Dispatch's tables and so never take another name (dispatchOwnInstanceRefusals). connection is nil
// with callerOwnsNetworkAdmissionAndSeedIam, where the consumer's other program owns the peering
// and the instance waits for nothing of it. It returns the instance and the two resources
// the migration Job waits for: the database and its login.
func newDispatchOwnInstance(ctx *pulumi.Context, dispatch string, args *DispatchArgs, s dispatchSettings, child pulumi.ResourceOption, network *compute.Network, connection *servicenetworking.Connection, password *random.RandomPassword) (*sql.DatabaseInstance, []pulumi.Resource, error) {
	// databaseWaitsFor names a value of a resource the consumer wants the instance's update to
	// follow, its own step before the restart (deleting the old tailnet device, say). The value
	// itself reaches no resource here: only the dependencies it carries do, which is all
	// dependsOnInput reads off it. A seed is still refused once it resolves, as it is in every
	// other Pulumi input of this component, since refuseDispatchSeed's ApplyT keeps the input's
	// own dependencies.
	instanceOpts := []pulumi.ResourceOption{child}
	if connection != nil {
		instanceOpts = append(instanceOpts, pulumi.DependsOn([]pulumi.Resource{connection}))
	}
	if args.DatabaseWaitsFor != nil {
		instanceOpts = append(instanceOpts, dependsOnInput(refuseDispatchSeed(args.DatabaseWaitsFor, dispatch, "databaseWaitsFor")))
	}
	// AvailabilityType is databaseAvailabilityType. The bridged Terraform provider declares
	// settings.availability_type without ForceNew (terraform-provider-google-beta v8.6.0, commit
	// e6f3d61a347c, the upstream pulumi-gcp v10.1.0 bridges:
	// google-beta/services/sql/resource_sql_database_instance.go:449-462), so switching between
	// ZONAL and REGIONAL updates the instance in place: Cloud SQL restarts it once, and the change
	// cannot be stopped once started.
	//
	// DatabaseFlags sets cloudsql.enable_pg_textsearch to on, which makes Cloud SQL load
	// pg_textsearch in shared_preload_libraries. Dispatch's migrations create that extension
	// (20261208053027_pg_textsearch.up.sql), and a server that does not preload it refuses the
	// create, so Dispatch's boot stops at that migration. Cloud SQL offers the flag on POSTGRES_17
	// and POSTGRES_18 alone and marks it requiresRestart (`gcloud sql flags list
	// --database-version=POSTGRES_N` lists no such flag for POSTGRES_15 or POSTGRES_16), so the
	// apply that sets it restarts an instance where it was off, once.
	//
	// DatabaseFlags also sets pg_textsearch.compress_segments to off, which every server Dispatch
	// runs on must set (docs/site/src/content/docs/dispatch/server/search.md): pg_textsearch 1.5.1
	// cannot read a compressed posting block near the end of a segment, and every search that reads
	// such a block fails until a REINDEX (timescale/pg_textsearch#584, fixed in 1.6.0). Cloud SQL's
	// list of flags (https://cloud.google.com/sql/docs/postgres/flags) marks this one as needing no
	// restart.
	//
	// The provider declares settings.database_flags as an optional set that is not computed
	// (resource_sql_database_instance.go:558-563 at the commit above), and its settings update
	// sends the whole set (:3067-3069 and :3149), so the component declares the instance's whole
	// list of flags: a flag set on the instance outside this program is removed by the next apply
	// that updates the instance, unless the program declares it.
	instance, err := sql.NewDatabaseInstance(ctx, s.hostname, &sql.DatabaseInstanceArgs{
		DatabaseVersion: pulumi.String(s.databaseVersion), Region: pulumi.String(s.region), DeletionProtection: pulumi.Bool(s.deletionProtection),
		Settings: &sql.DatabaseInstanceSettingsArgs{
			DeletionProtectionEnabled: pulumi.Bool(s.deletionProtection),
			Tier:                      pulumi.String(s.databaseTier), Edition: pulumi.String("ENTERPRISE"), AvailabilityType: pulumi.String(s.databaseAvailabilityType), DiskType: pulumi.String("PD_SSD"), DiskSize: pulumi.Int(10), DiskAutoresize: pulumi.Bool(true),
			IpConfiguration:     &sql.DatabaseInstanceSettingsIpConfigurationArgs{Ipv4Enabled: pulumi.Bool(false), PrivateNetwork: network.ID(), SslMode: pulumi.String("ENCRYPTED_ONLY")},
			BackupConfiguration: &sql.DatabaseInstanceSettingsBackupConfigurationArgs{Enabled: pulumi.Bool(true), PointInTimeRecoveryEnabled: pulumi.Bool(true), StartTime: pulumi.String("08:00"), TransactionLogRetentionDays: pulumi.Int(7), BackupRetentionSettings: &sql.DatabaseInstanceSettingsBackupConfigurationBackupRetentionSettingsArgs{RetainedBackups: pulumi.Int(14)}},
			DatabaseFlags: sql.DatabaseInstanceSettingsDatabaseFlagArray{
				sql.DatabaseInstanceSettingsDatabaseFlagArgs{Name: pulumi.String("cloudsql.enable_pg_textsearch"), Value: pulumi.String("on")},
				sql.DatabaseInstanceSettingsDatabaseFlagArgs{Name: pulumi.String("pg_textsearch.compress_segments"), Value: pulumi.String("off")},
			},
		},
	}, instanceOpts...)
	if err != nil {
		return nil, nil, err
	}
	// deletionProtection also keeps the database itself: PREVENT refuses its delete, which an
	// instance replacement would otherwise make first.
	databasePolicy := "DELETE"
	if s.deletionProtection {
		databasePolicy = "PREVENT"
	}
	database, err := sql.NewDatabase(ctx, s.hostname, &sql.DatabaseArgs{Instance: instance.Name, Name: pulumi.String(defaultDispatchDatabase), DeletionPolicy: pulumi.String(databasePolicy)}, child)
	if err != nil {
		return nil, nil, err
	}
	user, err := sql.NewUser(ctx, s.hostname, &sql.UserArgs{Instance: instance.Name, Name: pulumi.String(defaultDispatchDatabase), Password: password.Result}, child)
	if err != nil {
		return nil, nil, err
	}
	return instance, []pulumi.Resource{database, user}, nil
}

// dispatchDatabaseConnectionName is existingDatabaseInstance, the connection name of a Cloud SQL
// instance the component does not make, once it resolves: a seed is refused first, naming the
// input (refuseDispatchSeed), then a value that is not <project>:<region>:<instance>
// (connectionNameRule), as a core.InputError naming existingDatabaseInstance. Each fails the
// output, wrapped with the component's type and name, so no child is registered with the value
// and the proxy is never handed a name it cannot connect to. Neither refusal quotes the value: it
// arrives from another resource or stack, as a secret or not, so the shape's refusal says what the
// form is instead.
func dispatchDatabaseConnectionName(dispatch string, value pulumi.StringInput) pulumi.StringOutput {
	return refuseDispatchSeed(value, dispatch, "existingDatabaseInstance").ApplyT(func(name string) (string, error) {
		if !connectionNameRule.MatchString(name) {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf("existingDatabaseInstance",
				"existingDatabaseInstance must be a Cloud SQL instance's connection name, <project>:<region>:<instance>, as its connectionName gives it: a project id, or a domain-scoped one as <domain>:<project>, a region, and the instance's name, each in lowercase (not echoed)"))
		}
		return name, nil
	}).(pulumi.StringOutput)
}
