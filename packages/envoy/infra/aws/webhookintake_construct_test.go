package aws_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
)

func TestWebhookIntakeConstructUsesTheCertificateOutput(t *testing.T) {
	checkWebhookIntakeConstruct(t, "", "")
}

const intakeTestGitHubKey = "arn:aws:kms:us-west-2:000000000000:key/4e043039-b4ba-48ce-8787-cc832ce719f2"
const intakeTestSlackKey = "arn:aws:kms:us-west-2:000000000000:key/mrk-086f91f4f0214b4db417f32ba4d53174"

func TestWebhookIntakeConstructScopesSigningKeys(t *testing.T) {
	t.Run("GitHub only", func(t *testing.T) { checkWebhookIntakeConstruct(t, intakeTestGitHubKey, "") })
	t.Run("Slack only", func(t *testing.T) { checkWebhookIntakeConstruct(t, "", intakeTestSlackKey) })
	t.Run("both", func(t *testing.T) { checkWebhookIntakeConstruct(t, intakeTestGitHubKey, intakeTestSlackKey) })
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

	queuePolicies := make(map[string][]intakePolicyStatement)
	for logicalName, name := range queueNames {
		queue := m.Named(t, queueType, logicalName)
		require.True(t, queue.RPC.GetProtect(), "%s must be protected against deletion", logicalName)
		require.Contains(t, queue.Inputs, resource.PropertyKey("policy"), "%s must get its data policy at creation", logicalName)
		require.EqualValues(t, 1048576, queue.Inputs["maxMessageSize"].NumberValue())
		require.EqualValues(t, 1209600, queue.Inputs["messageRetentionSeconds"].NumberValue())
		require.NotContains(t, queue.Inputs, resource.PropertyKey("redrivePolicy"))
		allowPolicy := queue.Inputs["redriveAllowPolicy"]
		require.True(t, allowPolicy.IsString(), "%s must declare a native redrive allow policy", logicalName)
		var redrive map[string]string
		require.NoError(t, json.Unmarshal([]byte(allowPolicy.StringValue()), &redrive), logicalName)
		require.Equal(t, map[string]string{"redrivePermission": "denyAll"}, redrive, logicalName)
		queuePolicies[name] = intakePolicyStatements(t, queue)
		require.NotEmpty(t, queuePolicies[name], "%s has no resource-policy statements", logicalName)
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
	route := m.Named(t, "aws:lb/listenerRule:ListenerRule", "example-intake-webhook-routes")
	actions := route.Inputs["actions"].ArrayValue()
	require.Len(t, actions, 1)
	forward := actions[0].ObjectValue()
	require.Equal(t, "forward", forward["type"].StringValue())
	require.Equal(t, targetOutputs["arn"].StringValue(), forward["targetGroupArn"].StringValue())
	var paths []string
	for _, condition := range route.Inputs["conditions"].ArrayValue() {
		if pattern := condition.ObjectValue()["pathPattern"]; pattern.IsObject() {
			for _, path := range pattern.ObjectValue()["values"].ArrayValue() {
				paths = append(paths, path.StringValue())
			}
		}
	}
	require.ElementsMatch(t, []string{"/webhook/github", "/webhook/slack"}, paths)
	env := make([]string, 0, len(container.Environment)+len(container.Secrets))
	names := make(map[string]bool, cap(env))
	for _, entry := range container.Environment {
		require.NotContains(t, names, entry.Name, "duplicate receiver setting")
		names[entry.Name] = true
		env = append(env, entry.Name+"="+entry.Value)
	}
	signingValues := map[string]string{githubARN: "fixture-github-signature", slackARN: "fixture-slack-signature"}
	require.Len(t, container.Secrets, len(signingValues))
	for _, secret := range container.Secrets {
		require.NotContains(t, names, secret.Name, "duplicate receiver setting")
		names[secret.Name] = true
		value, ok := signingValues[secret.ValueFrom]
		require.True(t, ok, "the receiver may receive only the configured signing secrets")
		env = append(env, secret.Name+"="+value)
	}
	settings, err := receiver.ReadSettings(env)
	require.NoError(t, err)
	require.Equal(t, queueURL+ci, settings.QueueCI)
	require.Equal(t, queueURL+other, settings.QueueOther)
	require.Equal(t, ":"+strconv.Itoa(port), settings.Listen)
	require.Equal(t, signingValues[githubARN], settings.GitHubSecret)
	require.Equal(t, signingValues[slackARN], settings.SlackSecret)

	require.Equal(t, "awslogs", container.LogConfiguration.LogDriver)
	logGroup := m.Named(t, logGroupType, "example-intake-receiver-logs")
	require.Equal(t, logGroup.Inputs["name"].StringValue(), container.LogConfiguration.Options["awslogs-group"])
	_, logOutputs := m.Computed(pulumi.MockResourceArgs{TypeToken: logGroup.Type, Name: logGroup.Name, Inputs: logGroup.Inputs})
	prefix := container.LogConfiguration.Options["awslogs-stream-prefix"]
	require.NotEmpty(t, prefix)
	logStreams := logOutputs["arn"].StringValue() + ":log-stream:" + prefix + "/*"

	registrations := m.Registrations()
	policy := m.Named(t, rolePolicyType, "example-intake-execution")
	require.Equal(t, executionName, policy.Inputs["role"].StringValue())
	for _, registration := range registrations {
		if registration.Type == rolePolicyType && registration.Inputs["role"].StringValue() == executionName {
			require.Equal(t, policy.Name, registration.Name, "unexpected inline policy on the execution role")
		}
	}
	execution, keyGrants := intakeRoleGrants(t, registrations, executionName)
	requireIntakeDecryptDecisions(t, keyGrants, githubKey, githubARN, slackKey, slackARN)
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
	if githubKey != "" || slackKey != "" {
		require.Contains(t, policy.RPC.GetPropertyDependencies()["policy"].GetUrns(), string(upstream), "signing key outputs reach the execution policy")
	}

	type queueActor struct {
		name, role, principal            string
		publishDelivery, processDelivery []string
	}
	actors := []queueActor{
		{"receive signed webhooks", receiverName, receiverARN, []string{ci, other}, nil},
		{"handle or set aside stored webhooks", "listener", listenerARN, []string{failed}, []string{ci, other}},
		{"resend failed webhooks", "resend", resendARN, []string{ci, other}, []string{failed}},
		{"unrelated workload with ambient rights", "", "arn:aws:iam::000000000000:role/elsewhere/listener", nil, nil},
	}
	queues := []string{ci, other, failed}
	for _, name := range queues {
		for _, statement := range queuePolicies[name] {
			exceptions, ok := statement.Condition["ArnNotEquals"]["aws:PrincipalArn"]
			if !ok {
				continue
			}
			for _, principal := range intakePolicyStrings(t, exceptions) {
				if slices.ContainsFunc(actors, func(actor queueActor) bool { return actor.principal == principal }) {
					continue
				}
				actors = append(actors, queueActor{name: "unexpected queue policy exception " + principal, principal: principal})
			}
		}
	}
	for _, actor := range actors {
		t.Run(actor.name, func(t *testing.T) {
			grants, _ := intakeRoleGrants(t, registrations, actor.role)
			for _, name := range queues {
				publishes := slices.Contains(actor.publishDelivery, name)
				processes := slices.Contains(actor.processDelivery, name)
				for _, request := range []struct {
					action               string
					componentAllows      bool
					survivesAmbientGrant bool
				}{
					{"sqs:SendMessage", publishes, publishes},
					{"sqs:ReceiveMessage", processes, processes},
					{"sqs:ChangeMessageVisibility", processes, processes},
					{"sqs:DeleteMessage", processes, processes},
					{"sqs:GetQueueAttributes", false, true},
					{"sqs:SetQueueAttributes", false, true},
					{"sqs:PurgeQueue", false, true},
				} {
					target := queueARN + name
					action := strings.ToLower(request.action)
					require.Equal(t, request.componentAllows, slices.Contains(grants[action], target),
						"%s on %s with the component's role policy", request.action, name)
					require.Equal(t, request.survivesAmbientGrant,
						!intakeQueueDenies(t, queuePolicies[name], actor.principal, request.action, target),
						"%s on %s with an ambient identity allow", request.action, name)
					if request.componentAllows {
						grants[action] = slices.DeleteFunc(grants[action], func(arn string) bool { return arn == target })
					}
				}
			}
			for action, targets := range grants {
				require.Empty(t, targets, "component grants %s outside this workflow", action)
			}
		})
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

func intakeQueueDenies(t *testing.T, statements []intakePolicyStatement, principal, action, target string) bool {
	t.Helper()
	for _, statement := range statements {
		require.Equal(t, "Deny", statement.Effect, "queue policy cannot grant a data operation by itself")
		require.Equal(t, "*", statement.Principal, "this check evaluates queue denials for every calling principal")
		require.Nil(t, statement.NotAction)
		require.Nil(t, statement.NotResource)
		if !intakePolicyMatches(t, statement.Action, strings.ToLower(action), true) ||
			!intakePolicyMatches(t, statement.Resource, target, false) {
			continue
		}
		if len(statement.Condition) == 0 {
			return true
		}
		require.Len(t, statement.Condition, 1)
		exceptions := statement.Condition["ArnNotEquals"]
		require.Len(t, exceptions, 1, "unsupported queue-policy condition")
		if !intakePolicyMatches(t, exceptions["aws:PrincipalArn"], principal, false) {
			return true
		}
	}
	return false
}

func intakePolicyMatches(t *testing.T, member any, value string, foldCase bool) bool {
	t.Helper()
	wildcards := strings.NewReplacer(`\*`, `.*`, `\?`, `.`)
	for _, pattern := range intakePolicyStrings(t, member) {
		if foldCase {
			pattern = strings.ToLower(pattern)
		}
		if regexp.MustCompile("^" + wildcards.Replace(regexp.QuoteMeta(pattern)) + "$").MatchString(value) {
			return true
		}
	}
	return false
}

func requireIntakeDecryptDecisions(t *testing.T, grants []intakePolicyStatement, githubKey, githubSecret, slackKey, slackSecret string) {
	t.Helper()
	const foreignKey = "arn:aws:kms:us-west-2:000000000000:key/0c12d44a-980a-4d32-9cf6-16091579166a"
	const foreignSecret = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/unrelated-123abc"
	const secretsManager = "secretsmanager.us-west-2.amazonaws.com"
	const secretContext = "kms:encryptioncontext:secretarn"
	const viaService = "kms:viaservice"
	keys := map[string]bool{intakeTestGitHubKey: true, intakeTestSlackKey: true, foreignKey: true}
	secrets := map[string]bool{githubSecret: true, slackSecret: true, foreignSecret: true, "": true}
	services := map[string]bool{secretsManager: true, "secretsmanager.us-east-1.amazonaws.com": true, "": true}
	for _, grant := range grants {
		for _, key := range intakePolicyStrings(t, grant.Resource) {
			require.True(t, key == githubKey || key == slackKey, "unexpected kms:Decrypt key resource %q", key)
		}
		for operator, conditions := range grant.Condition {
			require.Equal(t, "StringEquals", operator, "unsupported condition operator on kms:Decrypt")
			for field, member := range conditions {
				values := intakePolicyStrings(t, member)
				require.NotEmpty(t, values, field)
				switch strings.ToLower(field) {
				case secretContext:
					for _, value := range values {
						secrets[value] = true
					}
				case viaService:
					for _, value := range values {
						services[value] = true
					}
				default:
					t.Fatalf("unsupported kms:Decrypt condition key %q", field)
				}
			}
		}
	}
	for key := range keys {
		for secret := range secrets {
			for service := range services {
				context := map[string]string{secretContext: secret, viaService: service}
				want := service == secretsManager &&
					((key == githubKey && secret == githubSecret) || (key == slackKey && secret == slackSecret))
				allowed := slices.ContainsFunc(grants, func(grant intakePolicyStatement) bool {
					if !intakePolicyMatches(t, grant.Resource, key, false) {
						return false
					}
					for field, member := range grant.Condition["StringEquals"] {
						value := context[strings.ToLower(field)]
						if value == "" || !slices.Contains(intakePolicyStrings(t, member), value) {
							return false
						}
					}
					return true
				})
				require.Equal(t, want, allowed, "kms:Decrypt on %s with SecretARN %q via %q", key, secret, service)
			}
		}
	}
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
				require.Empty(t, statement.Principal, registration.Name)
				require.Nil(t, statement.NotAction, registration.Name)
				require.Nil(t, statement.NotResource, registration.Name)
				for _, action := range intakePolicyStrings(t, statement.Action) {
					require.NotContains(t, action, "*", registration.Name)
					require.NotContains(t, action, "?", registration.Name)
					action = strings.ToLower(action)
					if action != "kms:decrypt" {
						require.Empty(t, statement.Condition, "unsupported identity-policy condition on %s", action)
					}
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
