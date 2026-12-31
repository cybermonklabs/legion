package gcp_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	rigReceiverMember = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/ns/trial-space/sa/trial-receiver"
	rigListenerMember = "principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-intake.svc.id.goog/subject/ns/trial-space/sa/trial-listener"
	rigReceiverURN = resource.URN("urn:pulumi:s::p::kubernetes:core/v1:ServiceAccount::test-receiver")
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
	inputs["listenerCluster"] = property.New("trial-cluster")
	inputs["listenerLocation"] = property.New("us-west1")
	inputs["listenerNamespace"] = property.New("trial-space")
	inputs["listenerContainer"] = property.New("trial-listener")
	return inputs
}

type rigGrant struct{ resource, role, member string }

func checkRigGrants(registrations []pulumitest.Registration) error {
	want := map[rigGrant]int{
		{"projects/example-intake/topics/example-ci-topics-physical", "roles/pubsub.publisher", rigReceiverMember}: 1,
		{"projects/example-intake/topics/example-other-topics-physical", "roles/pubsub.publisher", rigReceiverMember}: 1,
		{"projects/example-intake/topics/example-failed-topics-physical", "roles/pubsub.publisher", rigListenerMember}: 1,
		{"projects/example-intake/subscriptions/example-ci-subscriptions-physical", "roles/pubsub.subscriber", rigListenerMember}: 1,
		{"projects/example-intake/subscriptions/example-other-subscriptions-physical", "roles/pubsub.subscriber", rigListenerMember}: 1,
	}
	observed := make(map[rigGrant]int)
	for _, reg := range registrations {
		for _, member := range []string{rigReceiverMember, rigListenerMember} {
			if !strings.Contains(reg.Type, "IAM") && !strings.Contains(reg.Type, "Iam") {
				continue
			}
			if !strings.Contains(fmt.Sprint(reg.Inputs), member) {
				continue
			}
			if !reg.Inputs["member"].IsString() || reg.Inputs["member"].StringValue() != member || !reg.Inputs["condition"].IsNull() || reg.Inputs["project"].StringValue() != "example-intake" {
				return fmt.Errorf("unexpected IAM binding %s for %s", reg.Name, member)
			}
			var target string
			switch reg.Type {
			case webhookIntakeTestTopicGrant:
				target = reg.Inputs["topic"].StringValue()
			case webhookIntakeTestSubscriptionGrant:
				target = reg.Inputs["subscription"].StringValue()
			default:
				return fmt.Errorf("unexpected IAM type %s for %s", reg.Type, member)
			}
			key := rigGrant{target, reg.Inputs["role"].StringValue(), member}
			if want[key] == 0 {
				return fmt.Errorf("unexpected grant %s on %s for %s", key.role, target, member)
			}
			observed[key]++
		}
	}
	if !maps.Equal(want, observed) {
		return fmt.Errorf("got grants %v, want %v", observed, want)
	}
	return nil
}

func TestWebhookIntakeKubernetesGrants(t *testing.T) {
	t.Parallel()
	m, response, err := constructWebhookIntakeWithInputs(t, webhookIntakeKubernetesInputs())
	require.NoError(t, err)
	render := m.Registrations()
	for _, planted := range []pulumitest.Registration{
		{Type: webhookIntakeTestSubscriptionGrant, Name: "rig-ci-receiver", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "subscription": "projects/example-intake/subscriptions/example-ci-subscriptions-physical", "role": "roles/pubsub.subscriber", "member": rigReceiverMember,
		})},
		{Type: webhookIntakeTestTopicGrant, Name: "production-ci-receiver", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "topic": "projects/example-intake/topics/webhook-intake-ci-z4c920", "role": "roles/pubsub.publisher", "member": rigReceiverMember,
		})},
		{Type: webhookIntakeTestSubscriptionGrant, Name: "production-ci-listener", Inputs: resource.NewPropertyMapFromMap(map[string]any{
			"project": "example-intake", "subscription": "projects/example-intake/subscriptions/webhook-intake-ci-7b91dc", "role": "roles/pubsub.subscriber", "member": rigListenerMember,
		})},
	} {
		require.ErrorContains(t, checkRigGrants(append(slices.Clone(render), planted)), "unexpected grant ")
		t.Logf("control refused %s", planted.Name)
	}
	require.NoError(t, checkRigGrants(render))
	t.Log("actual render grants exactly five resource-scoped rights to the two Kubernetes workload principals")
	grant := m.Named(t, webhookIntakeTestTopicGrant, "example-ci-receiver")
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

func TestWebhookIntakeKubernetesRefusalsAndCounts(t *testing.T) {
	t.Parallel()
	m, _, err := constructWebhookIntakeWithInputs(t, webhookIntakeKubernetesInputs())
	require.NoError(t, err)
	receiver := `resource.type = "k8s_container" AND resource.labels.project_id = "example-intake" AND resource.labels.container_name = "trial-receiver" AND resource.labels.cluster_name = "trial-cluster" AND resource.labels.location = "us-west1" AND resource.labels.namespace_name = "trial-space"`
	listener := strings.Replace(receiver, "trial-receiver", "trial-listener", 1)
	metric := m.Named(t, webhookIntakeTestMetric, "example-receiver-refusals")
	wantRefusalFilter := receiver + ` AND log_id("stderr") AND jsonPayload.msg = "intake refused" AND jsonPayload.route = ("github" OR "slack") AND jsonPayload.reason = ("no_room" OR "store_timeout" OR "store_error")`
	exactRefusalFilter := func(filter string) error {
		if filter != wantRefusalFilter {
			return fmt.Errorf("receiver refusal filter differs: %s", filter)
		}
		return nil
	}
	got := metric.Inputs["filter"].StringValue()
	for _, wrong := range []struct{ from, to string }{
		{`namespace_name = "trial-space"`, `namespace_name = "production"`},
		{`cluster_name = "trial-cluster"`, `cluster_name = "other-cluster"`},
		{`container_name = "trial-receiver"`, `container_name = "trial-listener"`},
		{`log_id("stderr")`, `log_id("stdout")`},
		{`OR "store_error"`, `OR "store_error" OR "bad_signature"`},
	} {
		require.Contains(t, got, wrong.from, "the control must change the rendered filter")
		require.Error(t, exactRefusalFilter(strings.Replace(got, wrong.from, wrong.to, 1)))
	}
	require.NoError(t, exactRefusalFilter(got))
	t.Log("refusal filter refused foreign scope, the wrong stream and a nontransient refusal")
	require.NotContains(t, metric.Inputs["description"].StringValue(), "HTTP")
	sink := m.One(t, webhookIntakeTestSink)
	filter := sink.Inputs["filter"].StringValue()
	require.Contains(t, filter, receiver+` AND log_id("stdout") AND jsonPayload.producer =~ "^receiver$" AND jsonPayload.operation =~ "^(store_started|not_stored)$"`)
	require.Contains(t, filter, listener+` AND log_id("stdout") AND jsonPayload.producer =~ "^listener$" AND jsonPayload.operation =~ "^acknowledged$"`)
	require.NotContains(t, filter, "cloud_run_revision")
	alarm := m.Named(t, webhookIntakeTestAlertPolicy, "example-receiver-refusals")
	condition := webhookIntakeRoutedCondition(t, alarm, "CRITICAL", "pageNotificationChannels")["conditionPrometheusQueryLanguage"].ObjectValue()
	require.Contains(t, condition["query"].StringValue(), `monitored_resource="k8s_container", project_id="example-intake", container_name="trial-receiver", cluster_name="trial-cluster", location="us-west1", namespace_name="trial-space"`)
	for _, name := range []string{"example-backlog", "example-backlog-relay"} {
		service := m.Named(t, webhookIntakeTestService, name)
		container := service.Inputs["template"].ObjectValue()["containers"].ArrayValue()[0].ObjectValue()
		envs := webhookIntakeContainerEnvs(container)
		for key, want := range map[string]string{
			"KUBERNETES_CLUSTER":   "trial-cluster",
			"KUBERNETES_LOCATION":  "us-west1",
			"KUBERNETES_NAMESPACE": "trial-space",
			"RECEIVER_CONTAINER":   "trial-receiver",
			"LISTENER_CONTAINER":   "trial-listener",
		} {
			require.Equal(t, want, envs["ENVOY_INTAKE_BACKLOG_"+key], name+" "+key)
		}
	}
}
