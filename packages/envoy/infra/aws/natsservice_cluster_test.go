package aws_test

import (
	"encoding/json"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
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

	// These addresses and mounts come from the released single-task component.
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

	for _, member := range []struct{ service, task, fileSystem, accessPoint string }{
		{"example-nats-service", "example-nats-task", "example-nats-efs", "example-nats-efs-ap"},
		{"example-nats-1-service", "example-nats-1-task", "example-nats-1-efs", "example-nats-1-efs-ap"},
		{"example-nats-2-service", "example-nats-2-task", "example-nats-2-efs", "example-nats-2-efs-ap"},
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
				HealthCheck  struct{ Command []string }
				PortMappings []struct{ ContainerPort int }
				Environment  []struct{ Name, Value string }
			}
			require.NoError(t, json.Unmarshal([]byte(children[member.task].Inputs["containerDefinitions"].StringValue()), &definitions))
			require.NotEmpty(t, definitions)
			require.Equal(t, "nats", definitions[0].Name)
			probe := definitions[0].HealthCheck.Command[1]
			require.Contains(t, probe, "http://127.0.0.1:8222/healthz?js-enabled-only=true", "cold boot cannot wait for the other members")
			require.Contains(t, probe, "elif [ -e /data/.envoy-cluster-healthy ]; then exit 1", "an established member must pass full local JetStream health")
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
