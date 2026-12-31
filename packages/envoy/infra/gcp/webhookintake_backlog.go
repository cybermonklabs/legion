package gcp

import (
	"fmt"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/cloudrunv2"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/projects"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/pubsub"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/serviceaccount"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/storage"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const webhookIntakeCheckpointObject = "checkpoint.json"

func newWebhookIntakeBacklog(ctx *pulumi.Context, componentName, intakeID, receiverName string, args *WebhookIntakeArgs, lanes map[string]webhookIntakeLane, members map[string]pulumi.StringOutput, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) (pulumi.StringOutput, []pulumi.Resource, error) {
	var topicReady pulumi.StringOutput
	project := pulumi.String(args.Project)
	name := componentName + "-backlog"
	countName := name + "-counts"
	topic, err := pubsub.NewTopic(ctx, countName, &pubsub.TopicArgs{Project: project}, child)
	if err != nil {
		return topicReady, nil, err
	}
	topicID := topic.ID().ToStringOutput()
	subscription, err := pubsub.NewSubscription(ctx, countName, &pubsub.SubscriptionArgs{
		Project:                  project,
		Topic:                    topicID,
		AckDeadlineSeconds:       pulumi.Int(60),
		ExpirationPolicy:         &pubsub.SubscriptionExpirationPolicyArgs{Ttl: pulumi.String("")},
		MessageRetentionDuration: pulumi.String("2678400s"),
	}, child, pulumi.Protect(true))
	if err != nil {
		return topicReady, nil, err
	}

	filter := fmt.Sprintf(`jsonPayload.msg =~ "^intake backlog count$" AND jsonPayload.lane =~ "^(ci|other)$" AND ((%s AND jsonPayload.producer =~ "^receiver$" AND jsonPayload.operation =~ "^(store_started|not_stored)$") OR (%s AND log_id("stdout") AND jsonPayload.producer =~ "^listener$" AND jsonPayload.operation =~ "^acknowledged$"))`,
		webhookIntakeCloudRunStdoutFilter(args, receiverName), webhookIntakeListenerFilter(args))
	sink, err := logging.NewProjectSink(ctx, countName, &logging.ProjectSinkArgs{
		Project:              project,
		Filter:               pulumi.String(filter),
		Destination:          pulumi.Sprintf("pubsub.googleapis.com/%s", topicID),
		UniqueWriterIdentity: pulumi.Bool(true),
	}, child, pulumi.DependsOn([]pulumi.Resource{subscription}))
	if err != nil {
		return topicReady, nil, err
	}
	sinkPublisher, err := pubsub.NewTopicIAMMember(ctx, countName+"-sink", &pubsub.TopicIAMMemberArgs{
		Project: project, Topic: topicID, Role: pulumi.String("roles/pubsub.publisher"), Member: sink.WriterIdentity,
	}, child)
	if err != nil {
		return topicReady, nil, err
	}
	resendPublisher, err := pubsub.NewTopicIAMMember(ctx, countName+"-resend", &pubsub.TopicIAMMemberArgs{
		Project: project, Topic: topicID, Role: pulumi.String("roles/pubsub.publisher"), Member: members[core.IntakeResend],
	}, child, pulumi.DependsOn([]pulumi.Resource{subscription}))
	if err != nil {
		return topicReady, nil, err
	}

	email, monitoringGrant, err := webhookIntakeBacklogIdentity(ctx, name, intakeID, args, members, child)
	if err != nil {
		return topicReady, nil, err
	}
	member := pulumi.Sprintf("serviceAccount:%s", email)
	subscriptionID := subscription.ID().ToStringOutput()
	subscriber, err := pubsub.NewSubscriptionIAMMember(ctx, countName+"-evaluator", &pubsub.SubscriptionIAMMemberArgs{
		Project: project, Subscription: subscriptionID, Role: pulumi.String("roles/pubsub.subscriber"), Member: member,
	}, child)
	if err != nil {
		return topicReady, nil, err
	}
	bucket, err := storage.NewBucket(ctx, name+"-checkpoint", &storage.BucketArgs{
		Name:                     pulumi.String("envoy-intake-" + args.Project + "-" + intakeID[:16]),
		Project:                  project,
		Location:                 pulumi.String(strings.ToUpper(args.Location)),
		UniformBucketLevelAccess: pulumi.Bool(true),
		PublicAccessPrevention:   pulumi.String("enforced"),
		ForceDestroy:             pulumi.Bool(false),
	}, child, pulumi.Protect(true))
	if err != nil {
		return topicReady, nil, err
	}
	checkpoint, err := storage.NewBucketObject(ctx, name+"-checkpoint", &storage.BucketObjectArgs{
		Bucket: bucket.Name, Name: pulumi.String(webhookIntakeCheckpointObject),
		Content: pulumi.String(`{"version":1}`), ContentType: pulumi.String("application/json"),
	}, child, pulumi.Protect(true), pulumi.IgnoreChanges([]string{"content"}))
	if err != nil {
		return topicReady, nil, err
	}
	checkpointGrant, err := storage.NewBucketIAMMember(ctx, name+"-checkpoint-evaluator", &storage.BucketIAMMemberArgs{
		Bucket: bucket.Name, Role: pulumi.String("roles/storage.objectUser"), Member: member,
		Condition: &storage.BucketIAMMemberConditionArgs{
			Title:      pulumi.String("CheckpointObjectOnly"),
			Expression: pulumi.Sprintf(`resource.name == "projects/_/buckets/%s/objects/%s"`, bucket.Name, webhookIntakeCheckpointObject),
		},
	}, child)
	if err != nil {
		return topicReady, nil, err
	}

	serviceName := "intake-" + intakeID + "-backlog"
	stateMetric, countMetric, err := webhookIntakeBacklogMetrics(ctx, name, serviceName, args, child)
	if err != nil {
		return topicReady, nil, err
	}
	deps := []pulumi.Resource{subscriber, checkpoint, checkpointGrant, stateMetric, countMetric}
	if monitoringGrant != nil {
		deps = append(deps, monitoringGrant)
	}
	ci, other := lanes[core.IntakeCILane], lanes[core.IntakeOtherLane]
	envs := cloudrunv2.ServiceTemplateContainerEnvArray{}
	for _, env := range []struct {
		key   string
		value pulumi.StringInput
	}{
		{"PROJECT", project}, {"SUBSCRIPTION", subscriptionID},
		{"BUCKET", bucket.Name}, {"OBJECT", pulumi.String(webhookIntakeCheckpointObject)},
		{"CI_TOPIC", ci.topic.Name}, {"CI_SUBSCRIPTION", ci.subscription.Name},
		{"OTHER_TOPIC", other.topic.Name}, {"OTHER_SUBSCRIPTION", other.subscription.Name},
	} {
		envs = append(envs, cloudrunv2.ServiceTemplateContainerEnvArgs{
			Name: pulumi.String("ENVOY_INTAKE_BACKLOG_" + env.key), Value: env.value,
		})
	}
	service, err := cloudrunv2.NewService(ctx, name, &cloudrunv2.ServiceArgs{
		Name:               pulumi.String(serviceName),
		Project:            project,
		Location:           pulumi.String(args.Location),
		Ingress:            pulumi.String("INGRESS_TRAFFIC_INTERNAL_ONLY"),
		InvokerIamDisabled: pulumi.Bool(false),
		DefaultUriDisabled: pulumi.Bool(true),
		DeletionProtection: pulumi.Bool(false),
		Scaling: &cloudrunv2.ServiceScalingArgs{
			ScalingMode: pulumi.String("MANUAL"), ManualInstanceCount: pulumi.Int(1),
		},
		Template: &cloudrunv2.ServiceTemplateArgs{
			ServiceAccount: email,
			Containers: cloudrunv2.ServiceTemplateContainerArray{cloudrunv2.ServiceTemplateContainerArgs{
				Image: webhookIntakeImage("backlogImage", args.BacklogImage),
				Envs:  envs,
				Ports: &cloudrunv2.ServiceTemplateContainerPortsArgs{ContainerPort: pulumi.Int(8080)},
				Resources: &cloudrunv2.ServiceTemplateContainerResourcesArgs{
					CpuIdle: pulumi.Bool(false),
					Limits:  pulumi.StringMap{"cpu": pulumi.String("2"), "memory": pulumi.String("2Gi")},
				},
				StartupProbe: &cloudrunv2.ServiceTemplateContainerStartupProbeArgs{
					HttpGet:          &cloudrunv2.ServiceTemplateContainerStartupProbeHttpGetArgs{Path: pulumi.String("/readyz")},
					PeriodSeconds:    pulumi.Int(4),
					TimeoutSeconds:   pulumi.Int(2),
					FailureThreshold: pulumi.Int(30),
				},
				LivenessProbe: &cloudrunv2.ServiceTemplateContainerLivenessProbeArgs{
					HttpGet:        &cloudrunv2.ServiceTemplateContainerLivenessProbeHttpGetArgs{Path: pulumi.String("/healthz")},
					PeriodSeconds:  pulumi.Int(10),
					TimeoutSeconds: pulumi.Int(2),
				},
			}},
		},
	}, child, pulumi.DependsOn(deps))
	if err != nil {
		return topicReady, nil, err
	}
	if err := webhookIntakeEvaluatorAlarms(ctx, componentName, args, service, stateMetric, channels, child); err != nil {
		return topicReady, nil, err
	}
	topicReady = pulumi.All(topicID, resendPublisher.ID(), sinkPublisher.ID(), service.ID()).ApplyT(func(values []any) string {
		return values[0].(string)
	}).(pulumi.StringOutput)
	return topicReady, []pulumi.Resource{sink, sinkPublisher, service}, nil
}

func webhookIntakeCloudRunStdoutFilter(args *WebhookIntakeArgs, serviceName string) string {
	return fmt.Sprintf(`resource.type = "cloud_run_revision" AND resource.labels.project_id = %q AND resource.labels.service_name = %q AND resource.labels.location = %q AND log_id("run.googleapis.com/stdout")`,
		args.Project, serviceName, args.Location)
}

func webhookIntakeBacklogIdentity(ctx *pulumi.Context, name, intakeID string, args *WebhookIntakeArgs, members map[string]pulumi.StringOutput, child pulumi.ResourceOption) (pulumi.StringOutput, *projects.IAMMember, error) {
	project := pulumi.String(args.Project)
	var email pulumi.StringOutput
	if args.BacklogServiceAccount != nil {
		email = webhookIntakeAccountEmail("backlogServiceAccount", args.BacklogServiceAccount)
	} else {
		account, err := serviceaccount.NewAccount(ctx, name, &serviceaccount.AccountArgs{
			AccountId: pulumi.String("intake-b-" + intakeID), DisplayName: pulumi.String("Webhook intake backlog evaluator"), Project: project,
		}, child)
		if err != nil {
			return email, nil, err
		}
		email = account.Email
	}
	email = pulumi.All(email, members[core.IntakeReceiver], members[core.IntakeListener], members[core.IntakeResend]).ApplyT(func(values []any) (string, error) {
		email := values[0].(string)
		for _, actor := range values[1:] {
			if strings.EqualFold("serviceAccount:"+email, actor.(string)) {
				return "", core.InputErrorf("backlogServiceAccount", "backlogServiceAccount: must differ from the receiver, listener and resend identities")
			}
		}
		return email, nil
	}).(pulumi.StringOutput)
	if args.BacklogServiceAccount != nil {
		return email, nil, nil
	}
	role, err := projects.NewIAMCustomRole(ctx, name+"-monitoring", &projects.IAMCustomRoleArgs{
		Project: project, RoleId: pulumi.String("intakeBacklog_" + intakeID), Title: pulumi.String("Read webhook intake native metrics"),
		Permissions: pulumi.StringArray{pulumi.String("monitoring.timeSeries.list")},
	}, child)
	if err != nil {
		return email, nil, err
	}
	grant, err := projects.NewIAMMember(ctx, name+"-monitoring-evaluator", &projects.IAMMemberArgs{
		Project: project, Role: role.Name, Member: pulumi.Sprintf("serviceAccount:%s", email),
	}, child)
	return email, grant, err
}
