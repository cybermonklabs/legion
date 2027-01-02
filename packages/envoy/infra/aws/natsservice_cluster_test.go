package aws_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	envoynats "github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/topology"
)

const trialRouteSecret = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/nats-route-Ab12Cd"

func clusterNatsArgs() *envoyaws.NatsServiceArgs {
	args := exampleArgs()
	args.NatsReplicas = nil
	args.RoutePasswordSecretArn = pulumi.String(trialRouteSecret)
	return args
}

func TestNatsServiceRollsThreeFencedMembersWithoutReplacingPrimaryStorage(t *testing.T) {
	m, out, err := run(t, clusterNatsArgs(), true)
	require.NoError(t, err)
	children := childrenOf(t, m)

	primary := children["example-nats-service"]
	require.Equal(t, ecsServiceType, primary.Type)
	require.Equal(t, "arn:example:example-nats-cloudmap", primary.Inputs["serviceRegistries"].ObjectValue()["registryArn"].StringValue())
	require.Equal(t, "nats://example-bus.example-namespace.internal.example:4222", out["internalUrl"])
	require.Equal(t, "example-nats-efs-id", out["efsId"])
	require.Equal(t, "/nats-data", children["example-nats-efs-ap"].Inputs["rootDirectory"].ObjectValue()["path"].StringValue())
	require.Equal(t, "arn:example:example-nats-task", out["taskDefinitionArn"])

	services := 0
	for _, child := range children {
		if child.Type == ecsServiceType {
			services++
		}
	}
	require.Equal(t, 3, services, "the default hub must run three independent deployments")
	requireWaitsFor(t, children, "example-nats-1-service", "example-nats-service")
	requireWaitsFor(t, children, "example-nats-2-service", "example-nats-1-service")
	group := children["example-nats-routes-ingress"].Inputs
	require.EqualValues(t, 6222, group["fromPort"].NumberValue())
	require.Equal(t, "example-nats-routes-sg-id", group["sourceSecurityGroupId"].StringValue())
	require.Equal(t, group["sourceSecurityGroupId"], group["securityGroupId"])

	for _, member := range []struct {
		service, task, fileSystem, accessPoint string
		first                                  bool
	}{
		{"example-nats-service", "example-nats-task", "example-nats-efs", "example-nats-efs-ap", true},
		{"example-nats-1-service", "example-nats-1-task", "example-nats-1-efs", "example-nats-1-efs-ap", false},
		{"example-nats-2-service", "example-nats-2-task", "example-nats-2-efs", "example-nats-2-efs-ap", false},
	} {
		t.Run(member.service, func(t *testing.T) {
			r := children[member.service]
			require.Equal(t, member.service, r.Inputs["name"].StringValue())
			require.EqualValues(t, 1, r.Inputs["desiredCount"].NumberValue())
			require.EqualValues(t, 100, r.Inputs["deploymentMaximumPercent"].NumberValue(), "the scheduler must stop the old task before starting the next")
			require.Zero(t, r.Inputs["deploymentMinimumHealthyPercent"].NumberValue())
			require.True(t, r.Inputs["waitForSteadyState"].BoolValue())
			breaker := r.Inputs["deploymentCircuitBreaker"].ObjectValue()
			require.True(t, breaker["enable"].BoolValue())
			require.True(t, breaker["rollback"].BoolValue())

			store := children[member.fileSystem]
			require.True(t, store.RPC.GetProtect())
			require.True(t, store.RPC.GetRetainOnDelete())
			require.True(t, children[member.accessPoint].RPC.GetProtect())
			backup := children[member.fileSystem+"-backup"]
			require.Equal(t, "aws:efs/backupPolicy:BackupPolicy", backup.Type)
			require.Equal(t, member.fileSystem+"-id", backup.Inputs["fileSystemId"].StringValue())
			require.Equal(t, "ENABLED", backup.Inputs["backupPolicy"].ObjectValue()["status"].StringValue())
			volumes := children[member.task].Inputs["volumes"].ArrayValue()
			var mounts int
			for _, v := range volumes {
				volume := v.ObjectValue()
				if volume["name"].StringValue() != "nats-data" {
					continue
				}
				mounts++
				config := volume["efsVolumeConfiguration"].ObjectValue()
				require.Equal(t, member.fileSystem+"-id", config["fileSystemId"].StringValue())
				require.Equal(t, member.accessPoint+"-id", config["authorizationConfig"].ObjectValue()["accessPointId"].StringValue())
			}
			require.Equal(t, 1, mounts)

			var definitions []struct {
				Name         string
				Command      []string
				HealthCheck  struct{ Command []string }
				PortMappings []struct{ ContainerPort int }
				Environment  []struct{ Name, Value string }
			}
			require.NoError(t, json.Unmarshal([]byte(children[member.task].Inputs["containerDefinitions"].StringValue()), &definitions))
			require.NotEmpty(t, definitions)
			require.Equal(t, "nats", definitions[0].Name)
			require.Contains(t, definitions[0].Command[0], "  max_file_store: 9663676416\n", "a cluster member without maxFileStoreGb keeps the 9 GiB default")
			probe := definitions[0].HealthCheck.Command[1]
			if member.first {
				require.Contains(t, probe, "http://127.0.0.1:8222/healthz?js-enabled-only=true", "the first member's cold boot cannot wait for the members deployed after it")
				require.Contains(t, probe, "elif [ -e /data/.envoy-cluster-healthy ]; then exit 1", "an established first member must pass full local JetStream health")
			} else {
				require.Equal(t, "wget -qO- http://127.0.0.1:8222/healthz || exit 1", probe, "a later member deploys only once it joins a quorum with the members before it")
			}
			require.Len(t, definitions[0].PortMappings, 2)
			require.Equal(t, 4222, definitions[0].PortMappings[0].ContainerPort)
			require.Equal(t, 6222, definitions[0].PortMappings[1].ContainerPort)
			require.Len(t, definitions[0].Environment, 1)
			require.Equal(t, "GOMEMLIMIT", definitions[0].Environment[0].Name)
			require.Equal(t, "716MiB", definitions[0].Environment[0].Value)
		})
	}
}

func TestNatsServiceConstructPublishesOnlyTheWebsocketTLSFrontDoor(t *testing.T) {
	args := clusterNatsArgs()
	args.Authorization = privateNatsService().Authorization
	args.Websocket = &envoyaws.NatsWebsocketArgs{
		Hostname:          "nats.example.com",
		CertificateArn:    pulumi.String("arn:aws:acm:example-region-1:000000000000:certificate/01234567-89ab-cdef-0123-456789abcdef"),
		IngressCidrBlocks: []string{"10.9.0.0/16"},
	}
	m, out, err := construct(t, natsServiceType, "example-nats", inputs(t, args, fromUpstream), false)
	require.NoError(t, err)
	children := childrenOf(t, m)
	listener := m.One(t, "aws:lb/listener:Listener")
	require.Equal(t, "TLS", listener.Inputs["protocol"].StringValue())
	require.EqualValues(t, 443, listener.Inputs["port"].NumberValue())
	require.Contains(t, listener.RPC.GetPropertyDependencies()["certificateArn"].GetUrns(), string(upstream))
	require.Equal(t, "wss://nats.example.com/", out.State.Get("websocketUrl").AsString())
	require.Equal(t, "nlb.internal.example", out.State.Get("websocketDnsName").AsString())
	balancer := m.One(t, "aws:lb/loadBalancer:LoadBalancer")
	balancerName := balancer.Inputs["name"].StringValue()
	require.Regexp(t, `^[a-zA-Z0-9]([a-zA-Z0-9-]{0,30}[a-zA-Z0-9])?$`, balancerName)
	require.NotContains(t, balancerName, "internal-")
	physicalNames := map[string]bool{balancerName: true}
	for _, child := range m.Registrations() {
		if child.Type == "aws:lb/targetGroup:TargetGroup" {
			name := child.Inputs["name"].StringValue()
			require.Regexp(t, `^[a-zA-Z0-9]([a-zA-Z0-9-]{0,30}[a-zA-Z0-9])?$`, name)
			require.False(t, physicalNames[name])
			physicalNames[name] = true
		}
	}
	require.Len(t, physicalNames, 4, "the network load balancer and all three target groups use valid distinct names")
	front := children["example-nats-websocket-frontend-ingress"].Inputs
	require.EqualValues(t, 443, front["fromPort"].NumberValue())
	origin := children["example-nats-websocket-origin-ingress"].Inputs
	require.Equal(t, "example-nats-websocket-frontend-sg-id", origin["sourceSecurityGroupId"].StringValue())
	require.EqualValues(t, 8443, origin["fromPort"].NumberValue())

	targets := map[string]bool{}
	for _, name := range []string{"example-nats", "example-nats-1", "example-nats-2"} {
		service := children[name+"-service"]
		balancers := service.Inputs["loadBalancers"].ArrayValue()
		require.Len(t, balancers, 1)
		entry := balancers[0].ObjectValue()
		require.Equal(t, "nats", entry["containerName"].StringValue())
		require.EqualValues(t, 8443, entry["containerPort"].NumberValue())
		arn := entry["targetGroupArn"].StringValue()
		require.NotEmpty(t, arn)
		require.False(t, targets[arn], "each ECS service must register its own targets")
		targets[arn] = true
	}
	action := listener.Inputs["defaultActions"].ArrayValue()[0].ObjectValue()["forward"].ObjectValue()
	require.Len(t, action["targetGroups"].ArrayValue(), 3)
	for _, target := range action["targetGroups"].ArrayValue() {
		require.True(t, targets[target.ObjectValue()["arn"].StringValue()])
	}
}

func TestNatsServiceStopsTheRollWhenThePrimaryKeepsAnOldRevision(t *testing.T) {
	m := newMocks()
	computed := m.Computed
	const oldRevision = "arn:aws:ecs:example-region-1:000000000000:task-definition/example-nats-family:1"
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, state := computed(args)
		if args.TypeToken == ecsServiceType && args.Name == "example-nats-service" {
			state["taskDefinition"] = resource.NewProperty(oldRevision)
		}
		return id, state
	}
	err := m.Run(func(ctx *pulumi.Context) error {
		provider, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewNatsService(ctx, "example-nats", clusterNatsArgs(), pulumi.Providers(provider))
		return err
	})
	require.ErrorContains(t, err, "ECS service example-nats-service reported NATS revision")
	require.ErrorContains(t, err, oldRevision)
	children := childrenOf(t, m)
	require.Contains(t, children, "example-nats-service", "the primary had a real mocked deployment")
	require.NotContains(t, children, "example-nats-1-service")
	require.NotContains(t, children, "example-nats-2-service")
}

func TestNatsServiceRejectsAnExternalClientGroupThatOpensTheRoutePort(t *testing.T) {
	m := newMocks()
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		result, err := mockAnswer(args)
		if args.Token == "aws:vpc/getSecurityGroupRule:getSecurityGroupRule" && err == nil {
			result["fromPort"], result["toPort"] = resource.NewProperty(6200.0), resource.NewProperty(6300.0)
		}
		return result, err
	}
	err := m.Run(func(ctx *pulumi.Context) error {
		provider, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		service, err := envoyaws.NewNatsService(ctx, "example-nats", clusterNatsArgs(), pulumi.Providers(provider))
		if err != nil {
			return err
		}
		_, err = awaitOutputs(ctx, map[string]pulumi.StringOutput{"clientGroup": service.SecurityGroupId})
		return err
	})
	require.ErrorContains(t, err, "admits TCP port 6222")
}

func TestTheHubNamesItsServersAsTheyNameThemselves(t *testing.T) {
	named := regexp.MustCompile(`(?m)^server_name: "([^"]+)"$`)
	for what, row := range map[string]struct {
		args   func() *envoyaws.NatsServiceArgs
		change func(*envoyaws.NatsServiceArgs)
		want   int
	}{
		"one server":              {exampleArgs, func(*envoyaws.NatsServiceArgs) {}, 1},
		"three servers":           {clusterNatsArgs, func(*envoyaws.NatsServiceArgs) {}, 3},
		"a name for the first":    {clusterNatsArgs, func(a *envoyaws.NatsServiceArgs) { a.PrimaryServerName = "old-hub" }, 3},
		"a name in the arguments": {clusterNatsArgs, func(a *envoyaws.NatsServiceArgs) { a.ServerArgs = append(a.ServerArgs, "--server_name=older-hub") }, 3},
	} {
		t.Run(what, func(t *testing.T) {
			args := row.args()
			row.change(args)
			m, resp, err := construct(t, natsServiceType, "example-nats", inputs(t, args, fromUpstream), false)
			require.NoError(t, err)
			children := childrenOf(t, m)
			var servers []string
			for _, task := range []string{"example-nats-task", "example-nats-1-task", "example-nats-2-task"}[:row.want] {
				name := named.FindStringSubmatch(containerDefinitions(t, children, task)[0]["command"].([]any)[0].(string))
				require.NotNil(t, name, task)
				servers = append(servers, name[1])
			}
			require.Equal(t, servers, outputValue(resp.State.Get("serverNames")))
		})
	}
}

func TestNatsServiceRefusesAnUnsafeClusterBeforeRegisteringResources(t *testing.T) {
	for _, row := range []struct {
		field  string
		change func(*envoyaws.NatsServiceArgs)
	}{
		{"natsImage", func(a *envoyaws.NatsServiceArgs) { a.NatsImage = "example.registry/nats:latest" }},
		{"tailscaleImage", func(a *envoyaws.NatsServiceArgs) { a.TailscaleImage = "example.registry/tailscale:latest" }},
		{"syncAlways", func(a *envoyaws.NatsServiceArgs) { a.SyncAlways = true }},
		{"routePasswordSecretArn", func(a *envoyaws.NatsServiceArgs) { a.RoutePasswordSecretArn = nil }},
		{"waitForSteadyState", func(a *envoyaws.NatsServiceArgs) { a.WaitForSteadyState = pulumi.BoolRef(false) }},
		{"serverArgs", func(a *envoyaws.NatsServiceArgs) {
			a.ServerArgs = append(a.ServerArgs, "--server_name="+a.TailnetHostname+"-1")
		}},
	} {
		t.Run(row.field, func(t *testing.T) {
			args := clusterNatsArgs()
			row.change(args)
			m, _, err := run(t, args, true)
			require.ErrorContains(t, err, row.field)
			require.Equal(t, []string{awsProviderType}, m.Types())
		})
	}
}

func TestNatsServiceSingleMemberWithoutAFileStoreLimitKeepsTheServersDefault(t *testing.T) {
	upgraded := exampleArgs()
	require.Equal(t, 1, *upgraded.NatsReplicas)
	require.Nil(t, upgraded.MaxFileStoreGb)
	command := natsCommand(t, upgraded)[0].(string)
	require.Contains(t, command, "jetstream {\n  store_dir: \"/data\"\n  max_memory_store: 1\n}\n", "a single member upgraded in place from an unbounded store keeps the server's default limit")
	require.NotContains(t, command, "max_file_store")

	capped := exampleArgs()
	capped.MaxFileStoreGb = pulumi.IntRef(2)
	require.Contains(t, natsCommand(t, capped)[0].(string), "jetstream {\n  store_dir: \"/data\"\n  max_file_store: 2147483648\n  max_memory_store: 1\n}\n", "a given limit is still written for a single member")
}

func TestNatsServiceRefusesAFileStoreLimitOfZeroBeforeRegistering(t *testing.T) {
	for _, row := range []struct {
		name string
		args *envoyaws.NatsServiceArgs
	}{{"single member", exampleArgs()}, {"cluster", clusterNatsArgs()}} {
		t.Run(row.name, func(t *testing.T) {
			row.args.MaxFileStoreGb = pulumi.IntRef(0)
			requireInputError(t, row.args.Validate(), "maxFileStoreGb")
			m, _, err := run(t, row.args, true)
			require.ErrorContains(t, err, "maxFileStoreGb")
			require.Equal(t, []string{awsProviderType}, m.Types())
		})
	}
}

func TestNatsServiceBoundsStreamMaxBytesByTheMembersFileStoreLimit(t *testing.T) {
	unbounded := exampleArgs()
	unbounded.StreamMaxBytes = pulumi.IntRef(20 << 30)
	require.NoError(t, unbounded.Validate(), "a single member without maxFileStoreGb has no limit for streamMaxBytes to stay below")

	capped := exampleArgs()
	capped.StreamMaxBytes, capped.MaxFileStoreGb = pulumi.IntRef(20<<30), pulumi.IntRef(20)
	requireInputError(t, capped.Validate(), "streamMaxBytes")

	cluster := clusterNatsArgs()
	cluster.StreamMaxBytes = pulumi.IntRef(9 << 30)
	requireInputError(t, cluster.Validate(), "streamMaxBytes")
	cluster.StreamMaxBytes = pulumi.IntRef(9<<30 - 1)
	require.NoError(t, cluster.Validate(), "a cluster member without maxFileStoreGb keeps the 9 GiB default")
}

func TestNatsServiceRoutePasswordRefusalNamesTheSingleMemberUpgrade(t *testing.T) {
	cluster := clusterNatsArgs()
	cluster.RoutePasswordSecretArn = nil
	err := cluster.Validate()
	requireInputError(t, err, "routePasswordSecretArn")
	require.ErrorContains(t, err, "natsReplicas: 1")

	upgrade := clusterNatsArgs()
	upgrade.RoutePasswordSecretArn, upgrade.NatsReplicas = nil, pulumi.IntRef(1)
	require.NoError(t, upgrade.Validate(), "the remedy the refusal names")

	withPassword := clusterNatsArgs()
	withPassword.NatsReplicas = pulumi.IntRef(1)
	err = withPassword.Validate()
	requireInputError(t, err, "routePasswordSecretArn")
	require.ErrorContains(t, err, "routePasswordSecretArn requires clustered NATS")
}

func TestNatsServiceKeepsASingleMembersLegacyServerName(t *testing.T) {
	for _, given := range [][]string{{"-n", "legacy_hub"}, {"--server_name=legacy_hub"}} {
		t.Run(strings.Join(given, " "), func(t *testing.T) {
			args := exampleArgs()
			args.ServerArgs = append(args.ServerArgs, given...)
			require.NoError(t, args.Validate())
			require.Contains(t, natsCommand(t, args)[0].(string), "\nserver_name: \"legacy_hub\"\n")
		})
	}
	t.Run("a cluster member's name stays a DNS name", func(t *testing.T) {
		args := clusterNatsArgs()
		args.ServerArgs = append(args.ServerArgs, "--server_name=legacy_hub")
		requireInputError(t, args.Validate(), "primaryServerName")
		m, _, err := run(t, args, true)
		require.ErrorContains(t, err, "primaryServerName")
		require.Equal(t, []string{awsProviderType}, m.Types())
	})
}

const (
	topologyJobImage = "example.registry/envoy@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	topologySeedArn  = "arn:aws:secretsmanager:example-region-1:000000000000:secret:example/topology-Ab12Cd"
)

func boundedTopologyStore(t *testing.T) (string, int64) {
	t.Helper()
	var name string
	var size int64
	for _, row := range topology.Declared() {
		if limit := row.Config().MaxBytes; limit > 1<<30 && (size == 0 || limit < size) {
			name, size = row.Name(), limit
		}
	}
	require.NotZero(t, size, "a declared store with a byte limit above 1 GiB")
	return name, size
}

func topologyNatsArgs(store string, storeGb int64, credential envoyaws.NatsTopologyArgs) *envoyaws.NatsServiceArgs {
	args := clusterNatsArgs()
	args.MaxFileStoreGb = pulumi.IntRef(int(storeGb))
	credential.Image, credential.Stores = topologyJobImage, []string{store}
	args.Topology = &credential
	return args
}

func TestNatsServiceTopologyNeedsItsStoresBelowTheFileStoreLimit(t *testing.T) {
	store, size := boundedTopologyStore(t)
	seed := envoyaws.NatsTopologyArgs{SeedSecretArn: pulumi.String(topologySeedArn)}
	requireInputError(t, topologyNatsArgs(store, (size-1)>>30, seed).Validate(), "topology.stores")
	require.NoError(t, topologyNatsArgs(store, (2*size)>>30+1, seed).Validate())
}

func TestNatsServiceRefusesAStaticTopologySeedBesideOperatorMadeStreams(t *testing.T) {
	store, size := boundedTopologyStore(t)
	withCallout := func(operatorMade bool, credential envoyaws.NatsTopologyArgs) *envoyaws.NatsServiceArgs {
		args := topologyNatsArgs(store, (2*size)>>30+1, credential)
		args.Authorization = &envoyaws.AuthorizationArgs{
			Users:               []envoyaws.UserArgs{authServiceUser()},
			Callout:             &envoynats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
			StreamsOperatorMade: operatorMade,
		}
		return args
	}
	seed := envoyaws.NatsTopologyArgs{SeedSecretArn: pulumi.String(topologySeedArn)}
	err := withCallout(true, seed).Validate()
	requireInputError(t, err, "topology.seedSecretArn")
	require.ErrorContains(t, err, "use topology.natsAudience with topology.taskRoleArn")

	role := envoyaws.NatsTopologyArgs{NatsAudience: "fixture-topology", TaskRoleArn: pulumi.String("arn:aws:iam::000000000000:role/example-topology")}
	require.NoError(t, withCallout(true, role).Validate(), "the remedy the refusal names")
	require.NoError(t, withCallout(false, seed).Validate(), "a static seed beside a callout that leaves stream creation to static users")
}

func topologyJobOf(t *testing.T, args *envoyaws.NatsServiceArgs) map[string]any {
	t.Helper()
	m := newMocks()
	computed := m.Computed
	m.Computed = func(a pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(a)
		switch a.TypeToken {
		case ecsServiceType:
			id = "arn:aws:ecs:example-region-1:000000000000:service/example/" + a.Name
		case taskDefinitionType:
			out["arn"] = resource.NewProperty("arn:aws:ecs:example-region-1:000000000000:task-definition/" + a.Name + ":1")
		}
		return id, out
	}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		region, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
		if err != nil {
			return err
		}
		shell, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewNatsService(ctx, "example-nats", args, pulumi.Providers(region, shell))
		return err
	}))
	return containerDefinitions(t, childrenOf(t, m), "example-nats-topology-task")[0]
}

func TestTheTopologyJobAddsTheLanesItIsGiven(t *testing.T) {
	store, size := boundedTopologyStore(t)
	with := func(lanes ...string) *envoyaws.NatsServiceArgs {
		return topologyNatsArgs(store, (2*size)>>30+1, envoyaws.NatsTopologyArgs{SeedSecretArn: pulumi.String(topologySeedArn), AddLanes: lanes})
	}
	require.Nil(t, topologyJobOf(t, with())["environment"])
	require.Equal(t, []any{map[string]any{"name": "ENVOY_TOPOLOGY_ADD_LANES", "value": "notifications.envoy.list.*,notifications.envoy.notice.>"}},
		topologyJobOf(t, with("notifications.envoy.list.*", "notifications.envoy.notice.>"))["environment"])
	requireInputError(t, with("notifications.envoy.list.>").Validate(), "topology.addLanes")
}

func TestTheTopologyJobOfAHubWithOneServerMakesOneCopy(t *testing.T) {
	store, size := boundedTopologyStore(t)
	seed := envoyaws.NatsTopologyArgs{SeedSecretArn: pulumi.String(topologySeedArn)}
	three := topologyNatsArgs(store, (2*size)>>30+1, seed)
	require.NotContains(t, topologyJobOf(t, three)["command"].([]any)[0], "--copies")

	one := topologyNatsArgs(store, (2*size)>>30+1, seed)
	one.NatsReplicas, one.RoutePasswordSecretArn, one.SyncAlways = pulumi.IntRef(1), nil, true
	require.NoError(t, one.Validate())
	require.Contains(t, topologyJobOf(t, one)["command"].([]any)[0], " --copies 1 ")
	one.MaxFileStoreGb = nil
	requireInputError(t, one.Validate(), "topology.stores")
}

func TestNatsServiceRefusesAStaticTopologySeedOnHeldRender(t *testing.T) {
	store, size := boundedTopologyStore(t)
	withStaticSeed := func(held bool) *envoyaws.NatsServiceArgs {
		args := topologyNatsArgs(store, (2*size)>>30+1, envoyaws.NatsTopologyArgs{
			SeedSecretArn: pulumi.String(topologySeedArn),
		})
		args.Authorization = &envoyaws.AuthorizationArgs{
			HeldRender: held,
			Users: []envoyaws.UserArgs{{
				Name:      "example-topology",
				NKey:      "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG",
				HasSeed:   true,
				Publish:   &envoynats.RulesArgs{Allow: []string{"$JS.API.STREAM.CREATE." + store}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX_envoy._topology.>"}},
			}},
		}
		return args
	}
	t.Run("release_static_seed", func(t *testing.T) {
		require.NoError(t, withStaticSeed(false).Validate())
	})
	t.Run("held_static_seed", func(t *testing.T) {
		err := withStaticSeed(true).Validate()
		requireInputError(t, err, "topology.seedSecretArn")
		require.ErrorContains(t, err, "authorization.heldRender")
		require.ErrorContains(t, err, "topology.natsAudience with topology.taskRoleArn")
	})
	t.Run("held_role_token", func(t *testing.T) {
		args := topologyNatsArgs(store, (2*size)>>30+1, envoyaws.NatsTopologyArgs{
			NatsAudience: "fixture-topology",
			TaskRoleArn:  pulumi.String("arn:aws:iam::000000000000:role/example-topology"),
		})
		args.Authorization = &envoyaws.AuthorizationArgs{
			Users:               []envoyaws.UserArgs{authServiceUser()},
			Callout:             &envoynats.AuthCalloutArgs{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
			HeldRender:          true,
			StreamsOperatorMade: true,
		}
		require.NoError(t, args.Validate())
	})
}
