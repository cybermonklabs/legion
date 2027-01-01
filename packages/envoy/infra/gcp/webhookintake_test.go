package gcp_test

import (
	"fmt"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
)

const (
	webhookIntakeTestProject           = "example-intake"
	webhookIntakeTestListenerEmail     = "serviceAccount:listener@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestReceiverImage     = "us-central1-docker.pkg.dev/example-intake/images/receiver@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	webhookIntakeTestBacklogImage      = "us-central1-docker.pkg.dev/example-intake/images/backlog@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	webhookIntakeTestReceiverEmail     = "receiver@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestEvaluatorEmail    = "evaluator@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestListener          = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/kubernetes.serviceaccount.uid/f9d901a4-aa6c-450c-9a98-482c00947d54"
	webhookIntakeTestResend            = "serviceAccount:resend@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestComponent         = "envoy-infra:gcp:WebhookIntake"
	webhookIntakeTestTopic             = "gcp:pubsub/topic:Topic"
	webhookIntakeTestSubscription      = "gcp:pubsub/subscription:Subscription"
	webhookIntakeTestTopicGrant        = "gcp:pubsub/topicIAMMember:TopicIAMMember"
	webhookIntakeTestSubscriptionGrant = "gcp:pubsub/subscriptionIAMMember:SubscriptionIAMMember"
	webhookIntakeTestAccount           = "gcp:serviceaccount/account:Account"
	webhookIntakeTestService           = "gcp:cloudrunv2/service:Service"
	webhookIntakeTestAlertPolicy       = "gcp:monitoring/alertPolicy:AlertPolicy"
	webhookIntakeTestServiceCreated    = "2026-01-01T00:00:00Z"
	webhookIntakeTestRelayCreated      = "2026-01-01T00:02:00.250Z"
)

func constructWebhookIntake(t *testing.T, inputs map[string]property.Value) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	request := webhookIntakeTestInputs()
	for key, value := range inputs {
		request[key] = value
	}
	return constructWebhookIntakeWithInputs(t, request)
}

func constructWebhookIntakeWithInputs(t *testing.T, request map[string]property.Value) (*pulumitest.Mocks, p.ConstructResponse, error) {
	t.Helper()
	providers := map[tokens.Package]p.ProviderReference{
		"gcp": {Urn: resource.URN("urn:pulumi:s::p::pulumi:providers:gcp::example"), ID: "example-id"},
	}
	m := &pulumitest.Mocks{Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		var collection string
		switch args.TypeToken {
		case webhookIntakeTestTopic:
			collection = "topics"
		case webhookIntakeTestSubscription:
			collection = "subscriptions"
		case "gcp:logging/metric:Metric":
			if args.Name == "example-receiver-refusals" {
				return "", resource.PropertyMap{"name": resource.NewProperty("example-observed-refusal-metric")}
			}
			return "", resource.PropertyMap{"name": resource.NewProperty(args.Name + "-physical")}
		case webhookIntakeTestService:
			created := webhookIntakeTestServiceCreated
			if args.Name == "example-backlog-relay" {
				created = webhookIntakeTestRelayCreated
			}
			return "", resource.PropertyMap{"createTime": resource.NewProperty(created)}
		case webhookIntakeTestAccount:
			email := webhookIntakeTestReceiverEmail
			switch args.Name {
			case "example-backlog":
				email = webhookIntakeTestEvaluatorEmail
			case "example-backlog-relay":
				email = "relay@example-intake.iam.gserviceaccount.com"
			}
			return "", resource.PropertyMap{
				"email":  resource.NewProperty(email),
				"member": resource.NewProperty("serviceAccount:" + email),
			}
		case "gcp:logging/projectSink:ProjectSink":
			return "", resource.PropertyMap{"writerIdentity": resource.NewProperty(webhookIntakeTestSinkWriter)}
		case "gcp:projects/iAMCustomRole:IAMCustomRole":
			return "", resource.PropertyMap{"name": resource.NewProperty("projects/" + webhookIntakeTestProject + "/roles/" + args.Inputs["roleId"].StringValue())}
		default:
			return "", nil
		}
		name := webhookIntakePhysicalName(args.Name, collection)
		return "projects/" + webhookIntakeTestProject + "/" + collection + "/" + name, resource.PropertyMap{"name": resource.NewProperty(name)}
	}}
	response, err := pulumitest.Construct(t, m, webhookIntakeTestComponent, "example", request, false, providers)
	return m, response, err
}

func webhookIntakeTestInputs() map[string]property.Value {
	return map[string]property.Value{
		"project":                     property.New(webhookIntakeTestProject),
		"location":                    property.New("us-central1"),
		"receiverImage":               property.New(webhookIntakeTestReceiverImage),
		"backlogImage":                property.New(webhookIntakeTestBacklogImage),
		"githubSecret":                property.New("projects/example-intake/secrets/github"),
		"slackSecret":                 property.New("projects/example-intake/secrets/slack"),
		"listenerMember":              property.New(webhookIntakeTestListener),
		"resendMember":                property.New(webhookIntakeTestResend),
		"pageNotificationChannels":    property.New(property.NewArray([]property.Value{property.New("projects/example-intake/notificationChannels/1")})),
		"warningNotificationChannels": property.New(property.NewArray([]property.Value{property.New("projects/example-intake/notificationChannels/2")})),
		"failedNotificationChannels":  property.New(property.NewArray([]property.Value{property.New("projects/example-intake/notificationChannels/3")})),
		"listenerCluster":             property.New("example-cluster"),
		"listenerLocation":            property.New("us-central1-b"),
		"listenerNamespace":           property.New("example-listener"),
		"listenerContainer":           property.New("webhook-listener"),
	}
}

func webhookIntakePhysicalName(name, collection string) string {
	return name + "-" + collection + "-physical"
}

func webhookIntakeDeclaredQueueGrants(t *testing.T, m *pulumitest.Mocks) map[string]map[string]pulumitest.Registration {
	t.Helper()
	grants := make(map[string]map[string]pulumitest.Registration)
	for _, reg := range m.Registrations() {
		var attribute resource.PropertyKey
		var collection, role string
		switch reg.Type {
		case webhookIntakeTestTopicGrant:
			attribute, collection, role = "topic", "topics", "roles/pubsub.publisher"
		case webhookIntakeTestSubscriptionGrant:
			attribute, collection, role = "subscription", "subscriptions", "roles/pubsub.subscriber"
		case webhookIntakeTestCustomRole, webhookIntakeTestProjectIAM:
			continue
		default:
			require.False(t, strings.HasPrefix(reg.Type, "gcp:pubsub/") && strings.Contains(reg.Type, "IAM"), "%s registers %s", reg.Name, reg.Type)
			require.False(t, strings.HasPrefix(reg.Type, "gcp:projects/iAM"), "%s registers %s", reg.Name, reg.Type)
			continue
		}
		require.Equal(t, webhookIntakeTestProject, reg.Inputs["project"].StringValue(), reg.Name)
		require.Equal(t, role, reg.Inputs["role"].StringValue(), reg.Name)
		require.True(t, reg.Inputs["condition"].IsNull(), reg.Name)
		target := reg.Inputs[attribute].StringValue()
		require.True(t, strings.HasPrefix(target, "projects/"+webhookIntakeTestProject+"/"+collection+"/"), reg.Name)
		member := reg.Inputs["member"].StringValue()
		require.NotEmpty(t, member, reg.Name)
		if grants[target] == nil {
			grants[target] = make(map[string]pulumitest.Registration)
		}
		require.NotContains(t, grants[target], member, reg.Name)
		grants[target][member] = reg
	}
	return grants
}

func TestWebhookIntakeCloudRunKeepsReceiverCapacityWarm(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)
	receiver := m.Named(t, webhookIntakeTestService, "example-receiver")

	require.True(t, receiver.Inputs["scaling"].IsObject(), "the receiver needs a warm instance floor")
	scaling := receiver.Inputs["scaling"].ObjectValue()
	require.Equal(t, "AUTOMATIC", scaling["scalingMode"].StringValue())
	template := receiver.Inputs["template"].ObjectValue()
	require.True(t, template["maxInstanceRequestConcurrency"].IsNumber(), "the component must set the concurrency that its warm capacity requires")
	slotsPerInstance := template["maxInstanceRequestConcurrency"].NumberValue()
	const githubWorkSeconds, slackWorkSeconds = 6.5, 1.5
	const designOfferRate, warmAdmissionReserveSeconds = 1080, 1
	warmSlots := scaling["minInstanceCount"].NumberValue() * slotsPerInstance
	require.GreaterOrEqual(t, warmSlots, float64(designOfferRate*(githubWorkSeconds+warmAdmissionReserveSeconds)),
		"the warm fleet must admit a full design-rate work window with one second of arrival headroom")

	require.True(t, scaling["maxInstanceCount"].IsNumber(), "the component must set its receiver's scale-out limit")
	const designOfferSlots = designOfferRate * max(githubWorkSeconds, slackWorkSeconds)
	require.GreaterOrEqual(t, scaling["maxInstanceCount"].NumberValue()*slotsPerInstance, float64(designOfferSlots),
		"the receiver must be able to admit 1,080 requests per second through its work budgets")
	require.Greater(t, scaling["maxInstanceCount"].NumberValue()*slotsPerInstance, warmSlots,
		"the receiver must be able to scale out during a refusal surge")

	container := template["containers"].ArrayValue()[0].ObjectValue()
	probe := container["startupProbe"].ObjectValue()
	require.Equal(t, "/readyz", probe["httpGet"].ObjectValue()["path"].StringValue())
	require.Equal(t, float64(1), probe["periodSeconds"].NumberValue(),
		"a second startup probe must not wait out the Slack reply allowance")
	require.Equal(t, float64(1), probe["timeoutSeconds"].NumberValue())
	require.Equal(t, float64(60), probe["periodSeconds"].NumberValue()*probe["failureThreshold"].NumberValue(),
		"the receiver still has one minute to become ready")
}

func TestWebhookIntakeConstructLinksEachLaneToItsOwnTopicAndSubscription(t *testing.T) {
	t.Parallel()
	identity := resource.URN("urn:pulumi:stack::project::kubernetes:core/v1:ServiceAccount::example-listener")
	image := resource.URN("urn:pulumi:stack::project::pulumi:pulumi:StackReference::receiver-image")
	m, response, err := constructWebhookIntake(t, map[string]property.Value{
		"listenerMember": property.New(webhookIntakeTestListener).WithDependencies([]resource.URN{identity}),
		"receiverImage":  property.New(webhookIntakeTestReceiverImage).WithDependencies([]resource.URN{image}),
	})
	require.NoError(t, err)
	m.Named(t, webhookIntakeTestAccount, "example-receiver")
	service := m.Named(t, webhookIntakeTestService, "example-receiver")
	template := service.Inputs["template"].ObjectValue()
	require.Equal(t, webhookIntakeTestReceiverEmail, template["serviceAccount"].StringValue())
	require.Equal(t, template["serviceAccount"].StringValue(), response.State.Get("receiverServiceAccountEmail").AsString())
	receiverMember := "serviceAccount:" + template["serviceAccount"].StringValue()
	evaluatorMember := "serviceAccount:" + webhookIntakeTestEvaluatorEmail
	grants := webhookIntakeDeclaredQueueGrants(t, m)
	countPath := webhookIntakeBacklogPipelineOf(t, m, response.State.Get("backlogTopic").AsString())
	knownTargets := map[string]bool{
		countPath.rawSubscriptionID:                   true,
		countPath.batchSubscriptionID:                 true,
		response.State.Get("backlogTopic").AsString(): true,
		countPath.batchTopicID:                        true,
	}
	lanes := []struct {
		name, read, write string
		failed            bool
	}{
		{"example-ci", "listenerCi", "resendCi", false},
		{"example-other", "listenerOther", "resendOther", false},
		{"example-failed", "failedRead", "failedWrite", true},
	}
	for _, lane := range lanes {
		topic := m.Named(t, webhookIntakeTestTopic, lane.name)
		subscription := m.Named(t, webhookIntakeTestSubscription, lane.name)
		topicName := webhookIntakePhysicalName(topic.Name, "topics")
		subscriptionName := webhookIntakePhysicalName(subscription.Name, "subscriptions")
		topicID := "projects/" + webhookIntakeTestProject + "/topics/" + topicName
		subscriptionID := "projects/" + webhookIntakeTestProject + "/subscriptions/" + subscriptionName
		knownTargets[topicID], knownTargets[subscriptionID] = true, true
		require.Equal(t, webhookIntakeTestProject, topic.Inputs["project"].StringValue(), lane.name)
		require.Equal(t, webhookIntakeTestProject, subscription.Inputs["project"].StringValue(), lane.name)
		require.Equal(t, topicID, subscription.Inputs["topic"].StringValue(), lane.name)
		require.Equal(t, "2678400s", subscription.Inputs["messageRetentionDuration"].StringValue(), lane.name)
		require.True(t, subscription.Inputs["expirationPolicy"].IsObject(), lane.name)
		require.Equal(t, "", subscription.Inputs["expirationPolicy"].ObjectValue()["ttl"].StringValue(), lane.name)
		require.True(t, subscription.Inputs["retryPolicy"].IsNull(), lane.name)
		require.True(t, subscription.Inputs["deadLetterPolicy"].IsNull(), lane.name)
		require.Equal(t, !lane.failed, subscription.Inputs["enableExactlyOnceDelivery"].BoolValue(), lane.name)
		require.True(t, subscription.RPC.GetProtect(), lane.name)

		require.Equal(t, "pubsub://example-intake/"+subscriptionName, response.State.Get(lane.read).AsString(), lane.read)
		require.Equal(t, "pubsub://example-intake/"+topicName, response.State.Get(lane.write).AsString(), lane.write)
		actors := map[string]bool{
			receiverMember: true, webhookIntakeTestListener: true, webhookIntakeTestResend: true,
			evaluatorMember: true, "serviceAccount:session@example-intake.iam.gserviceaccount.com": true,
		}
		for member := range grants[topicID] {
			actors[member] = true
		}
		for member := range grants[subscriptionID] {
			actors[member] = true
		}
		for member := range actors {
			publishGrant, canPublish := grants[topicID][member]
			pullGrant, canPull := grants[subscriptionID][member]
			if lane.failed {
				require.Equal(t, member == webhookIntakeTestListener, canPublish, "%s publish %s", member, lane.name)
				require.Equal(t, member == webhookIntakeTestResend, canPull, "%s pull %s", member, lane.name)
			} else {
				require.Equal(t, member == receiverMember || member == webhookIntakeTestResend, canPublish, "%s publish %s", member, lane.name)
				require.Equal(t, member == webhookIntakeTestListener, canPull, "%s pull %s", member, lane.name)
			}
			if member == webhookIntakeTestListener {
				listenerGrant := pullGrant
				if lane.failed {
					listenerGrant = publishGrant
				}
				require.Contains(t, listenerGrant.RPC.GetPropertyDependencies()["member"].GetUrns(), string(identity), listenerGrant.Name)
			}
		}
	}
	for target := range grants {
		require.Contains(t, knownTargets, target)
	}
	var topics, subscriptions int
	for _, reg := range m.Registrations() {
		if reg.Type == webhookIntakeTestTopic {
			topics++
		}
		if reg.Type == webhookIntakeTestSubscription {
			subscriptions++
		}
	}
	require.Equal(t, len(lanes)+2, topics)
	require.Equal(t, len(lanes)+2, subscriptions)

	require.Contains(t, service.RPC.GetPropertyDependencies()["template"].GetUrns(), string(image))
	containers := template["containers"].ArrayValue()
	require.Len(t, containers, 1)
	container := containers[0].ObjectValue()
	require.Equal(t, webhookIntakeTestReceiverImage, container["image"].StringValue())
	secrets := map[string]string{"github": "github-test-secret", "slack": "slack-test-secret"}
	var environ []string
	for _, entry := range container["envs"].ArrayValue() {
		env := entry.ObjectValue()
		value := env["value"]
		if !value.IsString() {
			ref := env["valueSource"].ObjectValue()["secretKeyRef"].ObjectValue()
			require.Equal(t, "latest", ref["version"].StringValue())
			secret, ok := secrets[ref["secret"].StringValue()]
			require.True(t, ok, "unexpected secret reference %s", ref["secret"])
			value = resource.NewStringProperty(secret)
		}
		environ = append(environ, env["name"].StringValue()+"="+value.StringValue())
	}
	require.Len(t, environ, 4)
	settings, err := receiver.ReadSettings(environ)
	require.NoError(t, err)
	require.Equal(t, response.State.Get("resendCi").AsString(), settings.QueueCI)
	require.Equal(t, response.State.Get("resendOther").AsString(), settings.QueueOther)
	require.Equal(t, "github-test-secret", settings.GitHubSecret)
	require.Equal(t, "slack-test-secret", settings.SlackSecret)
}

func TestWebhookIntakeConstructScopesListenerAlarms(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntake(t, nil)
	require.NoError(t, err)

	restarts := m.Named(t, webhookIntakeTestAlertPolicy, "example-listener-restarts")
	warning := m.Named(t, webhookIntakeTestAlertPolicy, "example-failure-warning")
	restartConditions := restarts.Inputs["conditions"].ArrayValue()
	warningConditions := warning.Inputs["conditions"].ArrayValue()
	require.Len(t, restartConditions, 1)
	require.Len(t, warningConditions, 1)
	restart := restartConditions[0].ObjectValue()["conditionThreshold"].ObjectValue()
	alignments := restart["aggregations"].ArrayValue()
	require.Len(t, alignments, 1)
	require.Equal(t, "ALIGN_DELTA", alignments[0].ObjectValue()["perSeriesAligner"].StringValue())
	require.Equal(t, "3600s", alignments[0].ObjectValue()["alignmentPeriod"].StringValue())
	require.Equal(t, "0s", restart["duration"].StringValue())
	require.Equal(t, "COMPARISON_GT", restart["comparison"].StringValue())
	threshold := restart["thresholdValue"].NumberValue()
	require.False(t, float64(12-10) > threshold, "two restarts within the hour stay quiet")
	require.True(t, float64(13-10) > threshold, "the third restart pages")
	restartFilter := restart["filter"].StringValue()
	warningFilter := warningConditions[0].ObjectValue()["conditionMatchedLog"].ObjectValue()["filter"].StringValue()
	for _, filter := range []string{restartFilter, warningFilter} {
		terms := strings.Split(filter, " AND ")
		require.Contains(t, terms, `resource.type = "k8s_container"`)
		require.Contains(t, terms, `resource.labels.project_id = "example-intake"`)
		require.Contains(t, terms, `resource.labels.cluster_name = "example-cluster"`)
		require.Contains(t, terms, `resource.labels.location = "us-central1-b"`)
		require.Contains(t, terms, `resource.labels.namespace_name = "example-listener"`)
		require.Contains(t, terms, `resource.labels.container_name = "webhook-listener"`)
	}
}

func TestWebhookIntakeConstructRejectsUnpinnedReceiverImage(t *testing.T) {
	t.Parallel()
	for _, image := range []string{
		"us-central1-docker.pkg.dev/example-intake/images/receiver:trial",
		"us-central1-docker.pkg.dev/example-intake/images/receiver@sha256:1234",
	} {
		t.Run(image, func(t *testing.T) {
			_, _, err := constructWebhookIntake(t, map[string]property.Value{
				"receiverImage":  property.New(image),
				"listenerMember": property.New(webhookIntakeTestListenerEmail),
			})
			require.ErrorContains(t, err, "receiverImage: must be pinned by digest")
		})
	}
}

func TestWebhookIntakeConstructRequiresEveryListenerScopeField(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"listenerCluster", "listenerLocation", "listenerNamespace", "listenerContainer"} {
		t.Run(field, func(t *testing.T) {
			_, _, err := constructWebhookIntake(t, map[string]property.Value{
				field:            property.New(""),
				"listenerMember": property.New(webhookIntakeTestListenerEmail),
			})
			require.ErrorContains(t, err, field)
		})
	}
}

func TestWebhookIntakeConstructRejectsBroadQueueMembers(t *testing.T) {
	t.Parallel()
	for name, member := range map[string]string{
		"GKE namespace and name":    "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/ns/example-listener/sa/webhook-listener",
		"GKE pool through subject":  "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/external-workload",
		"legacy GKE member":         "serviceAccount:example-intake.svc.id.goog[example-listener/webhook-listener]",
		"whole external pool":       "principalSet://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-ci-pool/*",
		"encoded external wildcard": "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-ci-pool/subject/%2A",
		"group":                     "group:agents@example.com",
	} {
		t.Run(name, func(t *testing.T) {
			for _, field := range []string{"listenerMember", "resendMember"} {
				t.Run(field, func(t *testing.T) {
					inputs := map[string]property.Value{"listenerMember": property.New(webhookIntakeTestListenerEmail)}
					inputs[field] = property.New(member)
					_, _, err := constructWebhookIntake(t, inputs)
					require.ErrorContains(t, err, field+": must be a single")
				})
			}
		})
	}
}

func TestWebhookIntakeConstructAcceptsSingleExternalWorkloadSubject(t *testing.T) {
	t.Parallel()
	const subject = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-ci-pool/subject/repo:example/receiver:ref:refs/heads/main"
	m, _, err := constructWebhookIntake(t, map[string]property.Value{"resendMember": property.New(subject)})
	require.NoError(t, err)
	grant := m.Named(t, webhookIntakeTestSubscriptionGrant, "example-failed-resend")
	require.Equal(t, subject, grant.Inputs["member"].StringValue())
}

func TestWebhookIntakeConstructUsesReceiverAccountAndPageLabels(t *testing.T) {
	t.Parallel()
	const (
		email       = "provisioned-receiver@example-intake.iam.gserviceaccount.com"
		secretGrant = "gcp:secretmanager/secretIamMember:SecretIamMember"
	)
	account := resource.URN("urn:pulumi:bootstrap::bootstrap::gcp:serviceaccount/account:Account::intake")
	routing := resource.URN("urn:pulumi:alerts::alerts::pulumi:pulumi:StackReference::routing")
	m, response, err := constructWebhookIntake(t, map[string]property.Value{
		"receiverServiceAccount": property.New(email).WithDependencies([]resource.URN{account}),
		"pageUserLabels": property.New(property.NewMap(map[string]property.Value{
			"routing": property.New("urgent"), "team": property.New("ops"),
		})).WithDependencies([]resource.URN{routing}),
	})
	require.NoError(t, err)

	t.Run("receiver account", func(t *testing.T) {
		require.Equal(t, email, response.State.Get("receiverServiceAccountEmail").AsString())
		service := m.Named(t, webhookIntakeTestService, "example-receiver")
		require.Equal(t, email, service.Inputs["template"].ObjectValue()["serviceAccount"].StringValue())
		require.Contains(t, service.RPC.GetPropertyDependencies()["template"].GetUrns(), string(account))

		deps := service.RPC.GetDependencies()
		for _, reg := range m.Registrations() {
			require.False(t, reg.Type == webhookIntakeTestAccount && reg.Name == service.Name)
		}
		var topics, secrets []string
		for _, reg := range m.Registrations() {
			if reg.Type == webhookIntakeTestSubscription && !strings.HasPrefix(reg.Name, "example-backlog-") {
				require.Contains(t, deps, webhookIntakeChildURN(t, reg))
			}
			if member := reg.Inputs["member"]; !member.IsString() || member.StringValue() != "serviceAccount:"+email {
				continue
			}
			switch reg.Type {
			case webhookIntakeTestTopicGrant:
				require.Equal(t, "roles/pubsub.publisher", reg.Inputs["role"].StringValue())
				topics = append(topics, reg.Inputs["topic"].StringValue())
			case secretGrant:
				require.Equal(t, "roles/secretmanager.secretAccessor", reg.Inputs["role"].StringValue())
				secrets = append(secrets, reg.Inputs["secretId"].StringValue())
			default:
				t.Fatalf("unexpected receiver grant %s %s", reg.Type, reg.Name)
			}
			require.Contains(t, deps, webhookIntakeChildURN(t, reg))
			require.Contains(t, reg.RPC.GetPropertyDependencies()["member"].GetUrns(), string(account), reg.Name)
		}
		require.ElementsMatch(t, []string{
			"projects/example-intake/topics/example-ci-topics-physical",
			"projects/example-intake/topics/example-other-topics-physical",
		}, topics)
		require.ElementsMatch(t, []string{"projects/example-intake/secrets/github", "projects/example-intake/secrets/slack"}, secrets)
	})

	t.Run("page policies", func(t *testing.T) {
		routes := map[string]string{
			"receiver refusals":            "pageNotificationChannels",
			"listener restarts":            "pageNotificationChannels",
			"count path blind":             "pageNotificationChannels",
			"delivery failing for an hour": "warningNotificationChannels",
			"unreconciled backlog":         "warningNotificationChannels",
			"failed native backlog":        "failedNotificationChannels",
			"ci evaluator backlog":         "pageNotificationChannels",
			"other evaluator backlog":      "pageNotificationChannels",
			"ci native backlog":            "warningNotificationChannels",
			"other native backlog":         "warningNotificationChannels",
		}
		for _, reg := range m.Registrations() {
			if reg.Type != webhookIntakeTestAlertPolicy {
				continue
			}
			signal := webhookIntakeWatchedSignal(t, m, reg)
			route, expected := routes[signal]
			require.True(t, expected, "unexpected or duplicate signal %q in policy %s", signal, reg.Name)
			delete(routes, signal)
			labels := reg.Inputs["userLabels"]
			if route == "pageNotificationChannels" {
				webhookIntakeRoutedCondition(t, reg, "CRITICAL", route)
				require.True(t, labels.IsObject(), reg.Name)
				require.Equal(t, map[string]any{"routing": "urgent", "team": "ops"}, labels.ObjectValue().Mappable(), reg.Name)
				require.Contains(t, reg.RPC.GetPropertyDependencies()["userLabels"].GetUrns(), string(routing), reg.Name)
			} else {
				webhookIntakeRoutedCondition(t, reg, "WARNING", route)
				require.True(t, labels.IsNull(), reg.Name)
				require.NotContains(t, reg.RPC.GetDependencies(), string(routing), reg.Name)
			}
		}
		require.Empty(t, routes, "missing policy destinations")
	})
}

func webhookIntakeWatchedSignal(t *testing.T, m *pulumitest.Mocks, alarm pulumitest.Registration) string {
	t.Helper()
	conditions := alarm.Inputs["conditions"].ArrayValue()
	require.Len(t, conditions, 1, alarm.Name)
	condition := conditions[0].ObjectValue()
	inputs := webhookIntakeTestInputs()
	listener := rigLogRow(inputs, inputs["listenerContainer"].AsString(), "stdout")
	switch {
	case condition["conditionThreshold"].IsObject():
		matches := intakeLogPredicate(t, condition["conditionThreshold"].ObjectValue()["filter"].StringValue())
		if matches(intakeRowWith(listener, "metric.type", "kubernetes.io/container/restart_count")) {
			return "listener restarts"
		}
		row := map[string]string{
			"metric.type":                "pubsub.googleapis.com/subscription/num_undelivered_messages",
			"resource.type":              "pubsub_subscription",
			"resource.labels.project_id": webhookIntakeTestProject,
		}
		var signal string
		for _, lane := range []string{"ci", "other", "failed"} {
			subscription := m.Named(t, webhookIntakeTestSubscription, "example-"+lane)
			name := webhookIntakePhysicalName(subscription.Name, "subscriptions")
			if matches(intakeRowWith(row, "resource.labels.subscription_id", name)) {
				require.Empty(t, signal, "%s watches more than one work or failed subscription", alarm.Name)
				signal = lane + " native backlog"
			}
		}
		return signal
	case condition["conditionMatchedLog"].IsObject():
		matches := intakeLogPredicate(t, condition["conditionMatchedLog"].ObjectValue()["filter"].StringValue())
		if matches(intakeRowWith(listener, "jsonPayload.msg", "intake delivery failing for an hour")) {
			return "delivery failing for an hour"
		}
	case condition["conditionMonitoringQueryLanguage"].IsObject():
		query := condition["conditionMonitoringQueryLanguage"].ObjectValue()["query"].StringValue()
		state := m.Named(t, webhookIntakeTestMetric, "example-backlog-state")
		if strings.Contains(query, "| metric 'logging.googleapis.com/user/"+state.Name+"-physical'") {
			for _, lane := range []string{"ci", "other"} {
				if strings.Contains(query, fmt.Sprintf("metric.lane == '%s'", lane)) {
					return lane + " evaluator backlog"
				}
			}
		}
	case condition["conditionPrometheusQueryLanguage"].IsObject():
		query := condition["conditionPrometheusQueryLanguage"].ObjectValue()["query"].StringValue()
		state := m.Named(t, webhookIntakeTestMetric, "example-backlog-state")
		stateSelector := fmt.Sprintf(`__name__=%q`, "logging.googleapis.com/user/"+state.Name+"-physical")
		for _, term := range webhookIntakePromQLSelectors(query) {
			switch {
			case strings.Contains(term.selector, `__name__="logging.googleapis.com/user/example-observed-refusal-metric"`):
				return "receiver refusals"
			case strings.Contains(term.selector, stateSelector) && term.absent:
				return "count path blind"
			case strings.Contains(term.selector, stateSelector) && strings.Contains(term.selector, `measurement="unreconciled"`):
				return "unreconciled backlog"
			}
		}
	}
	return ""
}

func TestWebhookIntakeConstructRejectsInvalidReceiverAccount(t *testing.T) {
	t.Parallel()
	t.Run("IAM member instead of email", func(t *testing.T) {
		_, _, err := constructWebhookIntake(t, map[string]property.Value{
			"receiverServiceAccount": property.New("serviceAccount:receiver@example-intake.iam.gserviceaccount.com"),
		})
		require.ErrorContains(t, err, "receiverServiceAccount: must be a service account email")
	})
	t.Run("shared with listener", func(t *testing.T) {
		const email = "example-listener@example-intake.iam.gserviceaccount.com"
		_, _, err := constructWebhookIntake(t, map[string]property.Value{
			"listenerMember":         property.New("serviceAccount:" + email),
			"receiverServiceAccount": property.New(email),
		})
		require.ErrorContains(t, err, "listenerMember: must differ from the receiver's service account")
	})
}
