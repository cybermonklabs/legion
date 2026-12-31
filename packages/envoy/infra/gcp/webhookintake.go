package gcp

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/cloudrunv2"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/pubsub"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/secretmanager"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/serviceaccount"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
)

const webhookIntakeType = "envoy-infra:gcp:WebhookIntake"

// WebhookIntake contains the receiver address and the queue addresses for the listener and resend command.
type WebhookIntake struct {
	pulumi.ResourceState
	ReceiverURL                 pulumi.StringOutput `pulumi:"receiverUrl"`
	ListenerCI                  pulumi.StringOutput `pulumi:"listenerCi"`
	ListenerOther               pulumi.StringOutput `pulumi:"listenerOther"`
	FailedWrite                 pulumi.StringOutput `pulumi:"failedWrite"`
	FailedRead                  pulumi.StringOutput `pulumi:"failedRead"`
	ResendCI                    pulumi.StringOutput `pulumi:"resendCi"`
	ResendOther                 pulumi.StringOutput `pulumi:"resendOther"`
	ReceiverServiceAccountEmail pulumi.StringOutput `pulumi:"receiverServiceAccountEmail"`
	ReceiverServiceName         pulumi.StringOutput `pulumi:"receiverServiceName"`
}

// NewWebhookIntake deploys the Google Cloud webhook receiver, its queues and monitoring.
func NewWebhookIntake(ctx *pulumi.Context, name string, args *WebhookIntakeArgs, opts ...pulumi.ResourceOption) (*WebhookIntake, error) {
	if err := validateWebhookIntakeArgs(name, args); err != nil {
		return nil, fmt.Errorf("%s: %w", webhookIntakeType, err)
	}
	if err := providers.Require(ctx.Context(), webhookIntakeType, "gcp", opts...); err != nil {
		return nil, err
	}

	comp := &WebhookIntake{}
	if err := ctx.RegisterComponentResource(webhookIntakeType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := pulumi.Parent(comp)
	accountID := sha256.Sum256([]byte(ctx.Project() + "\x00" + ctx.Stack() + "\x00" + name))
	receiverAccount, err := serviceaccount.NewAccount(ctx, name+"-receiver", &serviceaccount.AccountArgs{
		AccountId:   pulumi.String(fmt.Sprintf("intake-%x", accountID[:10])),
		DisplayName: pulumi.String("Webhook intake receiver"),
		Project:     pulumi.String(args.Project),
	}, child)
	if err != nil {
		return nil, err
	}
	members := webhookIntakeMembers(args, receiverAccount.Member)
	channels := webhookIntakeChannels(args)
	lanes := make(map[string]webhookIntakeLane)
	var prerequisites []pulumi.Resource
	for _, access := range core.IntakeQueues() {
		laneName := name + "-" + access.Lane
		lane, dependencies, err := newWebhookIntakeLane(ctx, laneName, args.Project, access, members, child)
		if err != nil {
			return nil, err
		}
		lanes[access.Lane] = lane
		prerequisites = append(prerequisites, dependencies...)
		if err := webhookIntakeBacklogAlarm(ctx, laneName, args.Project, access, lane.subscription.Name, channels, child); err != nil {
			return nil, err
		}
	}

	envs := cloudrunv2.ServiceTemplateContainerEnvArray{
		cloudrunv2.ServiceTemplateContainerEnvArgs{Name: pulumi.String(core.IntakeQueueCI), Value: lanes[core.IntakeCILane].publishAddress},
		cloudrunv2.ServiceTemplateContainerEnvArgs{Name: pulumi.String(core.IntakeQueueOther), Value: lanes[core.IntakeOtherLane].publishAddress},
	}
	refs := webhookIntakeSecretRefs(args)
	for index, secret := range []struct{ suffix, variable string }{
		{"github", core.IntakeGitHubSecret}, {"slack", core.IntakeSlackSecret},
	} {
		ref := refs.Index(pulumi.Int(index))
		secretProject := ref.ApplyT(func(ref string) string { return strings.SplitN(ref, "/", 3)[1] }).(pulumi.StringOutput)
		grant, err := secretmanager.NewSecretIamMember(ctx, name+"-"+secret.suffix+"-accessor", &secretmanager.SecretIamMemberArgs{
			Project:  secretProject,
			SecretId: ref,
			Role:     pulumi.String("roles/secretmanager.secretAccessor"),
			Member:   receiverAccount.Member,
		}, child)
		if err != nil {
			return nil, err
		}
		prerequisites = append(prerequisites, grant)
		cloudRunRef := ref.ApplyT(func(ref string) string {
			if short, sameProject := strings.CutPrefix(ref, "projects/"+args.Project+"/secrets/"); sameProject {
				return short
			}
			return ref
		}).(pulumi.StringOutput)
		envs = append(envs, cloudrunv2.ServiceTemplateContainerEnvArgs{
			Name: pulumi.String(secret.variable),
			ValueSource: &cloudrunv2.ServiceTemplateContainerEnvValueSourceArgs{
				SecretKeyRef: &cloudrunv2.ServiceTemplateContainerEnvValueSourceSecretKeyRefArgs{
					Secret: cloudRunRef, Version: pulumi.String("latest"),
				},
			},
		})
	}

	receiver, err := cloudrunv2.NewService(ctx, name+"-receiver", &cloudrunv2.ServiceArgs{
		Project:            pulumi.String(args.Project),
		Location:           pulumi.String(args.Location),
		Ingress:            pulumi.String("INGRESS_TRAFFIC_ALL"),
		InvokerIamDisabled: pulumi.Bool(true),
		DeletionProtection: pulumi.Bool(false),
		Template: &cloudrunv2.ServiceTemplateArgs{
			ServiceAccount: receiverAccount.Email,
			Timeout:        pulumi.String("10s"),
			Containers: cloudrunv2.ServiceTemplateContainerArray{cloudrunv2.ServiceTemplateContainerArgs{
				Image: webhookIntakeImage(args.ReceiverImage),
				Envs:  envs,
				Ports: &cloudrunv2.ServiceTemplateContainerPortsArgs{ContainerPort: pulumi.Int(8080)},
				StartupProbe: &cloudrunv2.ServiceTemplateContainerStartupProbeArgs{
					HttpGet:          &cloudrunv2.ServiceTemplateContainerStartupProbeHttpGetArgs{Path: pulumi.String("/readyz")},
					PeriodSeconds:    pulumi.Int(2),
					TimeoutSeconds:   pulumi.Int(1),
					FailureThreshold: pulumi.Int(30),
				},
			}},
		},
	}, child, pulumi.DependsOn(prerequisites))
	if err != nil {
		return nil, err
	}
	if err := webhookIntakeServiceAlarms(ctx, name, args, receiver, channels, child); err != nil {
		return nil, err
	}

	comp.ReceiverURL = receiver.Uri
	comp.ListenerCI = lanes[core.IntakeCILane].read
	comp.ListenerOther = lanes[core.IntakeOtherLane].read
	comp.FailedWrite = lanes[core.IntakeFailedLane].write
	comp.FailedRead = lanes[core.IntakeFailedLane].read
	comp.ResendCI = lanes[core.IntakeCILane].write
	comp.ResendOther = lanes[core.IntakeOtherLane].write
	comp.ReceiverServiceAccountEmail = receiverAccount.Email
	comp.ReceiverServiceName = receiver.Name
	if err := ctx.RegisterResourceOutputs(comp, pulumi.Map{
		"receiverUrl":                 comp.ReceiverURL,
		"listenerCi":                  comp.ListenerCI,
		"listenerOther":               comp.ListenerOther,
		"failedWrite":                 comp.FailedWrite,
		"failedRead":                  comp.FailedRead,
		"resendCi":                    comp.ResendCI,
		"resendOther":                 comp.ResendOther,
		"receiverServiceAccountEmail": comp.ReceiverServiceAccountEmail,
		"receiverServiceName":         comp.ReceiverServiceName,
	}); err != nil {
		return nil, err
	}
	return comp, nil
}

type webhookIntakeLane struct {
	subscription                *pubsub.Subscription
	publishAddress, read, write pulumi.StringOutput
}

func newWebhookIntakeLane(ctx *pulumi.Context, name, project string, access core.IntakeQueueAccess, members map[string]pulumi.StringOutput, child pulumi.ResourceOption) (webhookIntakeLane, []pulumi.Resource, error) {
	var lane webhookIntakeLane
	topic, err := pubsub.NewTopic(ctx, name, &pubsub.TopicArgs{Project: pulumi.String(project)}, child)
	if err != nil {
		return lane, nil, err
	}
	subscription, err := pubsub.NewSubscription(ctx, name, &pubsub.SubscriptionArgs{
		Project:                  pulumi.String(project),
		Topic:                    topic.ID().ToStringOutput(),
		ExpirationPolicy:         &pubsub.SubscriptionExpirationPolicyArgs{Ttl: pulumi.String("")},
		MessageRetentionDuration: pulumi.String("2678400s"),
	}, child, pulumi.Protect(true))
	if err != nil {
		return lane, nil, err
	}
	lane.subscription = subscription
	lane.publishAddress = pulumi.Sprintf("pubsub://%s/%s", project, topic.Name)
	dependencies := []pulumi.Resource{subscription}
	for _, publisher := range access.Publishers {
		grant, err := pubsub.NewTopicIAMMember(ctx, name+"-"+publisher, &pubsub.TopicIAMMemberArgs{
			Project: pulumi.String(project),
			Topic:   topic.ID().ToStringOutput(),
			Role:    pulumi.String("roles/pubsub.publisher"),
			Member:  members[publisher],
		}, child, pulumi.DependsOn([]pulumi.Resource{subscription}))
		if err != nil {
			return lane, nil, err
		}
		if publisher == core.IntakeReceiver {
			dependencies = append(dependencies, grant)
		} else {
			lane.write = webhookIntakeAddress(project, topic.Name, grant)
		}
	}
	subscriber, err := pubsub.NewSubscriptionIAMMember(ctx, name+"-"+access.Subscriber, &pubsub.SubscriptionIAMMemberArgs{
		Project:      pulumi.String(project),
		Subscription: subscription.ID().ToStringOutput(),
		Role:         pulumi.String("roles/pubsub.subscriber"),
		Member:       members[access.Subscriber],
	}, child)
	if err != nil {
		return lane, nil, err
	}
	lane.read = webhookIntakeAddress(project, subscription.Name, subscriber)
	return lane, dependencies, nil
}

func webhookIntakeAddress(project string, name pulumi.StringOutput, grant pulumi.CustomResource) pulumi.StringOutput {
	return pulumi.All(name, grant.ID()).ApplyT(func(values []any) string {
		return "pubsub://" + project + "/" + values[0].(string)
	}).(pulumi.StringOutput)
}
