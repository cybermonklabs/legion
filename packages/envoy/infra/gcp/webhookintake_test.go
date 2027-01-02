package gcp_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/intakelogs"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
)

const (
	webhookIntakeTestProject           = "example-intake"
	webhookIntakeTestListenerEmail     = "serviceAccount:listener@example-intake.iam.gserviceaccount.com"
	webhookIntakeTestReceiverImage     = "us-central1-docker.pkg.dev/example-intake/images/receiver@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	webhookIntakeTestReceiverEmail     = "receiver@example-intake.iam.gserviceaccount.com"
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
	webhookIntakeTestMetric            = "gcp:logging/metric:Metric"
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
		case webhookIntakeTestMetric:
			return "", resource.PropertyMap{"name": resource.NewProperty("example-observed-refusal-metric")}
		case webhookIntakeTestAccount:
			email := webhookIntakeTestReceiverEmail
			return "", resource.PropertyMap{
				"email":  resource.NewProperty(email),
				"member": resource.NewProperty("serviceAccount:" + email),
			}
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

func webhookIntakeChildURN(t *testing.T, reg pulumitest.Registration) string {
	t.Helper()
	parent := resource.URN(reg.RPC.GetParent())
	require.True(t, parent.IsValid(), "%s has no component parent", reg.Name)
	require.Equal(t, webhookIntakeTestComponent, string(parent.Type()), reg.Name)
	return string(resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), tokens.Type(reg.Type), reg.Name))
}

func webhookIntakeTestID(reg pulumitest.Registration) string {
	collection := "subscriptions"
	if reg.Type == webhookIntakeTestTopic {
		collection = "topics"
	}
	return "projects/" + webhookIntakeTestProject + "/" + collection + "/" + webhookIntakePhysicalName(reg.Name, collection)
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
	require.Equal(t, float64(84), scaling["minInstanceCount"].NumberValue())
	require.Equal(t, float64(100), scaling["maxInstanceCount"].NumberValue())
	template := receiver.Inputs["template"].ObjectValue()
	require.True(t, template["scaling"].IsNull(), "the receiver uses Cloud Run's default utilization")
	slotsPerInstance := template["maxInstanceRequestConcurrency"].NumberValue()
	require.Equal(t, float64(100), slotsPerInstance)
	const githubWorkSeconds, slackWorkSeconds = 6.5, 1.0
	const designOfferRate, warmAdmissionReserveSeconds = 1080, 1
	warmSlots := scaling["minInstanceCount"].NumberValue() * slotsPerInstance
	require.GreaterOrEqual(t, warmSlots, float64(designOfferRate*(githubWorkSeconds+warmAdmissionReserveSeconds)),
		"the warm fleet must admit a full design-rate work window with one second of arrival headroom")

	const designOfferSlots = designOfferRate * max(githubWorkSeconds, slackWorkSeconds)
	require.GreaterOrEqual(t, scaling["maxInstanceCount"].NumberValue()*slotsPerInstance, float64(designOfferSlots),
		"the receiver must be able to admit 1,080 requests per second through its work budgets")
	require.Greater(t, scaling["maxInstanceCount"].NumberValue()*slotsPerInstance, warmSlots,
		"the receiver must be able to scale out during a refusal surge")

	container := template["containers"].ArrayValue()[0].ObjectValue()
	resources := container["resources"].ObjectValue()
	require.True(t, resources["cpuIdle"].BoolValue())
	limits := resources["limits"].ObjectValue()
	require.Equal(t, "1000m", limits["cpu"].StringValue())
	require.Equal(t, "1Gi", limits["memory"].StringValue())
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
	grants := webhookIntakeDeclaredQueueGrants(t, m)
	knownTargets := make(map[string]bool)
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
			"serviceAccount:session@example-intake.iam.gserviceaccount.com": true,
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
		switch reg.Type {
		case webhookIntakeTestTopic:
			topics++
		case webhookIntakeTestSubscription:
			subscriptions++
		}
		require.NotContains(t, reg.Type, "gcp:storage/")
		require.NotContains(t, reg.Type, "gcp:logging/projectSink:")
	}
	require.Equal(t, len(lanes), topics)
	require.Equal(t, len(lanes), subscriptions)
	require.Equal(t, "example-receiver", m.One(t, webhookIntakeTestService).Name)
	require.Equal(t, "example-receiver", m.One(t, webhookIntakeTestAccount).Name)
	require.Equal(t, "example-receiver-refusals", m.One(t, webhookIntakeTestMetric).Name)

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
	failed := m.Named(t, webhookIntakeTestAlertPolicy, "example-failed-queue-write")
	require.Equal(t, "Webhook intake delivery failing for an hour", warning.Inputs["displayName"].StringValue())
	require.Equal(t, "The webhook listener could not write a delivery to the failed queue.", failed.Inputs["displayName"].StringValue())
	restartConditions := restarts.Inputs["conditions"].ArrayValue()
	warningCondition := webhookIntakeRoutedCondition(t, warning, "WARNING", "warningNotificationChannels")
	failedCondition := webhookIntakeRoutedCondition(t, failed, "CRITICAL", "pageNotificationChannels")
	require.Len(t, restartConditions, 1)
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
	warningFilter := warningCondition["conditionMatchedLog"].ObjectValue()["filter"].StringValue()
	failedFilter := failedCondition["conditionMatchedLog"].ObjectValue()["filter"].StringValue()
	inputs := webhookIntakeTestInputs()
	scope := rigLogRow(inputs, inputs["listenerContainer"].AsString(), "stderr")
	warningLog, failedLog := intakelogs.Reader(t)
	warningRow := intakeRowWith(scope, "jsonPayload.msg", warningLog["msg"])
	failedRow := intakeRowWith(scope, "jsonPayload.msg", failedLog["msg"])
	matchesWarning, matchesFailed := intakeLogPredicate(t, warningFilter), intakeLogPredicate(t, failedFilter)
	require.True(t, matchesWarning(warningRow))
	require.False(t, matchesWarning(failedRow))
	require.True(t, matchesFailed(failedRow), "a refused failed-queue write must page")
	require.False(t, matchesFailed(warningRow), "an hour warning must stay off the pager")
	for field, foreign := range rigForeignScope {
		require.False(t, matchesFailed(intakeRowWith(failedRow, field, foreign)), "failed write from foreign %s", field)
	}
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
			if reg.Type == webhookIntakeTestSubscription {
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
			"backlog metric absence":       "pageNotificationChannels",
			"delivery failing for an hour": "warningNotificationChannels",
			"failed queue write":           "pageNotificationChannels",
			"failed native backlog":        "failedNotificationChannels",
			"ci native backlog":            "pageNotificationChannels",
			"other native backlog":         "pageNotificationChannels",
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
				webhookIntakeRoutedConditions(t, reg, "CRITICAL", route)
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
	if len(conditions) == 2 {
		for _, condition := range conditions {
			require.True(t, condition.IsObject(), alarm.Name)
			require.True(t, condition.ObjectValue()["conditionAbsent"].IsObject(), alarm.Name)
		}
		return "backlog metric absence"
	}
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
			"metric.type":                "pubsub.googleapis.com/subscription/num_unacked_messages_by_region",
			"resource.type":              "pubsub_subscription",
			"resource.labels.project_id": webhookIntakeTestProject,
		}
		var signal string
		for _, lane := range []string{"ci", "other", "failed"} {
			if lane == "failed" {
				row["metric.type"] = "pubsub.googleapis.com/subscription/num_undelivered_messages"
			}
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
		if matches(intakeRowWith(listener, "jsonPayload.msg", "intake failed queue write failed")) {
			return "failed queue write"
		}
	case condition["conditionPrometheusQueryLanguage"].IsObject():
		query := condition["conditionPrometheusQueryLanguage"].ObjectValue()["query"].StringValue()
		for _, selector := range intakePromQLSeries.FindAllString(query, -1) {
			if strings.Contains(selector, `__name__="logging.googleapis.com/user/example-observed-refusal-metric"`) {
				return "receiver refusals"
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
