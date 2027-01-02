package gcp_test

import (
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sendKeptMetric   = "envoy-nats-session-send-kept"
	sendStoredMetric = "envoy-nats-session-send-stored"
	sendAlarmPolicy  = "envoy-nats-session-sends-not-stored"
)

func sessionSendAlarmsInput() property.Map {
	return property.NewMap(map[string]property.Value{
		"project":              property.New("example-observability"),
		"clusterName":          property.New("example-gke"),
		"clusterLocation":      property.New("us-central1"),
		"namespace":            property.New("agents"),
		"containers":           stringArray("worker", "reviewer"),
		"notificationChannels": stringArray(listenerChannel).WithDependencies([]resource.URN{upstream}),
	})
}

func constructSessionSendAlarms(t *testing.T, alarms property.Map) (*pulumitest.Mocks, error) {
	t.Helper()
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	delete(inputs, "tailnet")
	inputs["sessionSendAlarms"] = property.New(alarms)
	m := newMocks()
	_, err := pulumitest.Construct(t, m, clusteredHubType, "example-clustered-hub", inputs, false,
		map[tokens.Package]p.ProviderReference{"gcp": dispatchConstructGCP})
	return m, err
}

func sessionSendRow(fields map[string]string) map[string]string {
	row := map[string]string{
		"resource.type":                  "k8s_container",
		"resource.labels.project_id":     "example-observability",
		"resource.labels.location":       "us-central1",
		"resource.labels.cluster_name":   "example-gke",
		"resource.labels.namespace_name": "agents",
		"resource.labels.container_name": "worker",
	}
	maps.Copy(row, fields)
	return row
}

type sessionSendLine struct {
	State string `json:"state"`
	ID    string `json:"id"`
	Line  string `json:"line"`
}

func sessionSendLines(t *testing.T) []sessionSendLine {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", "session-send.json"))
	require.NoError(t, err)
	var shared struct {
		Lines []sessionSendLine `json:"lines"`
	}
	require.NoError(t, json.Unmarshal(raw, &shared))
	require.Len(t, shared.Lines, 2)
	return shared.Lines
}

func sessionSendWritten(t *testing.T, line string) map[string]map[string]string {
	t.Helper()
	var text, standard, structured strings.Builder
	slog.New(slog.NewTextHandler(&text, nil)).Warn(line, "session", "example")
	log.New(&standard, "", log.LstdFlags).Print("WARN " + line)
	slog.New(slog.NewJSONHandler(&structured, nil)).Warn(line)
	var record map[string]any
	require.NoError(t, json.Unmarshal([]byte(structured.String()), &record))
	return map[string]map[string]string{
		"the line alone as text":             {"textPayload": line},
		"the line of a prefixed stderr":      {"textPayload": "envoy-channel: " + line + "\n"},
		"the line of Go's text handler":      {"textPayload": text.String()},
		"the line of Go's standard logger":   {"textPayload": standard.String()},
		"the msg of Go's JSON handler":       {"jsonPayload.level": fmt.Sprint(record["level"]), "jsonPayload.msg": fmt.Sprint(record["msg"])},
		"the message of a TypeScript logger": {"jsonPayload.level": "warn", "jsonPayload.message": line},
	}
}

// TestSessionSendAlarmsCountEachLineInItsOwnMetric shows that each of the two lines, in each form in which a
// program writes it, is counted by its own metric and not by the other, and that the lines are the contract's.
func TestSessionSendAlarmsCountEachLineInItsOwnMetric(t *testing.T) {
	t.Parallel()
	m, err := constructSessionSendAlarms(t, sessionSendAlarmsInput())
	require.NoError(t, err)
	words := map[string]string{"kept": native.SessionSendKeptLine, "stored": native.SessionSendStoredLine}
	filters := map[string]intakePredicate{}
	for state, name := range map[string]string{"kept": sendKeptMetric, "stored": sendStoredMetric} {
		filter := m.Named(t, listenerMetricType, name).Inputs["filter"].StringValue()
		t.Logf("%s: %s", state, filter)
		filters[state] = intakeLogPredicate(t, filter)
	}
	other := map[string]string{"kept": "stored", "stored": "kept"}
	for _, shared := range sessionSendLines(t) {
		line := words[shared.State] + " " + shared.ID
		require.Equal(t, shared.Line, line)
		for form, fields := range sessionSendWritten(t, line) {
			t.Run(shared.State+"/"+form, func(t *testing.T) {
				row := sessionSendRow(fields)
				require.True(t, filters[shared.State](row), "its own metric counts %v", fields)
				require.False(t, filters[other[shared.State]](row), "the other metric counts %v", fields)
			})
		}
		for name, text := range map[string]string{
			"words without an id":  words[shared.State] + " <id>",
			"an id that goes on":   line + "0",
			"a word that goes on":  "x" + line,
			"another end of it":    strings.Replace(line, words[shared.State], "Envoy send not stored:", 1),
			"an id of other signs": words[shared.State] + " " + strings.ToUpper(shared.ID),
		} {
			for _, field := range []string{"textPayload", "jsonPayload.msg", "jsonPayload.message"} {
				for state, counts := range filters {
					require.False(t, counts(sessionSendRow(map[string]string{field: text})), "%s: the %s metric counts %s=%q", name, state, field, text)
				}
			}
		}
		require.False(t, filters[shared.State](sessionSendRow(map[string]string{"jsonPayload.error": line})), "the line in another field counts")
	}
}

// TestSessionSendAlarmsCountOnlyTheNamedContainers shows that a line counts in each container that the stack
// names, and not in another container, namespace, cluster, location or project.
func TestSessionSendAlarmsCountOnlyTheNamedContainers(t *testing.T) {
	t.Parallel()
	m, err := constructSessionSendAlarms(t, sessionSendAlarmsInput())
	require.NoError(t, err)
	for name, words := range map[string]string{sendKeptMetric: native.SessionSendKeptLine, sendStoredMetric: native.SessionSendStoredLine} {
		counts := intakeLogPredicate(t, m.Named(t, listenerMetricType, name).Inputs["filter"].StringValue())
		row := sessionSendRow(map[string]string{"textPayload": words + " " + strings.Repeat("0a", 16)})
		for _, container := range []string{"worker", "reviewer"} {
			require.True(t, counts(intakeRowWith(row, "resource.labels.container_name", container)), "%s in %s", name, container)
		}
		for field, foreign := range map[string]string{
			"resource.type":                  "k8s_pod",
			"resource.labels.project_id":     "other-project",
			"resource.labels.location":       "europe-west1",
			"resource.labels.cluster_name":   "other-gke",
			"resource.labels.namespace_name": "envoy",
			"resource.labels.container_name": "worker-sidecar",
		} {
			t.Run(name+"/"+field, func(t *testing.T) {
				require.False(t, counts(intakeRowWith(row, field, foreign)), "counts a line of %s", foreign)
			})
		}
	}
}

// TestSessionSendAlarmsFireOnMessagesKeptAndNotStored shows what the alert compares: the two metrics over one
// window, with no stored line read as none, for longer than a program that closes goes on trying.
func TestSessionSendAlarmsFireOnMessagesKeptAndNotStored(t *testing.T) {
	t.Parallel()
	m, err := constructSessionSendAlarms(t, sessionSendAlarmsInput())
	require.NoError(t, err)
	policy := m.Named(t, listenerPolicyType, sendAlarmPolicy)
	query := map[string]string{}
	for state, name := range map[string]string{"kept": sendKeptMetric, "stored": sendStoredMetric} {
		metric := m.Named(t, listenerMetricType, name)
		metricName := metric.Inputs["name"].StringValue()
		require.Equal(t, "envoy/session-sends/us-central1/example-gke/agents/envoy/envoy-nats/"+state, metricName)
		descriptor := metric.Inputs["metricDescriptor"].ObjectValue()
		require.Equal(t, "DELTA", descriptor["metricKind"].StringValue())
		require.Equal(t, "INT64", descriptor["valueType"].StringValue())
		for _, reg := range []pulumitest.Registration{metric, policy} {
			require.Equal(t, "example-observability", reg.Inputs["project"].StringValue())
			require.True(t, strings.HasPrefix(reg.RPC.GetProvider(), string(dispatchConstructGCP.Urn)+"::"), reg.RPC.GetProvider())
			require.Contains(t, reg.RPC.GetParent(), "::example-clustered-hub")
		}
		parent := resource.URN(policy.RPC.GetParent())
		require.Contains(t, policy.RPC.GetPropertyDependencies()["conditions"].GetUrns(),
			string(resource.NewURN(parent.Stack(), parent.Project(), tokens.Type(clusteredHubType), tokens.Type(listenerMetricType), name)))
		query[state] = `sum(sum_over_time({__name__="logging.googleapis.com/user/` + metricName +
			`", monitored_resource="k8s_container", project_id="example-observability", location="us-central1", cluster_name="example-gke", namespace_name="agents"}[3600s]))`
	}
	conditions := policy.Inputs["conditions"].ArrayValue()
	require.Len(t, conditions, 1)
	condition := conditions[0].ObjectValue()["conditionPrometheusQueryLanguage"].ObjectValue()
	require.Equal(t, query["kept"]+" - ("+query["stored"]+" or vector(0)) > 0", condition["query"].StringValue())
	t.Logf("query: %s", condition["query"].StringValue())
	require.Equal(t, "900s", condition["duration"].StringValue())
	require.Equal(t, "30s", condition["evaluationInterval"].StringValue())
	require.True(t, condition["disableMetricValidation"].BoolValue(), "Monitoring must accept the policy while no line was counted yet")
	require.Less(t, native.SessionSendCloseWaitMs+native.SessionSendAnswerWaitMs, 900_000, "the alert waits longer than a program that closes")

	require.Equal(t, listenerChannel, policy.Inputs["notificationChannels"].ArrayValue()[0].StringValue())
	require.Contains(t, policy.RPC.GetPropertyDependencies()["notificationChannels"].GetUrns(), string(upstream))
	content := policy.Inputs["documentation"].ObjectValue()["content"].StringValue()
	t.Logf("text: %s", content)
	search := regexp.MustCompile("(?s)```\n(.*?)\n```").FindStringSubmatch(content)
	require.NotNil(t, search, "the text gives the filter to read next")
	for _, words := range []string{native.SessionSendKeptLine, native.SessionSendStoredLine} {
		require.Contains(t, search[1], words)
	}
	require.Contains(t, search[1], `resource.labels.namespace_name="agents"`)
}

// TestSessionSendAlarmsStayOffWhenOmitted shows that a hub without the input makes no metric and no alert, and
// that a hub with it makes the same other resources with the same inputs as a hub without it.
func TestSessionSendAlarmsStayOffWhenOmitted(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	delete(inputs, "tailnet")
	off, _, err := constructClustered(t, inputs, false)
	require.NoError(t, err)
	require.NotContains(t, off.Types(), listenerMetricType)
	require.NotContains(t, off.Types(), listenerPolicyType)
	on, err := constructSessionSendAlarms(t, sessionSendAlarmsInput())
	require.NoError(t, err)
	others := func(m *pulumitest.Mocks) map[string]resource.PropertyMap {
		made := map[string]resource.PropertyMap{}
		for _, reg := range m.Registrations() {
			if reg.Type != listenerMetricType && reg.Type != listenerPolicyType && reg.Type != clusteredHubType {
				made[reg.Type+" "+reg.Name] = reg.Inputs
			}
		}
		return made
	}
	require.NotEmpty(t, others(off))
	require.Equal(t, others(off), others(on))
}

// TestSessionSendAlarmsNeedAnExplicitGoogleProvider shows that the hub registers nothing where the alarms have
// no Google provider to be made with.
func TestSessionSendAlarmsNeedAnExplicitGoogleProvider(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	delete(inputs, "tailnet")
	inputs["sessionSendAlarms"] = property.New(sessionSendAlarmsInput())
	m, _, err := constructClustered(t, inputs, false)
	require.ErrorContains(t, err, `needs a "gcp" provider`)
	require.Empty(t, m.Registrations())
}

// TestSessionSendAlarmsRefuseAnIncompleteInput shows that each missing or malformed field is refused by its
// name before the hub registers anything.
func TestSessionSendAlarmsRefuseAnIncompleteInput(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, field string
		value       property.Value
	}{
		{"no project", "project", property.New("")},
		{"no cluster name", "clusterName", property.New("")},
		{"no cluster location", "clusterLocation", property.New("")},
		{"no namespace", "namespace", property.New("")},
		{"a namespace that is no label", "namespace", property.New("Agents")},
		{"no containers", "containers", stringArray()},
		{"a blank container", "containers", stringArray("worker", "")},
		{"a container twice", "containers", stringArray("worker", "worker")},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := constructSessionSendAlarms(t, sessionSendAlarmsInput().Set(row.field, row.value))
			require.ErrorContains(t, err, "sessionSendAlarms."+row.field)
			require.Empty(t, m.Registrations())
		})
	}
}
