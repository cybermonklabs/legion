package gcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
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
	require.Equal(t, "projects/"+project+"/topics/"+webhookIntakePhysicalName(topic.Name, "topics"), topicID)
	require.True(t, subscription.RPC.GetProtect())
	require.Equal(t, "pubsub.googleapis.com/"+topicID, sink.Inputs["destination"].StringValue())
	require.Equal(t, project, sink.Inputs["project"].StringValue())
	require.True(t, sink.Inputs["uniqueWriterIdentity"].BoolValue())
	require.Contains(t, receiver.RPC.GetDependencies(), webhookIntakeChildURN(t, sink))
	require.Contains(t, sink.RPC.GetDependencies(), webhookIntakeChildURN(t, subscription))

	filter := sink.Inputs["filter"].StringValue()
	scope := webhookIntakeTestInputs()
	for label, value := range map[string]string{
		"project_id":     project,
		"service_name":   receiver.Inputs["name"].StringValue(),
		"location":       receiver.Inputs["location"].StringValue(),
		"cluster_name":   scope["listenerCluster"].AsString(),
		"namespace_name": scope["listenerNamespace"].AsString(),
		"container_name": scope["listenerContainer"].AsString(),
	} {
		require.Contains(t, filter, fmt.Sprintf(`resource.labels.%s = %q`, label, value))
	}
	require.Contains(t, filter, fmt.Sprintf(`resource.labels.location = %q`, scope["listenerLocation"].AsString()))

	publishers := webhookIntakeDeclaredQueueGrants(t, m)[topicID]
	require.Contains(t, publishers, webhookIntakeTestSinkWriter, "the Logging Router can send count records")
	require.Contains(t, publishers, scope["resendMember"].AsString(), "the resend command can submit counts directly")
	require.Len(t, publishers, 2, "only the Logging Router and resend can publish counts")
	sinkGrant := publishers[webhookIntakeTestSinkWriter]
	require.Contains(t, sinkGrant.RPC.GetPropertyDependencies()["member"].GetUrns(), webhookIntakeChildURN(t, sink))
	require.Contains(t, receiver.RPC.GetDependencies(), webhookIntakeChildURN(t, sinkGrant))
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
	require.Equal(t, webhookIntakeTestEvaluatorEmail, email)
	require.Equal(t, "INGRESS_TRAFFIC_INTERNAL_ONLY", service.Inputs["ingress"].StringValue())
	require.False(t, service.Inputs["invokerIamDisabled"].BoolValue())
	require.True(t, service.Inputs["defaultUriDisabled"].BoolValue())
	scaling := service.Inputs["scaling"].ObjectValue()
	require.Equal(t, resource.NewProperty("MANUAL"), scaling["scalingMode"], "autoscaling started competing consumers on the count subscription")
	require.Equal(t, resource.NewProperty(float64(1)), scaling["manualInstanceCount"], "one background evaluator can read the queue and replace its checkpoint")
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
	require.True(t, bucket.RPC.GetProtect())
	require.Equal(t, bucketName, checkpoint.Inputs["bucket"].StringValue())
	require.Equal(t, "checkpoint.json", objectName, "the evaluator only loads checkpoint.json")
	content, _ := pulumitest.Plain(checkpoint.Inputs["content"])
	var seed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(content.StringValue()), &seed))
	require.Equal(t, map[string]json.RawMessage{"version": json.RawMessage("1")}, seed, "the evaluator must start with an empty version-one checkpoint")
	require.True(t, checkpoint.RPC.GetProtect())
	require.Contains(t, checkpoint.RPC.GetIgnoreChanges(), "content")

	role := m.One(t, webhookIntakeTestCustomRole)
	monitoringGrant := m.One(t, webhookIntakeTestProjectIAM)
	checkpointGrant := m.One(t, webhookIntakeTestBucketIAM)
	project := service.Inputs["project"].StringValue()
	subscription := m.Named(t, webhookIntakeTestSubscription, "example-backlog-counts")
	subscriptionID := "projects/" + project + "/subscriptions/" + webhookIntakePhysicalName(subscription.Name, "subscriptions")
	member := "serviceAccount:" + webhookIntakeTestEvaluatorEmail
	subscribers := webhookIntakeDeclaredQueueGrants(t, m)[subscriptionID]
	require.Contains(t, subscribers, member, "the evaluator can pull count records")
	require.Len(t, subscribers, 1, "the evaluator alone pulls from the count subscription")
	countGrant := subscribers[member]

	t.Run("native_time_series_read", func(t *testing.T) {
		require.Equal(t, webhookIntakeTestProject, role.Inputs["project"].StringValue())
		require.Equal(t, webhookIntakeTestProject, monitoringGrant.Inputs["project"].StringValue())
		require.Equal(t, member, monitoringGrant.Inputs["member"].StringValue())
		require.Equal(t, "projects/"+webhookIntakeTestProject+"/roles/"+role.Inputs["roleId"].StringValue(), monitoringGrant.Inputs["role"].StringValue())
		require.True(t, monitoringGrant.Inputs["condition"].IsNull(), "the evaluator can list native time series in the project")
		require.Contains(t, monitoringGrant.RPC.GetPropertyDependencies()["role"].GetUrns(), webhookIntakeChildURN(t, role))
		require.Equal(t, []resource.PropertyValue{resource.NewProperty("monitoring.timeSeries.list")}, role.Inputs["permissions"].ArrayValue(),
			"the evaluator can list native time series without project-wide writes, delivery access, or secret access")
	})

	t.Run("checkpoint_replacement", func(t *testing.T) {
		require.Equal(t, member, checkpointGrant.Inputs["member"].StringValue(), "the component grants checkpoint access only to the evaluator")
		require.Equal(t, bucketName, checkpointGrant.Inputs["bucket"].StringValue())
		require.Equal(t, "roles/storage.objectUser", checkpointGrant.Inputs["role"].StringValue(), "replacement requires both object create and delete permissions")
		condition := checkpointGrant.Inputs["condition"]
		require.True(t, condition.IsObject())
		require.Equal(t, fmt.Sprintf(`resource.name == %q`, "projects/_/buckets/"+bucketName+"/objects/"+objectName),
			condition.ObjectValue()["expression"].StringValue(), "the grant covers the exact checkpoint and excludes sibling objects")
		for _, reg := range m.Registrations() {
			if strings.HasPrefix(reg.Type, "gcp:storage/bucketIAM") {
				require.Equal(t, webhookIntakeChildURN(t, checkpointGrant), webhookIntakeChildURN(t, reg), "unexpected checkpoint bucket grant")
			}
		}
	})

	grantURNs := make(map[string]bool)
	for _, grant := range []pulumitest.Registration{countGrant, checkpointGrant, monitoringGrant} {
		urn := webhookIntakeChildURN(t, grant)
		grantURNs[urn] = true
		require.Contains(t, service.RPC.GetDependencies(), urn)
	}
	for _, reg := range m.Registrations() {
		if grantee := reg.Inputs["member"]; grantee.IsString() && grantee.StringValue() == member {
			require.Contains(t, grantURNs, webhookIntakeChildURN(t, reg), "unexpected evaluator grant %s", reg.Name)
		}
	}
	require.Contains(t, service.RPC.GetDependencies(), webhookIntakeChildURN(t, checkpoint))

	envs := make(map[string]string)
	for _, item := range container["envs"].ArrayValue() {
		env := item.ObjectValue()
		envs[env["name"].StringValue()] = env["value"].StringValue()
	}
	require.Equal(t, project, envs["ENVOY_INTAKE_BACKLOG_PROJECT"])
	require.Equal(t, subscriptionID, envs["ENVOY_INTAKE_BACKLOG_SUBSCRIPTION"])
	require.Equal(t, bucketName, envs["ENVOY_INTAKE_BACKLOG_BUCKET"])
	require.Equal(t, objectName, envs["ENVOY_INTAKE_BACKLOG_OBJECT"])
	for _, lane := range []struct{ name, env string }{{"example-ci", "CI"}, {"example-other", "OTHER"}} {
		work := m.Named(t, webhookIntakeTestSubscription, lane.name)
		topic := m.Named(t, webhookIntakeTestTopic, lane.name)
		require.Equal(t, webhookIntakePhysicalName(topic.Name, "topics"), envs["ENVOY_INTAKE_BACKLOG_"+lane.env+"_TOPIC"])
		require.Equal(t, webhookIntakePhysicalName(work.Name, "subscriptions"), envs["ENVOY_INTAKE_BACKLOG_"+lane.env+"_SUBSCRIPTION"])
	}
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
