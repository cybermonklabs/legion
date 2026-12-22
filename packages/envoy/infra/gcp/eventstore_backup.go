package gcp

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/serviceaccount"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/storage"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	defaultEventStoreBackupKeep   = 7
	maxEventStoreBackupKeep       = 1000
	defaultEventStoreBackupPrefix = "events/"
	// The backup job's size: clickhouse client waiting on the server's BACKUP, then wget and
	// clickhouse local reading a listing.
	eventStoreBackupCPU    = "250m"
	eventStoreBackupMemory = "512Mi"
	// eventStoreBackupDeadlineSeconds bounds one run of the job, its BACKUP with it: a client that
	// goes away cancels its query.
	eventStoreBackupDeadlineSeconds = 3 * 60 * 60
	// eventStoreBackupStartSeconds is how late after its time the job may still start; a later
	// start waits for the next time, so a controller that was away never runs a pile of backups.
	eventStoreBackupStartSeconds = 60 * 60
	// eventStoreBackupClientKey is the key of the job's Secret holding its clickhouse client file
	// (eventstore.BackupClientXML).
	eventStoreBackupClientKey = "client.xml"
	// eventStoreBackupClientDir is where the job mounts that Secret.
	eventStoreBackupClientDir = "/etc/legion/backup-client"
	// eventStoreBackupConfigAnnotation is the server pod's annotation holding the SHA-256 of the
	// backups' endpoint file, which the server reads only at its start.
	eventStoreBackupConfigAnnotation = "envoy-infra.sjawhar.dev/backup-config"
	// Cloud Storage as the server's S3 client reaches it (the XML API), and as the job lists and
	// deletes (the JSON API), and where a GKE pod reads its Google account's token.
	cloudStorageXMLAPI  = "https://storage.googleapis.com/"
	cloudStorageJSONAPI = "https://storage.googleapis.com/storage/v1"
	gkeMetadataTokenURL = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
	// gcpOAuthSigning signs the server's requests to the backups' endpoint with the token GKE's
	// metadata server gives the pod's Google account: no key exists anywhere.
	gcpOAuthSigning = "<http_client>gcp_oauth</http_client>"
)

var (
	// cronFieldRule is what one field of a five-field schedule holds; the CronJob controller
	// judges the rest.
	cronFieldRule = regexp.MustCompile(`^[0-9A-Za-z*/,?-]+$`)
	cronMacroRule = regexp.MustCompile(`^@(yearly|annually|monthly|weekly|daily|midnight|hourly)$`)
	// bucketNameRule is Cloud Storage's rule for a bucket's name.
	bucketNameRule  = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,61}[a-z0-9]$`)
	gcpLocationRule = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*[A-Za-z0-9]$`)
	// backupPrefixRule keeps each segment of the prefix to characters an object name, a URL and
	// a grant's pattern all take as they are, and no segment of dots alone.
	backupPrefixRule = regexp.MustCompile(`^([a-z0-9_-][a-z0-9._-]*/)+$`)
	// googleAccountIDRule is Google IAM's rule for a service account's id.
	googleAccountIDRule = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// eventStoreBackup is backup, validated, with the defaults applied.
type eventStoreBackup struct {
	schedule  string
	keep      int
	existing  pulumi.StringInput // the deployment's bucket, checked once it resolves; nil to make one
	location  string             // the made bucket's location
	prefix    string
	accountID string
}

// resolveEventStoreBackup validates backup, nil without one, for the store name.
func resolveEventStoreBackup(name string, a *EventStoreBackupArgs) (*eventStoreBackup, error) {
	if a == nil {
		return nil, nil
	}
	b := &eventStoreBackup{schedule: a.Schedule, keep: defaultEventStoreBackupKeep, prefix: defaultEventStoreBackupPrefix, accountID: name + "-backup"}
	if !validCronSchedule(a.Schedule) {
		return nil, core.InputErrorf("backup.schedule", "backup.schedule %q must be five fields separated by single spaces, such as \"25 3 * * *\", or a macro such as @daily", a.Schedule)
	}
	if a.Keep != nil {
		if *a.Keep < 1 || *a.Keep > maxEventStoreBackupKeep {
			return nil, core.InputErrorf("backup.keep", "backup.keep %d must be between 1 and %d", *a.Keep, maxEventStoreBackupKeep)
		}
		b.keep = *a.Keep
	}
	switch {
	case a.Bucket != nil && a.Location != nil:
		return nil, core.InputErrorf("backup.location", "backup.location is the location of a bucket the component makes, and backup.bucket names the deployment's own: give one of them")
	case a.Bucket != nil:
		b.existing = a.Bucket
	case a.Location != nil:
		if !gcpLocationRule.MatchString(*a.Location) {
			return nil, core.InputErrorf("backup.location", "backup.location %q must be a Cloud Storage location, such as us-central1 or US", *a.Location)
		}
		b.location = *a.Location
	default:
		return nil, core.InputErrorf("backup.bucket", "backup needs backup.bucket, an existing bucket, or backup.location, where the component makes one")
	}
	if a.Prefix != nil {
		if !backupPrefixRule.MatchString(*a.Prefix) {
			return nil, core.InputErrorf("backup.prefix", "backup.prefix %q must be segments of lowercase letters, digits, '.', '_' and '-', each ending in '/', such as events/", *a.Prefix)
		}
		b.prefix = *a.Prefix
	}
	if a.AccountId != nil {
		if !googleAccountIDRule.MatchString(*a.AccountId) {
			return nil, core.InputErrorf("backup.accountId", "backup.accountId %q must be a Google service account's id: 6 to 30 lowercase letters, digits and '-', a letter first", *a.AccountId)
		}
		b.accountID = *a.AccountId
	} else if !googleAccountIDRule.MatchString(b.accountID) {
		return nil, core.InputErrorf("backup.accountId", "the store's name gives the backup's Google service account the id %q, which is not 6 to 30 lowercase letters, digits and '-': set backup.accountId", b.accountID)
	}
	return b, nil
}

// validCronSchedule says whether schedule is five fields of cronFieldRule, separated by single
// spaces, or a macro.
func validCronSchedule(schedule string) bool {
	if cronMacroRule.MatchString(schedule) {
		return true
	}
	fields := strings.Split(schedule, " ")
	if len(fields) != 5 {
		return false
	}
	for _, field := range fields {
		if !cronFieldRule.MatchString(field) {
			return false
		}
	}
	return true
}

// url is the backups' prefix in bucket as the server's S3 client reaches it.
func (b *eventStoreBackup) url(bucket string) string {
	return cloudStorageXMLAPI + bucket + "/" + b.prefix
}

// eventStoreBackupName is the name of the backup's CronJob and of its ServiceAccount, Secret,
// ConfigMap and NetworkPolicy.
func eventStoreBackupName(name string) string { return name + "-backup" }

// eventStoreBackupSelector is the backup job's pod labels, which the server's NetworkPolicy admits
// to the native port.
func eventStoreBackupSelector(name string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "clickhouse-backup",
		"app.kubernetes.io/instance":  name,
		"app.kubernetes.io/component": "event-store-backup",
	}
}

// eventStoreBackupCloud is what the backup makes on Google Cloud: the backups' Google service
// account, the bucket's name, and the grants the pods' tokens need, which the Kubernetes objects
// that use them wait on.
type eventStoreBackupCloud struct {
	account *serviceaccount.Account
	bucket  pulumi.StringOutput
	grants  []pulumi.Resource
}

// newEventStoreBackupCloud registers the backup's Google objects, each the component's child on
// the consumer's gcp provider: the service account backup.accountId; without backup.bucket, the
// bucket <name>-backups-<suffix> in backup.location, with uniform access and public access
// prevented, protected, since it holds the only copy of what the store held; the account's
// roles/storage.objectUser on the bucket, to write, read, list and delete its objects; and
// roles/iam.workloadIdentityUser on the account for the servers' and the backup job's Kubernetes
// ServiceAccounts, so GKE's metadata server gives their pods its token. The ServiceAccounts' pool is
// the account's project's, <project>.svc.id.goog: the cluster runs Workload Identity in the gcp
// provider's project.
func newEventStoreBackupCloud(ctx *pulumi.Context, comp *EventStore, name string, s eventStoreSettings) (*eventStoreBackupCloud, error) {
	b := s.backup
	child := pulumi.Parent(comp)
	account, err := serviceaccount.NewAccount(ctx, b.accountID, &serviceaccount.AccountArgs{
		AccountId:   pulumi.String(b.accountID),
		DisplayName: pulumi.String("Event store backups, " + s.namespace + "/" + s.name),
	}, child)
	if err != nil {
		return nil, err
	}
	cloud := &eventStoreBackupCloud{account: account}
	if b.existing != nil {
		cloud.bucket = refuseBackupBucket(b.existing, eventStoreType+" "+name)
	} else {
		bucket, err := storage.NewBucket(ctx, s.name+"-backups", &storage.BucketArgs{
			Location:                 pulumi.String(b.location),
			UniformBucketLevelAccess: pulumi.Bool(true),
			PublicAccessPrevention:   pulumi.String("enforced"),
		}, child, pulumi.Protect(true))
		if err != nil {
			return nil, err
		}
		cloud.bucket = bucket.Name
	}
	grant, err := storage.NewBucketIAMMember(ctx, s.name+"-backups-object-user", &storage.BucketIAMMemberArgs{
		Bucket: cloud.bucket,
		Role:   pulumi.String("roles/storage.objectUser"),
		Member: account.Member,
	}, child)
	if err != nil {
		return nil, err
	}
	cloud.grants = append(cloud.grants, grant)
	for _, ksa := range []string{s.name, eventStoreBackupName(s.name)} {
		binding, err := serviceaccount.NewIAMMember(ctx, ksa+"-workload-identity", &serviceaccount.IAMMemberArgs{
			ServiceAccountId: account.Name,
			Role:             pulumi.String("roles/iam.workloadIdentityUser"),
			Member:           pulumi.Sprintf("serviceAccount:%s.svc.id.goog[%s/%s]", account.Project, s.namespace, ksa),
		}, child)
		if err != nil {
			return nil, err
		}
		cloud.grants = append(cloud.grants, binding)
	}
	return cloud, nil
}

// googleAccountMetaOutput is meta with gkeServiceAccountAnnotation naming email, an output.
func googleAccountMetaOutput(meta *metav1.ObjectMetaArgs, email pulumi.StringOutput) *metav1.ObjectMetaArgs {
	meta.Annotations = pulumi.StringMap{gkeServiceAccountAnnotation: email}
	return meta
}

// newEventStoreBackupJob registers the backup's Kubernetes objects in the store's namespace, each
// the component's child on its own provider (opts) under <name>-backup: the job's ServiceAccount,
// acting as the backups' Google account; its Secret, holding its clickhouse client file with
// legion_backup's password; its ConfigMap, holding the script; the CronJob, which waits on all three
// and on the Google grants; and its NetworkPolicy, which admits nothing, since nothing calls the
// job.
func newEventStoreBackupJob(ctx *pulumi.Context, s eventStoreSettings, cloud *eventStoreBackupCloud, password pulumi.StringOutput, opts ...pulumi.ResourceOption) error {
	b := s.backup
	name := eventStoreBackupName(s.name)
	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     googleAccountMetaOutput(objectMeta(name, s.namespace), cloud.account.Email),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return err
	}
	client := password.ApplyT(eventstore.BackupClientXML).(pulumi.StringOutput)
	secret, err := corev1.NewSecret(ctx, name, &corev1.SecretArgs{
		Metadata:   objectMeta(name, s.namespace),
		StringData: pulumi.StringMap{eventStoreBackupClientKey: pulumi.ToSecret(client).(pulumi.StringOutput)},
	}, opts...)
	if err != nil {
		return err
	}
	script, err := corev1.NewConfigMap(ctx, name, &corev1.ConfigMapArgs{
		Metadata: objectMeta(name, s.namespace),
		Data:     pulumi.StringMap{eventstore.BackupScriptFile: pulumi.String(eventstore.BackupScript())},
	}, opts...)
	if err != nil {
		return err
	}
	env := corev1.EnvVarArray{
		valueEnv(eventstore.BackupHostEnv, s.address()),
		valueEnv(eventstore.BackupPortEnv, strconv.Itoa(eventstore.NativePort)),
		valueEnv(eventstore.BackupClientConfigEnv, eventStoreBackupClientDir+"/"+eventStoreBackupClientKey),
		corev1.EnvVarArgs{Name: pulumi.String(eventstore.BackupURLEnv), Value: cloud.bucket.ApplyT(b.url).(pulumi.StringOutput)},
		valueEnv(eventstore.BackupStorageAPIEnv, cloudStorageJSONAPI),
		valueEnv(eventstore.BackupTokenURLEnv, gkeMetadataTokenURL),
		corev1.EnvVarArgs{Name: pulumi.String(eventstore.BackupBucketEnv), Value: cloud.bucket},
		valueEnv(eventstore.BackupPrefixEnv, b.prefix),
		valueEnv(eventstore.BackupKeepEnv, strconv.Itoa(b.keep)),
	}
	pods := pulumi.ToStringMap(eventStoreBackupSelector(s.name))
	waits := append([]pulumi.Resource{account, secret, script}, cloud.grants...)
	if _, err := batchv1.NewCronJob(ctx, name, &batchv1.CronJobArgs{
		Metadata: objectMeta(name, s.namespace),
		Spec: batchv1.CronJobSpecArgs{
			Schedule:                   pulumi.String(b.schedule),
			TimeZone:                   pulumi.String("Etc/UTC"),
			ConcurrencyPolicy:          pulumi.String("Forbid"),
			StartingDeadlineSeconds:    pulumi.Int(eventStoreBackupStartSeconds),
			SuccessfulJobsHistoryLimit: pulumi.Int(3),
			FailedJobsHistoryLimit:     pulumi.Int(3),
			JobTemplate: batchv1.JobTemplateSpecArgs{
				Spec: batchv1.JobSpecArgs{
					// One more try of a run that failed, a new backup under a later name.
					BackoffLimit:          pulumi.Int(1),
					ActiveDeadlineSeconds: pulumi.Int(eventStoreBackupDeadlineSeconds),
					Template: corev1.PodTemplateSpecArgs{
						Metadata: &metav1.ObjectMetaArgs{Labels: pods},
						Spec:     eventStoreBackupPod(s, env),
					},
				},
			},
		},
	}, append(opts, pulumi.DependsOn(waits))...); err != nil {
		return err
	}
	_, err = networkPolicy(ctx, name, s.namespace, eventStoreBackupSelector(s.name), nil, opts...)
	return err
}

// eventStoreBackupPod is the backup job's pod: the server's image, as its clickhouse user, running
// eventstore.BackupScript with env, its client file mounted from the job's Secret, readable by the
// pod's group alone, as the server's users.d is, and no Kubernetes token: the Google token comes
// from GKE's metadata server.
func eventStoreBackupPod(s eventStoreSettings, env corev1.EnvVarArray) corev1.PodSpecArgs {
	name := eventStoreBackupName(s.name)
	security := restrictedPodSecurity(eventstore.ServerUID)
	security.FsGroup = pulumi.Int(eventstore.ServerUID)
	return corev1.PodSpecArgs{
		ServiceAccountName:           pulumi.String(name),
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		RestartPolicy:                pulumi.String("Never"),
		SecurityContext:              security,
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name:      pulumi.String("backup"),
			Image:     pulumi.String(s.image),
			Command:   pulumi.StringArray{pulumi.String("/bin/bash"), pulumi.String(eventstore.ScriptsDir + "/" + eventstore.BackupScriptFile)},
			Env:       env,
			Resources: resources(eventStoreBackupCPU, eventStoreBackupMemory),
			VolumeMounts: corev1.VolumeMountArray{
				corev1.VolumeMountArgs{Name: pulumi.String("script"), MountPath: pulumi.String(eventstore.ScriptsDir), ReadOnly: pulumi.Bool(true)},
				corev1.VolumeMountArgs{Name: pulumi.String("client"), MountPath: pulumi.String(eventStoreBackupClientDir), ReadOnly: pulumi.Bool(true)},
			},
			SecurityContext: restrictedContainerSecurity(),
		}},
		Volumes: corev1.VolumeArray{
			corev1.VolumeArgs{Name: pulumi.String("script"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: pulumi.String(name)}},
			corev1.VolumeArgs{Name: pulumi.String("client"), Secret: &corev1.SecretVolumeSourceArgs{
				SecretName: pulumi.String(name), DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
			}},
		},
	}
}

// refuseBackupBucket is backup.bucket once it resolves, refused naming backup.bucket, and never
// quoting a value that holds an nkey seed, when it holds one or is no Cloud Storage bucket's name:
// the name goes into a grant, a URL the server signs and the login's S3 grant, so every object
// that waits on it fails with the update rather than name another bucket.
func refuseBackupBucket(value pulumi.StringInput, store string) pulumi.StringOutput {
	return value.ToStringOutput().ApplyT(func(name string) (string, error) {
		if bus.HoldsSeed(name) {
			return "", fmt.Errorf("%s: %w", store, core.InputErrorf("backup.bucket", "%w", core.SeedRefusal("backup.bucket")))
		}
		if !bucketNameRule.MatchString(name) || strings.Contains(name, "..") {
			return "", fmt.Errorf("%s: %w", store, core.InputErrorf("backup.bucket", "backup.bucket %q must be a Cloud Storage bucket's name: 3 to 63 lowercase letters, digits, '-', '_' and '.', a letter or digit at each end", name))
		}
		return name, nil
	}).(pulumi.StringOutput)
}

// eventStoreBackupFiles are the server's files the backup adds once the bucket's name resolves: the
// backups' endpoint (config.d) and legion_backup (users.d).
func eventStoreBackupFiles(s eventStoreSettings, cloud *eventStoreBackupCloud, password pulumi.StringOutput) (endpoint, users pulumi.StringOutput) {
	endpoint = cloud.bucket.ApplyT(func(bucket string) string {
		return eventstore.BackupEndpointXML(s.backup.url(bucket), gcpOAuthSigning)
	}).(pulumi.StringOutput)
	users = pulumi.All(cloud.bucket, password).ApplyT(func(v []any) string {
		return eventstore.BackupUsersXML(v[1].(string), s.backup.url(v[0].(string)))
	}).(pulumi.StringOutput)
	return endpoint, users
}
