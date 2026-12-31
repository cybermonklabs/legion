package aws_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func TestWebhookIntakeConstructUsesTheCertificateOutput(t *testing.T) {
	checkWebhookIntakeConstruct(t, "", "")
}

func TestWebhookIntakeConstructScopesSigningKeys(t *testing.T) {
	const githubKey = "arn:aws:kms:us-west-2:000000000000:key/4e043039-b4ba-48ce-8787-cc832ce719f2"
	const slackKey = "arn:aws:kms:us-west-2:000000000000:key/mrk-086f91f4f0214b4db417f32ba4d53174"
	t.Run("GitHub only", func(t *testing.T) { checkWebhookIntakeConstruct(t, githubKey, "") })
	t.Run("Slack only", func(t *testing.T) { checkWebhookIntakeConstruct(t, "", slackKey) })
	t.Run("both", func(t *testing.T) { checkWebhookIntakeConstruct(t, githubKey, slackKey) })
}

func checkWebhookIntakeConstruct(t *testing.T, githubKey, slackKey string) {
	t.Helper()
	const certificate = "arn:aws:acm:us-west-2:000000000000:certificate/trial"
	const typ = "envoy-infra:aws:WebhookIntake"
	const listenerARN = "arn:aws:iam::000000000000:role/listener-path/listener"
	const resendARN = "arn:aws:iam::000000000000:role/resend-path/resend"
	const receiverName = "intake-http-task"
	const receiverARN = "arn:aws:iam::000000000000:role/workloads/intake-http-task"
	const executionName = "intake-startup-task"
	const executionARN = "arn:aws:iam::000000000000:role/workloads/intake-startup-task"
	const githubARN = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/github-abcdef"
	const slackARN = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/slack-uvwxyz"
	const queueARN = "arn:aws:sqs:us-west-2:000000000000:"
	const queueURL = "https://sqs.us-west-2.amazonaws.com/000000000000/"
	const ci = "check-runs-2396"
	const other = "push-and-slack-5801"
	const failed = "terminal-deliveries-4925"
	const rolePath = "/workloads/"
	const rolePrefix = "intake-"
	const boundary = "arn:aws:iam::000000000000:policy/workloads-boundary"
	const rolePolicyType = "aws:iam/rolePolicy:RolePolicy"
	const queueType = "aws:sqs/queue:Queue"

	queueNames := map[string]string{"example-intake-ci": ci, "example-intake-other": other, "example-intake-failed": failed}
	m := newMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		switch args.TypeToken {
		case queueType:
			name := queueNames[args.Name]
			return "", resource.PropertyMap{
				"name": resource.NewProperty(name),
				"arn":  resource.NewProperty(queueARN + name),
				"url":  resource.NewProperty(queueURL + name),
			}
		case roleType:
			switch args.Name {
			case "example-intake-task-role":
				return receiverName, resource.PropertyMap{"name": resource.NewProperty(receiverName), "arn": resource.NewProperty(receiverARN)}
			case "example-intake-execution-role":
				return executionName, resource.PropertyMap{"name": resource.NewProperty(executionName), "arn": resource.NewProperty(executionARN)}
			}
			return computed(args)
		case "aws:lb/loadBalancer:LoadBalancer", "aws:lb/targetGroup:TargetGroup":
			return "", resource.PropertyMap{
				"arn":       resource.NewProperty("arn:aws:elasticloadbalancing:us-west-2:000000000000:" + args.Name),
				"arnSuffix": resource.NewProperty(args.Name + "/revision"),
				"dnsName":   resource.NewProperty("alb.example.com"),
			}
		case rolePolicyType, "aws:cloudwatch/eventRule:EventRule":
			return "", resource.PropertyMap{"name": resource.NewProperty(args.Name + "-physical")}
		case logGroupType:
			return "", resource.PropertyMap{"arn": resource.NewProperty("arn:aws:logs:us-west-2:000000000000:log-group:" + args.Inputs["name"].StringValue())}
		default:
			return computed(args)
		}
	}
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token == "aws:index/getPartition:getPartition" {
			return resource.PropertyMap{"partition": resource.NewProperty("aws"), "dnsSuffix": resource.NewProperty("amazonaws.com")}, nil
		}
		if args.Token == "aws:iam/getRole:getRole" {
			if !strings.HasPrefix(args.Provider, providerURN+"::") {
				return nil, fmt.Errorf("IAM role lookup used provider %q", args.Provider)
			}
			name := args.Args["name"].StringValue()
			role, ok := map[string]string{"listener": listenerARN, "resend": resendARN}[name]
			if !ok {
				return nil, fmt.Errorf("unexpected IAM role lookup %q", name)
			}
			return resource.PropertyMap{"arn": resource.NewProperty(role)}, nil
		}
		return mockAnswer(args)
	}
	in := map[string]property.Value{
		"image":          property.New("000000000000.dkr.ecr.us-west-2.amazonaws.com/example/receiver@sha256:" + strings.Repeat("a", 64)),
		"hostname":       property.New("webhook.example.com"),
		"certificateArn": fromUpstream(certificate), "vpcId": property.New("vpc-example"),
		"publicSubnetIds":        property.New(property.NewArray([]property.Value{property.New("subnet-public-a"), property.New("subnet-public-b")})),
		"subnetIds":              property.New(property.NewArray([]property.Value{property.New("subnet-private-a"), property.New("subnet-private-b")})),
		"clusterArn":             property.New("arn:aws:ecs:us-west-2:000000000000:cluster/trial"),
		"githubWebhookSecretArn": property.New(githubARN),
		"slackSigningSecretArn":  property.New(slackARN),
		"listenerRoleName":       property.New("listener"), "resendRoleName": property.New("resend"),
		"listenerServiceName": property.New("listener-service"), "listenerLogGroupName": property.New("/ecs/listener"),
		"pagerTopicArn": property.New("arn:aws:sns:us-west-2:000000000000:page"), "warningTopicArn": property.New("arn:aws:sns:us-west-2:000000000000:warn"),
		"failedTopicArn": property.New("arn:aws:sns:us-west-2:000000000000:failed"),
		"iamPath":        property.New(rolePath), "namePrefix": property.New(rolePrefix), "permissionsBoundaryArn": property.New(boundary),
	}
	if githubKey != "" {
		in["githubWebhookSecretKeyArn"] = fromUpstream(githubKey)
	}
	if slackKey != "" {
		in["slackSigningSecretKeyArn"] = fromUpstream(slackKey)
	}
	result, err := pulumitest.Construct(t, m, typ, "example-intake", in, false, map[tokens.Package]p.ProviderReference{
		"aws": {Urn: resource.URN(providerURN), ID: "example-aws-id"},
	})
	require.NoError(t, err)
	listener := m.One(t, "aws:lb/listener:Listener")
	require.Equal(t, certificate, listener.Inputs["certificateArn"].StringValue())
	require.Contains(t, listener.RPC.GetPropertyDependencies()["certificateArn"].GetUrns(), string(upstream))
	for name, child := range childrenOf(t, m) {
		require.True(t, strings.HasPrefix(child.RPC.GetProvider(), providerURN+"::"), "%s uses the explicit AWS provider", name)
	}
	for output, name := range map[string]string{
		"listenerCi": ci, "listenerOther": other, "failedWrite": failed,
		"failedRead": failed, "resendCi": ci, "resendOther": other,
	} {
		require.Equal(t, queueURL+name, result.State.Get(output).AsString(), output)
	}
	require.Equal(t, receiverARN, result.State.Get("receiverTaskRoleArn").AsString())

	read := []any{"sqs:ReceiveMessage", "sqs:ChangeMessageVisibility", "sqs:DeleteMessage"}
	send := []any{"sqs:SendMessage"}
	for _, lane := range []struct {
		logicalName, reader string
		publishers          []any
	}{
		{"example-intake-ci", listenerARN, []any{receiverARN, resendARN}},
		{"example-intake-other", listenerARN, []any{receiverARN, resendARN}},
		{"example-intake-failed", resendARN, []any{listenerARN}},
	} {
		queue := m.Named(t, queueType, lane.logicalName)
		require.Contains(t, queue.Inputs, resource.PropertyKey("policy"), "%s must get its data policy at creation", lane.logicalName)
		require.EqualValues(t, 1048576, queue.Inputs["maxMessageSize"].NumberValue())
		require.EqualValues(t, 1209600, queue.Inputs["messageRetentionSeconds"].NumberValue())
		require.NotContains(t, queue.Inputs, resource.PropertyKey("redrivePolicy"))
		denyExcept := func(actions, principals []any) intakePolicyStatement {
			return intakePolicyStatement{
				Effect: "Deny", Principal: "*", Action: actions, Resource: "*",
				Condition: map[string]map[string]any{"ArnNotEquals": {"aws:PrincipalArn": principals}},
			}
		}
		require.ElementsMatch(t, []intakePolicyStatement{
			denyExcept(read, []any{lane.reader}),
			denyExcept(send, lane.publishers),
		}, intakePolicyStatements(t, queue), lane.logicalName)
	}
	require.NotContains(t, m.Types(), "aws:sqs/queuePolicy:QueuePolicy")

	for _, role := range []string{"example-intake-task-role", "example-intake-execution-role"} {
		registration := m.Named(t, roleType, role)
		require.Equal(t, rolePath, registration.Inputs["path"].StringValue())
		require.Equal(t, rolePrefix, registration.Inputs["namePrefix"].StringValue())
		require.Equal(t, boundary, registration.Inputs["permissionsBoundary"].StringValue())
		require.ElementsMatch(t, []string{"namePrefix", "path"}, registration.RPC.GetIgnoreChanges())
		require.NotContains(t, registration.Inputs, resource.PropertyKey("inlinePolicies"))
		require.NotContains(t, registration.Inputs, resource.PropertyKey("managedPolicyArns"))
	}

	task := m.One(t, taskDefinitionType)
	require.Equal(t, receiverARN, task.Inputs["taskRoleArn"].StringValue())
	require.Equal(t, executionARN, task.Inputs["executionRoleArn"].StringValue())
	parent := resource.URN(task.RPC.GetParent())
	queueDependencies := task.RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns()
	for logicalName := range queueNames {
		urn := resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), queueType, logicalName)
		if logicalName != "example-intake-failed" {
			require.Contains(t, queueDependencies, string(urn), "receiver task waits for the work queue and its policy")
		}
	}
	for _, name := range []string{"example-intake-execution", "example-intake-receiver-queues"} {
		urn := resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), rolePolicyType, name)
		require.Contains(t, task.RPC.GetDependencies(), string(urn), "receiver task waits for %s", name)
	}
	var containers []struct {
		Name             string
		Environment      []struct{ Name, Value string }
		Secrets          []struct{ Name, ValueFrom string }
		PortMappings     []struct{ ContainerPort int }
		LogConfiguration struct {
			LogDriver string
			Options   map[string]string
		}
	}
	require.NoError(t, json.Unmarshal([]byte(task.Inputs["containerDefinitions"].StringValue()), &containers))
	require.Len(t, containers, 1)
	container := containers[0]
	require.Len(t, container.PortMappings, 1)
	port := container.PortMappings[0].ContainerPort
	require.Positive(t, port)
	target := m.One(t, "aws:lb/targetGroup:TargetGroup")
	require.EqualValues(t, port, target.Inputs["port"].NumberValue())
	service := m.One(t, ecsServiceType)
	balancers := service.Inputs["loadBalancers"].ArrayValue()
	require.Len(t, balancers, 1)
	balancer := balancers[0].ObjectValue()
	require.EqualValues(t, port, balancer["containerPort"].NumberValue())
	require.Equal(t, container.Name, balancer["containerName"].StringValue())
	_, targetOutputs := m.Computed(pulumi.MockResourceArgs{TypeToken: target.Type, Name: target.Name, Inputs: target.Inputs})
	require.Equal(t, targetOutputs["arn"].StringValue(), balancer["targetGroupArn"].StringValue())
	require.ElementsMatch(t, []struct{ Name, Value string }{
		{"ENVOY_INTAKE_QUEUE_CI", queueURL + ci},
		{"ENVOY_INTAKE_QUEUE_OTHER", queueURL + other},
		{"ENVOY_INTAKE_LISTEN", ":" + strconv.Itoa(port)},
	}, container.Environment)
	require.ElementsMatch(t, []struct{ Name, ValueFrom string }{
		{"ENVOY_GITHUB_WEBHOOK_SECRET", githubARN},
		{"ENVOY_SLACK_SIGNING_SECRET", slackARN},
	}, container.Secrets)

	require.Equal(t, "awslogs", container.LogConfiguration.LogDriver)
	logGroup := m.Named(t, logGroupType, "example-intake-receiver-logs")
	require.Equal(t, logGroup.Inputs["name"].StringValue(), container.LogConfiguration.Options["awslogs-group"])
	_, logOutputs := m.Computed(pulumi.MockResourceArgs{TypeToken: logGroup.Type, Name: logGroup.Name, Inputs: logGroup.Inputs})
	prefix := container.LogConfiguration.Options["awslogs-stream-prefix"]
	require.NotEmpty(t, prefix)
	logStreams := logOutputs["arn"].StringValue() + ":log-stream:" + prefix + "/*"

	registrations := m.Registrations()
	runtime, _ := intakeRoleGrants(t, registrations, receiverName)
	require.Len(t, runtime, 1, "the receiver's runtime role can only send events")
	require.ElementsMatch(t, []string{queueARN + ci, queueARN + other}, runtime["sqs:sendmessage"])
	execution, keyGrants := intakeRoleGrants(t, registrations, executionName)
	require.ElementsMatch(t, []string{githubARN, slackARN}, execution["secretsmanager:getsecretvalue"])
	for action, resources := range execution {
		if strings.HasPrefix(action, "secretsmanager:") {
			require.Equal(t, "secretsmanager:getsecretvalue", action)
		}
		if action != "ecr:getauthorizationtoken" && action != "logs:createlogstream" && action != "logs:putlogevents" {
			for _, arn := range resources {
				require.NotContains(t, arn, "*", action)
				require.NotContains(t, arn, "?", action)
			}
		}
	}
	require.Equal(t, []string{logStreams}, execution["logs:createlogstream"])
	require.Equal(t, []string{logStreams}, execution["logs:putlogevents"])
	require.Equal(t, []string{"arn:aws:ecr:us-west-2:000000000000:repository/example/receiver"}, execution["ecr:batchgetimage"])
	var wantKeys []intakePolicyStatement
	for _, fixture := range []struct{ key, secret string }{{githubKey, githubARN}, {slackKey, slackARN}} {
		if fixture.key == "" {
			continue
		}
		wantKeys = append(wantKeys, intakePolicyStatement{
			Effect: "Allow", Action: "kms:Decrypt", Resource: fixture.key,
			Condition: map[string]map[string]any{"StringEquals": {
				"kms:EncryptionContext:SecretARN": fixture.secret,
				"kms:ViaService":                  "secretsmanager.us-west-2.amazonaws.com",
			}},
		})
	}
	require.ElementsMatch(t, wantKeys, keyGrants, "only the execution role gets decrypt access for the supplied signing keys")
	if len(wantKeys) > 0 {
		policy := m.Named(t, rolePolicyType, "example-intake-execution")
		require.Contains(t, policy.RPC.GetPropertyDependencies()["policy"].GetUrns(), string(upstream), "signing key outputs reach the execution policy")
	}

	for _, actor := range []struct {
		policy, role string
		grants       []intakePolicyStatement
	}{
		{"example-intake-receiver-queues", receiverName, []intakePolicyStatement{
			{Effect: "Allow", Action: send, Resource: queueARN + ci},
			{Effect: "Allow", Action: send, Resource: queueARN + other},
		}},
		{"example-intake-listener-queues", "listener", []intakePolicyStatement{
			{Effect: "Allow", Action: read, Resource: queueARN + ci},
			{Effect: "Allow", Action: read, Resource: queueARN + other},
			{Effect: "Allow", Action: send, Resource: queueARN + failed},
		}},
		{"example-intake-resend-queues", "resend", []intakePolicyStatement{
			{Effect: "Allow", Action: send, Resource: queueARN + ci},
			{Effect: "Allow", Action: send, Resource: queueARN + other},
			{Effect: "Allow", Action: read, Resource: queueARN + failed},
		}},
	} {
		policy := m.Named(t, rolePolicyType, actor.policy)
		require.Equal(t, actor.role, policy.Inputs["role"].StringValue(), actor.policy)
		require.ElementsMatch(t, actor.grants, intakePolicyStatements(t, policy), actor.policy)
	}
}

type intakePolicyStatement struct {
	Effect      string
	Principal   string
	Action      any
	NotAction   any
	NotResource any
	Resource    any
	Condition   map[string]map[string]any
}

func intakePolicyStatements(t *testing.T, registration pulumitest.Registration) []intakePolicyStatement {
	t.Helper()
	var policy struct{ Statement []intakePolicyStatement }
	require.NoError(t, json.Unmarshal([]byte(registration.Inputs["policy"].StringValue()), &policy), registration.Name)
	return policy.Statement
}

func intakeRoleGrants(t *testing.T, registrations []pulumitest.Registration, role string) (map[string][]string, []intakePolicyStatement) {
	t.Helper()
	grants := make(map[string][]string)
	var keyGrants []intakePolicyStatement
	for _, registration := range registrations {
		switch registration.Type {
		case "aws:iam/rolePolicy:RolePolicy":
			if registration.Inputs["role"].StringValue() != role {
				continue
			}
			for _, statement := range intakePolicyStatements(t, registration) {
				require.Equal(t, "Allow", statement.Effect, registration.Name)
				require.Nil(t, statement.NotAction, registration.Name)
				require.Nil(t, statement.NotResource, registration.Name)
				for _, action := range intakePolicyStrings(t, statement.Action) {
					require.NotContains(t, action, "*", registration.Name)
					require.NotContains(t, action, "?", registration.Name)
					action = strings.ToLower(action)
					grants[action] = append(grants[action], intakePolicyStrings(t, statement.Resource)...)
					if action == "kms:decrypt" {
						keyGrants = append(keyGrants, statement)
					}
				}
			}
		case "aws:iam/rolePolicyAttachment:RolePolicyAttachment":
			require.NotEqual(t, role, registration.Inputs["role"].StringValue(), registration.Name)
		case "aws:iam/policyAttachment:PolicyAttachment":
			if roles := registration.Inputs["roles"]; roles.IsArray() {
				for _, attached := range roles.ArrayValue() {
					require.NotEqual(t, role, attached.StringValue(), registration.Name)
				}
			}
		case "aws:iam/rolePolicyAttachmentsExclusive:RolePolicyAttachmentsExclusive":
			require.NotEqual(t, role, registration.Inputs["roleName"].StringValue(), registration.Name)
		}
	}
	return grants, keyGrants
}

func intakePolicyStrings(t *testing.T, value any) []string {
	t.Helper()
	if text, ok := value.(string); ok {
		return []string{text}
	}
	items, ok := value.([]any)
	require.True(t, ok, "IAM policy member must be a string or a list of strings: %v", value)
	values := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		require.True(t, ok, "IAM policy member must be a string: %v", item)
		values[i] = text
	}
	return values
}
