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
	"github.com/sjawhar/envoy/internal/intake/backlog"
)

const webhookIntakeCheckpointObject = "checkpoint.json"

func newWebhookIntakeBacklog(ctx *pulumi.Context, componentName, intakeID, receiverName string, args *WebhookIntakeArgs, lanes map[string]webhookIntakeLane, members map[string]pulumi.StringOutput, channels webhookIntakeAlertChannels, child pulumi.ResourceOption) (pulumi.StringOutput, []pulumi.Resource, error) {
	var topicReady pulumi.StringOutput
	project := pulumi.String(args.Project)
	name := componentName + "-backlog"
	countName, batchName := name+"-counts", name+"-batches"
	topicID, rawSubscription, err := newWebhookIntakeCountQueue(ctx, countName, project, child)
	if err != nil {
		return topicReady, nil, err
	}
	batchTopicID, batchSubscription, err := newWebhookIntakeCountQueue(ctx, batchName, project, child)
	if err != nil {
		return topicReady, nil, err
	}

	receiver := webhookIntakeCloudRunStdoutFilter(args, receiverName)
	if args.KubernetesReceiver != nil {
		receiver = webhookIntakePodFilter(args, args.KubernetesReceiver.Container) + ` AND log_id("stdout")`
	}
	filter := fmt.Sprintf(`jsonPayload.msg =~ "^%s$" AND jsonPayload.lane =~ "^(%s|%s)$" AND ((%s AND jsonPayload.producer =~ "^%s$" AND jsonPayload.operation =~ "^(%s|%s)$") OR (%s AND log_id("stdout") AND jsonPayload.producer =~ "^%s$" AND jsonPayload.operation =~ "^%s$"))`,
		backlog.CountMessage, core.IntakeCILane, core.IntakeOtherLane,
		receiver, backlog.Receiver, backlog.StoreStarted, backlog.NotStored,
		webhookIntakeListenerFilter(args), backlog.Listener, backlog.Acknowledged)
	sink, err := logging.NewProjectSink(ctx, countName, &logging.ProjectSinkArgs{
		Project:              project,
		Filter:               pulumi.String(filter),
		Destination:          pulumi.Sprintf("pubsub.googleapis.com/%s", topicID),
		UniqueWriterIdentity: pulumi.Bool(true),
	}, child, pulumi.DependsOn([]pulumi.Resource{rawSubscription}))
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
	}, child, pulumi.DependsOn([]pulumi.Resource{rawSubscription}))
	if err != nil {
		return topicReady, nil, err
	}

	email, monitoringGrant, err := webhookIntakeBacklogIdentity(ctx, name, intakeID, args, members, child)
	if err != nil {
		return topicReady, nil, err
	}
	member := pulumi.Sprintf("serviceAccount:%s", email)
	batchSubscriptionID := batchSubscription.ID().ToStringOutput()
	subscriber, err := pubsub.NewSubscriptionIAMMember(ctx, batchName+"-evaluator", &pubsub.SubscriptionIAMMemberArgs{
		Project: project, Subscription: batchSubscriptionID, Role: pulumi.String("roles/pubsub.subscriber"), Member: member,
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
	// The evaluator owns the checkpoint after seeding. The Google provider also
	// diffs the generation and checksums when the live content changes.
	checkpoint, err := storage.NewBucketObject(ctx, name+"-checkpoint", &storage.BucketObjectArgs{
		Bucket: bucket.Name, Name: pulumi.String(webhookIntakeCheckpointObject),
		Content: pulumi.String(`{"version":1}`), ContentType: pulumi.String("application/json"),
	}, child, pulumi.Protect(true), pulumi.IgnoreChanges([]string{"content", "detectMd5hash", "crc32c", "generation", "md5hash"}))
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
	image := webhookIntakeImage("backlogImage", args.BacklogImage)
	relayName := serviceName + "-relay"
	progress, err := logging.NewMetric(ctx, name+"-relay-progress", &logging.MetricArgs{
		Project:     project,
		Filter:      pulumi.String(webhookIntakeCloudRunStdoutFilter(args, relayName) + fmt.Sprintf(` AND jsonPayload.msg = %q`, backlog.RelayProgressMessage)),
		Description: pulumi.String("Webhook intake relay progress after reading raw counts and publishing batches"),
	}, child)
	if err != nil {
		return topicReady, nil, err
	}
	stateMetric, countMetric, err := webhookIntakeBacklogMetrics(ctx, name, serviceName, args, child)
	if err != nil {
		return topicReady, nil, err
	}
	deps := []pulumi.Resource{subscriber, checkpoint, checkpointGrant, stateMetric, countMetric}
	if monitoringGrant != nil {
		deps = append(deps, monitoringGrant)
	}
	ci, other := lanes[core.IntakeCILane], lanes[core.IntakeOtherLane]
	evaluatorEnv := cloudrunv2.ServiceTemplateContainerEnvArray{
		webhookIntakeBacklogEnv("PROJECT", project),
		webhookIntakeBacklogEnv("REGION", pulumi.String(args.Location)),
		webhookIntakeBacklogEnv("SUBSCRIPTION", batchSubscriptionID),
		webhookIntakeBacklogEnv("BATCHED", pulumi.String("1")),
		webhookIntakeBacklogEnv("BUCKET", bucket.Name),
		webhookIntakeBacklogEnv("OBJECT", pulumi.String(webhookIntakeCheckpointObject)),
		webhookIntakeBacklogEnv("CI_TOPIC", ci.topic.Name),
		webhookIntakeBacklogEnv("CI_SUBSCRIPTION", ci.subscription.Name),
		webhookIntakeBacklogEnv("OTHER_TOPIC", other.topic.Name),
		webhookIntakeBacklogEnv("OTHER_SUBSCRIPTION", other.subscription.Name),
	}
	container := webhookIntakeCountContainer(image, "2", "2Gi", append(evaluatorEnv, webhookIntakeKubernetesCountEnv(args)...))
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
			Containers:     cloudrunv2.ServiceTemplateContainerArray{container},
		},
	}, child, pulumi.DependsOn(deps))
	if err != nil {
		return topicReady, nil, err
	}
	relay, err := newWebhookIntakeCountRelay(ctx, name+"-relay", relayName, intakeID, args, image,
		email, members, rawSubscription, batchTopicID, batchSubscription, progress, service, child)
	if err != nil {
		return topicReady, nil, err
	}
	if err := webhookIntakeEvaluatorAlarms(ctx, componentName, args, service, relay, stateMetric, progress,
		rawSubscription.Name, batchSubscription.Name, channels, child); err != nil {
		return topicReady, nil, err
	}
	topicReady = pulumi.All(topicID, resendPublisher.ID(), sinkPublisher.ID(), service.ID(), relay.ID()).ApplyT(func(values []any) string {
		return values[0].(string)
	}).(pulumi.StringOutput)
	return topicReady, []pulumi.Resource{sink, sinkPublisher, service, relay}, nil
}

func newWebhookIntakeCountQueue(ctx *pulumi.Context, name string, project pulumi.String, child pulumi.ResourceOption) (pulumi.StringOutput, *pubsub.Subscription, error) {
	topic, err := pubsub.NewTopic(ctx, name, &pubsub.TopicArgs{Project: project}, child)
	if err != nil {
		return pulumi.StringOutput{}, nil, err
	}
	topicID := topic.ID().ToStringOutput()
	subscription, err := pubsub.NewSubscription(ctx, name, &pubsub.SubscriptionArgs{
		Project:                  project,
		Topic:                    topicID,
		AckDeadlineSeconds:       pulumi.Int(60),
		ExpirationPolicy:         &pubsub.SubscriptionExpirationPolicyArgs{Ttl: pulumi.String("")},
		MessageRetentionDuration: pulumi.String("2678400s"),
	}, child, pulumi.Protect(true))
	return topicID, subscription, err
}

func newWebhookIntakeCountRelay(ctx *pulumi.Context, name, serviceName, intakeID string, args *WebhookIntakeArgs, image pulumi.StringOutput, evaluator pulumi.StringOutput, members map[string]pulumi.StringOutput, raw *pubsub.Subscription, batchTopic pulumi.StringOutput, batches *pubsub.Subscription, progress *logging.Metric, writer *cloudrunv2.Service, child pulumi.ResourceOption) (*cloudrunv2.Service, error) {
	project := pulumi.String(args.Project)
	const field = "backlogRelayServiceAccount"
	var email pulumi.StringOutput
	if args.BacklogRelayServiceAccount != nil {
		email = webhookIntakeAccountEmail(field, args.BacklogRelayServiceAccount)
	} else {
		account, err := serviceaccount.NewAccount(ctx, name, &serviceaccount.AccountArgs{
			AccountId: pulumi.String("intake-r-" + intakeID), DisplayName: pulumi.String("Webhook intake count relay"), Project: project,
		}, child)
		if err != nil {
			return nil, err
		}
		email = account.Email
	}
	email = pulumi.All(email, evaluator, members[core.IntakeReceiver], members[core.IntakeListener], members[core.IntakeResend]).ApplyT(func(values []any) (string, error) {
		relay := values[0].(string)
		if strings.EqualFold(relay, values[1].(string)) {
			return "", core.InputErrorf(field, "backlogRelayServiceAccount: must differ from the evaluator identity")
		}
		for _, actor := range values[2:] {
			if strings.EqualFold("serviceAccount:"+relay, actor.(string)) {
				return "", core.InputErrorf(field, "backlogRelayServiceAccount: must differ from the receiver, listener and resend identities")
			}
		}
		return relay, nil
	}).(pulumi.StringOutput)
	member := pulumi.Sprintf("serviceAccount:%s", email)
	rawID := raw.ID().ToStringOutput()
	subscriber, err := pubsub.NewSubscriptionIAMMember(ctx, name+"-subscriber", &pubsub.SubscriptionIAMMemberArgs{
		Project: project, Subscription: rawID, Role: pulumi.String("roles/pubsub.subscriber"), Member: member,
	}, child)
	if err != nil {
		return nil, err
	}
	publisher, err := pubsub.NewTopicIAMMember(ctx, name+"-publisher", &pubsub.TopicIAMMemberArgs{
		Project: project, Topic: batchTopic, Role: pulumi.String("roles/pubsub.publisher"), Member: member,
	}, child)
	if err != nil {
		return nil, err
	}
	relayEnv := cloudrunv2.ServiceTemplateContainerEnvArray{
		webhookIntakeBacklogEnv("PROJECT", project),
		webhookIntakeBacklogEnv("REGION", pulumi.String(args.Location)),
		webhookIntakeBacklogEnv("SUBSCRIPTION", rawID),
		webhookIntakeBacklogEnv("RELAY_TOPIC", batchTopic),
	}
	container := webhookIntakeCountContainer(image, "1", "512Mi", append(relayEnv, webhookIntakeKubernetesCountEnv(args)...))
	container.Args = pulumi.StringArray{pulumi.String("relay")}
	return cloudrunv2.NewService(ctx, name, &cloudrunv2.ServiceArgs{
		Name:               pulumi.String(serviceName),
		Project:            project,
		Location:           pulumi.String(args.Location),
		Ingress:            pulumi.String("INGRESS_TRAFFIC_INTERNAL_ONLY"),
		InvokerIamDisabled: pulumi.Bool(false),
		DefaultUriDisabled: pulumi.Bool(true),
		DeletionProtection: pulumi.Bool(false),
		Scaling: &cloudrunv2.ServiceScalingArgs{
			ScalingMode: pulumi.String("AUTOMATIC"), MinInstanceCount: pulumi.Int(4), MaxInstanceCount: pulumi.Int(12),
		},
		Template: &cloudrunv2.ServiceTemplateArgs{
			ServiceAccount: email,
			Containers:     cloudrunv2.ServiceTemplateContainerArray{container},
		},
	}, child, pulumi.DependsOn([]pulumi.Resource{subscriber, publisher, batches, progress, writer}))
}

func webhookIntakeBacklogEnv(key string, value pulumi.StringInput) cloudrunv2.ServiceTemplateContainerEnvArgs {
	return cloudrunv2.ServiceTemplateContainerEnvArgs{Name: pulumi.String("ENVOY_INTAKE_BACKLOG_" + key), Value: value}
}

func webhookIntakeKubernetesCountEnv(args *WebhookIntakeArgs) cloudrunv2.ServiceTemplateContainerEnvArray {
	if args.KubernetesReceiver == nil {
		return nil
	}
	return cloudrunv2.ServiceTemplateContainerEnvArray{
		webhookIntakeBacklogEnv("KUBERNETES_CLUSTER", pulumi.String(args.ListenerCluster)),
		webhookIntakeBacklogEnv("KUBERNETES_LOCATION", pulumi.String(args.ListenerLocation)),
		webhookIntakeBacklogEnv("KUBERNETES_NAMESPACE", pulumi.String(args.ListenerNamespace)),
		webhookIntakeBacklogEnv("RECEIVER_CONTAINER", pulumi.String(args.KubernetesReceiver.Container)),
		webhookIntakeBacklogEnv("LISTENER_CONTAINER", pulumi.String(args.ListenerContainer)),
	}
}

func webhookIntakeCountContainer(image pulumi.StringOutput, cpu, memory string, envs cloudrunv2.ServiceTemplateContainerEnvArray) cloudrunv2.ServiceTemplateContainerArgs {
	return cloudrunv2.ServiceTemplateContainerArgs{
		Image: image,
		Envs:  envs,
		Ports: &cloudrunv2.ServiceTemplateContainerPortsArgs{ContainerPort: pulumi.Int(8080)},
		Resources: &cloudrunv2.ServiceTemplateContainerResourcesArgs{
			CpuIdle: pulumi.Bool(false),
			Limits:  pulumi.StringMap{"cpu": pulumi.String(cpu), "memory": pulumi.String(memory)},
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
	}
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
