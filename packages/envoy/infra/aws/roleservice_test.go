package aws_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	bucketsSeedArn     = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/buckets"
	roleServiceRoleArn = "arn:aws:iam::000000000000:role/envoy/example-role-service-task"
)

func exampleRoleServiceArgs() *envoyaws.RoleServiceArgs {
	return &envoyaws.RoleServiceArgs{
		Image:                exampleDispatchImage,
		NatsUrls:             pulumi.StringArray{pulumi.String("nats://example-nats.internal.example:4222")},
		NatsAudience:         "envoy-nats",
		NatsServiceNames:     pulumi.ToStringArray([]string{"listener/example-machine", "dispatch/example-machine", "role-service/-"}),
		TaskRoleArn:          pulumi.String(roleServiceRoleArn),
		HubServiceArn:        pulumi.String("arn:aws:ecs:us-west-2:000000000000:service/example/example-nats"),
		HubFileSystemId:      pulumi.String("fs-example"),
		BrokerServiceName:    pulumi.String("agent-secrets-broker"),
		BucketsSeedSecretArn: pulumi.String(bucketsSeedArn),
		ClusterArn:           pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"),
		SubnetIds:            pulumi.StringArray{pulumi.String("subnet-a"), pulumi.String("subnet-b")},
		SecurityGroupId:      pulumi.String("sg-example"),
	}
}

func runRoleService(t *testing.T, args *envoyaws.RoleServiceArgs) (map[string]pulumitest.Registration, error) {
	t.Helper()
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		awsp, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		_, err = envoyaws.NewRoleService(ctx, "example-roles", args, pulumi.Providers(awsp, cmd))
		return err
	})
	if err != nil {
		return nil, err
	}
	return childrenOf(t, m), nil
}

func waitsOf(children map[string]pulumitest.Registration, name string) string {
	return strings.Join(children[name].RPC.GetDependencies(), " ") + " "
}

func TestRoleServiceProvisionsTheHubsBuckets(t *testing.T) {
	children, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	r := renderedTaskOf(t, children, "example-roles-provision-task")
	require.NotContains(t, r.inputs, "taskRoleArn", "the job calls no AWS API")
	require.Empty(t, r.volumes())
	require.Len(t, r.containers, 1)
	job := r.containers["provision"]
	require.Equal(t, []any{"/usr/local/bin/envoy-infra"}, job["entryPoint"])
	made := []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state", "envoy_private_projects"}
	want := []string{"buckets", "create", "--nats", "nats://example-nats.internal.example:4222", "--replicas", "1"}
	granted, _ := buckets.Grant()
	for _, bucket := range made {
		want = append(want, "--bucket", bucket)
		require.Contains(t, granted, "$JS.API.STREAM.CREATE.KV_"+bucket, "the hub's buckets user may make each bucket the job makes")
	}
	require.Equal(t, want, toStrings(job["command"]))
	require.Equal(t, []any{map[string]any{"name": "NATS_NKEY_SEED", "valueFrom": bucketsSeedArn}}, job["secrets"])
	read := inputsOf(t, children, "example-roles-provision-execution-buckets-seed-read")
	require.Equal(t, "example-roles-provision-execution-role-autonamed", read["role"], "the execution role, which injects the seed, reads it")
	require.Contains(t, read["policy"], bucketsSeedArn)
	for name, c := range children {
		if c.Type == "aws:iam/rolePolicy:RolePolicy" && name != "example-roles-provision-execution-buckets-seed-read" {
			require.NotContains(t, c.Inputs["policy"].StringValue(), bucketsSeedArn, "%s grants the buckets seed", name)
		}
	}
	require.Contains(t, inputsOf(t, children, "example-roles-provision")["triggers"], "fs-example", "a new hub store runs the job again")
}

func TestRoleServiceRunsAsItsOwnTaskRole(t *testing.T) {
	children, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	r := renderedTaskOf(t, children, "example-roles-task")
	require.Equal(t, roleServiceRoleArn, r.inputs["taskRoleArn"])
	require.Equal(t, "arn:example:role/example-roles-execution-role", r.inputs["executionRoleArn"])
	requireTokenFromItsOwnWriter(t, r, "role-service", "envoy-nats")
	require.Equal(t, map[string]string{
		"NATS_URLS":                 "nats://example-nats.internal.example:4222",
		"ENVOY_ALLOW_REMOTE_NATS":   "1",
		"NATS_SERVICE_TOKEN_FILE":   "/run/envoy-nats-token/token",
		"ENVOY_ROLE_LISTEN_ADDR":    ":9040",
		"ENVOY_ROLE_TRUSTED_SCOPES": `[{"kind":"dispatch","identity":"example-machine","scope":{"approve_only":false,"binding_generation":0,"owner":"","projects":[],"read_only":false,"scope":"all"}}]`,
	}, r.env("role-service"))
	service := r.containers["role-service"]
	require.Equal(t, []any{"/usr/local/bin/envoy-role-service"}, service["entryPoint"])
	require.Equal(t, exampleDispatchImage, service["image"])
	require.Equal(t, []any{map[string]any{"containerPort": 9040.0, "protocol": "tcp"}}, service["portMappings"])
	require.Equal(t, []any{"CMD-SHELL", "curl -sf http://127.0.0.1:9040/readyz || exit 1"}, service["healthCheck"].(map[string]any)["command"],
		"a deployment is steady once the service serves sends")
	role, statement := identityPolicyOf(t, children, "example-roles-sts-identity-token")
	require.Equal(t, "example-role-service-task", role, "the writer's grant is on the task role the service is given")
	requireTheCalloutsAudienceAlone(t, statement, "envoy-nats")
	inputs := inputsOf(t, children, "example-roles-service")
	require.Equal(t, 1.0, inputs["desiredCount"])
	require.Equal(t, true, inputs["waitForSteadyState"])
	require.Equal(t, map[string]any{
		"assignPublicIp": false, "securityGroups": []any{"sg-example"}, "subnets": []any{"subnet-a", "subnet-b"},
	}, inputs["networkConfiguration"])
}

func TestRoleServiceRefusesWhatItCannotRun(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(a *envoyaws.RoleServiceArgs)
	}{
		{"no auth service's names", "natsServiceNames", func(a *envoyaws.RoleServiceArgs) { a.NatsServiceNames = nil }},
		{"no task role", "taskRoleArn", func(a *envoyaws.RoleServiceArgs) { a.TaskRoleArn = nil }},
		{"no hub to wait for", "hubServiceArn", func(a *envoyaws.RoleServiceArgs) { a.HubServiceArn = nil }},
		{"no hub store", "hubFileSystemId", func(a *envoyaws.RoleServiceArgs) { a.HubFileSystemId = nil }},
		{"no auth service to wait for", "brokerServiceName", func(a *envoyaws.RoleServiceArgs) { a.BrokerServiceName = nil }},
		{"no buckets user's seed", "bucketsSeedSecretArn", func(a *envoyaws.RoleServiceArgs) { a.BucketsSeedSecretArn = nil }},
		{"no subnet", "subnetIds", func(a *envoyaws.RoleServiceArgs) { a.SubnetIds = nil }},
		{"an audience STS cannot take", "natsAudience", func(a *envoyaws.RoleServiceArgs) { a.NatsAudience = "" }},
		{"an image by tag", "image", func(a *envoyaws.RoleServiceArgs) { a.Image = "example.registry/envoy:latest" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleRoleServiceArgs()
			row.edit(args)
			_, err := runRoleService(t, args)
			requireInputError(t, err, row.input)
		})
	}
}

func TestConstructTakesTheRoleServicesInputsFromAnotherResource(t *testing.T) {
	for _, row := range []struct {
		name    string
		subnets property.Value
		preview bool
	}{
		{"known", wholeSubnetList(false), false},
		{"not known until the update", property.New(property.Computed).WithDependencies([]resource.URN{upstream}), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := constructWithSubnets(t, "envoy-infra:aws:RoleService", "example-roles", *exampleRoleServiceArgs(), row.subnets, row.preview)
			require.NoError(t, err)
			for _, child := range m.Registrations() {
				if child.Name == "example-roles-service" || child.Name == "example-roles-provision" {
					require.Contains(t, child.RPC.GetDependencies(), string(upstream), child.Name)
				}
			}
		})
	}
}

// TestEachAWSServiceIsAdmittedAsItsOwnTaskRole renders the listener, Dispatch and the role service each with the task
// role the program made for it, and the auth service naming them: each kind's entry names the role its own task runs
// as, and no two services share one.
func TestEachAWSServiceIsAdmittedAsItsOwnTaskRole(t *testing.T) {
	listenerArgs := exampleListenerArgs()
	noWebhooks(listenerArgs)
	throughTheAuthService(listenerArgs, "listener/example-machine").TaskRoleArn = pulumi.String(listenerRoleArn)
	listener, _ := runListenerOK(t, listenerArgs)
	dispatchArgs := minimalDispatchArgs()
	dispatchArgs.NatsAudience, dispatchArgs.TaskRoleArn = "envoy-nats", pulumi.String(dispatchRoleArn)
	dispatch, err := runDefaultDispatch(t, dispatchArgs)
	require.NoError(t, err)
	roles, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	runs := map[string]any{
		"listener":     renderedTaskOf(t, listener, "example-listener-task").inputs["taskRoleArn"],
		"dispatch":     renderedTaskOf(t, dispatch, "dispatch-task").inputs["taskRoleArn"],
		"role-service": renderedTaskOf(t, roles, "example-roles-task").inputs["taskRoleArn"],
	}
	broker, err := runDefaultBroker(t, natsBrokerArgs())
	require.NoError(t, err)
	seen := map[any]string{}
	for _, entry := range strings.Fields(renderedTaskOf(t, broker, "agent-secrets-broker-task").env("agent-secrets-broker")["BROKER_NATS_SERVICES"]) {
		head, account, _ := strings.Cut(entry, "=")
		kind, _, _ := strings.Cut(head, "/")
		require.Equal(t, runs[kind], account, "the %s entry names the role %s's task runs as", kind, kind)
		other, twice := seen[account]
		require.False(t, twice, "%s and %s share the principal %s", kind, other, account)
		seen[account] = kind
	}
	require.Len(t, seen, len(runs))

	shared := natsBrokerArgs()
	shared.NatsServices[1].RoleArn = pulumi.String(listenerRoleArn)
	_, err = runDefaultBroker(t, shared)
	require.ErrorContains(t, err, "give each service a task role of its own", "an auth service listing one role for two services is refused")
}

// TestTheHubsClientsStartAfterTheBucketsAndTheAuthService wires the five components as aws-roles.md does: the buckets
// are made once the hub and the auth service are steady, and each client of the hub starts once they are made.
func TestTheHubsClientsStartAfterTheBucketsAndTheAuthService(t *testing.T) {
	m := wiredMocks(t)
	m.ProviderVersions = newMocks().ProviderVersions
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		awsp, err := newAWSProvider(ctx)
		if err != nil {
			return err
		}
		cmd, err := command.NewProvider(ctx, "example-command", nil)
		if err != nil {
			return err
		}
		rnd, err := random.NewProvider(ctx, "example-random", nil)
		if err != nil {
			return err
		}
		opts := pulumi.Providers(awsp, cmd, rnd)
		hubArgs := calloutNatsService()
		hubArgs.BucketsNkey = keyBuckets
		hub, err := envoyaws.NewNatsService(ctx, "example-nats", hubArgs, opts)
		if err != nil {
			return err
		}
		brokerArgs := natsBrokerArgs()
		brokerArgs.NatsUrls = pulumi.StringArray{hub.InternalUrl}
		broker, err := envoyaws.NewSecretsBroker(ctx, "agent-secrets", brokerArgs, opts)
		if err != nil {
			return err
		}
		args := exampleRoleServiceArgs()
		args.NatsUrls = pulumi.StringArray{hub.InternalUrl}
		args.HubServiceArn, args.HubFileSystemId, args.BrokerServiceName, args.NatsServiceNames = hub.ServiceArn, hub.EfsId, broker.ServiceName, broker.NatsServiceNames
		roles, err := envoyaws.NewRoleService(ctx, "example-roles", args, opts)
		if err != nil {
			return err
		}
		listenerArgs := exampleListenerArgs()
		noWebhooks(listenerArgs)
		throughTheAuthService(listenerArgs).TaskRoleArn = pulumi.String(listenerRoleArn)
		listenerArgs.NatsServiceNames = broker.NatsServiceNames
		listenerArgs.NatsProvisioned = roles.NatsProvisioned
		if _, err := envoyaws.NewWebhookListener(ctx, "example-listener", listenerArgs, opts); err != nil {
			return err
		}
		dispatchArgs := minimalDispatchArgs()
		dispatchArgs.NatsProvisioned = roles.NatsProvisioned
		_, err = envoyaws.NewDispatch(ctx, "dispatch", dispatchArgs, opts)
		return err
	}))
	children := childrenOf(t, m)
	for _, name := range []string{"example-nats-service", "agent-secrets-broker-service"} {
		require.Equal(t, true, inputsOf(t, children, name)["waitForSteadyState"], name)
		require.Contains(t, waitsOf(children, "example-roles-provision"), "::"+name+" ", "the job runs against a hub and an auth service that serve")
	}
	for _, name := range []string{"example-roles-service", "example-listener-service", "dispatch-service"} {
		require.Contains(t, waitsOf(children, name), "::example-roles-provision ", name)
	}
	for _, name := range []string{"example-listener-service", "dispatch-service"} {
		require.NotContains(t, waitsOf(children, name), "::example-roles-service ", "%s waits for the buckets alone", name)
	}
}
