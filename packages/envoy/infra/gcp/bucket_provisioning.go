package gcp

import (
	"math"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// BucketProvisioningArgs turns on the Job that makes the copied buckets. The Job signs in to NATS through the auth
// service with its ServiceAccount's projected token for the listener's natsAudience, so it takes no credential input.
type BucketProvisioningArgs struct {
	SeedSecretName string `pulumi:"seedSecretName,optional"`
	SeedSecretKey  string `pulumi:"seedSecretKey,optional"`
}

func (b *BucketProvisioningArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "BucketProvisioning")
	a.Describe(&b.SeedSecretName, "Removed: the Job signs in with its ServiceAccount's projected token, and a value is refused.")
	a.Describe(&b.SeedSecretKey, "Removed: the Job signs in with its ServiceAccount's projected token, and a value is refused.")
}

func validateBucketProvisioning(hub *ClusteredNatsHubArgs, listener *clusteredHubListener, listenerPath string) error {
	args := hub.BucketProvisioning
	if args == nil {
		return nil
	}
	if listener == nil {
		return core.InputErrorf("bucketProvisioning", "bucketProvisioning requires the clustered hub's listener and its Envoy image")
	}
	if hub.HeldRender {
		return core.InputErrorf("bucketProvisioning", "bucketProvisioning cannot be used with heldRender, which removes the bucket operator's JetStream access")
	}
	if hub.AuthCallout != nil && hub.StreamsOperatorMade != nil && *hub.StreamsOperatorMade {
		return core.InputErrorf("bucketProvisioning", "bucketProvisioning cannot be used with streamsOperatorMade and authCallout together, which remove the bucket operator's stream creation grants")
	}
	if hub.AccountLayout != "" {
		return core.InputErrorf("bucketProvisioning", "bucketProvisioning cannot be used with accountLayout: its Job makes buckets before the deploy can compare the accounts of the hub's servers (AccountGate)")
	}
	for _, removed := range []struct{ input, value string }{
		{"bucketProvisioning.seedSecretName", args.SeedSecretName}, {"bucketProvisioning.seedSecretKey", args.SeedSecretKey},
	} {
		if removed.value != "" {
			return core.InputErrorf(removed.input, "%s was removed: the Job signs in to NATS through the auth service with its ServiceAccount's projected token "+
				"for %s.natsAudience and mounts no seed; unset %s", removed.input, listenerPath, removed.input)
		}
	}
	if listener.natsAudience == "" {
		return core.InputErrorf("bucketProvisioning", "bucketProvisioning requires %s.natsAudience: the Job signs in to NATS through the auth service "+
			"with its ServiceAccount's projected token for that audience, as the listener does, and the hub renders no user for it", listenerPath)
	}
	return nil
}

func clusteredHubBucketName(release string) string {
	return release + "-buckets"
}

func clusteredHubBucketSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-buckets",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "bucket-provisioning",
	}
}

func newClusteredHubBucketJob(ctx *pulumi.Context, s clusteredHubSettings, waits []pulumi.Resource, opts ...pulumi.ResourceOption) (*batchv1.Job, error) {
	name := clusteredHubBucketName(s.name)
	account, err := corev1.NewServiceAccount(ctx, name, &corev1.ServiceAccountArgs{
		Metadata:                     objectMeta(name, s.namespace),
		AutomountServiceAccountToken: pulumi.Bool(false),
	}, opts...)
	if err != nil {
		return nil, err
	}
	_, volume := natsTokenCredential(s.listener.natsAudience)
	container := corev1.ContainerArgs{
		Name:            pulumi.String("buckets"),
		Image:           pulumi.String(s.listener.image),
		Command:         pulumi.StringArray{pulumi.String(core.EnvoyInfraExecutable)},
		Args:            pulumi.ToStringArray(append(core.CopiedBucketCreateArgs(s.serviceURL, s.natsReplicas), "--token-file", natsCredentialDir+"/"+natsTokenFile)),
		VolumeMounts:    corev1.VolumeMountArray{natsCredentialMount(volume)},
		Resources:       resources(defaultClusteredHubListenerCPU, defaultClusteredHubListenerMemory),
		SecurityContext: restrictedContainerSecurity(),
	}
	wait := (core.BucketProvisioningTimeout + time.Minute).String()
	return batchv1.NewJob(ctx, name, &batchv1.JobArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Namespace:   pulumi.String(s.namespace),
			Annotations: pulumi.StringMap{"pulumi.com/replaceUnready": pulumi.String("true")},
		},
		Spec: &batchv1.JobSpecArgs{
			BackoffLimit:          pulumi.Int(math.MaxInt32),
			ActiveDeadlineSeconds: pulumi.Int(int(core.BucketProvisioningTimeout / time.Second)),
			Template: corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.ToStringMap(clusteredHubBucketSelector(s.name))},
				Spec: corev1.PodSpecArgs{
					ServiceAccountName:           pulumi.String(name),
					AutomountServiceAccountToken: pulumi.Bool(false),
					EnableServiceLinks:           pulumi.Bool(false),
					RestartPolicy:                pulumi.String("Never"),
					SecurityContext:              restrictedPodSecurity(clusteredHubTailnetUID),
					Containers:                   corev1.ContainerArray{container},
					Volumes:                      corev1.VolumeArray{volume},
				},
			},
		},
	}, append(opts, pulumi.DependsOn(append(append([]pulumi.Resource{}, waits...), account)), pulumi.Timeouts(&pulumi.CustomTimeouts{Create: wait, Update: wait}))...)
}
