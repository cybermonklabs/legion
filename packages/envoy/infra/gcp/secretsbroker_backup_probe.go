package gcp

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/monitoring"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/projects"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	networkingv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/networking/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

func registerGoogleBrokerBackupProbe(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, ns []pulumi.Resource) error {
	const (
		probeKey      = "backupProbe"
		accountKey    = "backupProbeServiceAccount"
		resultsKey    = "backupProbeResults"
		containerName = "backup-probe"
	)
	probeName := cmp.Or(s.Names[probeKey], s.logical("sqlProbe"))
	accountName := s.physical(accountKey)
	account, err := corev1.NewServiceAccount(ctx, s.logical(accountKey), &corev1.ServiceAccountArgs{
		Metadata: objectMeta(accountName, s.Namespace), AutomountServiceAccountToken: pulumi.Bool(false),
	}, s.options(comp, accountKey, pulumi.DependsOn(ns))...)
	if err != nil {
		return err
	}
	labels := pulumi.StringMap{"app": pulumi.String(probeName)}
	egress, err := registerGoogleBrokerBackupProbeEgress(ctx, comp, s, ns, labels)
	if err != nil {
		return err
	}

	metricName := s.physical(resultsKey)
	outcomes := core.BrokerBackupProbeResults()
	terms := make([]string, 0, len(outcomes))
	for _, outcome := range outcomes {
		terms = append(terms, fmt.Sprintf("%q", outcome))
	}
	filter := fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.project_id=%q AND resource.labels.location=%q AND resource.labels.cluster_name=%q AND resource.labels.namespace_name=%q AND resource.labels.container_name=%q AND labels."k8s-pod/app"=%q AND jsonPayload.message=%q AND jsonPayload.result=(%s)`,
		s.Project, s.ClusterLocation, s.ClusterName, s.Namespace, containerName, probeName, core.BrokerBackupProbeMessage, strings.Join(terms, " OR "))
	results, err := logging.NewMetric(ctx, s.logical(resultsKey), &logging.MetricArgs{
		Project: pulumi.String(s.Project), Name: pulumi.String(metricName), Filter: pulumi.String(filter),
		Description:     pulumi.String("Outcomes of the Cloud SQL automated backup inventory probe"),
		LabelExtractors: pulumi.StringMap{"result": pulumi.String("EXTRACT(jsonPayload.result)")},
		MetricDescriptor: &logging.MetricMetricDescriptorArgs{
			MetricKind: pulumi.String("DELTA"), ValueType: pulumi.String("INT64"),
			Labels: logging.MetricMetricDescriptorLabelArray{&logging.MetricMetricDescriptorLabelArgs{
				Key: pulumi.String("result"), ValueType: pulumi.String("STRING"),
			}},
		},
	}, s.options(comp, resultsKey)...)
	if err != nil {
		return err
	}
	waits := []pulumi.Resource{account, egress, results}
	if !s.ExistingWorkloadGrants {
		grant, err := registerGoogleBrokerBackupProbeGrant(ctx, comp, s, s.principalFor(account, accountKey))
		if err != nil {
			return err
		}
		waits = append(waits, grant)
	}
	_, err = batchv1.NewCronJob(ctx, s.logical(probeKey), &batchv1.CronJobArgs{
		Metadata: objectMeta(probeName, s.Namespace),
		Spec: &batchv1.CronJobSpecArgs{
			Schedule: pulumi.String("*/5 * * * *"), ConcurrencyPolicy: pulumi.String("Forbid"),
			StartingDeadlineSeconds: pulumi.Int(60), SuccessfulJobsHistoryLimit: pulumi.Int(2), FailedJobsHistoryLimit: pulumi.Int(2),
			JobTemplate: &batchv1.JobTemplateSpecArgs{Spec: &batchv1.JobSpecArgs{
				BackoffLimit: pulumi.Int(0), ActiveDeadlineSeconds: pulumi.Int(60),
				Template: &corev1.PodTemplateSpecArgs{
					Metadata: &metav1.ObjectMetaArgs{Labels: labels},
					Spec: &corev1.PodSpecArgs{
						ServiceAccountName: pulumi.String(accountName), RestartPolicy: pulumi.String("Never"), AutomountServiceAccountToken: pulumi.Bool(false),
						SecurityContext: &corev1.PodSecurityContextArgs{SeccompProfile: &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")}},
						Containers: corev1.ContainerArray{&corev1.ContainerArgs{
							Name: pulumi.String(containerName), Image: pulumi.String(s.Image),
							Command: pulumi.ToStringArray(append([]string{"/usr/local/bin/envoy-infra"},
								core.CloudSQLBackupProbeArgs(s.database.Project, s.database.InstanceName, s.database.BackupStartTime)...)),
							SecurityContext: googleBrokerContainerSecurity(65532), Resources: googleBrokerResources("250m", "256Mi"),
						}},
					},
				},
			}},
		},
	}, s.options(comp, probeKey, pulumi.DependsOn(waits))...)
	if err != nil {
		return err
	}
	return registerGoogleBrokerBackupProbeAlerts(ctx, comp, s, results, metricName)
}

func registerGoogleBrokerBackupProbeGrant(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, principal pulumi.StringInput) (*projects.IAMMember, error) {
	const roleKey, grantKey = "backupProbeRole", "backupProbeGrant"
	project := s.database.Project
	roleID := strings.ReplaceAll(s.logical(roleKey), "-", "_")
	role, err := projects.NewIAMCustomRole(ctx, s.logical(roleKey), &projects.IAMCustomRoleArgs{
		Project: pulumi.String(project), RoleId: pulumi.String(roleID), Title: pulumi.String("Broker Cloud SQL backup inventory"),
		Permissions: pulumi.ToStringArray([]string{"cloudsql.backupRuns.list"}),
	}, s.options(comp, roleKey)...)
	if err != nil {
		return nil, err
	}
	instance := "projects/" + project + "/instances/" + s.database.InstanceName
	return projects.NewIAMMember(ctx, s.logical(grantKey), &projects.IAMMemberArgs{
		Project: pulumi.String(project), Role: pulumi.String("projects/" + project + "/roles/" + roleID), Member: principal,
		Condition: &projects.IAMMemberConditionArgs{
			Title:      pulumi.String("broker-backup-probe-instance"),
			Expression: pulumi.String(fmt.Sprintf(`resource.service == "sqladmin.googleapis.com" && resource.type == "sqladmin.googleapis.com/Instance" && resource.name == %q`, instance)),
		},
	}, s.options(comp, grantKey, pulumi.DependsOn([]pulumi.Resource{role}))...)
}

func registerGoogleBrokerBackupProbeEgress(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, ns []pulumi.Resource, labels pulumi.StringMap) (*networkingv1.NetworkPolicy, error) {
	const key = "backupProbeEgressPolicy"
	dns := append(namespacePeers([]string{"kube-system"}), ipBlockPeers(s.DNSCIDRs)...)
	blocked := slices.Concat([]string{"10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"}, s.BlockedCIDRs)
	if s.Airlock != nil {
		blocked = append(blocked, s.Airlock.ClusterRanges...)
	}
	https := networkingv1.NetworkPolicyPeerArray{&networkingv1.NetworkPolicyPeerArgs{
		IpBlock: &networkingv1.IPBlockArgs{Cidr: pulumi.String("0.0.0.0/0"), Except: pulumi.ToStringArray(blocked)},
	}}
	return networkingv1.NewNetworkPolicy(ctx, s.logical(key), &networkingv1.NetworkPolicyArgs{
		Metadata: objectMeta(s.physical(key), s.Namespace),
		Spec: &networkingv1.NetworkPolicySpecArgs{
			PodSelector: &metav1.LabelSelectorArgs{MatchLabels: labels}, PolicyTypes: pulumi.ToStringArray([]string{"Egress"}),
			Egress: networkingv1.NetworkPolicyEgressRuleArray{
				googleBrokerEgress(dns, "UDP", 53), googleBrokerEgress(dns, "TCP", 53),
				googleBrokerEgress(ipBlockPeers([]string{"169.254.169.254/32"}), "TCP", 80),
				googleBrokerEgress(ipBlockPeers([]string{"169.254.169.252/32"}), "TCP", 988),
				googleBrokerEgress(https, "TCP", 443),
			},
		},
	}, s.options(comp, key, pulumi.DependsOn(ns))...)
}

func registerGoogleBrokerBackupProbeAlerts(ctx *pulumi.Context, comp *SecretsBroker, s googleBrokerSettings, metric *logging.Metric, metricName string) error {
	scope := fmt.Sprintf(`__name__=%q,monitored_resource="k8s_container",project_id=%q,location=%q,cluster_name=%q,namespace_name=%q`,
		"logging.googleapis.com/user/"+metricName, s.Project, s.ClusterLocation, s.ClusterName, s.Namespace)
	matcherExcept := func(excluded core.BrokerBackupProbeResult) string {
		var terms []string
		for _, outcome := range core.BrokerBackupProbeResults() {
			if outcome != excluded {
				terms = append(terms, regexp.QuoteMeta(string(outcome)))
			}
		}
		return fmt.Sprintf("=~%q", strings.Join(terms, "|"))
	}
	latest := func(outcomes string) string {
		return fmt.Sprintf(`max_over_time((max(timestamp({%s,result%s} > 0)))[15m:1m])`, scope, outcomes)
	}
	missing := fmt.Sprintf(`%s > clamp_min(%s or vector(0), time() - 900)`,
		latest(fmt.Sprintf("=%q", core.BrokerBackupProbeMissing)), latest(matcherExcept(core.BrokerBackupProbeMissing)))
	unavailable := fmt.Sprintf(`(sum(sum_over_time({%s,result%s}[15m])) or vector(0)) < 1`, scope, matcherExcept(core.BrokerBackupProbeUnknown))
	for _, alert := range []struct {
		id, display, condition, severity, query, duration string
	}{
		{"backup-missing", "scheduled database backup missing", "No successful Cloud SQL backup after the scheduled window", "ERROR", missing, "0s"},
		{"backup-probe-unavailable", "database backup probe unavailable", "The Cloud SQL backup probe has no recent complete inventory", "WARNING", unavailable, "600s"},
	} {
		condition := &monitoring.AlertPolicyConditionArgs{
			DisplayName: pulumi.String(alert.condition),
			ConditionPrometheusQueryLanguage: &monitoring.AlertPolicyConditionConditionPrometheusQueryLanguageArgs{
				Query: pulumi.String(alert.query), Duration: pulumi.String(alert.duration), EvaluationInterval: pulumi.String("60s"),
				DisableMetricValidation: pulumi.Bool(true),
			},
		}
		if err := registerGoogleBrokerAlert(ctx, comp, s, alert.id, alert.display, alert.severity, condition, metric); err != nil {
			return err
		}
	}
	return nil
}
