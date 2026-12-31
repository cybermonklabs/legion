package aws_test

import (
	"encoding/json"
	"slices"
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
	const certificate = "arn:aws:acm:us-west-2:000000000000:certificate/trial"
	const typ = "envoy-infra:aws:WebhookIntake"
	const listenerARN = "arn:aws:iam::000000000000:role/listener-path/listener"
	const resendARN = "arn:aws:iam::000000000000:role/resend-path/resend"
	m := newMocks()
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		switch args.TypeToken {
		case "aws:sqs/queue:Queue":
			return "", resource.PropertyMap{
				"name": resource.NewProperty(args.Name + "-physical"),
				"arn":  resource.NewProperty("arn:aws:sqs:us-west-2:000000000000:" + args.Name + "-physical"),
				"url":  resource.NewProperty("https://sqs.us-west-2.amazonaws.com/000000000000/" + args.Name + "-physical"),
			}
		case "aws:lb/loadBalancer:LoadBalancer", "aws:lb/targetGroup:TargetGroup":
			return "", resource.PropertyMap{
				"arn":       resource.NewProperty("arn:aws:elasticloadbalancing:us-west-2:000000000000:" + args.Name),
				"arnSuffix": resource.NewProperty(args.Name + "/revision"),
				"dnsName":   resource.NewProperty("alb.example.com"),
			}
		case "aws:iam/rolePolicy:RolePolicy", "aws:cloudwatch/eventRule:EventRule":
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
			role := map[string]string{"listener": listenerARN, "resend": resendARN}[args.Args["name"].StringValue()]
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
		"githubWebhookSecretArn": property.New("arn:aws:secretsmanager:us-west-2:000000000000:secret:example/github-abcdef"),
		"slackSigningSecretArn":  property.New("arn:aws:secretsmanager:us-west-2:000000000000:secret:example/slack-abcdef"),
		"listenerRoleName":       property.New("listener"), "resendRoleName": property.New("resend"),
		"listenerServiceName": property.New("listener-service"), "listenerLogGroupName": property.New("/ecs/listener"),
		"pagerTopicArn": property.New("arn:aws:sns:us-west-2:000000000000:page"), "warningTopicArn": property.New("arn:aws:sns:us-west-2:000000000000:warn"),
		"failedTopicArn": property.New("arn:aws:sns:us-west-2:000000000000:failed"),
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

	execution := m.Named(t, "aws:iam/rolePolicy:RolePolicy", "example-intake-execution")
	var policy struct {
		Statement []struct {
			Action   any
			Resource any
		}
	}
	require.NoError(t, json.Unmarshal([]byte(execution.Inputs["policy"].StringValue()), &policy))
	var repository any
	for _, statement := range policy.Statement {
		if actions, ok := statement.Action.([]any); ok {
			for _, action := range actions {
				if action == "ecr:BatchGetImage" {
					repository = statement.Resource
				}
			}
		}
	}
	require.Equal(t, "arn:aws:ecr:us-west-2:000000000000:repository/example/receiver", repository)

	readers := map[string]string{
		result.State.Get("listenerCi").AsString():    listenerARN,
		result.State.Get("listenerOther").AsString(): listenerARN,
		result.State.Get("failedRead").AsString():    resendARN,
	}
	require.Len(t, readers, 3, "every lane has its own queue")
	for _, registration := range m.Registrations() {
		if registration.Type != "aws:sqs/queuePolicy:QueuePolicy" {
			continue
		}
		url := registration.Inputs["queueUrl"].StringValue()
		reader, exists := readers[url]
		require.True(t, exists, "queue policy for %s must protect one of the three queues", url)
		var queuePolicy struct {
			Statement []struct {
				Effect    string
				Principal string
				Action    []string
				Condition map[string]map[string][]string
			}
		}
		require.NoError(t, json.Unmarshal([]byte(registration.Inputs["policy"].StringValue()), &queuePolicy))
		var protected bool
		for _, statement := range queuePolicy.Statement {
			if statement.Effect == "Deny" && statement.Principal == "*" &&
				slices.Contains(statement.Action, "sqs:ReceiveMessage") {
				require.Equal(t, []string{reader}, statement.Condition["ArnNotEquals"]["aws:PrincipalArn"])
				protected = true
			}
		}
		require.True(t, protected, "queue %s must refuse inherited reads by other principals", url)
		delete(readers, url)
	}
	require.Empty(t, readers, "queues missing a resource policy")
}
