package aws

import (
	"fmt"
	"slices"
	"strings"

	"github.com/distribution/reference"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/iam"
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/sqs"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const webhookIntakeType = "envoy-infra:aws:WebhookIntake"

// WebhookIntakeArgs names the existing AWS resources that receive or support webhook intake.
type WebhookIntakeArgs struct {
	Image                  string                  `pulumi:"image"`
	Hostname               string                  `pulumi:"hostname"`
	CertificateArn         pulumi.StringInput      `pulumi:"certificateArn"`
	HostedZoneId           pulumi.StringInput      `pulumi:"hostedZoneId,optional"`
	VpcId                  pulumi.StringInput      `pulumi:"vpcId"`
	PublicSubnetIds        pulumi.StringArrayInput `pulumi:"publicSubnetIds"`
	SubnetIds              pulumi.StringArrayInput `pulumi:"subnetIds"`
	ClusterArn             pulumi.StringInput      `pulumi:"clusterArn"`
	GitHubWebhookSecretArn pulumi.StringInput      `pulumi:"githubWebhookSecretArn"`
	SlackSigningSecretArn  pulumi.StringInput      `pulumi:"slackSigningSecretArn"`
	ListenerRoleName       pulumi.StringInput      `pulumi:"listenerRoleName"`
	ResendRoleName         pulumi.StringInput      `pulumi:"resendRoleName"`
	ListenerServiceName    pulumi.StringInput      `pulumi:"listenerServiceName"`
	ListenerLogGroupName   pulumi.StringInput      `pulumi:"listenerLogGroupName"`
	PagerTopicArn          pulumi.StringInput      `pulumi:"pagerTopicArn"`
	WarningTopicArn        pulumi.StringInput      `pulumi:"warningTopicArn"`
	FailedTopicArn         pulumi.StringInput      `pulumi:"failedTopicArn"`
	PermissionsBoundaryArn pulumi.StringInput      `pulumi:"permissionsBoundaryArn,optional"`
	IamPath                string                  `pulumi:"iamPath,optional"`
	NamePrefix             string                  `pulumi:"namePrefix,optional"`
	BaseTags               map[string]string       `pulumi:"baseTags,optional"`
}

// WebhookIntake exposes the HTTPS address, the queue addresses and the AWS names used to test the receiver.
type WebhookIntake struct {
	pulumi.ResourceState
	ReceiverUrl             pulumi.StringOutput `pulumi:"receiverUrl"`
	ListenerCI              pulumi.StringOutput `pulumi:"listenerCi"`
	ListenerOther           pulumi.StringOutput `pulumi:"listenerOther"`
	FailedWrite             pulumi.StringOutput `pulumi:"failedWrite"`
	FailedRead              pulumi.StringOutput `pulumi:"failedRead"`
	ResendCI                pulumi.StringOutput `pulumi:"resendCi"`
	ResendOther             pulumi.StringOutput `pulumi:"resendOther"`
	LoadBalancerDnsName     pulumi.StringOutput `pulumi:"loadBalancerDnsName"`
	ReceiverServiceName     pulumi.StringOutput `pulumi:"receiverServiceName"`
	ReceiverTaskRoleArn     pulumi.StringOutput `pulumi:"receiverTaskRoleArn"`
	ReceiverQueuePolicyName pulumi.StringOutput `pulumi:"receiverQueuePolicyName"`
}

func checkIntakeArgs(name string, args WebhookIntakeArgs) error {
	if err := seededPlainInput(args); err != nil {
		return err
	}
	if !dispatchImageShape.MatchString(args.Image) {
		return core.InputErrorf("image", "image must be pinned by digest, in the form <repository>@sha256:<64 hex>")
	}
	if !strings.Contains(args.Hostname, ".") || strings.HasPrefix(args.Hostname, ".") || strings.HasSuffix(args.Hostname, ".") || strings.ContainsAny(args.Hostname, "*/:?#@ \\\t\r\n") {
		return core.InputErrorf("hostname", "hostname must be the public DNS name covered by certificateArn")
	}
	for _, input := range []struct {
		name string
		set  bool
	}{
		{"vpcId", args.VpcId != nil}, {"publicSubnetIds", args.PublicSubnetIds != nil}, {"subnetIds", args.SubnetIds != nil},
		{"clusterArn", args.ClusterArn != nil}, {"certificateArn", args.CertificateArn != nil},
		{"githubWebhookSecretArn", args.GitHubWebhookSecretArn != nil}, {"slackSigningSecretArn", args.SlackSigningSecretArn != nil},
		{"listenerRoleName", args.ListenerRoleName != nil}, {"resendRoleName", args.ResendRoleName != nil},
		{"listenerServiceName", args.ListenerServiceName != nil}, {"listenerLogGroupName", args.ListenerLogGroupName != nil},
		{"pagerTopicArn", args.PagerTopicArn != nil}, {"warningTopicArn", args.WarningTopicArn != nil}, {"failedTopicArn", args.FailedTopicArn != nil},
	} {
		if !input.set {
			return core.InputErrorf(input.name, "%s is required", input.name)
		}
	}
	if err := checkRoleSettings(true, args.PermissionsBoundaryArn, args.IamPath, args.NamePrefix); err != nil {
		return err
	}
	if err := checkRoleNames(name, madeRoles(true, true), args.NamePrefix); err != nil {
		return err
	}
	return refuseServiceTag(args.BaseTags)
}

// NewWebhookIntake provisions the queues, the public receiver and the intake alarms using the explicit AWS provider.
func NewWebhookIntake(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, opts ...pulumi.ResourceOption) (*WebhookIntake, error) {
	if err := refuseSeededName(webhookIntakeType, name); err != nil {
		return nil, err
	}
	if err := checkIntakeArgs(name, *args); err != nil {
		return nil, fmt.Errorf("%s %s: %w", webhookIntakeType, name, err)
	}
	image, err := reference.ParseNormalizedNamed(args.Image)
	if err != nil {
		return nil, core.InputErrorf("image", "image is not a valid container image reference")
	}
	if err := providers.Require(ctx.Context(), webhookIntakeType, "aws", opts...); err != nil {
		return nil, err
	}
	checked := *args
	refuseSeedInputs(&checked, webhookIntakeType+" "+name)
	args = &checked

	comp := &WebhookIntake{}
	if err := ctx.RegisterComponentResource(webhookIntakeType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := childOptions(comp, false)
	tags := serviceTags(args.BaseTags, name)
	topology := core.IntakeQueues()
	queues := make(map[string]*sqs.Queue, len(topology))
	for _, row := range topology {
		queue, err := sqs.NewQueue(ctx, name+"-"+row.Lane, &sqs.QueueArgs{
			MaxMessageSize: pulumi.Int(1 << 20), MessageRetentionSeconds: pulumi.Int(14 * 24 * 60 * 60),
			ReceiveWaitTimeSeconds: pulumi.Int(20), SqsManagedSseEnabled: pulumi.Bool(true), Tags: tags,
		}, child...)
		if err != nil {
			return nil, err
		}
		queues[row.Lane] = queue
	}
	roles := roleSettings{boundary: args.PermissionsBoundaryArn, path: args.IamPath, namePrefix: args.NamePrefix}
	receiver, _, err := newTaskRole(ctx, name+"-task-role", roles, nil, tags, child)
	if err != nil {
		return nil, err
	}
	accessPolicies := make(map[string]*iam.RolePolicy)
	roleNames := pulumi.All(receiver.Name, args.ListenerRoleName, args.ResendRoleName).ApplyT(func(v []any) ([]string, error) {
		return intakeRoleNames(v[0].(string), v[1].(string), v[2].(string))
	}).(pulumi.StringArrayOutput)
	for _, actor := range []struct {
		key  string
		name pulumi.StringInput
	}{
		{core.IntakeReceiver, receiver.Name},
		{core.IntakeListener, roleNames.Index(pulumi.Int(0))},
		{core.IntakeResend, roleNames.Index(pulumi.Int(1))},
	} {
		policy, err := newInlinePolicy(ctx, name+"-"+actor.key+"-queues", actor.name, intakeQueuePolicy(actor.key, topology, queues), child)
		if err != nil {
			return nil, err
		}
		accessPolicies[actor.key] = policy
	}

	readerARNs := map[string]pulumi.StringOutput{
		core.IntakeListener: iam.LookupRoleOutput(ctx, iam.LookupRoleOutputArgs{Name: roleNames.Index(pulumi.Int(0))}, pulumi.Parent(comp)).Arn(),
		core.IntakeResend:   iam.LookupRoleOutput(ctx, iam.LookupRoleOutputArgs{Name: roleNames.Index(pulumi.Int(1))}, pulumi.Parent(comp)).Arn(),
	}
	accessReady := withOpts(child, pulumi.DependsOn([]pulumi.Resource{
		accessPolicies[core.IntakeReceiver], accessPolicies[core.IntakeListener], accessPolicies[core.IntakeResend],
	}))
	addresses := make(map[string]pulumi.StringOutput, len(topology))
	for _, row := range topology {
		address, err := restrictIntakeQueueReader(ctx, name+"-"+row.Lane+"-readers", queues[row.Lane], readerARNs[row.Subscriber], accessReady)
		if err != nil {
			return nil, err
		}
		addresses[row.Lane] = address
	}

	ci, other, failed := addresses[core.IntakeCILane], addresses[core.IntakeOtherLane], addresses[core.IntakeFailedLane]
	receiverPolicy := accessPolicies[core.IntakeReceiver]
	service, route, err := newIntakeReceiver(ctx, name, args, image, roles, receiver, receiverPolicy, ci, other, tags, child, pulumi.Parent(comp))
	if err != nil {
		return nil, err
	}
	if err := newIntakeAlarms(ctx, name, args, topology, queues, route.alb, route.targets, tags, child); err != nil {
		return nil, err
	}

	comp.ReceiverUrl = pulumi.String("https://" + args.Hostname).ToStringOutput()
	comp.ListenerCI, comp.ListenerOther = ci, other
	comp.FailedWrite, comp.FailedRead = failed, failed
	comp.ResendCI, comp.ResendOther = ci, other
	comp.LoadBalancerDnsName, comp.ReceiverServiceName = route.alb.DnsName, service.Name
	comp.ReceiverTaskRoleArn, comp.ReceiverQueuePolicyName = receiver.Arn, receiverPolicy.Name
	return comp, nil
}

func intakeRoleNames(receiver, listener, resend string) ([]string, error) {
	if strings.EqualFold(listener, receiver) {
		return nil, core.InputErrorf("listenerRoleName", "listenerRoleName must differ from the receiver task role name")
	}
	if strings.EqualFold(resend, receiver) || strings.EqualFold(resend, listener) {
		return nil, core.InputErrorf("resendRoleName", "resendRoleName must differ from the receiver and listener role names")
	}
	return []string{listener, resend}, nil
}

var intakeQueueReadActions = []string{"sqs:ReceiveMessage", "sqs:ChangeMessageVisibility", "sqs:DeleteMessage"}

func restrictIntakeQueueReader(ctx *pulumi.Context, name string, queue *sqs.Queue, readerARN pulumi.StringOutput, opts []pulumi.ResourceOption) (pulumi.StringOutput, error) {
	document := pulumi.All(queue.Arn, readerARN).ApplyT(func(values []any) string {
		return policyDocument(core.Object{
			{Key: "Effect", Value: "Deny"},
			{Key: "Principal", Value: "*"},
			{Key: "Action", Value: intakeQueueReadActions},
			{Key: "Resource", Value: values[0].(string)},
			{Key: "Condition", Value: arnCondition("ArnNotEquals", []string{values[1].(string)})},
		})
	}).(pulumi.StringOutput)
	policy, err := sqs.NewQueuePolicy(ctx, name, &sqs.QueuePolicyArgs{QueueUrl: queue.Url, Policy: document}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	return pulumi.All(queue.Url, policy.ID()).ApplyT(func(values []any) string {
		return values[0].(string)
	}).(pulumi.StringOutput), nil
}

func intakeQueuePolicy(actor string, topology []core.IntakeQueueAccess, queues map[string]*sqs.Queue) pulumi.StringOutput {
	type grant struct {
		arn     pulumi.StringOutput
		actions []string
	}
	var grants []grant
	for _, row := range topology {
		if slices.Contains(row.Publishers, actor) {
			grants = append(grants, grant{queues[row.Lane].Arn, []string{"sqs:SendMessage"}})
		}
		if row.Subscriber == actor {
			grants = append(grants, grant{queues[row.Lane].Arn, intakeQueueReadActions})
		}
	}
	arns := make([]any, len(grants))
	for i, grant := range grants {
		arns[i] = grant.arn
	}
	return pulumi.All(arns...).ApplyT(func(arns []any) string {
		statements := make([]core.Object, len(grants))
		for i, grant := range grants {
			statements[i] = allow(grant.actions, arns[i].(string))
		}
		return policyDocument(statements...)
	}).(pulumi.StringOutput)
}
