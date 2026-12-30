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

type dispatchNetwork struct {
	network, subnetwork pulumi.StringInput
	ownedNetworkName    pulumi.StringInput
	connection          *servicenetworking.Connection
	project             organizations.LookupProjectResultOutput
}

type dispatchCluster struct {
	name              pulumi.StringOutput
	issuer            pulumi.StringOutput
	kubeconfig        pulumi.StringOutput
	pool              pulumi.StringPtrOutput
	waitFor           []pulumi.Resource
	clusterIdentifier pulumi.StringPtrInput
}

type dispatchDatabase struct {
	connectionName            pulumi.StringOutput
	waitFor                   []pulumi.Resource
	migrateWaitFor            []pulumi.Resource
	password                  *random.RandomPassword
	signing                   []*random.RandomPassword
	agentToken                pulumi.StringOutput
	listenerToken             *random.RandomPassword
	principal                 pulumi.StringOutput
	poolRoot                  pulumi.StringOutput
	seedAccessor              *secretmanager.SecretIamMember
	listenerSeedAccessor      *secretmanager.SecretIamMember
	azureKeyAccessor          *secretmanager.SecretIamMember
	chatTokenAccessor         *secretmanager.SecretIamMember
	webSearchKeyAccessor      *secretmanager.SecretIamMember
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

func newDispatchNetwork(ctx *pulumi.Context, comp *Dispatch, s dispatchSettings, gcpProvider pulumi.ProviderResource) (*dispatchNetwork, error) {
	child := pulumi.Parent(comp)
	project := organizations.LookupProjectOutput(ctx, organizations.LookupProjectOutputArgs{}, pulumi.Provider(gcpProvider))
	if adopted := s.adoptedNetwork; adopted != nil {
		return &dispatchNetwork{network: pulumi.String(adopted.Network), subnetwork: pulumi.String(adopted.Subnetwork), project: project}, nil
	}
	if s.existingNetwork != "" {
		return &dispatchNetwork{project: project}, nil
	}
	network, err := compute.NewNetwork(ctx, s.hostname+"-network", &compute.NetworkArgs{AutoCreateSubnetworks: pulumi.Bool(false)}, child)
	if err != nil {
		return nil, err
	}
	vpc := &dispatchNetwork{network: network.ID(), ownedNetworkName: network.Name, project: project}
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
			_, err = compute.NewRouterNat(ctx, s.hostname, &compute.RouterNatArgs{
				Router: router.Name, Region: pulumi.String(s.region), NatIpAllocateOption: pulumi.String("AUTO_ONLY"), SourceSubnetworkIpRangesToNat: pulumi.String("ALL_SUBNETWORKS_ALL_IP_RANGES"),
				MinPortsPerVm: pulumi.Int(1024), EnableDynamicPortAllocation: pulumi.Bool(true), MaxPortsPerVm: pulumi.Int(65536), EnableEndpointIndependentMapping: pulumi.Bool(false),
			}, child)
			if err != nil {
				return nil, err
			}
		}
		vpc.subnetwork = subnetwork.ID()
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

func newDispatchCluster(ctx *pulumi.Context, comp *Dispatch, name string, s dispatchSettings, vpc *dispatchNetwork) (*dispatchCluster, error) {
	dispatch := dispatchType + " " + name
	child := pulumi.Parent(comp)
	workloadPool := vpc.project.ProjectId().Elem().ApplyT(func(id string) string { return id + ".svc.id.goog" }).(pulumi.StringOutput)
	clusterArgs := &container.ClusterArgs{
		Name: pulumi.String(s.hostname), Location: pulumi.String(s.region), EnableAutopilot: pulumi.Bool(true), Network: vpc.network, Subnetwork: vpc.subnetwork,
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

func gkeIssuer(project, location, name string) string {
	return fmt.Sprintf("https://container.googleapis.com/v1/projects/%s/locations/%s/clusters/%s", project, location, name)
}

type dispatchLookedUpCluster struct {
	name, location          string
	endpoint, caCertificate string
	pool, network           string
}

const advancedDatapath = "ADVANCED_DATAPATH"

func lookupDispatchCluster(ctx *pulumi.Context, s dispatchSettings, gcpProvider pulumi.ProviderResource) (*dispatchLookedUpCluster, error) {
	existing := s.existingCluster
	cluster, err := container.LookupCluster(ctx, &container.LookupClusterArgs{Name: existing.Name, Location: pulumi.StringRef(existing.Location)}, pulumi.Provider(gcpProvider))
	if err != nil {
		return nil, core.InputErrorf("existingCluster", "existingCluster: look up cluster %s in %s: %w", existing.Name, existing.Location, err)
	}
	refuse := func(why string) error {
		return core.InputErrorf("existingCluster", "existingCluster: cluster %s in %s %s", existing.Name, existing.Location, why)
	}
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

func newDispatchExistingCluster(name string, vpc *dispatchNetwork, cluster *dispatchLookedUpCluster) *dispatchCluster {
	dispatch := dispatchType + " " + name
	kubeconfig := pulumi.String(renderKubeconfig(cluster.endpoint, cluster.caCertificate, cluster.name)).ToStringOutput()
	if vpc.ownedNetworkName != nil {
		kubeconfig = vpc.ownedNetworkName.ToStringOutput().ApplyT(func(network string) (string, error) {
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

func dispatchKubeconfig(dispatch string, cluster *container.Cluster) pulumi.StringOutput {
	return pulumi.All(cluster.Endpoint, cluster.MasterAuth.ClusterCaCertificate(), cluster.Name).ApplyT(func(values []interface{}) (string, error) {
		parts, err := outputStrings(dispatch, values, "the cluster's endpoint", "the cluster's CA certificate", "the cluster's name")
		if err != nil {
			return "", err
		}
		return renderKubeconfig(parts[0], parts[1], parts[2]), nil
	}).(pulumi.StringOutput)
}

func newDispatchDatabase(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, s dispatchSettings, vpc *dispatchNetwork, cloud *dispatchCluster) (*dispatchDatabase, error) {
	dispatch := dispatchType + " " + name
	child := pulumi.Parent(comp)
	network, connection, project := vpc.network, vpc.connection, vpc.project
	var (
		password       *random.RandomPassword
		err            error
		connectionName pulumi.StringOutput
		waitFor        []pulumi.Resource
		migrateWaitFor []pulumi.Resource
	)
	if s.passwordLogin {
		password, err = random.NewRandomPassword(ctx, s.hostname+"-password", &random.RandomPasswordArgs{Length: pulumi.Int(32), Special: pulumi.Bool(false)}, child)
		if err != nil {
			return nil, err
		}
	}
	if s.existingDatabaseInstance {
		connectionName = dispatchDatabaseConnectionName(dispatch, args.ExistingDatabaseInstance)
	} else {
		instance, prerequisites, err := newDispatchOwnInstance(ctx, dispatch, args, s, child, network, connection, password)
		if err != nil {
			return nil, err
		}
		connectionName, waitFor, migrateWaitFor = instance.ConnectionName, []pulumi.Resource{instance}, prerequisites
	}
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
	var listenerToken *random.RandomPassword
	if s.listenerSharedToken {
		listenerToken, err = random.NewRandomPassword(ctx, s.hostname+"-listener-token", &random.RandomPasswordArgs{Length: pulumi.Int(48), Special: pulumi.Bool(false)}, child)
		if err != nil {
			return nil, err
		}
	}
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
	var seedAccessor, listenerSeedAccessor *secretmanager.SecretIamMember
	if s.natsSeedGrantsByName {
		seedAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-nats-seed-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.NatsSeedSecret, dispatch, "natsSeedSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
		listenerSeedAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-listener-nats-seed-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.NatsSeedSecret, dispatch, "natsSeedSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principalOf(s.hostname + "-listener")}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
	var azureKeyAccessor *secretmanager.SecretIamMember
	if s.azure.key {
		azureKeyAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-azure-embed-key-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.AzureEmbedKeySecret, dispatch, "azureEmbedKeySecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
	var chatTokenAccessor *secretmanager.SecretIamMember
	if s.answerer.place == dispatchAnswererEndpoint {
		chatTokenAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-chat-token-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.ChatTokenSecret, dispatch, "chatTokenSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
	var webSearchKeyAccessor *secretmanager.SecretIamMember
	if s.webSearch.key {
		webSearchKeyAccessor, err = secretmanager.NewSecretIamMember(ctx, s.hostname+"-web-search-key-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.WebSearchKeySecret, dispatch, "webSearchKeySecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: principal}, child, pulumi.DependsOn(cloud.waitFor))
		if err != nil {
			return nil, err
		}
	}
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
		azureKeyAccessor: azureKeyAccessor, chatTokenAccessor: chatTokenAccessor, webSearchKeyAccessor: webSearchKeyAccessor, legionStateTokenAccessors: legionStateTokenAccessors,
	}, nil
}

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

func newDispatchSeedGrantByUID(ctx *pulumi.Context, comp *Dispatch, name string, args *DispatchArgs, cloud *dispatchCluster, database *dispatchDatabase, accountName string, uid pulumi.StringOutput) (*secretmanager.SecretIamMember, error) {
	dispatch := dispatchType + " " + name
	member := pulumi.Sprintf("%s/kubernetes.serviceaccount.uid/%s", database.poolRoot, uid)
	return secretmanager.NewSecretIamMember(ctx, accountName+"-nats-seed-uid-accessor", &secretmanager.SecretIamMemberArgs{SecretId: refuseDispatchSeed(args.NatsSeedSecret, dispatch, "natsSeedSecret"), Role: pulumi.String("roles/secretmanager.secretAccessor"), Member: member}, pulumi.Parent(comp), pulumi.DependsOn(cloud.waitFor))
}

func newDispatchOwnInstance(ctx *pulumi.Context, dispatch string, args *DispatchArgs, s dispatchSettings, child pulumi.ResourceOption, network pulumi.StringInput, connection *servicenetworking.Connection, password *random.RandomPassword) (*sql.DatabaseInstance, []pulumi.Resource, error) {
	instanceOpts := []pulumi.ResourceOption{child}
	if connection != nil {
		instanceOpts = append(instanceOpts, pulumi.DependsOn([]pulumi.Resource{connection}))
	}
	if args.DatabaseWaitsFor != nil {
		instanceOpts = append(instanceOpts, dependsOnInput(refuseDispatchSeed(args.DatabaseWaitsFor, dispatch, "databaseWaitsFor")))
	}
	instance, err := sql.NewDatabaseInstance(ctx, s.hostname, &sql.DatabaseInstanceArgs{
		DatabaseVersion: pulumi.String(s.databaseVersion), Region: pulumi.String(s.region), DeletionProtection: pulumi.Bool(s.deletionProtection),
		Settings: &sql.DatabaseInstanceSettingsArgs{
			DeletionProtectionEnabled: pulumi.Bool(s.deletionProtection),
			Tier:                      pulumi.String(s.databaseTier), Edition: pulumi.String("ENTERPRISE"), AvailabilityType: pulumi.String(s.databaseAvailabilityType), DiskType: pulumi.String("PD_SSD"), DiskSize: pulumi.Int(10), DiskAutoresize: pulumi.Bool(true),
			IpConfiguration:     &sql.DatabaseInstanceSettingsIpConfigurationArgs{Ipv4Enabled: pulumi.Bool(false), PrivateNetwork: network, SslMode: pulumi.String("ENCRYPTED_ONLY")},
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
	databasePolicy := "DELETE"
	if s.deletionProtection {
		databasePolicy = "PREVENT"
	}
	database, err := sql.NewDatabase(ctx, s.hostname, &sql.DatabaseArgs{Instance: instance.Name, Name: pulumi.String(defaultDispatchDatabase), DeletionPolicy: pulumi.String(databasePolicy)}, child)
	if err != nil {
		return nil, nil, err
	}
	if !s.passwordLogin {
		return instance, []pulumi.Resource{database}, nil
	}
	userArgs := &sql.UserArgs{Instance: instance.Name, Name: pulumi.String(defaultDispatchDatabase), Password: password.Result}
	// The login owns the tables. The update that sets databaseIamUser lets it leave the program and stay in Cloud SQL.
	// Until that update is in the state, Pulumi refuses every update that leaves the login out.
	if s.databaseIamUser != "" {
		userArgs.DeletionPolicy = pulumi.String("ABANDON")
	}
	user, err := sql.NewUser(ctx, s.hostname, userArgs, child, pulumi.Protect(s.deletionProtection && s.databaseIamUser == ""))
	if err != nil {
		return nil, nil, err
	}
	return instance, []pulumi.Resource{database, user}, nil
}

func dispatchDatabaseConnectionName(dispatch string, value pulumi.StringInput) pulumi.StringOutput {
	return refuseDispatchSeed(value, dispatch, "existingDatabaseInstance").ApplyT(func(name string) (string, error) {
		if !connectionNameRule.MatchString(name) {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf("existingDatabaseInstance",
				"existingDatabaseInstance must be a Cloud SQL instance's connection name, <project>:<region>:<instance>, as its connectionName gives it: a project id, or a domain-scoped one as <domain>:<project>, a region, and the instance's name, each in lowercase (not echoed)"))
		}
		return name, nil
	}).(pulumi.StringOutput)
}
