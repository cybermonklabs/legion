package gcp_test

import (
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

const (
	vmLoggingWriterType = "gcp:projects/iAMMember:IAMMember"
	vmAlarmProject      = "example-project"
	vmAlarmChannel      = "projects/example-project/notificationChannels/1234"
)

func vmListenerAlarmInputs() map[string]property.Value {
	inputs := plainInputs()
	inputs["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	inputs["listener"] = property.New(inputs["listener"].AsMap().Set("alarms", property.New(property.NewMap(map[string]property.Value{
		"notificationChannels": stringArray(vmAlarmChannel).WithDependencies([]resource.URN{upstream}),
	}))))
	return inputs
}

func TestNatsHubListenerAlarmsKeepTheStatefulGroupAndWaitForLogging(t *testing.T) {
	t.Parallel()
	plain := plainInputs()
	plain["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	before, _, err := construct(t, plain, false)
	require.NoError(t, err)
	for _, typ := range []string{vmLoggingWriterType, listenerMetricType, listenerPolicyType} {
		require.Zero(t, countRegistrations(before, typ))
	}
	m, _, err := construct(t, vmListenerAlarmInputs(), false)
	require.NoError(t, err)
	for _, old := range children(before) {
		current := m.Named(t, old.Type, old.Name)
		oldInputs, newInputs := old.Inputs.Copy(), current.Inputs.Copy()
		if old.Type == templateType {
			metadata := newInputs["metadata"].ObjectValue()
			require.Len(t, metadata, 1, "the component preserves any project-level COS logging policy")
			require.Contains(t, metadata["user-data"].StringValue(), " --log-driver gcplogs ")
			delete(oldInputs, "metadata")
			delete(newInputs, "metadata")
		}
		require.Equal(t, oldInputs, newInputs, "existing inputs of %s", old.Type)
		require.Equal(t, old.RPC.GetParent(), current.RPC.GetParent(), "parent of %s", old.Type)
	}

	writer := m.One(t, vmLoggingWriterType)
	group := m.One(t, groupType)
	parent := resource.URN(group.RPC.GetParent())
	childURN := func(reg pulumitest.Registration) string {
		return string(resource.NewURN(parent.Stack(), parent.Project(), tokens.Type(hubType), tokens.Type(reg.Type), reg.Name))
	}
	require.Equal(t, vmAlarmProject, writer.Inputs["project"].StringValue())
	require.Equal(t, "roles/logging.logWriter", writer.Inputs["role"].StringValue())
	require.Equal(t, "serviceAccount:example-hub-hub@example-project.iam.gserviceaccount.com", writer.Inputs["member"].StringValue())
	require.Subset(t, group.RPC.GetDependencies(), before.One(t, groupType).RPC.GetDependencies(), "existing startup dependencies")
	require.Contains(t, group.RPC.GetDependencies(), childURN(writer), "the VM waits for its log writer grant")
	require.Equal(t, 9, countRegistrations(m, listenerMetricType))
	require.Equal(t, 9, countRegistrations(m, listenerPolicyType))
	for _, metric := range m.Registrations() {
		if metric.Type != listenerMetricType {
			continue
		}
		policy := m.Named(t, listenerPolicyType, metric.Name)
		for _, reg := range []pulumitest.Registration{writer, metric, policy} {
			require.Equal(t, vmAlarmProject, reg.Inputs["project"].StringValue())
			require.Equal(t, string(parent), reg.RPC.GetParent())
			require.Contains(t, reg.RPC.GetProvider(), "::"+gcpProviderType+"::gcp-example::")
		}
		require.Contains(t, group.RPC.GetDependencies(), childURN(policy), "the VM waits for each monitoring policy")
		require.Contains(t, policy.RPC.GetPropertyDependencies()["conditions"].GetUrns(), childURN(metric), "the policy waits for its log metric")
		require.Contains(t, policy.RPC.GetPropertyDependencies()["notificationChannels"].GetUrns(), string(upstream))
		require.Equal(t, vmAlarmChannel, policy.Inputs["notificationChannels"].ArrayValue()[0].StringValue())
		metricName := metric.Inputs["name"].StringValue()
		descriptor := metric.Inputs["metricDescriptor"].ObjectValue()
		require.Equal(t, "DELTA", descriptor["metricKind"].StringValue())
		require.Equal(t, "INT64", descriptor["valueType"].StringValue())
		condition := policy.Inputs["conditions"].ArrayValue()[0].ObjectValue()["conditionPrometheusQueryLanguage"].ObjectValue()
		require.Equal(t, `sum(sum_over_time({__name__="logging.googleapis.com/user/`+metricName+
			`", monitored_resource="gce_instance", project_id="example-project", zone="us-central1-a"}[300s])) >= 1`, condition["query"].StringValue())
		require.True(t, condition["disableMetricValidation"].BoolValue(), "a brand new Logs metric may have no Monitoring descriptor yet")
		require.Equal(t, "30s", condition["evaluationInterval"].StringValue())
		require.Equal(t, "0s", condition["duration"].StringValue())
	}
}

func TestNatsHubListenerAlarmsEnableWithoutNotificationChannels(t *testing.T) {
	t.Parallel()
	inputs := vmListenerAlarmInputs()
	listener := inputs["listener"].AsMap().Set("alarms", property.New(property.NewMap(map[string]property.Value{})))
	inputs["listener"] = property.New(listener)
	m, _, err := construct(t, inputs, false)
	require.NoError(t, err)
	require.Equal(t, 9, countRegistrations(m, listenerPolicyType))
	for _, r := range m.Registrations() {
		if r.Type == listenerPolicyType {
			require.True(t, r.Inputs["notificationChannels"].IsNull(), "channel input is optional")
		}
	}
}

func TestCloudConfigSendsOnlyTheOptedInVMListenerLogs(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	before, unset, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "cloud-config.golden"), unset)
	args.Listener.Alarms = &gcp.HubListenerAlarmsArgs{}
	after, _, err := gcp.CloudConfigOf(args)
	require.NoError(t, err)
	const unit = "/etc/systemd/system/envoy-listener.service"
	require.Equal(t, readGolden(t, "listener-with-alarms.service.golden"), fileOf(t, after, unit))
	for i := range after.WriteFiles {
		if after.WriteFiles[i].Path == unit {
			after.WriteFiles[i].Content = fileOf(t, before, unit)
		}
	}
	require.Equal(t, before, after, "only the listener's Docker unit needs to change")
}

func TestNatsHubListenerAlarmsMatchOnlyMessagesFromTheirVMDockerSource(t *testing.T) {
	t.Parallel()
	m, _, err := construct(t, vmListenerAlarmInputs(), false)
	require.NoError(t, err)
	const sourceLabel = `jsonPayload.container.metadata."envoy-listener-hub"`
	fields := map[string]string{
		"resource.type":               "gce_instance",
		"resource.labels.zone":        "us-central1-a",
		"resource.labels.instance_id": "123456789000",
		"logName":                     "projects/example-project/logs/gcplogs-docker-driver",
		sourceLabel:                   "example-hub",
	}
	const logTime = `{"time":"2026-01-02T03:04:05Z",`
	const goLogTime = `2026/01/02 03:04:05 `
	for _, row := range []struct {
		alarm, message, ignored string
	}{
		{"publish-failure", goLogTime + "github publish failed: no response from stream", goLogTime + "github publish refused: queue full"},
		{"publish-failure", logTime + `"level":"ERROR","msg":"listener exception publish failed","error":"no stream response"}`, goLogTime + "unrelated message github publish failed: no response"},
		{"webhook-refused", goLogTime + "github CI job attempt refused: record is too large", goLogTime + "github record received: CI job attempt refused"},
		{"webhook-refused", goLogTime + "slack publish refused: payload exceeds maximum body size", goLogTime + "slack publish failed: no response"},
		{"reconnect-hooks-stalled", goLogTime + `ERROR envoy nats reconnect hooks have not succeeded error="rewatch session cache: open session registry KV bucket: context deadline exceeded" stall_ms=75100`, goLogTime + "INFO envoy nats reconnect hooks have not succeeded stall_ms=75100"},
		{"stream-subject-dropped", goLogTime + "WARN envoy nats stream subject replaced by an overlapping one kept=notifications.>", goLogTime + "WARN envoy nats stream subject replaced by an overlapping one_else"},
		{"durable-refused", logTime + `"level":"ERROR","msg":"subscribe refused, shutting down","reason":"ack policy"}`, logTime + `"level":"ERROR","msg":"subscribe refused, shutting down again"}`},
		{"subscribe-exhausted", logTime + `"level":"ERROR","msg":"lease holder cannot deliver from the durable","waited_ms":135000}`, logTime + `"level":"WARN","msg":"lease holder cannot deliver from the durable"}`},
		{"bucket-missing", logTime + `"level":"ERROR","msg":"listener KV bucket is missing","bucket":"envoy_sessions"}`, logTime + `"level":"INFO","msg":"listener KV bucket is missing"}`},
		{"bucket-missing", logTime + `"level":"WARN","msg":"the known-session bucket is not open; this listener answers no session's 30-day record and writes none until an attempt of its own opens the bucket","error":"bus: KV STREAM.INFO: bucket is missing"}`, logTime + `"level":"WARN","msg":"the known-session bucket is not open; bucket is missing was checked","error":"authorization violation"}`},
		{"interest-row-held", logTime + `"level":"ERROR","msg":"listener held a session consumer filter: the session's interest row is missing"}`, logTime + `"level":"ERROR","msg":"unrelated error","reason":"listener held a session consumer filter: the session's interest row is missing"}`},
		{"handover-pending", logTime + `"level":"ERROR","msg":"listener held a handover: the replaced session has no known-session record"}`, logTime + `"level":"INFO","msg":"listener held a handover: the replaced session has no known-session record"}`},
	} {
		metric := m.Named(t, listenerMetricType, "example-hub-listener-"+row.alarm)
		require.Equal(t, "envoy/listener/vm/us-central1-a/example-hub/"+row.alarm, metric.Inputs["name"].StringValue())
		filter := metric.Inputs["filter"].StringValue()
		scope, message, ok := strings.Cut(filter, " AND (")
		require.True(t, ok, filter)
		matches := func(source map[string]string, log string) bool {
			return vmLogSourceMatches(scope, source) && vmLogMessageMatches(t, message, log)
		}
		rolled := maps.Clone(fields)
		rolled["resource.labels.instance_id"] = "123456789001"
		require.True(t, matches(rolled, row.message), "the same listener after a stateful VM replacement")
		require.True(t, matches(fields, row.message), "matching %s log: %s", row.alarm, row.message)
		require.False(t, matches(fields, row.ignored), "unrelated %s log: %s", row.alarm, row.ignored)
		for field, other := range map[string]string{
			sourceLabel:            "example-hub-foreign",
			"resource.labels.zone": "us-central1-b",
			"logName":              "projects/another-project/logs/gcplogs-docker-driver",
		} {
			foreign := maps.Clone(fields)
			foreign[field] = other
			require.False(t, matches(foreign, row.message), "the same message from a foreign %s", field)
		}
		for field := range fields {
			missing := maps.Clone(fields)
			delete(missing, field)
			require.False(t, matches(missing, row.message), "the same message without %s", field)
		}
	}
}

func vmLogSourceMatches(scope string, fields map[string]string) bool {
	for _, constraint := range strings.Split(scope, " AND ") {
		if key, ok := strings.CutSuffix(constraint, ":*"); ok {
			if fields[key] == "" {
				return false
			}
		} else if key, value, ok := strings.Cut(constraint, "="); !ok || strconv.Quote(fields[key]) != value {
			return false
		}
	}
	return true
}

func vmLogMessageMatches(t *testing.T, predicate, message string) bool {
	t.Helper()
	for _, alternative := range strings.Split(strings.TrimSuffix(predicate, ")"), " OR ") {
		encoded, ok := strings.CutPrefix(alternative, "jsonPayload.message=~")
		require.True(t, ok, "the driver stores every line at jsonPayload.message: %s", alternative)
		pattern, err := strconv.Unquote(encoded)
		require.NoError(t, err)
		re, err := regexp.Compile(pattern)
		require.NoError(t, err)
		if re.MatchString(message) {
			return true
		}
	}
	return false
}
