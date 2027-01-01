package gcp_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	backlogconfig "github.com/sjawhar/envoy/internal/intake/backlog/config"
)

const (
	rigReceiverMember = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/ns/trial-space/sa/trial-receiver"
	rigListenerMember = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/ns/trial-space/sa/trial-listener"
	rigResendMember   = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/ns/trial-space/sa/trial-runner"
	rigReceiverURN    = resource.URN("urn:pulumi:s::p::kubernetes:core/v1:ServiceAccount::test-receiver")
)

func webhookIntakeKubernetesInputs() map[string]property.Value {
	inputs := webhookIntakeTestInputs()
	for _, key := range []string{"receiverImage", "githubSecret", "slackSecret"} {
		delete(inputs, key)
	}
	inputs["kubernetesReceiver"] = property.New(property.NewMap(map[string]property.Value{
		"member":    property.New(rigReceiverMember).WithDependencies([]resource.URN{rigReceiverURN}),
		"container": property.New("trial-receiver"),
	}))
	inputs["listenerMember"] = property.New(rigListenerMember)
	inputs["resendMember"] = property.New(rigResendMember)
	inputs["listenerCluster"] = property.New("trial-cluster")
	inputs["listenerLocation"] = property.New("us-west1")
	inputs["listenerNamespace"] = property.New("trial-space")
	inputs["listenerContainer"] = property.New("trial-listener")
	return inputs
}

type rigQueueEndpoint struct {
	lane, action, id string
}

type rigGrant struct{ target, action, member string }

const (
	rigPublish = "pubsub.topics.publish"
	rigConsume = "pubsub.subscriptions.consume"
	rigSession = "serviceAccount:session@example-intake.iam.gserviceaccount.com"
)

func checkRigGrants(registrations []pulumitest.Registration, endpoints []rigQueueEndpoint) error {
	actors := []string{rigReceiverMember, rigListenerMember, rigResendMember, rigSession}
	queues := make(map[string]bool)
	for _, endpoint := range endpoints {
		if endpoint.lane != "raw-counts" {
			queues[endpoint.id] = true
		}
	}
	observed := make(map[rigGrant]int)
	for _, reg := range registrations {
		if !strings.Contains(reg.Type, "IAM") && !strings.Contains(reg.Type, "Iam") {
			continue
		}
		targetsQueue := false
		for _, field := range []resource.PropertyKey{"topic", "subscription"} {
			target := reg.Inputs[field]
			targetsQueue = targetsQueue || (target.IsString() && queues[target.StringValue()])
		}
		if !targetsQueue && !slices.ContainsFunc(actors, func(actor string) bool {
			return strings.Contains(fmt.Sprint(reg.Inputs), actor)
		}) {
			continue
		}
		grantee := reg.Inputs["member"]
		if !grantee.IsString() || grantee.StringValue() == "" || !reg.Inputs["condition"].IsNull() ||
			reg.Inputs["project"] != resource.NewStringProperty(webhookIntakeTestProject) {
			return fmt.Errorf("unexpected IAM binding %s", reg.Name)
		}
		member := grantee.StringValue()
		var target resource.PropertyValue
		var action string
		switch {
		case reg.Type == webhookIntakeTestTopicGrant && reg.Inputs["role"] == resource.NewStringProperty("roles/pubsub.publisher"):
			target, action = reg.Inputs["topic"], rigPublish
		case reg.Type == webhookIntakeTestSubscriptionGrant && reg.Inputs["role"] == resource.NewStringProperty("roles/pubsub.subscriber"):
			target, action = reg.Inputs["subscription"], rigConsume
		default:
			return fmt.Errorf("unexpected IAM grant %s for %s", reg.Name, member)
		}
		if !target.IsString() || target.StringValue() == "" {
			return fmt.Errorf("missing IAM target in %s for %s", reg.Name, member)
		}
		observed[rigGrant{target.StringValue(), action, member}]++
	}
	for _, endpoint := range endpoints {
		work := endpoint.lane == "ci" || endpoint.lane == "other"
		for _, actor := range actors {
			var allowed bool
			switch actor {
			case rigReceiverMember:
				allowed = work && endpoint.action == rigPublish
			case rigListenerMember:
				allowed = (work && endpoint.action == rigConsume) || (endpoint.lane == "failed" && endpoint.action == rigPublish)
			case rigResendMember:
				allowed = ((work || endpoint.lane == "raw-counts") && endpoint.action == rigPublish) ||
					(endpoint.lane == "failed" && endpoint.action == rigConsume)
			}
			key := rigGrant{endpoint.id, endpoint.action, actor}
			count := observed[key]
			if !allowed && count != 0 {
				return fmt.Errorf("unexpected grant %s on %s for %s", key.action, key.target, key.member)
			}
			if allowed && count != 1 {
				return fmt.Errorf("%s on %s for %s has %d grants, want one", key.action, key.target, key.member, count)
			}
			delete(observed, key)
		}
	}
	for key := range observed {
		return fmt.Errorf("unexpected grant %s on %s for %s", key.action, key.target, key.member)
	}
	return nil
}

func TestWebhookIntakeKubernetesGrants(t *testing.T) {
	t.Parallel()
	m, response, err := constructWebhookIntakeWithInputs(t, webhookIntakeKubernetesInputs())
	require.NoError(t, err)
	render := m.Registrations()
	var endpoints []rigQueueEndpoint
	for _, lane := range []string{"ci", "other", "failed"} {
		topic := m.Named(t, webhookIntakeTestTopic, "example-"+lane)
		subscription := m.Named(t, webhookIntakeTestSubscription, "example-"+lane)
		endpoints = append(endpoints,
			rigQueueEndpoint{lane, rigPublish, webhookIntakeTestID(topic)},
			rigQueueEndpoint{lane, rigConsume, webhookIntakeTestID(subscription)})
	}
	rawTopic := m.Named(t, webhookIntakeTestTopic, "example-backlog-counts")
	rawTopicID := webhookIntakeTestID(rawTopic)
	require.Equal(t, rawTopicID, response.State.Get("backlogTopic").AsString())
	endpoints = append(endpoints, rigQueueEndpoint{"raw-counts", rigPublish, rawTopicID})
	grant := m.Named(t, webhookIntakeTestTopicGrant, "example-ci-receiver")
	withoutReceiver := slices.DeleteFunc(slices.Clone(render), func(reg pulumitest.Registration) bool {
		return reg.Type == grant.Type && reg.Name == grant.Name
	})
	require.ErrorContains(t, checkRigGrants(withoutReceiver, endpoints), "has 0 grants, want one")
	require.ErrorContains(t, checkRigGrants(append(slices.Clone(render), grant), endpoints), "has 2 grants, want one")
	ciSubscription := webhookIntakeTestID(m.Named(t, webhookIntakeTestSubscription, "example-ci"))
	for _, member := range []string{rigReceiverMember, "serviceAccount:second-session@example-intake.iam.gserviceaccount.com"} {
		planted := pulumitest.Registration{Type: webhookIntakeTestSubscriptionGrant, Name: "rig-ci-extra", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": webhookIntakeTestProject, "subscription": ciSubscription, "role": "roles/pubsub.subscriber", "member": member,
		})}
		require.EqualError(t, checkRigGrants(append(slices.Clone(render), planted), endpoints),
			fmt.Sprintf("unexpected grant %s on %s for %s", rigConsume, ciSubscription, member))
	}
	for _, planted := range []pulumitest.Registration{
		{Type: webhookIntakeTestTopicGrant, Name: "production-ci-receiver", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "topic": "projects/example-intake/topics/webhook-intake-ci-z4c920", "role": "roles/pubsub.publisher", "member": rigReceiverMember,
		})},
		{Type: webhookIntakeTestSubscriptionGrant, Name: "production-ci-listener", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "subscription": "projects/example-intake/subscriptions/webhook-intake-ci-7b91dc", "role": "roles/pubsub.subscriber", "member": rigListenerMember,
		})},
		{Type: webhookIntakeTestTopicGrant, Name: "production-ci-resend", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "topic": "projects/example-intake/topics/webhook-intake-ci-z4c920", "role": "roles/pubsub.publisher", "member": rigResendMember,
		})},
	} {
		require.ErrorContains(t, checkRigGrants(append(slices.Clone(render), planted), endpoints), "unexpected grant ")
		t.Logf("control refused %s", planted.Name)
	}
	require.NoError(t, checkRigGrants(render, endpoints))
	require.Contains(t, grant.RPC.GetPropertyDependencies()["member"].GetUrns(), string(rigReceiverURN))
	for _, reg := range render {
		require.False(t, strings.HasPrefix(reg.Type, "kubernetes:"), reg.Name)
		require.NotEqual(t, "example-receiver", reg.Name)
		require.NotContains(t, reg.Type, "secretmanager/")
	}
	require.Equal(t, "pubsub://example-intake/example-ci-topics-physical", response.State.Get("receiverCi").AsString())
	require.Equal(t, "pubsub://example-intake/example-other-topics-physical", response.State.Get("receiverOther").AsString())
	require.Empty(t, response.State.Get("receiverUrl").AsString())
}

const rigProjectGrant = "gcp:projects/iAMMember:IAMMember"

func rigListenerCan(registrations []pulumitest.Registration, role string, key resource.PropertyKey, target string) bool {
	return slices.ContainsFunc(registrations, func(reg pulumitest.Registration) bool {
		if reg.Inputs["project"] != resource.NewStringProperty("example-intake") ||
			reg.Inputs["member"] != resource.NewStringProperty(rigListenerMember) ||
			reg.Inputs["role"] != resource.NewStringProperty(role) {
			return false
		}
		return reg.Type == rigProjectGrant || reg.Inputs[key] == resource.NewStringProperty(target)
	})
}

func checkRigListenerIsolation(registrations []pulumitest.Registration) error {
	for _, lane := range []string{"ci", "other"} {
		subscription := "projects/example-intake/subscriptions/example-" + lane + "-subscriptions-physical"
		topic := "projects/example-intake/topics/example-" + lane + "-topics-physical"
		if !rigListenerCan(registrations, "roles/pubsub.subscriber", "subscription", subscription) {
			return fmt.Errorf("listener cannot consume %s before removing the direct grant", lane)
		}
		withoutDirect := slices.DeleteFunc(slices.Clone(registrations), func(reg pulumitest.Registration) bool {
			return reg.Type == webhookIntakeTestSubscriptionGrant &&
				reg.Inputs["member"] == resource.NewStringProperty(rigListenerMember) &&
				reg.Inputs["subscription"] == resource.NewStringProperty(subscription)
		})
		if rigListenerCan(withoutDirect, "roles/pubsub.subscriber", "subscription", subscription) {
			return fmt.Errorf("listener can still consume %s after removing the direct grant", lane)
		}
		if rigListenerCan(registrations, "roles/pubsub.publisher", "topic", topic) {
			return fmt.Errorf("listener can publish to the %s work topic", lane)
		}
	}
	return nil
}

func TestWebhookIntakeKubernetesListenerLosesConsumeWithoutDirectGrant(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntakeWithInputs(t, webhookIntakeKubernetesInputs())
	require.NoError(t, err)
	render := m.Registrations()
	inherited := pulumitest.Registration{Type: rigProjectGrant, Name: "inherited-listener", Inputs: resource.NewPropertyMapFromMap(map[string]any{
		"project": "example-intake", "role": "roles/pubsub.subscriber", "member": rigListenerMember,
	})}
	require.ErrorContains(t, checkRigListenerIsolation(append(slices.Clone(render), inherited)), "can still consume ci after removing the direct grant")
	t.Log("control refused inherited project consume after removal of the direct subscription grant")
	for _, lane := range []string{"ci", "other"} {
		publisher := pulumitest.Registration{Type: webhookIntakeTestTopicGrant, Name: lane + "-listener-publisher", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "topic": "projects/example-intake/topics/example-" + lane + "-topics-physical",
			"role": "roles/pubsub.publisher", "member": rigListenerMember,
		})}
		require.ErrorContains(t, checkRigListenerIsolation(append(slices.Clone(render), publisher)), "listener can publish to the "+lane+" work topic")
		t.Logf("control refused listener publishing to the %s work topic", lane)
	}
	require.NoError(t, checkRigListenerIsolation(render))
	t.Log("on both rendered work subscriptions, removing the direct grant removes listener consume")
}

func TestWebhookIntakeKubernetesResendPrincipalScope(t *testing.T) {
	t.Parallel()
	for name, member := range map[string]string{
		"foreign pool":      strings.Replace(rigResendMember, "/example-intake.svc.id.goog/", "/other-intake.svc.id.goog/", 1),
		"foreign namespace": strings.Replace(rigResendMember, "/trial-space/", "/other-space/", 1),
		"wildcard":          strings.Replace(rigResendMember, "/trial-runner", "/*", 1),
		"pool principalSet": strings.Replace(rigResendMember, "principal://", "principalSet://", 1),
		"receiver alias":    rigReceiverMember,
		"listener alias":    rigListenerMember,
	} {
		t.Run(name, func(t *testing.T) {
			inputs := webhookIntakeKubernetesInputs()
			inputs["resendMember"] = property.New(member)
			_, _, err := constructWebhookIntakeWithInputs(t, inputs)
			require.ErrorContains(t, err, "resendMember")
		})
	}
	_, _, err := constructWebhookIntake(t, map[string]property.Value{"resendMember": property.New(rigResendMember)})
	require.ErrorContains(t, err, "resendMember: must be a single")
	for name, member := range map[string]string{
		"Google service account":              webhookIntakeTestResend,
		"GKE account UID in a different pool": "principal://iam.googleapis.com/projects/234567890123/locations/global/workloadIdentityPools/separate-intake.svc.id.goog/kubernetes.serviceaccount.uid/f9d901a4-aa6c-450c-9a98-482c00947d54",
		"external subject":                    "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-ci-pool/subject/repo:example/runner",
	} {
		t.Run(name, func(t *testing.T) {
			inputs := webhookIntakeKubernetesInputs()
			inputs["resendMember"] = property.New(member)
			m, _, err := constructWebhookIntakeWithInputs(t, inputs)
			require.NoError(t, err)
			grant := m.Named(t, webhookIntakeTestSubscriptionGrant, "example-failed-resend")
			require.Equal(t, member, grant.Inputs["member"].StringValue())
		})
	}
}

func TestWebhookIntakeKubernetesRejectsMixedPrincipalFormsInTheSamePool(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"listenerMember", "resendMember"} {
		t.Run(field, func(t *testing.T) {
			inputs := webhookIntakeKubernetesInputs()
			inputs[field] = property.New(webhookIntakeTestListener)
			_, _, err := constructWebhookIntakeWithInputs(t, inputs)
			require.ErrorContains(t, err, field)
		})
	}
}

func TestWebhookIntakeKubernetesAcceptsDistinctPrincipalsByUID(t *testing.T) {
	t.Parallel()
	const receiver = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/kubernetes.serviceaccount.uid/b61261f0-a447-44be-b696-99e6b456a8f2"
	const resend = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/kubernetes.serviceaccount.uid/100db415-f49d-461a-b022-bff6ec1542ac"
	inputs := webhookIntakeKubernetesInputs()
	inputs["kubernetesReceiver"] = property.New(property.NewMap(map[string]property.Value{
		"member":    property.New(receiver),
		"container": property.New("trial-receiver"),
	}))
	inputs["listenerMember"] = property.New(webhookIntakeTestListener)
	inputs["resendMember"] = property.New(resend)
	m, _, err := constructWebhookIntakeWithInputs(t, inputs)
	require.NoError(t, err)
	receiverGrant := m.Named(t, webhookIntakeTestTopicGrant, "example-ci-receiver")
	listenerGrant := m.Named(t, webhookIntakeTestSubscriptionGrant, "example-ci-listener")
	resendGrant := m.Named(t, webhookIntakeTestSubscriptionGrant, "example-failed-resend")
	require.Equal(t, receiver, receiverGrant.Inputs["member"].StringValue())
	require.Equal(t, webhookIntakeTestListener, listenerGrant.Inputs["member"].StringValue())
	require.Equal(t, resend, resendGrant.Inputs["member"].StringValue())
}

func TestWebhookIntakeKubernetesRefusalsAndCounts(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntakeWithInputs(t, webhookIntakeKubernetesInputs())
	require.NoError(t, err)
	inputs := webhookIntakeKubernetesInputs()
	receiver := inputs["kubernetesReceiver"].AsMap().Get("container").AsString()
	listener := inputs["listenerContainer"].AsString()
	metric := m.Named(t, webhookIntakeTestMetric, "example-receiver-refusals")
	refusalScope := rigLogRow(inputs, receiver, "stderr")
	refusalScope["jsonPayload.msg"] = "intake refused"
	refusalScope["jsonPayload.reason"] = "store_error"
	refusals := intakeLogPredicate(t, metric.Inputs["filter"].StringValue())
	for _, route := range []string{"github", "slack"} {
		row := intakeRowWith(refusalScope, "jsonPayload.route", route)
		for _, reason := range []string{"no_room", "store_timeout", "store_error"} {
			require.True(t, refusals(intakeRowWith(row, "jsonPayload.reason", reason)), "%s refusal: %s", route, reason)
		}
		for field, foreign := range rigForeignScope {
			require.False(t, refusals(intakeRowWith(row, field, foreign)), "refusal from foreign %s (%s)", field, route)
		}
		for field, foreign := range map[string]string{
			"logName":            "projects/example-intake/logs/stdout",
			"jsonPayload.msg":    "intake stored",
			"jsonPayload.route":  "health",
			"jsonPayload.reason": "bad_signature",
		} {
			require.False(t, refusals(intakeRowWith(row, field, foreign)), "non-refusal %s=%q (%s)", field, foreign, route)
		}
		delete(row, "jsonPayload.reason")
		require.False(t, refusals(row), "absent reason is not a transient refusal (%s)", route)
	}
	require.NotContains(t, metric.Inputs["description"].StringValue(), "HTTP")
	sink := m.One(t, webhookIntakeTestSink)
	forwards := intakeLogPredicate(t, sink.Inputs["filter"].StringValue())
	for _, producer := range []struct {
		name, container string
		operations      []string
		wrongOperation  string
	}{
		{"receiver", receiver, []string{"store_started", "not_stored"}, "acknowledged"},
		{"listener", listener, []string{"acknowledged"}, "store_started"},
	} {
		t.Run(producer.name+"_counts", func(t *testing.T) {
			row := rigLogRow(inputs, producer.container, "stdout")
			row["jsonPayload.msg"] = "intake backlog count"
			row["jsonPayload.producer"] = producer.name
			for _, lane := range []string{"ci", "other"} {
				laneRow := intakeRowWith(row, "jsonPayload.lane", lane)
				for _, operation := range producer.operations {
					require.True(t, forwards(intakeRowWith(laneRow, "jsonPayload.operation", operation)), "%s %s", lane, operation)
				}
			}
			row["jsonPayload.lane"], row["jsonPayload.operation"] = "ci", producer.operations[0]
			for field, foreign := range rigForeignScope {
				require.False(t, forwards(intakeRowWith(row, field, foreign)), "count from foreign %s", field)
			}
			for field, foreign := range map[string]string{
				"logName":               "projects/example-intake/logs/stderr",
				"jsonPayload.msg":       "intake backlog count diagnostic",
				"jsonPayload.lane":      "oci",
				"jsonPayload.producer":  producer.name + "-copy",
				"jsonPayload.operation": producer.wrongOperation,
			} {
				require.False(t, forwards(intakeRowWith(row, field, foreign)), "count lookalike %s=%q", field, foreign)
			}
			require.False(t, forwards(intakeRowWith(row, "jsonPayload.operation", producer.operations[0]+"_retry")))
			otherContainer := receiver
			if producer.container == receiver {
				otherContainer = listener
			}
			require.False(t, forwards(intakeRowWith(row, "resource.labels.container_name", otherContainer)), "count emitted by the other workload")
		})
	}
	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-receiver-refusals")
	condition := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")["conditionPrometheusQueryLanguage"].ObjectValue()
	require.True(t, condition["disableMetricValidation"].BoolValue())
	requireIntakeRefusalWindow(t, condition["query"].StringValue())
	require.Contains(t, alarm.RPC.GetPropertyDependencies()["conditions"].GetUrns(), webhookIntakeChildURN(t, metric))
	series := map[string]string{"__name__": "logging.googleapis.com/user/example-observed-refusal-metric", "monitored_resource": refusalScope["resource.type"]}
	for field, value := range refusalScope {
		if label, ok := strings.CutPrefix(field, "resource.labels."); ok {
			series[label] = value
		}
	}
	selectors := webhookIntakePromQLSelectors(condition["query"].StringValue())
	require.NotEmpty(t, selectors, "refusal page must select monitored time series")
	for _, selector := range selectors {
		matches := intakePromQLSelector(t, selector.selector)
		require.True(t, matches(series), "receiver refusal series is watched")
		for field, foreign := range rigForeignScope {
			label := strings.TrimPrefix(field, "resource.labels.")
			if field == "resource.type" {
				label = "monitored_resource"
			}
			require.False(t, matches(intakeRowWith(series, label, foreign)), "page selects foreign %s", label)
		}
		require.False(t, matches(intakeRowWith(series, "container_name", listener)), "listener is not the refusing workload")
		require.False(t, matches(intakeRowWith(series, "__name__", "logging.googleapis.com/user/another-metric")))
	}
	for _, service := range []struct {
		name  string
		relay bool
	}{{"example-backlog", false}, {"example-backlog-relay", true}} {
		container := webhookIntakeContainer(t, m.Named(t, webhookIntakeTestService, service.name))
		cfg := webhookIntakeCountConfig(t, container, service.relay)
		require.Equal(t, backlogconfig.PodScope{
			Cluster:   "trial-cluster",
			Location:  "us-west1",
			Namespace: "trial-space",
			Receiver:  "trial-receiver",
			Listener:  "trial-listener",
		}, cfg.Pods, service.name)
	}
}

var rigForeignScope = map[string]string{
	"resource.type":                  "cloud_run_revision",
	"resource.labels.project_id":     "other-project",
	"resource.labels.container_name": "unrelated-container",
	"resource.labels.cluster_name":   "other-cluster",
	"resource.labels.location":       "europe-west1",
	"resource.labels.namespace_name": "production",
}

func rigLogRow(inputs map[string]property.Value, container, stream string) map[string]string {
	project := inputs["project"].AsString()
	return map[string]string{
		"logName":                        "projects/" + project + "/logs/" + stream,
		"resource.type":                  "k8s_container",
		"resource.labels.project_id":     project,
		"resource.labels.container_name": container,
		"resource.labels.cluster_name":   inputs["listenerCluster"].AsString(),
		"resource.labels.location":       inputs["listenerLocation"].AsString(),
		"resource.labels.namespace_name": inputs["listenerNamespace"].AsString(),
	}
}
