package gcp

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/logging"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/monitoring"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/projects"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/sql"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/storage"
	"github.com/pulumi/pulumi-go-provider/infer"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

// DispatchDatabaseBackupArgs configures the nightly Cloud SQL export and its Cloud Monitoring alert.
type DispatchDatabaseBackupArgs struct {
	Image                string   `pulumi:"image"`
	NotificationChannels []string `pulumi:"notificationChannels"`
}

// Annotate defines the schema type and documents the backup inputs.
func (a *DispatchDatabaseBackupArgs) Annotate(an infer.Annotator) {
	an.SetToken("gcp", "DispatchDatabaseBackup")
	an.Describe(&a.Image, "Digest-pinned Google Cloud CLI image containing gcloud, its Python interpreter, GNU date, and the system CA bundle at /etc/ssl/certs/ca-certificates.crt.")
	an.Describe(&a.NotificationChannels, "Cloud Monitoring notification channel resource names in the cluster's project.")
}

const (
	dispatchDumpPrefix   = "dispatch/"
	dispatchDumpVerified = "dispatch_database_dump_verified"
	dispatchDumpExport   = `day=$(date -u +%F)
export CLOUDSDK_CONFIG=/tmp/dispatch-gcloud
python=$(gcloud info '--format=value(basic.python_location)' --quiet)
token=$(gcloud auth print-access-token --quiet)
[ -n "$token" ]
printf '%s\n' "$token" | SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt "$python" -c '
import json
import os
import sys
from urllib.parse import quote
from urllib.request import Request, urlopen

project = quote(os.environ["DUMP_PROJECT"], safe="")
instance = quote(os.environ["DUMP_INSTANCE"], safe="")
bucket = os.environ["DUMP_BUCKET"]
day = sys.argv[1]
body = {"exportContext": {
    "fileType": "SQL",
    "uri": f"gs://{bucket}/` + dispatchDumpPrefix + `{day}.sql.gz",
    "databases": [os.environ["DUMP_DATABASE"]],
    "offload": True,
}}
request = Request(
    f"https://sqladmin.googleapis.com/v1/projects/{project}/instances/{instance}/export",
    data=json.dumps(body).encode(),
    headers={
        "Authorization": "Bearer " + sys.stdin.read().strip(),
        "Content-Type": "application/json",
    },
    method="POST",
)
with urlopen(request, timeout=60) as response:
    operation = json.load(response)
if not operation.get("name") or operation.get("error"):
    sys.exit("Cloud SQL did not accept the Dispatch export request")
print("Cloud SQL accepted the Dispatch export request")
' "$day"`
	dispatchDumpCheck = `verify_dump() {
  size=$(CLOUDSDK_CONFIG=/tmp/dispatch-gcloud gcloud storage objects describe "gs://$DUMP_BUCKET/` + dispatchDumpPrefix + `$1.sql.gz" --format='value(size)' --quiet 2>/dev/null) || return 1
  case "$size" in ''|*[!0-9]*) return 1;; esac
  [ "$size" -gt 0 ] || return 1
  printf '{"event":"` + dispatchDumpVerified + `","bucket":"%s","date":"%s"}\n' "$DUMP_BUCKET" "$1"
}
now=$(date -u '+%F %H')
today=${now% *}
if verify_dump "$today"; then
  exit 0
fi
if [ "${now#* }" -lt 6 ]; then
  yesterday=$(date -u -d "$today yesterday" +%F)
  if verify_dump "$yesterday"; then
    exit 0
  fi
fi
printf 'No nonempty Dispatch dump could be read from gs://%s/` + dispatchDumpPrefix + `\n' "$DUMP_BUCKET" >&2
exit 1`
)

var dispatchDumpChannelRule = regexp.MustCompile(`^projects/([a-z][a-z0-9-]*[a-z0-9]|[0-9]+)/notificationChannels/[0-9]+$`)

func dispatchBackupSeededInput(args *DispatchDatabaseBackupArgs) string {
	if args == nil {
		return ""
	}
	if bus.HoldsSeed(args.Image) {
		return "databaseBackup.image"
	}
	for i, channel := range args.NotificationChannels {
		if bus.HoldsSeed(channel) {
			return fmt.Sprintf("databaseBackup.notificationChannels[%d]", i)
		}
	}
	return ""
}

func validateDispatchDatabaseBackup(args *DispatchDatabaseBackupArgs) error {
	if args == nil {
		return nil
	}
	if !imageRule.MatchString(args.Image) {
		return core.InputErrorf("databaseBackup.image", "databaseBackup.image must name a Google Cloud CLI image pinned by digest")
	}
	if len(args.NotificationChannels) == 0 {
		return core.InputErrorf("databaseBackup.notificationChannels", "databaseBackup.notificationChannels needs at least one Cloud Monitoring notification channel")
	}
	for i, channel := range args.NotificationChannels {
		if !dispatchDumpChannelRule.MatchString(channel) {
			return core.InputErrorf("databaseBackup.notificationChannels", "databaseBackup.notificationChannels[%d] must be projects/<project>/notificationChannels/<numeric id>", i)
		}
	}
	return nil
}

func newDispatchBackup(ctx *pulumi.Context, comp *Dispatch, dispatch string, args *DispatchDatabaseBackupArgs, s dispatchSettings, cloud *dispatchCluster, database *dispatchDatabase, provider pulumi.ProviderResource, kubeOpts []pulumi.ResourceOption) error {
	jobName := s.hostname + "-database-dump"
	checkName := jobName + "-check"
	bucketName := jobName + "s"
	project := database.projectID
	bucket, err := newDispatchProtectedBucket(ctx, comp, bucketName, s.region, project, storage.BucketLifecycleRuleArray{
		storage.BucketLifecycleRuleArgs{
			Action:    &storage.BucketLifecycleRuleActionArgs{Type: pulumi.String("Delete")},
			Condition: &storage.BucketLifecycleRuleConditionArgs{Age: pulumi.Int(30), MatchesPrefixes: pulumi.ToStringArray([]string{dispatchDumpPrefix})},
		},
	})
	if err != nil {
		return err
	}

	instanceParts := database.connectionName.ApplyT(func(connection string) ([]string, error) {
		if !connectionNameRule.MatchString(connection) {
			return nil, fmt.Errorf("%s: the backup needs a valid Cloud SQL connection name", dispatch)
		}
		return strings.Split(connection, ":"), nil
	}).(pulumi.StringArrayOutput)
	sqlProject := instanceParts.ApplyT(func(parts []string) string { return strings.Join(parts[:len(parts)-2], ":") }).(pulumi.StringOutput)
	sqlInstance := instanceParts.ApplyT(func(parts []string) string { return parts[len(parts)-1] }).(pulumi.StringOutput)
	instance := sql.LookupDatabaseInstanceOutput(ctx, sql.LookupDatabaseInstanceOutputArgs{
		Project: sqlProject,
		Name:    sqlInstance,
	}, pulumi.Provider(provider))
	writeRole, err := newDispatchStorageRole(ctx, comp, bucketName+"-create", project, "Create Dispatch database dump objects", "storage.objects.create")
	if err != nil {
		return err
	}
	writer := instance.ServiceAccountEmailAddress().ApplyT(func(email string) (string, error) {
		if email == "" {
			return "", fmt.Errorf("%s: Cloud SQL did not return its instance's export service account", dispatch)
		}
		return "serviceAccount:" + email, nil
	}).(pulumi.StringOutput)
	// Cloud SQL checks its service account's create permission at the bucket before exporting.
	writeGrant, err := newDispatchBucketGrant(ctx, comp, bucketName+"-create", bucket.Name, "", writeRole.Name, writer)
	if err != nil {
		return err
	}

	requester, err := newDispatchDumpAccount(ctx, s, jobName, kubeOpts)
	if err != nil {
		return err
	}
	exportRole, err := newDispatchStorageRole(ctx, comp, jobName+"-export", sqlProject, "Request a Dispatch Cloud SQL export", "cloudsql.instances.export")
	if err != nil {
		return err
	}
	exportGrant, err := projects.NewIAMMember(ctx, jobName+"-export", &projects.IAMMemberArgs{
		Project: sqlProject,
		Role:    exportRole.Name,
		Member:  dispatchUIDPrincipal(database.poolRoot, dispatchServiceAccountUID(ctx, dispatch, jobName, requester)),
		Condition: &projects.IAMMemberConditionArgs{
			Title:      pulumi.String(jobName),
			Expression: pulumi.Sprintf(`resource.service == "sqladmin.googleapis.com" && resource.name == "projects/%s/instances/%s"`, sqlProject, sqlInstance),
		},
	}, pulumi.Parent(comp))
	if err != nil {
		return err
	}
	env := corev1.EnvVarArray{
		corev1.EnvVarArgs{Name: pulumi.String("DUMP_BUCKET"), Value: bucket.Name},
		corev1.EnvVarArgs{Name: pulumi.String("DUMP_PROJECT"), Value: sqlProject},
		corev1.EnvVarArgs{Name: pulumi.String("DUMP_INSTANCE"), Value: sqlInstance},
		valueEnv("DUMP_DATABASE", s.databaseName),
	}
	exportWaits := append([]pulumi.Resource{requester, writeGrant, exportGrant}, database.migrateWaitFor...)
	if err := newDispatchDumpCron(ctx, jobName, s.namespace, "0 2 * * *", args.Image, "export", dispatchDumpExport, 3*60*60, env, kubeOpts, exportWaits); err != nil {
		return err
	}

	checker, err := newDispatchDumpAccount(ctx, s, checkName, kubeOpts)
	if err != nil {
		return err
	}
	readRole, err := newDispatchStorageRole(ctx, comp, bucketName+"-read", project, "Read Dispatch database dump objects", "storage.objects.get")
	if err != nil {
		return err
	}
	readGrant, err := newDispatchBucketGrant(ctx, comp, bucketName+"-read", bucket.Name, dispatchDumpPrefix, readRole.Name,
		dispatchUIDPrincipal(database.poolRoot, dispatchServiceAccountUID(ctx, dispatch, checkName, checker)))
	if err != nil {
		return err
	}
	metric, err := newDispatchDumpAlarm(ctx, comp, checkName, s.namespace, cloud.name, project, bucket.Name, args.NotificationChannels)
	if err != nil {
		return err
	}
	checkEnv := corev1.EnvVarArray{corev1.EnvVarArgs{Name: pulumi.String("DUMP_BUCKET"), Value: bucket.Name}}
	return newDispatchDumpCron(ctx, checkName, s.namespace, "*/10 * * * *", args.Image, "verify", dispatchDumpCheck, 5*60, checkEnv, kubeOpts, []pulumi.Resource{checker, readGrant, metric})
}

func newDispatchDumpAccount(ctx *pulumi.Context, s dispatchSettings, name string, opts []pulumi.ResourceOption) (*corev1.ServiceAccount, error) {
	return corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
}

func newDispatchDumpCron(ctx *pulumi.Context, name, namespace, schedule, image, container, script string, deadline int, env corev1.EnvVarArray, opts []pulumi.ResourceOption, waits []pulumi.Resource) error {
	pods := map[string]string{"app": name}
	policy, err := networkPolicy(ctx, name, namespace, pods, nil, opts...)
	if err != nil {
		return err
	}
	_, err = batchv1.NewCronJob(ctx, name, &batchv1.CronJobArgs{
		Metadata: objectMeta(name, namespace),
		Spec: batchv1.CronJobSpecArgs{
			Schedule:                   pulumi.String(schedule),
			TimeZone:                   pulumi.String("Etc/UTC"),
			ConcurrencyPolicy:          pulumi.String("Forbid"),
			StartingDeadlineSeconds:    pulumi.Int(300),
			SuccessfulJobsHistoryLimit: pulumi.Int(2),
			FailedJobsHistoryLimit:     pulumi.Int(3),
			JobTemplate: batchv1.JobTemplateSpecArgs{
				Spec: batchv1.JobSpecArgs{
					BackoffLimit:          pulumi.Int(0),
					ActiveDeadlineSeconds: pulumi.Int(deadline),
					Template: corev1.PodTemplateSpecArgs{
						Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.ToStringMap(pods)},
						Spec: corev1.PodSpecArgs{
							ServiceAccountName:           pulumi.String(name),
							AutomountServiceAccountToken: pulumi.Bool(false),
							EnableServiceLinks:           pulumi.Bool(false),
							RestartPolicy:                pulumi.String("Never"),
							SecurityContext:              restrictedPodSecurity(65532),
							Containers: corev1.ContainerArray{corev1.ContainerArgs{
								Name:            pulumi.String(container),
								Image:           pulumi.String(image),
								Command:         pulumi.ToStringArray([]string{"/bin/sh", "-ec"}),
								Args:            pulumi.ToStringArray([]string{script}),
								Env:             env,
								Resources:       resources("250m", "512Mi"),
								SecurityContext: restrictedContainerSecurity(),
							}},
						},
					},
				},
			},
		},
	}, append(opts, pulumi.DependsOn(append(waits, policy)))...)
	return err
}

func newDispatchDumpAlarm(ctx *pulumi.Context, comp *Dispatch, name, namespace string, cluster, project, bucket pulumi.StringOutput, channels []string) (*logging.Metric, error) {
	child := pulumi.Parent(comp)
	metric, err := logging.NewMetric(ctx, name, &logging.MetricArgs{
		Name:        pulumi.String(name + "-verified"),
		Project:     project,
		Description: pulumi.String("A check read a nonempty Dispatch database dump with the expected UTC date."),
		Filter: pulumi.Sprintf(`resource.type="k8s_container"
resource.labels.project_id=%q
resource.labels.cluster_name=%q
resource.labels.namespace_name=%q
resource.labels.pod_name=~%q
resource.labels.container_name="verify"
log_id("stdout")
jsonPayload.event=%q
jsonPayload.bucket=%q`, project, cluster, namespace, "^"+name+"-", dispatchDumpVerified, bucket),
	}, child)
	if err != nil {
		return nil, err
	}
	_, err = monitoring.NewAlertPolicy(ctx, name, &monitoring.AlertPolicyArgs{
		Project:              project,
		DisplayName:          pulumi.String(name + ": no recent Dispatch database dump"),
		Combiner:             pulumi.String("OR"),
		NotificationChannels: pulumi.ToStringArray(channels),
		Documentation: &monitoring.AlertPolicyDocumentationArgs{
			MimeType: pulumi.String("text/markdown"),
			Content:  pulumi.Sprintf("Check the export and verifier CronJobs in namespace `%s` and the latest `dispatch/YYYY-MM-DD.sql.gz` in `gs://%s`.", namespace, bucket),
		},
		Conditions: monitoring.AlertPolicyConditionArray{monitoring.AlertPolicyConditionArgs{
			DisplayName: pulumi.String("No verified dump in the last 30 minutes"),
			ConditionPrometheusQueryLanguage: &monitoring.AlertPolicyConditionConditionPrometheusQueryLanguageArgs{
				Query:                   pulumi.Sprintf(`(sum(increase({__name__=%q,monitored_resource="k8s_container",project_id=%q}[30m])) or vector(0)) <= 0`, pulumi.Sprintf("logging.googleapis.com/user/%s", metric.Name), project),
				Duration:                pulumi.String("300s"),
				EvaluationInterval:      pulumi.String("60s"),
				DisableMetricValidation: pulumi.Bool(true),
			},
		}},
	}, child)
	return metric, err
}
