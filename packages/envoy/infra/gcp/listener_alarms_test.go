package gcp_test

import (
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	listenerMetricType = "gcp:logging/metric:Metric"
	listenerPolicyType = "gcp:monitoring/alertPolicy:AlertPolicy"
	listenerChannel    = "projects/example-observability/notificationChannels/1234"
)

func listenerAlarmsInput() property.Value {
	return property.New(property.NewMap(map[string]property.Value{
		"project":              property.New("example-observability"),
		"clusterName":          property.New("example-gke"),
		"clusterLocation":      property.New("us-central1"),
		"notificationChannels": stringArray(listenerChannel).WithDependencies([]resource.URN{upstream}),
	}))
}

func listenerAlarmClusterInputs(shape string, alarms property.Value) map[string]property.Value {
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	tailnet := inputs["tailnet"].AsMap()
	listener := tailnet.Get("listener").AsMap()
	if !alarms.IsNull() {
		listener = listener.Set("alarms", alarms)
	}
	if shape == "standalone" {
		delete(inputs, "tailnet")
		inputs["listener"] = property.New(listener.
			Set("machineId", property.New("envoy-hub")).
			Set("clientNamespaces", stringArray("legion")).
			Set("oidcIssuer", property.New(clusteredListenerIssuer)).
			Set("oidcAudience", property.New(clusteredListenerAudience)).
			Set("oidcAccounts", stringArray(clusteredListenerAccount)))
	} else {
		inputs["tailnet"] = property.New(tailnet.Set("listener", property.New(listener)))
		inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	}
	return inputs
}

func TestListenerAlarmsRequireExplicitGoogleProvider(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"standalone", "tailnet"} {
		t.Run(shape, func(t *testing.T) {
			for _, providers := range []map[tokens.Package]p.ProviderReference{
				nil,
				{"random": dispatchConstructRandom},
			} {
				m := newMocks()
				_, err := pulumitest.Construct(t, m, clusteredHubType, "alarm-test", listenerAlarmClusterInputs(shape, listenerAlarmsInput()), false, providers)
				require.ErrorContains(t, err, `needs a "gcp" provider`)
				require.Empty(t, m.Registrations())
			}
		})
	}
}

func TestListenerAlarmsRejectAnIncompleteSource(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"project", "clusterName", "clusterLocation"} {
		t.Run(missing, func(t *testing.T) {
			in := listenerAlarmsInput().AsMap().Set(missing, property.New(""))
			m, _, err := constructClustered(t, listenerAlarmClusterInputs("tailnet", property.New(in)), false)
			require.ErrorContains(t, err, "tailnet.listener.alarms."+missing)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestListenerAlarmsRefuseSeedsInSourceIdentity(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, field := range []string{"project", "clusterName", "clusterLocation"} {
		t.Run(field, func(t *testing.T) {
			in := property.New(listenerAlarmsInput().AsMap().Set(field, property.New(seed)))
			clustered, _, err := constructClustered(t, listenerAlarmClusterInputs("tailnet", in), false)
			require.ErrorContains(t, err, "tailnet.listener.alarms."+field)
			require.NotContains(t, err.Error(), seed)
			require.Empty(t, clustered.Registrations())
			inputs := dispatchConstructBaseInputs()
			inputs["listenerAlarms"] = in
			dispatch, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, "listenerAlarms."+field)
			require.NotContains(t, err.Error(), seed)
			require.Empty(t, dispatch.Registrations())
		})
	}
}

func TestListenerAlarmsStayOffWhenOmitted(t *testing.T) {
	t.Parallel()
	m, _, err := constructClustered(t, listenerAlarmClusterInputs("tailnet", property.Value{}), false)
	require.NoError(t, err)
	require.NotContains(t, m.Types(), listenerMetricType)
	require.NotContains(t, m.Types(), listenerPolicyType)
	dispatch, _, err := constructDispatch(t, dispatchConstructBaseInputs(), false)
	require.NoError(t, err)
	require.NotContains(t, dispatch.Types(), listenerMetricType)
	require.NotContains(t, dispatch.Types(), listenerPolicyType)
}

func TestListenerAlarmsCountOnlyTheConfiguredWorkload(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"standalone", "tailnet", "dispatch"} {
		t.Run(shape, func(t *testing.T) {
			const project = "example-observability"
			name, namespace, container := "envoy-nats-listener", "envoy", "listener"
			labels := map[string]string{
				`labels."k8s-pod/app_kubernetes_io/name"`:      "nats-listener",
				`labels."k8s-pod/app_kubernetes_io/instance"`:  "envoy-nats",
				`labels."k8s-pod/app_kubernetes_io/component"`: "listener",
			}
			m := newMocks()
			typ, component := clusteredHubType, "alarm-test"
			providers := map[tokens.Package]p.ProviderReference{"gcp": dispatchConstructGCP}
			var inputs map[string]property.Value
			if shape == "dispatch" {
				typ, component = dispatchType, "example-dispatch"
				name, namespace, container = "example-dispatch-listener", "dispatch", "envoy-listener"
				labels = map[string]string{`labels."k8s-pod/app"`: "example-dispatch-listener"}
				providers = dispatchConstructProviders()
				inputs = dispatchConstructBaseInputs()
				inputs["listenerAlarms"] = listenerAlarmsInput()
			} else {
				inputs = listenerAlarmClusterInputs(shape, listenerAlarmsInput())
			}
			_, err := pulumitest.Construct(t, m, typ, component, inputs, false, providers)
			require.NoError(t, err)
			var metricCount, policyCount int
			for _, reg := range m.Registrations() {
				switch reg.Type {
				case listenerMetricType:
					metricCount++
				case listenerPolicyType:
					policyCount++
				}
			}
			require.Equal(t, 9, metricCount, "number of listener log metrics")
			require.Equal(t, 9, policyCount, "number of listener alarm policies")
			wantSignals := map[string]string{
				"publish-failure":         `jsonPayload.msg="listener exception publish failed"`,
				"webhook-refused":         `github ci suite event record`,
				"reconnect-hooks-stalled": `envoy nats reconnect hooks have not succeeded`,
				"stream-subject-dropped":  `envoy nats stream subject replaced by an overlapping one`,
				"durable-refused":         `jsonPayload.msg="subscribe refused, shutting down"`,
				"subscribe-exhausted":     `jsonPayload.msg="lease holder cannot deliver from the durable"`,
				"bucket-missing":          `jsonPayload.msg="listener KV bucket is missing"`,
				"interest-row-held":       `jsonPayload.msg="listener held a session consumer filter: the session's interest row is missing"`,
				"handover-pending":        `jsonPayload.msg="listener held a handover: the replaced session has no known-session record"`,
			}
			for signal, wantEntry := range wantSignals {
				logical := name + "-" + signal
				metric := m.Named(t, listenerMetricType, logical)
				policy := m.Named(t, listenerPolicyType, logical)
				for _, reg := range []pulumitest.Registration{metric, policy} {
					require.Equal(t, project, reg.Inputs["project"].StringValue())
					require.True(t, strings.HasPrefix(reg.RPC.GetProvider(), string(dispatchConstructGCP.Urn)+"::"),
						"registration uses the supplied Google provider, got %q", reg.RPC.GetProvider())
					require.Contains(t, reg.RPC.GetParent(), "::"+component)
				}
				filter := metric.Inputs["filter"].StringValue()
				fields := map[string]string{
					"resource.type":                                     "k8s_container",
					"resource.labels.project_id":                        project,
					"resource.labels.location":                          "us-central1",
					"resource.labels.cluster_name":                      "example-gke",
					"resource.labels.namespace_name":                    namespace,
					"resource.labels.container_name":                    container,
					`labels."logging.gke.io/top_level_controller_type"`: "Deployment",
					`labels."logging.gke.io/top_level_controller_name"`: name,
				}
				for key, value := range labels {
					fields[key] = value
				}
				scope, logCondition, ok := strings.Cut(filter, " AND (")
				require.True(t, ok, "the log predicate follows the workload scope")
				require.Contains(t, logCondition, wantEntry)
				require.True(t, testListenerScopeMatches(scope, fields), "the alarm counts this workload")
				for key := range fields {
					foreign := maps.Clone(fields)
					foreign[key] = "foreign-listener"
					require.False(t, testListenerScopeMatches(scope, foreign), "the same symptom from a foreign %s counted", key)
				}
				switch signal {
				case "publish-failure":
					testListenerTextMatch(t, logCondition, "github publish failed: no response from stream", "redelivery a: github publish failed: no response from stream")
				case "webhook-refused":
					testListenerTextMatch(t, logCondition, "github ci record refused: record is too large", "github published an error string github ci record refused: record is too large")
				case "reconnect-hooks-stalled":
					testListenerTextMatch(t, logCondition, "ERROR envoy nats reconnect hooks have not succeeded waited_ms=60000",
						"INFO envoy nats reconnect hooks have not succeeded waited_ms=60000")
				case "stream-subject-dropped":
					testListenerTextMatch(t, logCondition, "WARN envoy nats stream subject replaced by an overlapping one kept=notifications.>",
						"WARN envoy nats stream subject replaced by an overlapping one_else")
				}
				wantMetric := "envoy/listener/us-central1/example-gke/" + namespace + "/" + name + "/" + signal
				require.Equal(t, wantMetric, metric.Inputs["name"].StringValue())
				descriptor := metric.Inputs["metricDescriptor"].ObjectValue()
				require.Equal(t, "DELTA", descriptor["metricKind"].StringValue())
				parent := resource.URN(policy.RPC.GetParent())
				policyURN := resource.NewURN(parent.Stack(), parent.Project(), tokens.Type(typ), tokens.Type(listenerPolicyType), logical)
				require.Contains(t, m.Named(t, deploymentType, name).RPC.GetDependencies(), string(policyURN), "the alarm is installed before the listener starts")
				require.Equal(t, "INT64", descriptor["valueType"].StringValue())
				require.Equal(t, listenerChannel, policy.Inputs["notificationChannels"].ArrayValue()[0].StringValue())
				require.Contains(t, policy.RPC.GetPropertyDependencies()["notificationChannels"].GetUrns(), string(upstream))
				conditions := policy.Inputs["conditions"].ArrayValue()
				require.Len(t, conditions, 1)
				condition := conditions[0].ObjectValue()["conditionPrometheusQueryLanguage"]
				require.True(t, condition.IsObject(), "the alarm must install before the metric descriptor propagates to Monitoring")
				promQL := condition.ObjectValue()
				require.True(t, promQL["disableMetricValidation"].BoolValue(), "Monitoring must accept the policy while the metric is absent")
				require.Equal(t, "0s", promQL["duration"].StringValue())
				require.Equal(t, "30s", promQL["evaluationInterval"].StringValue())
				wantQuery := `sum(sum_over_time({__name__="logging.googleapis.com/user/` + wantMetric +
					`", monitored_resource="k8s_container", project_id="example-observability", location="us-central1", cluster_name="example-gke", namespace_name="` +
					namespace + `", container_name="` + container + `"}[300s])) >= 1`
				require.Equal(t, wantQuery, promQL["query"].StringValue())
				metricURN := resource.NewURN(parent.Stack(), parent.Project(), tokens.Type(typ), tokens.Type(listenerMetricType), logical)
				require.Contains(t, policy.RPC.GetPropertyDependencies()["conditions"].GetUrns(), string(metricURN))
			}
		})
	}
}

func testListenerScopeMatches(scope string, fields map[string]string) bool {
	for _, constraint := range strings.Split(scope, " AND ") {
		label, value, ok := strings.Cut(constraint, "=")
		if !ok || strconv.Quote(fields[label]) != value {
			return false
		}
	}
	return true
}

func testListenerTextMatch(t *testing.T, condition, matches, ignored string) {
	t.Helper()
	_, raw, ok := strings.Cut(condition, "textPayload=~")
	require.True(t, ok, "the condition matches the webhook's text log")
	quoted, err := strconv.QuotedPrefix(raw)
	require.NoError(t, err)
	// Cloud Logging passes regex backslashes to RE2. Go string unquoting would hide double escapes.
	line, err := regexp.Compile(quoted[1 : len(quoted)-1])
	require.NoError(t, err)
	prefix := time.Unix(0, 0).UTC().Format("2006/01/02 15:04:05") + " "
	require.True(t, line.MatchString(prefix+matches), matches)
	require.False(t, line.MatchString(prefix+ignored), ignored)
}

func TestListenerAlarmsKeepLongWorkloadMetricNamesDistinct(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, suffix := range []string{"a", "b"} {
		inputs := listenerAlarmClusterInputs("standalone", listenerAlarmsInput())
		namespace := strings.Repeat("n", 62) + suffix
		inputs["namespace"] = property.New(namespace)
		m := newMocks()
		_, err := pulumitest.Construct(t, m, clusteredHubType, "alarm-test", inputs, false, map[tokens.Package]p.ProviderReference{"gcp": dispatchConstructGCP})
		require.NoError(t, err)
		reg := m.Named(t, listenerMetricType, "envoy-nats-listener-reconnect-hooks-stalled")
		metric := reg.Inputs["name"].StringValue()
		require.LessOrEqual(t, len(metric), 100)
		require.False(t, seen[metric], "the two long workload identities share a metric")
		seen[metric] = true
		require.Contains(t, reg.Inputs["filter"].StringValue(), `resource.labels.namespace_name="`+namespace+`"`)
	}
}
