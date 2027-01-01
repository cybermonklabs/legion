package gcp_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	backlogconfig "github.com/sjawhar/envoy/internal/intake/backlog/config"
)

const (
	webhookIntakeTestSink       = "gcp:logging/projectSink:ProjectSink"
	webhookIntakeTestSinkWriter = "serviceAccount:log-router@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestBucket     = "gcp:storage/bucket:Bucket"
	webhookIntakeTestObject     = "gcp:storage/bucketObject:BucketObject"
	webhookIntakeTestBucketIAM  = "gcp:storage/bucketIAMMember:BucketIAMMember"
	webhookIntakeTestCustomRole = "gcp:projects/iAMCustomRole:IAMCustomRole"
	webhookIntakeTestProjectIAM = "gcp:projects/iAMMember:IAMMember"
	webhookIntakeTestMetric     = "gcp:logging/metric:Metric"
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
	subscription := m.Named(t, webhookIntakeTestSubscription, "example-backlog-batches")
	subscriptionID := "projects/" + project + "/subscriptions/" + webhookIntakePhysicalName(subscription.Name, "subscriptions")
	member := "serviceAccount:" + webhookIntakeTestEvaluatorEmail
	subscribers := webhookIntakeDeclaredQueueGrants(t, m)[subscriptionID]
	require.Contains(t, subscribers, member, "the evaluator can pull count records")
	require.Len(t, subscribers, 1, "the evaluator alone pulls from the count subscription")
	countGrant := subscribers[member]

	t.Run("native_time_series_read", func(t *testing.T) {
		require.Equal(t, webhookIntakeTestProject, role.Inputs["project"].StringValue())
		require.Equal(t, project, monitoringGrant.Inputs["project"].StringValue())
		require.Equal(t, member, monitoringGrant.Inputs["member"].StringValue())
		require.Equal(t, "projects/"+webhookIntakeTestProject+"/roles/"+role.Inputs["roleId"].StringValue(), monitoringGrant.Inputs["role"].StringValue())
		require.True(t, monitoringGrant.Inputs["condition"].IsNull(), "the evaluator can list native time series in the project")
		require.Contains(t, monitoringGrant.RPC.GetPropertyDependencies()["role"].GetUrns(), webhookIntakeChildURN(t, role))
		const readSeries = "monitoring.timeSeries.list"
		permissions := role.Inputs["permissions"]
		require.True(t, permissions.IsArray())
		assigned := make(map[string]int)
		for _, permission := range permissions.ArrayValue() {
			require.True(t, permission.IsString())
			assigned[permission.StringValue()]++
		}
		require.Equal(t, map[string]int{readSeries: 1}, assigned)
	})

	t.Run("checkpoint_replacement", func(t *testing.T) {
		require.Equal(t, member, checkpointGrant.Inputs["member"].StringValue(), "the component grants checkpoint access only to the evaluator")
		require.Equal(t, bucketName, checkpointGrant.Inputs["bucket"].StringValue())
		roleActions, known := intakeStorageRoleActions[checkpointGrant.Inputs["role"].StringValue()]
		require.True(t, known, "unmodeled checkpoint role %q", checkpointGrant.Inputs["role"].StringValue())
		condition := checkpointGrant.Inputs["condition"]
		require.True(t, condition.IsObject())
		expression := intakeParse(t, condition.ObjectValue()["expression"].StringValue())
		expression.expect("resource.name")
		expression.expect("==")
		protectedName := expression.value()
		require.Empty(t, expression.tokens, "the grant must name exactly one resource")

		bucketResource := "projects/_/buckets/" + bucketName
		checkpointResource := bucketResource + "/objects/" + objectName
		can := func(target, action string) bool {
			return target == protectedName && slices.Contains(roleActions, action)
		}
		for _, action := range []string{"storage.objects.get", "storage.objects.create", "storage.objects.delete"} {
			require.True(t, can(checkpointResource, action), "the evaluator requests %s on the checkpoint", action)
		}
		require.False(t, can(checkpointResource, "storage.objects.setIamPolicy"))
		require.False(t, can(checkpointResource, "storage.objects.setRetention"))
		require.False(t, can(bucketResource, "storage.objects.list"))
		require.False(t, can(bucketResource, "storage.buckets.delete"))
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

	cfg := webhookIntakeCountConfig(t, container, false)
	require.Equal(t, project, cfg.Project)
	require.Equal(t, service.Inputs["location"].StringValue(), cfg.Region)
	require.Equal(t, subscriptionID, cfg.Subscription)
	require.True(t, cfg.Batched)
	require.Equal(t, bucketName, cfg.Bucket)
	require.Equal(t, objectName, cfg.Object)
	require.Empty(t, cfg.Pods, "Cloud Run mode has no Kubernetes count scope")
	for _, lane := range []struct {
		name string
		work backlogconfig.WorkLane
	}{{"example-ci", cfg.CI}, {"example-other", cfg.Other}} {
		work := m.Named(t, webhookIntakeTestSubscription, lane.name)
		topic := m.Named(t, webhookIntakeTestTopic, lane.name)
		require.Equal(t, webhookIntakePhysicalName(topic.Name, "topics"), lane.work.Topic)
		require.Equal(t, webhookIntakePhysicalName(work.Name, "subscriptions"), lane.work.Subscription)
	}
}

func TestWebhookIntakeBacklogCheckpointKeepsLiveContentAfterRefresh(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)
	checkpoint := m.One(t, webhookIntakeTestObject)
	refreshed := checkpoint.Inputs.Copy()
	refreshed["detectMd5hash"] = resource.NewStringProperty("zPDWSs/GCl2joLK3jQOn2Q==")

	diffAfterRefresh := func(ignored []string) *resource.ObjectDiff {
		planned := checkpoint.Inputs.Copy()
		for _, name := range ignored {
			path, err := resource.ParsePropertyPath(name)
			require.NoError(t, err)
			require.True(t, path.Reset(refreshed, planned), name)
		}
		if _, explicitlySet := planned["detectMd5hash"]; !explicitlySet {
			planned["detectMd5hash"] = resource.NewStringProperty("different hash")
		}
		return refreshed.Diff(planned)
	}

	control := diffAfterRefresh([]string{"content"})
	require.NotNil(t, control, "the original content-only ignore lets the provider use its default instead of the live hash")
	require.Equal(t, resource.ValueDiff{
		Old: refreshed["detectMd5hash"],
		New: resource.NewStringProperty("different hash"),
	}, control.Updates["detectMd5hash"])
	require.Nil(t, diffAfterRefresh(checkpoint.RPC.GetIgnoreChanges()),
		"the provider must keep the live hash when planning against a refreshed checkpoint")
}

var intakeStorageRoleActions = map[string][]string{
	"roles/storage.objectViewer":  {"storage.objects.get", "storage.objects.list"},
	"roles/storage.objectCreator": {"storage.objects.create"},
	"roles/storage.objectUser":    {"storage.objects.get", "storage.objects.create", "storage.objects.delete", "storage.objects.list"},
	"roles/storage.objectAdmin":   {"storage.objects.get", "storage.objects.create", "storage.objects.delete", "storage.objects.list", "storage.objects.setIamPolicy", "storage.objects.setRetention"},
	"roles/storage.admin":         {"storage.objects.get", "storage.objects.create", "storage.objects.delete", "storage.objects.list", "storage.objects.setIamPolicy", "storage.objects.setRetention", "storage.buckets.delete"},
}

func TestWebhookIntakeBacklogConstructUsesPregrantedIdentity(t *testing.T) {
	t.Parallel()
	const evaluatorEmail = "bootstrap-evaluator@example-intake.iam.gserviceaccount.com"
	const relayEmail = "bootstrap-relay@example-intake.iam.gserviceaccount.com"
	relayIdentity := resource.URN("urn:pulumi:stack::project::gcp:serviceaccount/account:Account::bootstrap-relay")
	m, response, err := constructWebhookIntake(t, map[string]property.Value{
		"backlogServiceAccount":      property.New(evaluatorEmail),
		"backlogRelayServiceAccount": property.New(relayEmail).WithDependencies([]resource.URN{relayIdentity}),
	})
	require.NoError(t, err)
	require.Equal(t, "example-receiver", m.One(t, webhookIntakeTestAccount).Name)
	require.NotContains(t, m.Types(), webhookIntakeTestCustomRole)
	require.NotContains(t, m.Types(), webhookIntakeTestProjectIAM)
	pipeline := webhookIntakeBacklogPipelineOf(t, m, response.State.Get("backlogTopic").AsString())
	require.Equal(t, evaluatorEmail, pipeline.evaluator.Inputs["template"].ObjectValue()["serviceAccount"].StringValue())
	require.Equal(t, relayEmail, pipeline.relay.Inputs["template"].ObjectValue()["serviceAccount"].StringValue())
	requireWebhookIntakeSeparateCountRights(t, m, pipeline)
	require.Contains(t, pipeline.relay.RPC.GetPropertyDependencies()["template"].GetUrns(), string(relayIdentity))
	grants := webhookIntakeDeclaredQueueGrants(t, m)
	for _, target := range []string{pipeline.rawSubscriptionID, pipeline.batchTopicID} {
		grant := grants[target]["serviceAccount:"+relayEmail]
		require.Contains(t, grant.RPC.GetPropertyDependencies()["member"].GetUrns(), string(relayIdentity))
	}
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
		{"backlogRelayServiceAccount", webhookIntakeTestEvaluatorEmail, "backlogRelayServiceAccount: must differ"},
		{"backlogRelayServiceAccount", webhookIntakeTestReceiverEmail, "backlogRelayServiceAccount: must differ"},
		{"backlogRelayServiceAccount", "resend@example-intake.iam.gserviceaccount.com", "backlogRelayServiceAccount: must differ"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, _, err := constructWebhookIntake(t, map[string]property.Value{tc.field: property.New(tc.value)})
			require.ErrorContains(t, err, tc.message)
		})
	}
}

type webhookIntakeBacklogPipeline struct {
	rawSubscriptionID, batchTopicID, batchSubscriptionID string
	rawSubscription, batchSubscription, relay, evaluator pulumitest.Registration
	relayContainer                                       resource.PropertyMap
	relayConfig, evaluatorConfig                         backlogconfig.Config
}

func webhookIntakeBacklogPipelineOf(t *testing.T, m *pulumitest.Mocks, rawTopicID string) webhookIntakeBacklogPipeline {
	t.Helper()
	var relays []pulumitest.Registration
	for _, reg := range m.Registrations() {
		if reg.Type != webhookIntakeTestService {
			continue
		}
		if args := webhookIntakeContainer(t, reg)["args"]; args.IsArray() && slices.Equal(webhookIntakeStrings(args), []string{"relay"}) {
			relays = append(relays, reg)
		}
	}
	if len(relays) != 1 {
		t.Fatalf("%d Cloud Run services run container args [relay], want 1 relay from the raw count subscription to the evaluator", len(relays))
	}
	pipeline := webhookIntakeBacklogPipeline{relay: relays[0], evaluator: m.Named(t, webhookIntakeTestService, "example-backlog")}
	pipeline.relayContainer = webhookIntakeContainer(t, pipeline.relay)
	pipeline.relayConfig = webhookIntakeCountConfig(t, pipeline.relayContainer, true)
	pipeline.evaluatorConfig = webhookIntakeCountConfig(t, webhookIntakeContainer(t, pipeline.evaluator), false)
	pipeline.rawSubscription = webhookIntakeSubscriptionOn(t, m, rawTopicID)
	pipeline.rawSubscriptionID = webhookIntakeTestID(pipeline.rawSubscription)
	pipeline.batchSubscription = m.Named(t, webhookIntakeTestSubscription, "example-backlog-batches")
	pipeline.batchTopicID = pipeline.batchSubscription.Inputs["topic"].StringValue()
	pipeline.batchSubscriptionID = webhookIntakeTestID(pipeline.batchSubscription)
	return pipeline
}

func webhookIntakeTestID(reg pulumitest.Registration) string {
	collection := "subscriptions"
	if reg.Type == webhookIntakeTestTopic {
		collection = "topics"
	}
	return "projects/" + webhookIntakeTestProject + "/" + collection + "/" + webhookIntakePhysicalName(reg.Name, collection)
}

func webhookIntakeSubscriptionOn(t *testing.T, m *pulumitest.Mocks, topicID string) pulumitest.Registration {
	t.Helper()
	var found []pulumitest.Registration
	for _, reg := range m.Registrations() {
		if topic := reg.Inputs["topic"]; reg.Type == webhookIntakeTestSubscription && topic.IsString() && topic.StringValue() == topicID {
			found = append(found, reg)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d subscriptions read %s, want 1", len(found), topicID)
	}
	return found[0]
}

func webhookIntakeContainer(t *testing.T, service pulumitest.Registration) resource.PropertyMap {
	t.Helper()
	containers := service.Inputs["template"].ObjectValue()["containers"].ArrayValue()
	require.Len(t, containers, 1, service.Name)
	return containers[0].ObjectValue()
}

func webhookIntakeCountConfig(t *testing.T, container resource.PropertyMap, relay bool) backlogconfig.Config {
	t.Helper()
	require.True(t, container["envs"].IsArray())
	envs := make(map[string]string)
	for _, item := range container["envs"].ArrayValue() {
		env := item.ObjectValue()
		require.True(t, env["value"].IsString())
		envs[env["name"].StringValue()] = env["value"].StringValue()
	}
	cfg, err := backlogconfig.Read(func(key string) string { return envs[key] }, relay)
	require.NoError(t, err)
	return cfg
}

func webhookIntakeStrings(values resource.PropertyValue) []string {
	items := make([]string, 0, len(values.ArrayValue()))
	for _, value := range values.ArrayValue() {
		if !value.IsString() {
			return nil
		}
		items = append(items, value.StringValue())
	}
	return items
}

func webhookIntakeReaches(t *testing.T, m *pulumitest.Mocks, from, to pulumitest.Registration) bool {
	t.Helper()
	children := make(map[string]pulumitest.Registration)
	for _, reg := range m.Registrations() {
		if parent := resource.URN(reg.RPC.GetParent()); parent.IsValid() && string(parent.Type()) == webhookIntakeTestComponent {
			children[webhookIntakeChildURN(t, reg)] = reg
		}
	}
	target, seen := webhookIntakeChildURN(t, to), make(map[string]bool)
	for queue := []string{webhookIntakeChildURN(t, from)}; len(queue) > 0; queue = queue[1:] {
		reg, child := children[queue[0]]
		if !child || seen[queue[0]] {
			continue
		}
		seen[queue[0]] = true
		next := slices.Clone(reg.RPC.GetDependencies())
		for _, dependencies := range reg.RPC.GetPropertyDependencies() {
			next = append(next, dependencies.GetUrns()...)
		}
		if slices.Contains(next, target) {
			return true
		}
		queue = append(queue, next...)
	}
	return false
}

func requireWebhookIntakeSeparateCountRights(t *testing.T, m *pulumitest.Mocks, pipeline webhookIntakeBacklogPipeline) {
	t.Helper()
	runsAs := func(service pulumitest.Registration) string {
		return "serviceAccount:" + service.Inputs["template"].ObjectValue()["serviceAccount"].StringValue()
	}
	relay, evaluator := runsAs(pipeline.relay), runsAs(pipeline.evaluator)
	scope := webhookIntakeTestInputs()
	for _, other := range []string{
		evaluator, runsAs(m.Named(t, webhookIntakeTestService, "example-receiver")),
		scope["listenerMember"].AsString(), scope["resendMember"].AsString(),
	} {
		require.NotEqual(t, other, relay, "the relay runs as its own identity")
	}

	grants := webhookIntakeDeclaredQueueGrants(t, m)
	holders := func(target string) []string { return slices.Sorted(maps.Keys(grants[target])) }
	require.Equal(t, []string{relay}, holders(pipeline.rawSubscriptionID), "the relay alone pulls raw counts")
	require.Equal(t, []string{relay}, holders(pipeline.batchTopicID), "the relay alone publishes batches")
	require.Equal(t, []string{evaluator}, holders(pipeline.batchSubscriptionID), "the evaluator alone pulls batches")
	var evaluatorQueues []string
	for target, members := range grants {
		if _, held := members[evaluator]; held {
			evaluatorQueues = append(evaluatorQueues, target)
		}
	}
	require.Equal(t, []string{pipeline.batchSubscriptionID}, evaluatorQueues, "the evaluator holds no right on raw counts or work queues")
	require.True(t, webhookIntakeReaches(t, m, pipeline.evaluator, grants[pipeline.batchSubscriptionID][evaluator]),
		"the evaluator starts after it can pull batches")

	relayGrants := make(map[string]bool)
	for _, grant := range []pulumitest.Registration{grants[pipeline.rawSubscriptionID][relay], grants[pipeline.batchTopicID][relay]} {
		relayGrants[webhookIntakeChildURN(t, grant)] = true
		require.True(t, webhookIntakeReaches(t, m, pipeline.relay, grant), "the relay starts after %s", grant.Name)
	}
	held := make(map[string]bool)
	for _, reg := range m.Registrations() {
		if grantee := reg.Inputs["member"]; grantee.IsString() && grantee.StringValue() == relay {
			held[webhookIntakeChildURN(t, reg)] = true
		}
	}
	require.Equal(t, relayGrants, held, "the relay holds no right beyond pulling raw counts and publishing batches")
}

var (
	webhookIntakePromQLAbsent   = regexp.MustCompile(`\babsent(?:_over_time)?\(`)
	webhookIntakePromQLSelector = regexp.MustCompile(`(?:[A-Za-z_:][A-Za-z0-9_:]*)?\{[^{}]*\}`)
)

type webhookIntakePromQLTerm struct {
	selector string
	absent   bool
}

func webhookIntakePromQLSelectors(query string) []webhookIntakePromQLTerm {
	var calls [][2]int
	for _, call := range webhookIntakePromQLAbsent.FindAllStringIndex(query, -1) {
		depth, end := 1, call[1]
		for ; end < len(query) && depth > 0; end++ {
			switch query[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		calls = append(calls, [2]int{call[1], end})
	}
	var terms []webhookIntakePromQLTerm
	for _, at := range webhookIntakePromQLSelector.FindAllStringIndex(query, -1) {
		terms = append(terms, webhookIntakePromQLTerm{
			selector: strings.Join(strings.Fields(query[at[0]:at[1]]), ""),
			absent:   slices.ContainsFunc(calls, func(call [2]int) bool { return call[0] <= at[0] && at[1] <= call[1] }),
		})
	}
	return terms
}

func TestWebhookIntakeBacklogRelayCarriesRawCountsToTheEvaluatorInBatches(t *testing.T) {
	t.Parallel()
	m, response, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)
	rawTopicID := response.State.Get("backlogTopic").AsString()
	pipeline := webhookIntakeBacklogPipelineOf(t, m, rawTopicID)
	location := webhookIntakeTestInputs()["location"].AsString()

	require.Equal(t, "pubsub.googleapis.com/"+rawTopicID, m.One(t, webhookIntakeTestSink).Inputs["destination"].StringValue(),
		"the Logging sink still fills the exported raw topic")
	require.Equal(t, pipeline.rawSubscriptionID, pipeline.relayConfig.Subscription, "the relay pulls the raw count subscription")
	require.Equal(t, pipeline.batchTopicID, pipeline.relayConfig.RelayTopic, "the relay writes to the topic that fills the batch subscription")
	require.Equal(t, webhookIntakeTestProject, pipeline.relayConfig.Project)
	require.Equal(t, location, pipeline.relayConfig.Region)
	require.Empty(t, pipeline.relayConfig.Pods, "Cloud Run mode has no Kubernetes count scope")
	require.NotEqual(t, rawTopicID, pipeline.batchTopicID, "batches go to a topic of their own")
	var batchTopics int
	for _, reg := range m.Registrations() {
		if reg.Type == webhookIntakeTestTopic && webhookIntakeTestID(reg) == pipeline.batchTopicID {
			batchTopics++
		}
	}
	require.Equal(t, 1, batchTopics, "the component creates the batch topic")

	require.Equal(t, pipeline.batchSubscriptionID, pipeline.evaluatorConfig.Subscription, "the evaluator pulls batches from their dedicated subscription")
	require.True(t, pipeline.evaluatorConfig.Batched)
	require.Equal(t, webhookIntakeTestProject, pipeline.evaluatorConfig.Project)
	require.Equal(t, location, pipeline.evaluatorConfig.Region)

	for _, subscription := range []pulumitest.Registration{pipeline.rawSubscription, pipeline.batchSubscription} {
		if mode := subscription.Inputs["enableExactlyOnceDelivery"]; !mode.IsNull() {
			require.Equal(t, resource.NewProperty(false), mode, "%s uses standard delivery", subscription.Name)
		}
		require.True(t, subscription.Inputs["expirationPolicy"].IsObject(), subscription.Name)
		require.Equal(t, "", subscription.Inputs["expirationPolicy"].ObjectValue()["ttl"].StringValue(), "%s never expires", subscription.Name)
		require.Equal(t, "2678400s", subscription.Inputs["messageRetentionDuration"].StringValue(), "%s keeps counts 31 days", subscription.Name)
		require.True(t, subscription.RPC.GetProtect(), "%s is protected against deletion", subscription.Name)
	}
	require.True(t, webhookIntakeReaches(t, m, pipeline.relay, pipeline.batchSubscription),
		"Pub/Sub drops a batch published before the batch subscription exists")
	require.True(t, webhookIntakeReaches(t, m, pipeline.relay, pipeline.evaluator),
		"the batch evaluator must be ready before the relay forwards waiting raw records")
}

func TestWebhookIntakeBacklogRelayAndEvaluatorHoldSeparateCountRights(t *testing.T) {
	t.Parallel()
	m, response, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)
	pipeline := webhookIntakeBacklogPipelineOf(t, m, response.State.Get("backlogTopic").AsString())
	requireWebhookIntakeSeparateCountRights(t, m, pipeline)

	relayAccount := m.Named(t, webhookIntakeTestAccount, pipeline.relay.Name)
	require.Contains(t, pipeline.relay.RPC.GetPropertyDependencies()["template"].GetUrns(), webhookIntakeChildURN(t, relayAccount))
	accountID := relayAccount.Inputs["accountId"].StringValue()
	require.Regexp(t, `^[a-z][-a-z0-9]{4,28}[a-z0-9]$`, accountID, "Google creates a service account only for an ID of 6 to 30 characters")
	require.NotEqual(t, m.Named(t, webhookIntakeTestAccount, pipeline.evaluator.Name).Inputs["accountId"].StringValue(), accountID,
		"the relay and the evaluator are different accounts")
	require.Equal(t, webhookIntakeTestProject, relayAccount.Inputs["project"].StringValue())
}

func TestWebhookIntakeBacklogRelayScalesApartOnTheEvaluatorImage(t *testing.T) {
	t.Parallel()
	imageSource := resource.URN("urn:pulumi:stack::project::pulumi:pulumi:StackReference::backlog-image")
	m, response, err := constructWebhookIntake(t, map[string]property.Value{
		"backlogImage": property.New(webhookIntakeTestBacklogImage).WithDependencies([]resource.URN{imageSource}),
	})
	require.NoError(t, err)
	pipeline := webhookIntakeBacklogPipelineOf(t, m, response.State.Get("backlogTopic").AsString())
	relay, container := pipeline.relay, pipeline.relayContainer

	require.NotEqual(t, pipeline.evaluator.Inputs["name"].StringValue(), relay.Inputs["name"].StringValue(), "the relay is a Cloud Run service of its own")
	require.Equal(t, webhookIntakeTestBacklogImage, container["image"].StringValue(), "the relay runs the evaluator's image")
	require.Contains(t, relay.RPC.GetPropertyDependencies()["template"].GetUrns(), string(imageSource))

	scaling := relay.Inputs["scaling"]
	if scaling.IsObject() {
		require.True(t, scaling.ObjectValue()["manualInstanceCount"].IsNull())
		require.NotEqual(t, resource.NewProperty("MANUAL"), scaling.ObjectValue()["scalingMode"], "the relay scales on its own; only the evaluator is one manual instance")
	}
	var least float64
	var most []float64
	for _, bounds := range []resource.PropertyValue{scaling, relay.Inputs["template"].ObjectValue()["scaling"]} {
		if !bounds.IsObject() {
			continue
		}
		if count := bounds.ObjectValue()["minInstanceCount"]; count.IsNumber() {
			least = max(least, count.NumberValue())
		}
		if count := bounds.ObjectValue()["maxInstanceCount"]; count.IsNumber() {
			most = append(most, count.NumberValue())
		}
	}
	require.GreaterOrEqual(t, least, 1.0, "a relay scaled to zero leaves raw counts unread")
	for _, ceiling := range most {
		require.Greater(t, ceiling, 1.0, "the relay can add instances")
		require.GreaterOrEqual(t, ceiling, least)
	}

	resources := container["resources"]
	require.True(t, resources.IsObject(), "the relay sets its CPU allocation")
	require.Equal(t, resource.NewProperty(false), resources.ObjectValue()["cpuIdle"], "a pull consumer needs CPU while no request is open")
	for probe, path := range map[resource.PropertyKey]string{"startupProbe": "/readyz", "livenessProbe": "/healthz"} {
		require.True(t, container[probe].IsObject(), probe)
		require.Equal(t, path, container[probe].ObjectValue()["httpGet"].ObjectValue()["path"].StringValue(), probe)
	}
}

func TestWebhookIntakeBacklogBlindPageWatchesBothCountSubscriptions(t *testing.T) {
	t.Parallel()
	m, response, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)
	pipeline := webhookIntakeBacklogPipelineOf(t, m, response.State.Get("backlogTopic").AsString())
	relayName := pipeline.relay.Inputs["name"].StringValue()

	var progress []pulumitest.Registration
	for _, reg := range m.Registrations() {
		if filter := reg.Inputs["filter"]; reg.Type == webhookIntakeTestMetric && filter.IsString() &&
			strings.Contains(filter.StringValue(), "intake backlog relay progress") {
			progress = append(progress, reg)
		}
	}
	require.Equal(t, 1, len(progress), "one log metric counts the relay's progress reports")
	metric := progress[0]
	for label, value := range map[string]string{
		"project_id": webhookIntakeTestProject, "service_name": relayName, "location": webhookIntakeTestInputs()["location"].AsString(),
	} {
		require.Regexp(t, `resource\.labels\.`+label+`\s*=\s*`+regexp.QuoteMeta(fmt.Sprintf("%q", value)), metric.Inputs["filter"].StringValue(),
			"the metric counts only the relay's reports")
	}
	require.True(t, webhookIntakeReaches(t, m, pipeline.relay, metric), "the metric exists before the relay's first report")

	var pages []pulumitest.Registration
	for _, reg := range m.Registrations() {
		if reg.Type == webhookIntakeTestAlertPolicy && reg.Inputs["severity"].StringValue() == "CRITICAL" &&
			slices.Contains(reg.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, metric)) {
			pages = append(pages, reg)
		}
	}
	require.Equal(t, 1, len(pages), "one page watches the relay's progress")
	blind := pages[0]
	require.Equal(t, "example-backlog-blind", blind.Name, "the evaluator's blind page keeps its resource and open incidents")
	condition := webhookIntakeRoutedCondition(t, blind, "CRITICAL", "pageNotificationChannels")["conditionPrometheusQueryLanguage"]
	require.True(t, condition.IsObject())
	query := condition.ObjectValue()["query"].StringValue()
	selects := func(absent bool, parts ...string) bool {
		for _, term := range webhookIntakePromQLSelectors(query) {
			matched := term.absent == absent
			for _, part := range parts {
				matched = matched && strings.Contains(term.selector, part)
			}
			if matched {
				return true
			}
		}
		return false
	}
	userMetric := func(reg pulumitest.Registration) string {
		return fmt.Sprintf("%q", "logging.googleapis.com/user/"+reg.Name+"-physical")
	}
	require.True(t, selects(true, userMetric(metric), fmt.Sprintf("service_name=%q", relayName)), "the page fires when the relay's progress reports stop")
	t.Run("raw_age_survives_regional_metric_loss", func(t *testing.T) {
		require.True(t, selects(false, `"pubsub.googleapis.com/subscription/oldest_unacked_message_age_by_region"`,
			fmt.Sprintf(`subscription_id=%q`, webhookIntakePhysicalName(pipeline.rawSubscription.Name, "subscriptions"))),
			"the page must use regional raw ages when a storage region cannot contribute to the global metric")
	})
	t.Run("oldest_batch_pages_while_raw_is_current", func(t *testing.T) {
		require.True(t, selects(false, `"pubsub.googleapis.com/subscription/oldest_unacked_message_age_by_region"`,
			fmt.Sprintf(`subscription_id=%q`, webhookIntakePhysicalName(pipeline.batchSubscription.Name, "subscriptions"))),
			"old undelivered batches can page independently of raw age and active reports")
	})
	state := m.Named(t, webhookIntakeTestMetric, "example-backlog-state")
	evaluatorName := pipeline.evaluator.Inputs["name"].StringValue()
	require.True(t, selects(false, userMetric(state), fmt.Sprintf("service_name=%q", evaluatorName), `transport="untrusted"`),
		"the evaluator can report a loss of count coverage while it is still running")
	for _, lane := range []string{"ci", "other"} {
		require.True(t, selects(true, userMetric(state), fmt.Sprintf("lane=%q", lane)), "the page still fires when the evaluator stops reporting lane %s", lane)
	}
	t.Run("one_arm_suffices_after_both_services_have_settled", func(t *testing.T) {
		expression, guard, found := strings.Cut(query, " and on() ")
		require.True(t, found, "the cold-start guard must apply to all fault alternatives")
		require.Len(t, strings.Split(expression, " or "), 6, "each fault can page by itself")
		require.Len(t, regexp.MustCompile(`\}\)\s*>\s*120\)`).FindAllString(expression, -1), 2, "either count subscription can page above two minutes")
		earliest := time.Date(2026, time.January, 1, 0, 8, 1, 0, time.UTC).Unix()
		require.Equal(t, fmt.Sprintf("(vector(time()) >= %d)", earliest), guard,
			"use the first whole second at least six minutes after the later service creation")
	})
	dependencies := blind.RPC.GetPropertyDependencies()["conditions"].GetUrns()
	require.Contains(t, dependencies, webhookIntakeChildURN(t, pipeline.rawSubscription), "the query names the raw subscription's actual ID")
	require.Contains(t, dependencies, webhookIntakeChildURN(t, pipeline.batchSubscription), "the query names the batch subscription's actual ID")
	require.Contains(t, dependencies, webhookIntakeChildURN(t, pipeline.relay),
		"the relay check follows the created relay service, whose creation time delays its new metric's absence page")
}
