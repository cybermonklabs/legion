package gcp

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/monitoring"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

// ListenerAlarmsArgs selects the GKE cluster whose listener logs Cloud Monitoring should watch.
type ListenerAlarmsArgs struct {
	Project              string                  `pulumi:"project"`
	ClusterName          string                  `pulumi:"clusterName"`
	ClusterLocation      string                  `pulumi:"clusterLocation"`
	NotificationChannels pulumi.StringArrayInput `pulumi:"notificationChannels,optional"`
}

func (a *ListenerAlarmsArgs) Annotate(annotator infer.Annotator) {
	annotator.SetToken("gcp", "ListenerAlarms")
	annotator.Describe(&a.Project, "The project ID on the GKE workload's log entries. The logging metrics and alert policies are created in this project.")
}

var listenerAlarmProjectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

func (a *ListenerAlarmsArgs) seededInput(path string) (string, bool) {
	if a != nil {
		for _, field := range []struct{ key, value string }{
			{"project", a.Project}, {"clusterName", a.ClusterName}, {"clusterLocation", a.ClusterLocation},
		} {
			if bus.HoldsSeed(field.value) {
				return path + "." + field.key, true
			}
		}
	}
	return "", false
}

func (a *ListenerAlarmsArgs) check(path string) error {
	if a == nil {
		return nil
	}
	for _, field := range []struct {
		key, value, expected string
		valid                func(string) bool
	}{
		{"project", a.Project, "the GKE workload's Google Cloud project ID", listenerAlarmProjectID.MatchString},
		{"clusterName", a.ClusterName, "the GKE cluster name", dnsLabel},
		{"clusterLocation", a.ClusterLocation, "the GKE cluster's region or zone", dnsLabel},
	} {
		if !field.valid(field.value) {
			return core.InputErrorf(path+"."+field.key, "%s.%s must name %s", path, field.key, field.expected)
		}
	}
	return nil
}

type listenerAlarmWorkload struct {
	namespace, deployment, container string
	labels                           map[string]string
}

type listenerAlarmTarget struct {
	project              pulumi.StringInput
	notificationChannels pulumi.StringArrayInput
	logScope             pulumi.StringInput
	metricSelector       pulumi.StringInput
	metricPrefix         string
	workloadName         string
	displayPrefix        string
	readLogs             string
	rawMessage           bool
}

const vmListenerLogLabel = "envoy-listener-hub"

func newVMListenerAlarms(ctx *pulumi.Context, parent pulumi.Resource, project pulumi.StringInput,
	hostname, zone string, a *HubListenerAlarmsArgs,
) ([]pulumi.Resource, error) {
	// gcplogs gets the zone and instance ID from GCE metadata and serializes
	// selected Docker labels into container.metadata. Use the exact hub label
	// so the scope follows the managed listener when its VM is replaced.
	return registerListenerAlarms(ctx, parent, listenerAlarmTarget{
		project:              project,
		notificationChannels: a.NotificationChannels,
		logScope: pulumi.Sprintf(
			`logName="projects/%s/logs/gcplogs-docker-driver" AND resource.type="gce_instance" AND resource.labels.zone=%q AND resource.labels.instance_id:* AND jsonPayload.container.metadata.%q=%q`,
			project, zone, vmListenerLogLabel, hostname),
		metricSelector: pulumi.Sprintf(`monitored_resource="gce_instance", project_id=%q, zone=%q`, project, zone),
		metricPrefix:   strings.Join([]string{"envoy", "listener", "vm", zone, hostname}, "/"),
		workloadName:   hostname + "-listener",
		displayPrefix:  zone + "/",
		readLogs:       "Read the listener's log in Logs Explorer under `gcplogs-docker-driver`, or on the hub VM with `journalctl -u envoy-listener.service`.",
		rawMessage:     true,
	})
}

func listenerAlarmNamespaceScope(a *ListenerAlarmsArgs, namespace string) string {
	return fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.project_id=%q AND resource.labels.location=%q AND resource.labels.cluster_name=%q AND resource.labels.namespace_name=%q`,
		a.Project, a.ClusterLocation, a.ClusterName, namespace)
}

func listenerAlarmResourceScope(a *ListenerAlarmsArgs, w listenerAlarmWorkload) string {
	return fmt.Sprintf(`%s AND resource.labels.container_name=%q`, listenerAlarmNamespaceScope(a, w.namespace), w.container)
}

func listenerAlarmLogScope(resourceScope string, w listenerAlarmWorkload) string {
	parts := []string{resourceScope,
		`labels."logging.gke.io/top_level_controller_type"="Deployment"`,
		fmt.Sprintf(`labels."logging.gke.io/top_level_controller_name"=%q`, w.deployment),
	}
	for _, key := range slices.Sorted(maps.Keys(w.labels)) {
		label := "k8s-pod/" + strings.ReplaceAll(key, ".", "_")
		parts = append(parts, fmt.Sprintf(`labels.%q=%q`, label, w.labels[key]))
	}
	return strings.Join(parts, " AND ")
}

// Character classes keep Go's %q from doubling regex backslashes in the Cloud Logging filter.
const listenerGoLogTimestamp = `^[[:space:]]*[0-9]{4}/[0-9]{2}/[0-9]{2}[[:space:]]+[0-9]{2}:[0-9]{2}:[0-9]{2}[[:space:]]+`

func listenerAlarmLogCondition(alarm core.ListenerLogAlarm, rawMessage bool) string {
	textField := "textPayload"
	if rawMessage {
		textField = "jsonPayload.message"
	}
	matches := make([]string, 0, len(alarm.JSON)+2)
	for _, record := range alarm.JSON {
		if rawMessage {
			matches = append(matches, vmListenerJSONMatch(record))
		} else {
			matches = append(matches, gkeListenerJSONMatch(record))
		}
		if alarm.LegacySlogText {
			text := listenerGoLogTimestamp + record.Level + `[[:space:]]+` + regexp.QuoteMeta(record.Message) + `([[:space:]]|$)`
			matches = append(matches, fmt.Sprintf(`%s=~%q`, textField, text))
		}
	}
	plain := slices.Clone(alarm.CIRefusals)
	if alarm.WebhookPublishResult != "" {
		for _, source := range core.ListenerWebhookSources() {
			plain = append(plain, source+" publish "+alarm.WebhookPublishResult)
		}
	}
	if len(plain) != 0 {
		for i, prefix := range plain {
			plain[i] = regexp.QuoteMeta(prefix)
		}
		matches = append(matches, fmt.Sprintf(`%s=~%q`, textField, listenerGoLogTimestamp+"("+strings.Join(plain, "|")+"):"))
	}
	return "(" + strings.Join(matches, " OR ") + ")"
}

func gkeListenerJSONMatch(record core.ListenerLogRecord) string {
	message := fmt.Sprintf(`jsonPayload.msg=%q`, record.Message)
	if record.MessagePrefix {
		message = fmt.Sprintf(`jsonPayload.msg=~%q`, "^"+regexp.QuoteMeta(record.Message))
	}
	match := fmt.Sprintf(`(jsonPayload.level=%q AND %s`, record.Level, message)
	if record.ErrorSubstring != "" {
		match += fmt.Sprintf(` AND jsonPayload.error:%q`, record.ErrorSubstring)
	}
	return match + ")"
}

func vmListenerJSONMatch(record core.ListenerLogRecord) string {
	// Docker wraps the original stderr line in a string. The listener's Go
	// JSON handler emits time, level and msg before user attributes.
	message := strconv.Quote(record.Message)
	if record.MessagePrefix {
		message = strings.TrimSuffix(message, `"`)
	}
	pattern := `^[{]("time":"[^"]+",)?"level":` + regexp.QuoteMeta(strconv.Quote(record.Level)) +
		`,"msg":` + regexp.QuoteMeta(message)
	if record.ErrorSubstring != "" {
		pattern += `.*,"error":"([^"\\]|\\.)*(?i:` + regexp.QuoteMeta(record.ErrorSubstring) + `)`
	}
	return fmt.Sprintf(`jsonPayload.message=~%q`, pattern)
}

func alarmMetricName(family, prefix, alarm string) string {
	name := prefix + "/" + alarm
	if len(name) <= 100 {
		return name
	}
	scope := sha256.Sum256([]byte(prefix))
	return fmt.Sprintf("%s/%x/%s", family, scope[:16], alarm)
}

type logCounter struct {
	project           pulumi.StringInput
	name, description string
	filter            pulumi.StringInput
}

func newLogCounter(ctx *pulumi.Context, parent pulumi.Resource, name string, c logCounter) (*logging.Metric, error) {
	return logging.NewMetric(ctx, name, &logging.MetricArgs{
		Project:     c.project,
		Name:        pulumi.String(c.name),
		Description: pulumi.String(c.description),
		Filter:      c.filter,
		MetricDescriptor: &logging.MetricMetricDescriptorArgs{
			MetricKind: pulumi.String("DELTA"),
			ValueType:  pulumi.String("INT64"),
			Unit:       pulumi.String("1"),
		},
	}, pulumi.Parent(parent))
}

type logCounterPolicy struct {
	project                      pulumi.StringInput
	channels                     pulumi.StringArrayInput
	displayName, condition, text string
	query                        pulumi.StringInput
	duration                     time.Duration
}

func newLogCounterPolicy(ctx *pulumi.Context, parent pulumi.Resource, name string, a logCounterPolicy) (*monitoring.AlertPolicy, error) {
	condition := &monitoring.AlertPolicyConditionConditionPrometheusQueryLanguageArgs{
		Query:                   a.query,
		Duration:                pulumi.String(fmt.Sprintf("%ds", int(a.duration/time.Second))),
		EvaluationInterval:      pulumi.String("30s"),
		DisableMetricValidation: pulumi.Bool(true),
	}
	return monitoring.NewAlertPolicy(ctx, name, &monitoring.AlertPolicyArgs{
		Project:              a.project,
		DisplayName:          pulumi.String(a.displayName),
		Combiner:             pulumi.String("OR"),
		Enabled:              pulumi.Bool(true),
		NotificationChannels: a.channels,
		AlertStrategy: &monitoring.AlertPolicyAlertStrategyArgs{
			NotificationPrompts: pulumi.ToStringArray([]string{"OPENED", "CLOSED"}),
		},
		Documentation: &monitoring.AlertPolicyDocumentationArgs{
			Content:  pulumi.String(a.text),
			MimeType: pulumi.String("text/markdown"),
		},
		Conditions: monitoring.AlertPolicyConditionArray{
			&monitoring.AlertPolicyConditionArgs{DisplayName: pulumi.String(a.condition), ConditionPrometheusQueryLanguage: condition},
		},
	}, pulumi.Parent(parent))
}

func newListenerAlarms(ctx *pulumi.Context, parent pulumi.Resource, a *ListenerAlarmsArgs, w listenerAlarmWorkload) ([]pulumi.Resource, error) {
	if a == nil {
		return nil, nil
	}
	return registerListenerAlarms(ctx, parent, listenerAlarmTarget{
		project:              pulumi.String(a.Project),
		notificationChannels: a.NotificationChannels,
		logScope:             pulumi.String(listenerAlarmLogScope(listenerAlarmResourceScope(a, w), w)),
		metricSelector: pulumi.String(fmt.Sprintf(
			`monitored_resource="k8s_container", project_id=%q, location=%q, cluster_name=%q, namespace_name=%q, container_name=%q`,
			a.Project, a.ClusterLocation, a.ClusterName, w.namespace, w.container)),
		metricPrefix:  strings.Join([]string{"envoy", "listener", a.ClusterLocation, a.ClusterName, w.namespace, w.deployment}, "/"),
		workloadName:  w.deployment,
		displayPrefix: w.namespace + "/",
		readLogs: fmt.Sprintf("Read the listener's log with `kubectl -n %s logs deploy/%s -c %s`. After a restart use `--previous`.",
			w.namespace, w.deployment, w.container),
	})
}

func registerListenerAlarms(ctx *pulumi.Context, parent pulumi.Resource, target listenerAlarmTarget) ([]pulumi.Resource, error) {
	window := fmt.Sprintf("%ds", int(core.ListenerLogAlarmWindow/time.Second))
	alarms := core.ListenerLogAlarms()
	waits := make([]pulumi.Resource, 0, len(alarms))
	for _, alarm := range alarms {
		name := target.workloadName + "-" + alarm.Name
		metric, err := newLogCounter(ctx, parent, name, logCounter{
			project: target.project, name: alarmMetricName("envoy/listener", target.metricPrefix, alarm.Name), description: alarm.Summary,
			filter: pulumi.Sprintf("%s AND %s", target.logScope, listenerAlarmLogCondition(alarm, target.rawMessage)),
		})
		if err != nil {
			return nil, err
		}
		policy, err := newLogCounterPolicy(ctx, parent, name, logCounterPolicy{
			project: target.project, channels: target.notificationChannels, displayName: target.displayPrefix + name,
			condition: alarm.Name, text: alarm.Summary + "\n\n" + target.readLogs,
			query: pulumi.Sprintf(
				`sum(sum_over_time({__name__="logging.googleapis.com/user/%s", %s}[%s])) >= %d`,
				metric.Name, target.metricSelector, window, core.ListenerLogAlarmOccurrences),
		})
		if err != nil {
			return nil, err
		}
		waits = append(waits, policy)
	}
	return waits, nil
}
