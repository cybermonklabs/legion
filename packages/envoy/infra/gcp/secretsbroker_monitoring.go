package gcp

import (
	"fmt"
	"slices"
	"time"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/monitoring"
	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

const googleBrokerHealthProbe = `response=$(curl --fail --silent --show-error --connect-timeout 5 --max-time 10 -- "$1") || response=
if [ "$response" = '{"status":"ok"}' ]; then
    printf '%s\n' '{"message":"broker HTTPS probe","result":"ok"}'
else
    printf '%s\n' '{"message":"broker HTTPS probe","result":"failed"}'
fi
`

const googleBrokerMetricsInterval = 30 * time.Second

func googleBrokerAnswerAlarm(scope, selector string, window time.Duration, minimum int) string {
	metric := fmt.Sprintf(`broker_answers_total{%s,port!="edge",%s}`, scope, selector)
	step := googleBrokerMetricsInterval / time.Second
	current := fmt.Sprintf("last_over_time(%s[%ds])", metric, step)
	previous := fmt.Sprintf("last_over_time(%s[%ds] offset %ds)", metric, window/time.Second, step)
	previousScrape := fmt.Sprintf("present_over_time(broker_policy_age_seconds{%s}[%ds] offset %ds)", scope, window/time.Second, step)
	baseline := fmt.Sprintf("(%s <= %s) or %s * 0", previous, current, current)
	delta := fmt.Sprintf("(%s - (%s)) and on (instance) %s", current, baseline, previousScrape)
	return fmt.Sprintf("sum_over_time((sum(%s))[%dms:%ds]) >= %d", delta, (window-time.Millisecond)/time.Millisecond, step, minimum)
}

func googleBrokerUnservableAlarm(scope string) string {
	const stepSeconds = 1
	metric := fmt.Sprintf(`broker_unservable_secrets{%s}`, scope)
	timestamps := fmt.Sprintf("timestamp(%s) > time() - %d", metric, stepSeconds)
	sameScrape := fmt.Sprintf("(%[1]s) == on (instance) group_left max by (instance) (%[1]s)", timestamps)
	perReplica := fmt.Sprintf("count by (instance) ((%s >= 1) and (%s))", metric, sameScrape)
	windowMillis := (core.BrokerUnservableWindow - time.Millisecond) / time.Millisecond
	return fmt.Sprintf("(max(max_over_time((%s)[%dms:%ds])) or vector(0)) >= %d", perReplica, windowMillis, stepSeconds, core.BrokerUnservableMinimum)
}

func registerGoogleBrokerMonitoring(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, labels map[string]string, ns []pulumi.Resource, entrance pulumi.Resource) error {
	job := s.physical("podMonitoring")
	interval := fmt.Sprintf("%ds", googleBrokerMetricsInterval/time.Second)
	collector, err := apiextensions.NewCustomResource(ctx, s.logical("podMonitoring"), &apiextensions.CustomResourceArgs{
		ApiVersion: pulumi.String("monitoring.googleapis.com/v1"), Kind: pulumi.String("PodMonitoring"),
		Metadata: objectMeta(job, s.Namespace),
		OtherFields: kubernetes.UntypedArgs{"spec": pulumi.Map{
			"selector":  pulumi.Map{"matchLabels": pulumi.ToStringMap(labels)},
			"endpoints": pulumi.Array{pulumi.Map{"port": pulumi.String("metrics"), "path": pulumi.String("/metrics"), "interval": pulumi.String(interval)}},
		}},
	}, s.options(comp, "podMonitoring", pulumi.DependsOn(ns))...)
	if err != nil {
		return err
	}
	if err := registerGoogleBrokerDowntime(ctx, comp, s, entrance); err != nil {
		return err
	}
	if s.monitorBackups {
		if err := registerGoogleBrokerBackupAlert(ctx, comp, s); err != nil {
			return err
		}
		if err := registerGoogleBrokerBackupProbe(ctx, comp, s, ns); err != nil {
			return err
		}
	}
	scope := fmt.Sprintf(`project_id=%q,location=%q,cluster=%q,namespace=%q,job=%q`, s.Project, s.ClusterLocation, s.ClusterName, s.Namespace, job)
	age := `broker_policy_age_seconds{` + scope + `}`
	queries := []struct{ key, display, query, duration, severity string }{
		{"unservable", "secrets unservable", googleBrokerUnservableAlarm(scope), "0s", "ERROR"},
		{"refusals", "broker refusals rising", googleBrokerAnswerAlarm(scope, fmt.Sprintf(`outcome="refused",code!~%q`, core.BrokerRefusalExcludedCodes), core.BrokerRefusalWindow, core.BrokerRefusalMinimum), "0s", "WARNING"},
		{"pending", "pending requests rising", googleBrokerAnswerAlarm(scope, fmt.Sprintf(`outcome="refused",code=%q`, core.BrokerPendingRefusalCode), core.BrokerPendingRefusalWindow, core.BrokerPendingRefusalMinimum), "0s", "WARNING"},
		{"serverErrors", "failed broker answers", googleBrokerAnswerAlarm(scope, `outcome="failed"`, core.BrokerFailedAnswerWindow, core.BrokerFailedAnswerMinimum), "0s", "ERROR"},
		{"policyAge", "stale broker policy", fmt.Sprintf(`max(%[1]s) >= %[2]d or count(%[1]s != %[1]s) > 0`, age, core.BrokerPolicyAgeLimitSeconds), "60s", "ERROR"},
	}
	for _, query := range queries {
		condition := &monitoring.AlertPolicyConditionArgs{
			DisplayName: pulumi.String(query.display),
			ConditionPrometheusQueryLanguage: &monitoring.AlertPolicyConditionConditionPrometheusQueryLanguageArgs{
				Query: pulumi.String(query.query), Duration: pulumi.String(query.duration), EvaluationInterval: pulumi.String(interval),
				DisableMetricValidation: pulumi.Bool(true),
			},
		}
		if err := registerGoogleBrokerAlert(ctx, comp, s, query.key, query.display, query.severity, condition, collector); err != nil {
			return err
		}
	}
	return nil
}

func registerGoogleBrokerBackupAlert(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings) error {
	database := s.database
	const key = "backupFailures"
	name := s.physical(key)
	filter := fmt.Sprintf(`logName=%q AND resource.type="cloudsql_database" AND protoPayload.methodName="cloudsql.instances.automatedBackup" AND protoPayload.resourceName=%q`,
		"projects/"+database.Project+"/logs/cloudaudit.googleapis.com%2Fsystem_event", "projects/"+database.Project+"/instances/"+database.InstanceName)
	failures, err := logging.NewMetric(ctx, s.logical(key), &logging.MetricArgs{
		Project: pulumi.String(database.Project), Name: pulumi.String(name),
		Filter:      pulumi.String(filter + ` AND protoPayload.metadata.windowStatus=("STATUS_FAILED" OR "STATUS_SKIPPED")`),
		Description: pulumi.String("Cloud SQL automated backup windows that ended without a backup"),
	}, s.options(comp, key)...)
	if err != nil {
		return err
	}
	metricFilter := fmt.Sprintf(`metric.type=%q AND resource.type="cloudsql_database" AND resource.labels.project_id=%q`,
		"logging.googleapis.com/user/"+name, database.Project)
	condition := &monitoring.AlertPolicyConditionArgs{
		DisplayName: pulumi.String("Cloud SQL automated backup failed or was skipped"),
		ConditionThreshold: &monitoring.AlertPolicyConditionConditionThresholdArgs{
			Filter: pulumi.String(metricFilter), Comparison: pulumi.String("COMPARISON_GT"), Duration: pulumi.String("0s"), ThresholdValue: pulumi.Float64(0),
			Aggregations: monitoring.AlertPolicyConditionConditionThresholdAggregationArray{&monitoring.AlertPolicyConditionConditionThresholdAggregationArgs{
				AlignmentPeriod: pulumi.String("600s"), PerSeriesAligner: pulumi.String("ALIGN_SUM"), CrossSeriesReducer: pulumi.String("REDUCE_SUM"),
			}},
		},
	}
	if err := registerGoogleBrokerAlert(ctx, comp, s, "backup", "database backup failed or was skipped", "ERROR", condition, failures); err != nil {
		return err
	}

	const successKey = "backupSuccesses"
	_, err = logging.NewMetric(ctx, s.logical(successKey), &logging.MetricArgs{
		Project: pulumi.String(database.Project), Name: pulumi.String(s.physical(successKey)),
		Filter:      pulumi.String(filter + ` AND protoPayload.metadata.windowStatus="STATUS_SUCCEEDED"`),
		Description: pulumi.String("Cloud SQL automated backup windows reported as successful"),
	}, s.options(comp, successKey)...)
	return err
}

func registerGoogleBrokerDowntime(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, entrance pulumi.Resource) error {
	probeName := s.physical("probe")
	filter := fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.project_id=%q AND resource.labels.location=%q AND resource.labels.cluster_name=%q AND resource.labels.namespace_name=%q AND resource.labels.container_name="broker-probe" AND labels."k8s-pod/app"=%q AND jsonPayload.message="broker HTTPS probe"`,
		s.Project, s.ClusterLocation, s.ClusterName, s.Namespace, probeName)
	metricName := s.physical("httpsProbeFailures")
	failed, err := logging.NewMetric(ctx, s.logical("httpsProbeFailures"), &logging.MetricArgs{
		Project: pulumi.String(s.Project), Name: pulumi.String(metricName), Filter: pulumi.String(filter + ` AND jsonPayload.result="failed"`),
		Description: pulumi.String("Failed requests to the broker's HTTPS readiness endpoint"),
	}, s.options(comp, "httpsProbeFailures")...)
	if err != nil {
		return err
	}
	observed, err := logging.NewMetric(ctx, s.logical("httpsProbeRuns"), &logging.MetricArgs{
		Project: pulumi.String(s.Project), Name: pulumi.String(s.physical("httpsProbeRuns")), Filter: pulumi.String(filter),
		Description: pulumi.String("Completed HTTPS readiness probes of the broker"),
	}, s.options(comp, "httpsProbeRuns")...)
	if err != nil {
		return err
	}
	container := &corev1.ContainerArgs{
		Name: pulumi.String("broker-probe"), Image: pulumi.String(s.Image),
		Command:         pulumi.ToStringArray([]string{"/bin/sh", "-c", googleBrokerHealthProbe, "broker-probe", s.origin + googleBrokerReady}),
		SecurityContext: googleBrokerContainerSecurity(65532), Resources: googleBrokerResources("250m", "256Mi"),
	}
	var volumes corev1.VolumeArray
	if s.ProbeCAConfigMap != "" {
		volumes = append(volumes, &corev1.VolumeArgs{Name: pulumi.String("probe-ca"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(s.ProbeCAConfigMap)}})
		container.VolumeMounts = corev1.VolumeMountArray{&corev1.VolumeMountArgs{Name: pulumi.String("probe-ca"), MountPath: pulumi.String("/etc/broker-probe"), ReadOnly: pulumi.Bool(true)}}
		container.Env = corev1.EnvVarArray{&corev1.EnvVarArgs{Name: pulumi.String("CURL_CA_BUNDLE"), Value: pulumi.String("/etc/broker-probe/ca.crt")}}
	}
	if _, err := batchv1.NewCronJob(ctx, s.logical("probe"), &batchv1.CronJobArgs{
		Metadata: objectMeta(probeName, s.Namespace),
		Spec: &batchv1.CronJobSpecArgs{
			Schedule: pulumi.String("* * * * *"), ConcurrencyPolicy: pulumi.String("Forbid"),
			StartingDeadlineSeconds: pulumi.Int(30), SuccessfulJobsHistoryLimit: pulumi.Int(2), FailedJobsHistoryLimit: pulumi.Int(2),
			JobTemplate: &batchv1.JobTemplateSpecArgs{Spec: &batchv1.JobSpecArgs{
				BackoffLimit: pulumi.Int(0), ActiveDeadlineSeconds: pulumi.Int(45),
				Template: &corev1.PodTemplateSpecArgs{
					Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.StringMap{"app": pulumi.String(probeName)}},
					Spec: &corev1.PodSpecArgs{
						RestartPolicy: pulumi.String("Never"), AutomountServiceAccountToken: pulumi.Bool(false),
						SecurityContext: &corev1.PodSecurityContextArgs{SeccompProfile: &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")}},
						Containers:      corev1.ContainerArray{container}, Volumes: volumes,
					},
				},
			}},
		},
	}, s.options(comp, "probe", pulumi.DependsOn([]pulumi.Resource{entrance, failed, observed}))...); err != nil {
		return err
	}
	failureFilter := googleBrokerLogMetricFilter(s, metricName)
	failure := &monitoring.AlertPolicyConditionArgs{
		DisplayName: pulumi.String("Three failed HTTPS readiness probes in five minutes"),
		ConditionThreshold: &monitoring.AlertPolicyConditionConditionThresholdArgs{
			Filter: pulumi.String(failureFilter), Comparison: pulumi.String("COMPARISON_GT"), Duration: pulumi.String("0s"), ThresholdValue: pulumi.Float64(2),
			Aggregations: monitoring.AlertPolicyConditionConditionThresholdAggregationArray{&monitoring.AlertPolicyConditionConditionThresholdAggregationArgs{
				AlignmentPeriod: pulumi.String("300s"), PerSeriesAligner: pulumi.String("ALIGN_SUM"), CrossSeriesReducer: pulumi.String("REDUCE_SUM"),
			}},
		},
	}
	if err := registerGoogleBrokerAlert(ctx, comp, s, "downtime", "broker HTTPS readiness failed", "CRITICAL", failure, failed); err != nil {
		return err
	}
	missing := &monitoring.AlertPolicyConditionArgs{
		DisplayName: pulumi.String("The HTTPS probe stopped reporting"),
		ConditionAbsent: &monitoring.AlertPolicyConditionConditionAbsentArgs{
			Filter: pulumi.String(googleBrokerLogMetricFilter(s, s.physical("httpsProbeRuns"))), Duration: pulumi.String("600s"),
			Aggregations: monitoring.AlertPolicyConditionConditionAbsentAggregationArray{&monitoring.AlertPolicyConditionConditionAbsentAggregationArgs{
				AlignmentPeriod: pulumi.String("60s"), PerSeriesAligner: pulumi.String("ALIGN_SUM"), CrossSeriesReducer: pulumi.String("REDUCE_SUM"),
			}},
		},
	}
	return registerGoogleBrokerAlert(ctx, comp, s, "probeMissing", "broker HTTPS probe stopped reporting", "WARNING", missing, observed)
}

func googleBrokerLogMetricFilter(s googleBrokerSettings, metric string) string {
	return fmt.Sprintf(`metric.type=%q AND resource.type="k8s_container" AND resource.labels.project_id=%q AND resource.labels.cluster_name=%q AND resource.labels.namespace_name=%q`,
		"logging.googleapis.com/user/"+metric, s.Project, s.ClusterName, s.Namespace)
}

func registerGoogleBrokerAlert(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, id, display, severity string, condition *monitoring.AlertPolicyConditionArgs, waits ...pulumi.Resource) error {
	key := "alert-" + id
	_, err := monitoring.NewAlertPolicy(ctx, s.logical(key), &monitoring.AlertPolicyArgs{
		Project: pulumi.String(s.Project), DisplayName: pulumi.String(s.Hostname + ": " + display),
		Enabled: pulumi.Bool(true), Severity: pulumi.String(severity), Combiner: pulumi.String("OR"),
		Conditions: monitoring.AlertPolicyConditionArray{condition}, NotificationChannels: s.NotificationChannels,
	}, s.options(comp, key, pulumi.DependsOn(slices.Clone(waits)))...)
	return err
}
