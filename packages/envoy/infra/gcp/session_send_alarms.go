package gcp

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sessionSendAlarmWait   = native.SessionSendCloseWaitMs*time.Millisecond + 4*time.Minute
	sessionSendAlarmWindow = 4 * sessionSendAlarmWait
)

// SessionSendAlarmsArgs names the GKE containers whose agents store their own messages, for the count of the
// messages that they kept and did not store.
type SessionSendAlarmsArgs struct {
	Project              string                  `pulumi:"project"`
	ClusterName          string                  `pulumi:"clusterName"`
	ClusterLocation      string                  `pulumi:"clusterLocation"`
	Namespace            string                  `pulumi:"namespace"`
	Containers           []string                `pulumi:"containers"`
	NotificationChannels pulumi.StringArrayInput `pulumi:"notificationChannels,optional"`
}

// Annotate names the input's type in the Pulumi schema and describes its fields.
func (a *SessionSendAlarmsArgs) Annotate(annotator infer.Annotator) {
	annotator.SetToken("gcp", "SessionSendAlarms")
	annotator.Describe(&a.Project, "The project ID on the log entries of the agents' containers. The log metrics and the alert policy are created in this project.")
	annotator.Describe(&a.ClusterName, "The name of the GKE cluster that the agents run in.")
	annotator.Describe(&a.ClusterLocation, "The region or zone of that cluster.")
	annotator.Describe(&a.Namespace, "The Kubernetes namespace that the agents run in.")
	annotator.Describe(&a.Containers, "The names of the containers that the agents run in. At least one.")
	annotator.Describe(&a.NotificationChannels, "Cloud Monitoring notification channel names for the alert.")
}

func (a *SessionSendAlarmsArgs) cluster() *ListenerAlarmsArgs {
	return &ListenerAlarmsArgs{Project: a.Project, ClusterName: a.ClusterName, ClusterLocation: a.ClusterLocation}
}

func (a *SessionSendAlarmsArgs) check(path string) error {
	if a == nil {
		return nil
	}
	if err := a.cluster().check(path); err != nil {
		return err
	}
	if !dnsLabel(a.Namespace) {
		return core.InputErrorf(path+".namespace", "%s.namespace must name the Kubernetes namespace that the agents run in", path)
	}
	if len(a.Containers) == 0 {
		return core.InputErrorf(path+".containers", "%s.containers: at least one container is required, or no line is counted", path)
	}
	for i, container := range a.Containers {
		if !dnsLabel(container) {
			return core.InputErrorf(path+".containers", "%s.containers[%d] %q must be a DNS label, a container's name", path, i, container)
		}
		if slices.Contains(a.Containers[:i], container) {
			return core.InputErrorf(path+".containers", "%s.containers[%d] repeats %q", path, i, container)
		}
	}
	return nil
}

func (a *SessionSendAlarmsArgs) logScope() string {
	containers := make([]string, len(a.Containers))
	for i, container := range a.Containers {
		containers[i] = fmt.Sprintf(`resource.labels.container_name=%q`, container)
	}
	return listenerAlarmNamespaceScope(a.cluster(), a.Namespace) + " AND (" + strings.Join(containers, " OR ") + ")"
}

func (a *SessionSendAlarmsArgs) lineFilter(words string) string {
	line := `(^|[^[:alnum:]])` + regexp.QuoteMeta(words) + ` [0-9a-f]{32}([^[:alnum:]]|$)`
	return fmt.Sprintf(`%s AND (textPayload=~%q OR jsonPayload.msg=~%q OR jsonPayload.message=~%q)`, a.logScope(), line, line, line)
}

func (a *SessionSendAlarmsArgs) text() string {
	return fmt.Sprintf("Agents kept messages that are not stored. An agent's program stores the agent's messages itself. "+
		"It writes `%s <id>` when a message gets no answer at the first try, and `%s <id>` when that message is stored. "+
		"For %d minutes there were more kept than stored messages in the last %d minutes: some still wait, were refused at a later try, or are lost.\n\n"+
		"1. Find both lines in Logs Explorer with this filter. An id that has only the first line is a message that is not known to be stored.\n\n"+
		"```\n%s AND (%q OR %q)\n```\n\n"+
		"2. Search the log of that entry's pod for the id. A later line can say how the message ended.\n"+
		"3. If the pod runs, its program still tries: check that the hub's servers and the role service answer. "+
		"If the pod has ended, nobody tries any more and the message can be lost: tell whoever runs that agent.\n\n"+
		"The incident closes at the latest %d minutes after the last such message was kept, also where it is still not stored.",
		native.SessionSendKeptLine, native.SessionSendStoredLine,
		int(sessionSendAlarmWait/time.Minute), int(sessionSendAlarmWindow/time.Minute),
		a.logScope(), native.SessionSendKeptLine, native.SessionSendStoredLine,
		int(sessionSendAlarmWindow/time.Minute))
}

func newSessionSendAlarms(ctx *pulumi.Context, parent pulumi.Resource, hubNamespace, hubName string, a *SessionSendAlarmsArgs) error {
	if a == nil {
		return nil
	}
	const family = "envoy/session-sends"
	project := pulumi.String(a.Project)
	prefix := strings.Join([]string{family, a.ClusterLocation, a.ClusterName, a.Namespace, hubNamespace, hubName}, "/")
	count := func(state, words, description string) (pulumi.StringOutput, error) {
		metric, err := newLogCounter(ctx, parent, hubName+"-session-send-"+state, logCounter{
			project: project, name: alarmMetricName(family, prefix, state), description: description,
			filter: pulumi.String(a.lineFilter(words)),
		})
		if err != nil {
			return pulumi.StringOutput{}, err
		}
		return pulumi.Sprintf(
			`sum(sum_over_time({__name__="logging.googleapis.com/user/%s", monitored_resource="k8s_container", project_id=%q, location=%q, cluster_name=%q, namespace_name=%q}[%ds]))`,
			metric.Name, a.Project, a.ClusterLocation, a.ClusterName, a.Namespace, int(sessionSendAlarmWindow/time.Second)), nil
	}
	kept, err := count("kept", native.SessionSendKeptLine, "Messages that an agent's program kept because the first try had no answer.")
	if err != nil {
		return err
	}
	stored, err := count("stored", native.SessionSendStoredLine, "Messages that an agent's program stored after it had kept them.")
	if err != nil {
		return err
	}
	_, err = newLogCounterPolicy(ctx, parent, hubName+"-session-sends-not-stored", logCounterPolicy{
		project: project, channels: a.NotificationChannels, displayName: hubNamespace + "/" + hubName + "-session-sends-not-stored",
		condition: "session-sends-not-stored", text: a.text(),
		query: pulumi.Sprintf("%s - (%s or vector(0)) > 0", kept, stored), duration: sessionSendAlarmWait,
	})
	return err
}
