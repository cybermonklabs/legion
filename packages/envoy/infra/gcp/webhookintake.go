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

// WebhookIntake contains the receiver address and the work, failed, and backlog count queue addresses.
type WebhookIntake struct {
	pulumi.ResourceState
	ReceiverURL                 pulumi.StringOutput `pulumi:"receiverUrl"`
	ReceiverCI                  pulumi.StringOutput `pulumi:"receiverCi"`
	ReceiverOther               pulumi.StringOutput `pulumi:"receiverOther"`
	ListenerCI                  pulumi.StringOutput `pulumi:"listenerCi"`
	ListenerOther               pulumi.StringOutput `pulumi:"listenerOther"`
	FailedWrite                 pulumi.StringOutput `pulumi:"failedWrite"`
	FailedRead                  pulumi.StringOutput `pulumi:"failedRead"`
	ResendCI                    pulumi.StringOutput `pulumi:"resendCi"`
	ResendOther                 pulumi.StringOutput `pulumi:"resendOther"`
	BacklogTopic                pulumi.StringOutput `pulumi:"backlogTopic"`
	ReceiverServiceAccountEmail pulumi.StringOutput `pulumi:"receiverServiceAccountEmail"`
	ReceiverServiceName         pulumi.StringOutput `pulumi:"receiverServiceName"`
}

// NewWebhookIntake provisions webhook queues and monitoring, with a managed Cloud Run receiver unless the caller supplies a Kubernetes receiver.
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
	intakeID := fmt.Sprintf("%x", accountID[:10])
	receiverName := "intake-" + intakeID + "-receiver"
	var receiverEmail, receiverMember pulumi.StringOutput
	if args.KubernetesReceiver != nil {
		receiverEmail = pulumi.String("").ToStringOutput()
		receiverMember = webhookIntakeKubernetesMember(args)
	} else if args.ReceiverServiceAccount != nil {
		receiverEmail = webhookIntakeAccountEmail("receiverServiceAccount", args.ReceiverServiceAccount)
		receiverMember = pulumi.Sprintf("serviceAccount:%s", receiverEmail)
	} else {
		receiverAccount, err := serviceaccount.NewAccount(ctx, name+"-receiver", &serviceaccount.AccountArgs{
			AccountId:   pulumi.String("intake-" + intakeID),
			DisplayName: pulumi.String("Webhook intake receiver"),
			Project:     pulumi.String(args.Project),
		}, child)
		if err != nil {
			return nil, err
		}
		receiverEmail, receiverMember = receiverAccount.Email, receiverAccount.Member
	}
	members := webhookIntakeMembers(args, receiverMember)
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
		if err := webhookIntakeNativeBacklogAlarm(ctx, laneName, args, access, lane.subscription.Name, channels, child); err != nil {
			return nil, err
		}
	}

	backlogTopic, backlogReady, err := newWebhookIntakeBacklog(ctx, name, intakeID, receiverName, args, lanes, members, channels, child)
	if err != nil {
		return nil, err
	}
	prerequisites = append(prerequisites, backlogReady...)

	comp.ReceiverURL = pulumi.String("").ToStringOutput()
	comp.ReceiverServiceName = pulumi.String("").ToStringOutput()
	var receiver *cloudrunv2.Service
	if args.KubernetesReceiver == nil {
		receiver, err = newWebhookIntakeCloudRunReceiver(ctx, name, receiverName, args, lanes, receiverEmail, receiverMember, prerequisites, child)
		if err != nil {
			return nil, err
		}
		comp.ReceiverURL = receiver.Uri
		comp.ReceiverServiceName = receiver.Name
	}
	if err := webhookIntakeServiceAlarms(ctx, name, args, receiver, channels, child); err != nil {
		return nil, err
	}

	receiverWorkAddress := func(lane string) pulumi.StringOutput {
		return pulumi.All(lanes[lane].publishAddress, backlogTopic).ApplyT(func(values []any) string {
			return values[0].(string)
		}).(pulumi.StringOutput)
	}
	comp.ReceiverCI = receiverWorkAddress(core.IntakeCILane)
	comp.ReceiverOther = receiverWorkAddress(core.IntakeOtherLane)
	comp.ListenerCI = lanes[core.IntakeCILane].read
	comp.ListenerOther = lanes[core.IntakeOtherLane].read
	comp.FailedWrite = lanes[core.IntakeFailedLane].write
	comp.FailedRead = lanes[core.IntakeFailedLane].read
	comp.ResendCI = lanes[core.IntakeCILane].write
	comp.ResendOther = lanes[core.IntakeOtherLane].write
	comp.BacklogTopic = backlogTopic
	comp.ReceiverServiceAccountEmail = receiverEmail
	return comp, nil
}

func newWebhookIntakeCloudRunReceiver(ctx *pulumi.Context, name, receiverName string, args *WebhookIntakeArgs, lanes map[string]webhookIntakeLane, receiverEmail, receiverMember pulumi.StringOutput, prerequisites []pulumi.Resource, child pulumi.ResourceOption) (*cloudrunv2.Service, error) {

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
			Member:   receiverMember,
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

	return cloudrunv2.NewService(ctx, name+"-receiver", &cloudrunv2.ServiceArgs{
		Name:               pulumi.String(receiverName),
		Project:            pulumi.String(args.Project),
		Location:           pulumi.String(args.Location),
		Ingress:            pulumi.String("INGRESS_TRAFFIC_ALL"),
		InvokerIamDisabled: pulumi.Bool(true),
		DeletionProtection: pulumi.Bool(false),
		Scaling: &cloudrunv2.ServiceScalingArgs{
			ScalingMode:      pulumi.String("AUTOMATIC"),
			MinInstanceCount: pulumi.Int(84),
			MaxInstanceCount: pulumi.Int(100),
		},
		Template: &cloudrunv2.ServiceTemplateArgs{
			ServiceAccount:                receiverEmail,
			Timeout:                       pulumi.String("10s"),
			MaxInstanceRequestConcurrency: pulumi.Int(100),
			Containers: cloudrunv2.ServiceTemplateContainerArray{cloudrunv2.ServiceTemplateContainerArgs{
				Image: webhookIntakeImage("receiverImage", args.ReceiverImage),
				Envs:  envs,
				Ports: &cloudrunv2.ServiceTemplateContainerPortsArgs{ContainerPort: pulumi.Int(core.IntakeReceiverPort)},
				Resources: &cloudrunv2.ServiceTemplateContainerResourcesArgs{
					CpuIdle: pulumi.Bool(true),
					Limits:  pulumi.StringMap{"cpu": pulumi.String("1000m"), "memory": pulumi.String("1Gi")},
				},
				StartupProbe: &cloudrunv2.ServiceTemplateContainerStartupProbeArgs{
					HttpGet:          &cloudrunv2.ServiceTemplateContainerStartupProbeHttpGetArgs{Path: pulumi.String(core.IntakeReceiverReadyPath)},
					PeriodSeconds:    pulumi.Int(1),
					TimeoutSeconds:   pulumi.Int(1),
					FailureThreshold: pulumi.Int(60),
				},
			}},
		},
	}, child, pulumi.DependsOn(prerequisites))
}

type webhookIntakeLane struct {
	topic                       *pubsub.Topic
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
		Project:                   pulumi.String(project),
		Topic:                     topic.ID().ToStringOutput(),
		ExpirationPolicy:          &pubsub.SubscriptionExpirationPolicyArgs{Ttl: pulumi.String("")},
		MessageRetentionDuration:  pulumi.String("2678400s"),
		EnableExactlyOnceDelivery: pulumi.Bool(!access.IsFailed()),
	}, child, pulumi.Protect(true))
	if err != nil {
		return lane, nil, err
	}
	lane.topic = topic
	lane.subscription = subscription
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
			lane.publishAddress = webhookIntakeAddress(project, topic.Name, grant)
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
