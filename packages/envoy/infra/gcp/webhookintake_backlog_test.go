package gcp_test

import (
	"fmt"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	webhookIntakeTestSink       = "gcp:logging/projectSink:ProjectSink"
	webhookIntakeTestSinkWriter = "serviceAccount:log-router@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestBucket     = "gcp:storage/bucket:Bucket"
	webhookIntakeTestObject     = "gcp:storage/bucketObject:BucketObject"
	webhookIntakeTestBucketIAM  = "gcp:storage/bucketIAMMember:BucketIAMMember"
	webhookIntakeTestCustomRole = "gcp:projects/iAMCustomRole:IAMCustomRole"
	webhookIntakeTestProjectIAM = "gcp:projects/iAMMember:IAMMember"
)

func webhookIntakeChildURN(t *testing.T, reg pulumitest.Registration) string {
	t.Helper()
	parent := resource.URN(reg.RPC.GetParent())
	require.True(t, parent.IsValid(), "%s has no component parent", reg.Name)
	require.Equal(t, webhookIntakeTestComponent, string(parent.Type()), reg.Name)
	return string(resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), tokens.Type(reg.Type), reg.Name))
}

func TestWebhookIntakeBacklogConstructWiresCountSourcesBeforeTraffic(t *testing.T) {
	t.Parallel()
	m, response, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)
	receiver := m.Named(t, webhookIntakeTestService, "example-receiver")
	sink := m.One(t, webhookIntakeTestSink)
	topic := m.Named(t, webhookIntakeTestTopic, "example-backlog-counts")
	subscription := m.Named(t, webhookIntakeTestSubscription, topic.Name)
	project := receiver.Inputs["project"].StringValue()
	topicID := subscription.Inputs["topic"].StringValue()
	require.Regexp(t, `^projects/`+project+`/topics/[^/]+$`, topicID)
	require.Equal(t, topicID, response.State.Get("backlogTopic").AsString())
	require.Contains(t, subscription.RPC.GetPropertyDependencies()["topic"].GetUrns(), webhookIntakeChildURN(t, topic))
	require.EqualValues(t, 60, subscription.Inputs["ackDeadlineSeconds"].NumberValue())
	require.True(t, subscription.RPC.GetProtect())
	require.Equal(t, "pubsub.googleapis.com/"+topicID, sink.Inputs["destination"].StringValue())
	require.Equal(t, project, sink.Inputs["project"].StringValue())
	require.True(t, sink.Inputs["uniqueWriterIdentity"].BoolValue())
	require.Contains(t, sink.RPC.GetDependencies(), webhookIntakeChildURN(t, subscription))

	filter := sink.Inputs["filter"].StringValue()
	for _, term := range []string{
		`jsonPayload.msg =~ "^intake backlog count$"`, `jsonPayload.lane =~ "^(ci|other)$"`,
		`resource.type = "cloud_run_revision"`, `log_id("run.googleapis.com/stdout")`,
		fmt.Sprintf(`resource.labels.project_id = %q`, project),
		fmt.Sprintf(`resource.labels.service_name = %q`, receiver.Inputs["name"].StringValue()),
		fmt.Sprintf(`resource.labels.location = %q`, receiver.Inputs["location"].StringValue()),
		`jsonPayload.producer =~ "^receiver$" AND jsonPayload.operation =~ "^(store_started|not_stored)$"`,
		`resource.type = "k8s_container"`, `log_id("stdout")`,
		`resource.labels.cluster_name = "example-cluster"`, `resource.labels.location = "us-central1-b"`,
		`resource.labels.namespace_name = "example-listener"`, `resource.labels.container_name = "webhook-listener"`,
		`jsonPayload.producer =~ "^listener$" AND jsonPayload.operation =~ "^acknowledged$"`,
	} {
		require.Contains(t, filter, term)
	}
	require.NotContains(t, filter, `jsonPayload.producer =~ "^resend$"`)

	var publishers []string
	for _, reg := range m.Registrations() {
		if reg.Type != webhookIntakeTestTopicGrant {
			continue
		}
		target := reg.Inputs["topic"].StringValue()
		member := reg.Inputs["member"].StringValue()
		if member == webhookIntakeTestSinkWriter {
			require.Equal(t, topicID, target)
			require.Contains(t, reg.RPC.GetPropertyDependencies()["member"].GetUrns(), webhookIntakeChildURN(t, sink))
			require.Contains(t, receiver.RPC.GetDependencies(), webhookIntakeChildURN(t, reg))
		}
		if target == topicID {
			require.Equal(t, "roles/pubsub.publisher", reg.Inputs["role"].StringValue())
			publishers = append(publishers, member)
		}
	}
	require.ElementsMatch(t, []string{webhookIntakeTestSinkWriter, webhookIntakeTestResend}, publishers)
}

func TestWebhookIntakeBacklogConstructIsolatesEvaluatorAndPreservesCheckpoint(t *testing.T) {
	t.Parallel()
	imageSource := resource.URN("urn:pulumi:stack::project::pulumi:pulumi:StackReference::backlog-image")
	m, _, err := constructWebhookIntake(t, map[string]property.Value{
		"backlogImage": property.New(webhookIntakeTestBacklogImage).WithDependencies([]resource.URN{imageSource}),
	})
	require.NoError(t, err)
	service := m.Named(t, webhookIntakeTestService, "example-backlog")
	account := m.Named(t, webhookIntakeTestAccount, service.Name)
	template := service.Inputs["template"].ObjectValue()
	email := template["serviceAccount"].StringValue()
	require.Contains(t, service.RPC.GetPropertyDependencies()["template"].GetUrns(), webhookIntakeChildURN(t, account))
	require.Contains(t, service.RPC.GetPropertyDependencies()["template"].GetUrns(), string(imageSource))
	require.NotEqual(t, webhookIntakeTestReceiverEmail, email)
	require.Equal(t, "INGRESS_TRAFFIC_INTERNAL_ONLY", service.Inputs["ingress"].StringValue())
	require.False(t, service.Inputs["invokerIamDisabled"].BoolValue())
	require.True(t, service.Inputs["defaultUriDisabled"].BoolValue())
	scaling := service.Inputs["scaling"].ObjectValue()
	require.EqualValues(t, 1, scaling["minInstanceCount"].NumberValue())
	require.EqualValues(t, 1, scaling["maxInstanceCount"].NumberValue())
	containers := template["containers"].ArrayValue()
	require.Len(t, containers, 1)
	container := containers[0].ObjectValue()
	require.Equal(t, webhookIntakeTestBacklogImage, container["image"].StringValue())
	require.False(t, container["resources"].ObjectValue()["cpuIdle"].BoolValue())
	require.Equal(t, "/readyz", container["startupProbe"].ObjectValue()["httpGet"].ObjectValue()["path"].StringValue())
	require.Equal(t, "/healthz", container["livenessProbe"].ObjectValue()["httpGet"].ObjectValue()["path"].StringValue())

	bucket := m.One(t, webhookIntakeTestBucket)
	checkpoint := m.One(t, webhookIntakeTestObject)
	bucketName := bucket.Inputs["name"].StringValue()
	objectName := checkpoint.Inputs["name"].StringValue()
	require.True(t, bucket.Inputs["uniformBucketLevelAccess"].BoolValue())
	require.Equal(t, "enforced", bucket.Inputs["publicAccessPrevention"].StringValue())
	require.False(t, bucket.Inputs["forceDestroy"].BoolValue())
	require.Equal(t, bucketName, checkpoint.Inputs["bucket"].StringValue())
	require.Equal(t, "checkpoint.json", objectName)
	content := checkpoint.Inputs["content"]
	if plain, secret := pulumitest.Plain(content); secret {
		content = plain
	}
	require.JSONEq(t, `{"version":1}`, content.StringValue())
	require.True(t, checkpoint.RPC.GetProtect())
	require.Contains(t, checkpoint.RPC.GetIgnoreChanges(), "content")

	role := m.One(t, webhookIntakeTestCustomRole)
	m.One(t, webhookIntakeTestProjectIAM)
	permissions := role.Inputs["permissions"].ArrayValue()
	require.Len(t, permissions, 1)
	require.Equal(t, "monitoring.timeSeries.list", permissions[0].StringValue())
	project := service.Inputs["project"].StringValue()
	roleName := "projects/" + project + "/roles/" + role.Inputs["roleId"].StringValue()
	subscription := m.Named(t, webhookIntakeTestSubscription, "example-backlog-counts")
	subscriptionID := "projects/" + project + "/subscriptions/" + subscription.Name + "-subscriptions-physical"

	var grantTypes []string
	for _, reg := range m.Registrations() {
		if member := reg.Inputs["member"]; !member.IsString() || member.StringValue() != "serviceAccount:"+email {
			continue
		}
		grantTypes = append(grantTypes, reg.Type)
		require.Contains(t, service.RPC.GetDependencies(), webhookIntakeChildURN(t, reg))
		switch reg.Type {
		case webhookIntakeTestSubscriptionGrant:
			require.Equal(t, subscriptionID, reg.Inputs["subscription"].StringValue())
			require.Equal(t, "roles/pubsub.subscriber", reg.Inputs["role"].StringValue())
		case webhookIntakeTestBucketIAM:
			require.Equal(t, bucketName, reg.Inputs["bucket"].StringValue())
			require.Equal(t, "roles/storage.objectUser", reg.Inputs["role"].StringValue())
			require.Equal(t, fmt.Sprintf(`resource.name == "projects/_/buckets/%s/objects/%s"`, bucketName, objectName), reg.Inputs["condition"].ObjectValue()["expression"].StringValue())
		case webhookIntakeTestProjectIAM:
			require.Equal(t, project, reg.Inputs["project"].StringValue())
			require.Equal(t, roleName, reg.Inputs["role"].StringValue())
		default:
			t.Fatalf("unexpected evaluator grant %s %s", reg.Type, reg.Name)
		}
	}
	require.ElementsMatch(t, []string{webhookIntakeTestSubscriptionGrant, webhookIntakeTestBucketIAM, webhookIntakeTestProjectIAM}, grantTypes)
	require.Contains(t, service.RPC.GetDependencies(), webhookIntakeChildURN(t, checkpoint))

	envs := make(map[string]string)
	for _, item := range container["envs"].ArrayValue() {
		env := item.ObjectValue()
		envs[env["name"].StringValue()] = env["value"].StringValue()
	}
	want := map[string]string{
		"ENVOY_INTAKE_BACKLOG_PROJECT":      project,
		"ENVOY_INTAKE_BACKLOG_SUBSCRIPTION": subscriptionID,
		"ENVOY_INTAKE_BACKLOG_BUCKET":       bucketName,
		"ENVOY_INTAKE_BACKLOG_OBJECT":       objectName,
	}
	for _, lane := range []struct{ name, upper string }{{"ci", "CI"}, {"other", "OTHER"}} {
		work := m.Named(t, webhookIntakeTestSubscription, "example-"+lane.name)
		topicID := work.Inputs["topic"].StringValue()
		want["ENVOY_INTAKE_BACKLOG_"+lane.upper+"_TOPIC"] = topicID[len("projects/"+project+"/topics/"):]
		want["ENVOY_INTAKE_BACKLOG_"+lane.upper+"_SUBSCRIPTION"] = work.Name + "-subscriptions-physical"
	}
	require.Equal(t, want, envs)
}

func TestWebhookIntakeBacklogConstructUsesPregrantedIdentity(t *testing.T) {
	t.Parallel()
	const email = "bootstrap-evaluator@example-intake.iam.gserviceaccount.com"
	m, _, err := constructWebhookIntake(t, map[string]property.Value{"backlogServiceAccount": property.New(email)})
	require.NoError(t, err)
	m.One(t, webhookIntakeTestAccount)
	require.NotContains(t, m.Types(), webhookIntakeTestCustomRole)
	require.NotContains(t, m.Types(), webhookIntakeTestProjectIAM)
	service := m.Named(t, webhookIntakeTestService, "example-backlog")
	require.Equal(t, email, service.Inputs["template"].ObjectValue()["serviceAccount"].StringValue())
}

func TestWebhookIntakeBacklogConstructRequiresAnImage(t *testing.T) {
	t.Parallel()
	_, _, err := constructWebhookIntake(t, map[string]property.Value{"backlogImage": property.New(property.Null)})
	require.ErrorContains(t, err, "backlogImage")
}

func TestWebhookIntakeBacklogConstructRejectsUnpinnedImageAndSharedIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ field, value, message string }{
		{"backlogImage", "example/evaluator:current", "backlogImage: must be pinned by digest"},
		{"backlogServiceAccount", "resend@example-intake.iam.gserviceaccount.com", "backlogServiceAccount: must differ"},
		{"backlogServiceAccount", webhookIntakeTestReceiverEmail, "backlogServiceAccount: must differ"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, _, err := constructWebhookIntake(t, map[string]property.Value{tc.field: property.New(tc.value)})
			require.ErrorContains(t, err, tc.message)
		})
	}
}
