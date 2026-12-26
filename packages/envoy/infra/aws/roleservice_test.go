package aws_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	authorityEndpoint = "agent-secrets.cluster-test.us-west-2.rds.amazonaws.com"
	bucketsSeedArn    = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/nats/buckets"
	roleRuntimeArn    = "arn:aws:iam::000000000000:role/envoy/example-role-service-task"
)

func exampleRoleServiceArgs() *envoyaws.RoleServiceArgs {
	return &envoyaws.RoleServiceArgs{
		Image:                    exampleDispatchImage,
		NatsUrls:                 pulumi.StringArray{pulumi.String("nats://example-nats.internal.example:4222")},
		NatsAudience:             "envoy-nats",
		TaskRoleArn:              pulumi.String(roleRuntimeArn),
		ProvisionTaskRoleArn:     pulumi.String(provisionRoleArn),
		AuthorityEndpoint:        pulumi.String(authorityEndpoint),
		AuthorityResourceId:      pulumi.String("cluster-ABC"),
		AuthoritySecurityGroupId: pulumi.String("sg-authority"),
		HubFileSystemId:          pulumi.String("fs-example"),
		ClusterArn:               pulumi.String("arn:aws:ecs:us-west-2:000000000000:cluster/example"),
		SubnetIds:                []pulumi.StringInput{pulumi.String("subnet-a"), pulumi.String("subnet-b")},
		SecurityGroupId:          pulumi.String("sg-example"),
		BucketsSeedSecretArn:     pulumi.String(bucketsSeedArn),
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

func TestRoleServiceProvisionsAsItsOwnTaskRole(t *testing.T) {
	children, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	r := renderedTaskOf(t, children, "example-roles-provision-task")
	require.Equal(t, provisionRoleArn, r.inputs["taskRoleArn"])
	require.Contains(t, r.volumes(), "nats-token")
	writer := r.containers["nats-token-writer"]
	require.Equal(t, false, writer["essential"], "the task ends when its job does, not when its writer is stopped")
	require.Equal(t, "/usr/local/bin/envoy-identity sts --audience envoy-nats --token-file /run/envoy-nats-token/token",
		strings.Join(append(toStrings(writer["entryPoint"]), toStrings(writer["command"])...), " "))
	job := r.containers["provision"]
	require.Equal(t, []any{map[string]any{"containerName": "nats-token-writer", "condition": "HEALTHY"}}, job["dependsOn"],
		"the job starts once its writer reports a token")
	require.Equal(t, true, mountsOf(job)["nats-token"]["readOnly"])
	script := toStrings(job["command"])[0]
	require.Equal(t, strings.Join([]string{
		`seed=$PROVISION_BUCKETS_NKEY_SEED; unset PROVISION_BUCKETS_NKEY_SEED`,
		`NATS_NKEY_SEED="$seed" envoy-infra buckets create --nats nats://example-nats.internal.example:4222 --replicas 1` +
			" --bucket envoy_interests --bucket envoy_roles --bucket envoy_sessions --bucket envoy_known_sessions --bucket envoy_ci_state",
		`unset seed`,
		"envoy-infra topology apply --servers nats://example-nats.internal.example:4222 --token-file /run/envoy-nats-token/token",
		"envoy-infra roles generation advance --object 'postgres://role_generation_provision@" + authorityEndpoint +
			":5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem' --recovery-id bootstrap --create-at 1",
	}, "\n"), script, "the buckets step alone holds the buckets user's seed, and the topology step alone the token")
	require.Equal(t, []any{map[string]any{"name": "PROVISION_BUCKETS_NKEY_SEED", "valueFrom": bucketsSeedArn}}, job["secrets"])
	for _, e := range job["environment"].([]any) {
		require.NotContains(t, e.(map[string]any)["name"], "NATS_", "the job's environment names no NATS credential")
	}
	read := inputsOf(t, children, "example-roles-provision-execution-buckets-seed-read")
	require.Equal(t, "example-roles-provision-execution-role-autonamed", read["role"], "the execution role, which injects the seed, reads it")
	require.Contains(t, read["policy"], bucketsSeedArn)
	for name, c := range children {
		if c.Type == "aws:iam/rolePolicy:RolePolicy" && name != "example-roles-provision-execution-buckets-seed-read" {
			require.NotContains(t, c.Inputs["policy"].StringValue(), bucketsSeedArn, "%s grants the buckets seed", name)
		}
	}
	role, statement := identityPolicyOf(t, children, "example-roles-provision-sts-identity-token")
	require.Equal(t, "example-provision-task", role, "the job's grant is on the task role it is given")
	requireTheCalloutsAudienceAlone(t, statement, "envoy-nats")
	role, statement = identityPolicyOf(t, children, "example-roles-provision-database-connect")
	require.Equal(t, "example-provision-task", role)
	require.Equal(t, "rds-db:connect", statement["Action"])
	require.True(t, strings.HasSuffix(statement["Resource"].(string), ":dbuser:cluster-ABC/role_generation_provision"),
		"the job signs in as its own database user alone: %v", statement["Resource"])
	triggers := inputsOf(t, children, "example-roles-provision")["triggers"].([]any)
	require.Contains(t, triggers, "fs-example", "a new hub store runs the job again")
	require.Contains(t, triggers, authorityEndpoint, "a new authority runs the job again")
	ingress := inputsOf(t, children, "example-roles-provision-authority-ingress-task")
	egress := inputsOf(t, children, "example-roles-provision-task-egress-authority")
	for rule, want := range map[string]map[string]any{
		"ingress": {"type": "ingress", "securityGroupId": "sg-authority", "sourceSecurityGroupId": "sg-example"},
		"egress":  {"type": "egress", "securityGroupId": "sg-example", "sourceSecurityGroupId": "sg-authority"},
	} {
		got := map[string]map[string]any{"ingress": ingress, "egress": egress}[rule]
		for key, value := range want {
			require.Equal(t, value, got[key], "%s rule's %s", rule, key)
		}
		require.Equal(t, 5432.0, got["fromPort"], "%s rule", rule)
		require.Equal(t, 5432.0, got["toPort"], "%s rule", rule)
	}
	waits := strings.Join(children["example-roles-provision"].RPC.GetDependencies(), " ")
	for _, rule := range []string{"example-roles-provision-authority-ingress-task", "example-roles-provision-task-egress-authority"} {
		require.Contains(t, waits, "::"+rule, "the job runs once the store admits it")
	}
}

func TestRoleServiceRunsAfterProvisioningWithoutMakingProvisioningWait(t *testing.T) {
	children, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	runtime := renderedTaskOf(t, children, "example-roles-task")
	provision := renderedTaskOf(t, children, "example-roles-provision-task")
	require.Equal(t, roleRuntimeArn, runtime.inputs["taskRoleArn"])
	require.NotEqual(t, provision.inputs["executionRoleArn"], runtime.inputs["executionRoleArn"])
	require.Equal(t, []any{"FARGATE"}, runtime.inputs["requiresCompatibilities"])
	require.Equal(t, []any{"/usr/local/bin/envoy-role-service"}, runtime.containers["role-service"]["entryPoint"])
	require.Equal(t, "postgres://role_generation_service@"+authorityEndpoint+":5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem",
		runtime.env("role-service")["ENVOY_ROLE_GENERATION_OBJECT"])
	require.NotContains(t, runtime.containers["role-service"], "secrets")
	require.Contains(t, runtime.volumes(), "nats-token")
	require.Equal(t, true, runtime.containers["nats-token-writer"]["essential"])
	service := inputsOf(t, children, "example-roles-service")
	require.Equal(t, "FARGATE", service["launchType"])
	require.Equal(t, 1.0, service["desiredCount"])
	network := service["networkConfiguration"].(map[string]any)
	require.Equal(t, false, network["assignPublicIp"])
	require.Equal(t, []any{"sg-example"}, network["securityGroups"])
	waits := strings.Join(children["example-roles-service"].RPC.GetDependencies(), " ")
	require.Contains(t, waits, "::example-roles-provision")
	require.Contains(t, waits, "::example-roles-provision-authority-ingress-task")
	require.Contains(t, waits, "::example-roles-provision-task-egress-authority")
	require.NotContains(t, strings.Join(children["example-roles-provision"].RPC.GetDependencies(), " "), "::example-roles-service")
	role, statement := identityPolicyOf(t, children, "example-roles-sts-identity-token")
	require.Equal(t, "example-role-service-task", role)
	requireTheCalloutsAudienceAlone(t, statement, "envoy-nats")
	role, statement = identityPolicyOf(t, children, "example-roles-database-connect")
	require.Equal(t, "example-role-service-task", role)
	require.Equal(t, "rds-db:connect", statement["Action"])
	require.True(t, strings.HasSuffix(statement["Resource"].(string), ":dbuser:cluster-ABC/role_generation_service"))
	for name, child := range children {
		if child.Type != "aws:iam/rolePolicy:RolePolicy" || name == "example-roles-provision-execution-buckets-seed-read" {
			continue
		}
		var policy map[string]any
		require.NoError(t, json.Unmarshal([]byte(child.Inputs["policy"].StringValue()), &policy))
		require.NotContains(t, child.Inputs["policy"].StringValue(), bucketsSeedArn)
	}
}

func TestRoleServiceRefusesWhatItCannotRun(t *testing.T) {
	for _, row := range []struct {
		name, input string
		edit        func(a *envoyaws.RoleServiceArgs)
	}{
		{"no task role", "provisionTaskRoleArn", func(a *envoyaws.RoleServiceArgs) { a.ProvisionTaskRoleArn = nil }},
		{"no runtime role", "taskRoleArn", func(a *envoyaws.RoleServiceArgs) { a.TaskRoleArn = nil }},
		{"shared runtime role", "taskRoleArn", func(a *envoyaws.RoleServiceArgs) { a.TaskRoleArn = a.ProvisionTaskRoleArn }},
		{"no hub store", "hubFileSystemId", func(a *envoyaws.RoleServiceArgs) { a.HubFileSystemId = nil }},
		{"no way to the authority", "authoritySecurityGroupId", func(a *envoyaws.RoleServiceArgs) { a.AuthoritySecurityGroupId = nil }},
		{"no buckets user's seed", "bucketsSeedSecretArn", func(a *envoyaws.RoleServiceArgs) { a.BucketsSeedSecretArn = nil }},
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

// TestEachAWSServiceIsAdmittedAsItsOwnTaskRole renders the listener, Dispatch, provisioner and runtime with separate
// task roles. Only the runtime's two CONNECT profiles share its principal.
func TestEachAWSServiceIsAdmittedAsItsOwnTaskRole(t *testing.T) {
	listenerArgs := exampleListenerArgs()
	noWebhooks(listenerArgs)
	listenerArgs.SeedSecretArn, listenerArgs.NatsAudience, listenerArgs.TaskRoleArn = nil, "envoy-nats", pulumi.String(listenerRoleArn)
	listener, _ := runListenerOK(t, listenerArgs)
	dispatchArgs := minimalDispatchArgs()
	dispatchArgs.NatsAudience, dispatchArgs.TaskRoleArn = "envoy-nats", pulumi.String(dispatchRoleArn)
	dispatch, err := runDefaultDispatch(t, dispatchArgs)
	require.NoError(t, err)
	roles, err := runRoleService(t, exampleRoleServiceArgs())
	require.NoError(t, err)
	runs := map[string]any{
		"listener":             renderedTaskOf(t, listener, "example-listener-task").inputs["taskRoleArn"],
		"dispatch":             renderedTaskOf(t, dispatch, "dispatch-task").inputs["taskRoleArn"],
		"topology":             renderedTaskOf(t, roles, "example-roles-provision-task").inputs["taskRoleArn"],
		"role-service-rpc":     renderedTaskOf(t, roles, "example-roles-task").inputs["taskRoleArn"],
		"role-service-storage": renderedTaskOf(t, roles, "example-roles-task").inputs["taskRoleArn"],
	}
	brokerArgs := natsBrokerArgs()
	brokerArgs.NatsServices = append(brokerArgs.NatsServices,
		envoyaws.SecretsBrokerNatsServiceArgs{Kind: "role-service-rpc", RoleArn: pulumi.String(roleRuntimeArn)},
		envoyaws.SecretsBrokerNatsServiceArgs{Kind: "role-service-storage", RoleArn: pulumi.String(roleRuntimeArn)},
	)
	broker, err := runDefaultBroker(t, brokerArgs)
	require.NoError(t, err)
	seen := map[any][]string{}
	for _, entry := range strings.Fields(renderedTaskOf(t, broker, "agent-secrets-broker-task").env("agent-secrets-broker")["BROKER_NATS_SERVICES"]) {
		head, account, _ := strings.Cut(entry, "=")
		kind, _, _ := strings.Cut(head, "/")
		require.Equal(t, runs[kind], account, "the %s entry names the role %s's task runs as", kind, kind)
		seen[account] = append(seen[account], kind)
	}
	require.Len(t, seen, 4, "four distinct task roles cover the five service entries")
	require.ElementsMatch(t, []string{"role-service-rpc", "role-service-storage"}, seen[roleRuntimeArn])

	shared := natsBrokerArgs()
	shared.NatsServices[1].RoleArn = pulumi.String(listenerRoleArn)
	_, err = runDefaultBroker(t, shared)
	require.ErrorContains(t, err, "give each service a task role of its own", "an auth service listing one role for two services is refused")
}
