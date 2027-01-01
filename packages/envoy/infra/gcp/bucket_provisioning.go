package gcp

import (
	"math"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type BucketProvisioningArgs struct {
	SeedSecretName pulumi.StringInput `pulumi:"seedSecretName"`
	SeedSecretKey  string             `pulumi:"seedSecretKey"`
}

func (b *BucketProvisioningArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "BucketProvisioning")
}

func validateBucketProvisioning(hub *ClusteredNatsHubArgs, listener *clusteredHubListener) error {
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
	if args.SeedSecretName == nil {
		return core.InputErrorf("bucketProvisioning.seedSecretName", "bucketProvisioning.seedSecretName is required")
	}
	if name, ok := args.SeedSecretName.(pulumi.String); ok {
		if err := checkBucketSeedSecretName(string(name)); err != nil {
			return err
		}
	}
	if bus.HoldsSeed(args.SeedSecretKey) {
		return core.InputErrorf("bucketProvisioning.seedSecretKey", "%w", core.SeedRefusal("bucketProvisioning.seedSecretKey"))
	}
	if !isSecretKey(args.SeedSecretKey) {
		return core.InputErrorf("bucketProvisioning.seedSecretKey", "bucketProvisioning.seedSecretKey must match %s", secretKeyRule)
	}
	return nil
}

func checkBucketSeedSecretName(name string) error {
	const field = "bucketProvisioning.seedSecretName"
	if bus.HoldsSeed(name) {
		return core.InputErrorf(field, "%w", core.SeedRefusal(field))
	}
	if !dnsSubdomain(name) {
		return core.InputErrorf(field, "bucketProvisioning.seedSecretName must name a Secret in the hub's namespace")
	}
	return nil
}

func clusteredHubBucketSelector(release string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "nats-buckets",
		"app.kubernetes.io/instance":  release,
		"app.kubernetes.io/component": "bucket-provisioning",
	}
}

func newClusteredHubBucketJob(ctx *pulumi.Context, s clusteredHubSettings, opts ...pulumi.ResourceOption) (*batchv1.Job, error) {
	seed := s.bucketProvisioning.SeedSecretName.ToStringOutput().ApplyT(func(name string) (string, error) {
		return name, checkBucketSeedSecretName(name)
	}).(pulumi.StringOutput)
	volume := corev1.VolumeArgs{Name: pulumi.String(natsSeedFile), Secret: &corev1.SecretVolumeSourceArgs{
		SecretName:  seed,
		DefaultMode: pulumi.Int(clusteredHubListenerSeedMode),
		Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{
			Key: pulumi.String(s.bucketProvisioning.SeedSecretKey), Path: pulumi.String(natsSeedFile),
		}},
	}}
	container := corev1.ContainerArgs{
		Name:            pulumi.String("buckets"),
		Image:           pulumi.String(s.listener.image),
		Command:         pulumi.StringArray{pulumi.String(core.EnvoyInfraExecutable)},
		Args:            pulumi.ToStringArray(core.CopiedBucketCreateArgs(s.serviceURL, s.natsReplicas)),
		Env:             corev1.EnvVarArray{natsSeedEnv()},
		VolumeMounts:    corev1.VolumeMountArray{natsCredentialMount(volume)},
		Resources:       resources(defaultClusteredHubListenerCPU, defaultClusteredHubListenerMemory),
		SecurityContext: restrictedContainerSecurity(),
	}
	security := restrictedPodSecurity(clusteredHubTailnetUID)
	security.FsGroup = pulumi.Int(clusteredHubTailnetUID)
	wait := (core.BucketProvisioningTimeout + time.Minute).String()
	return batchv1.NewJob(ctx, s.name+"-buckets", &batchv1.JobArgs{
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
					AutomountServiceAccountToken: pulumi.Bool(false),
					EnableServiceLinks:           pulumi.Bool(false),
					RestartPolicy:                pulumi.String("Never"),
					SecurityContext:              security,
					Containers:                   corev1.ContainerArray{container},
					Volumes:                      corev1.VolumeArray{volume},
				},
			},
		},
	}, append(opts, pulumi.Timeouts(&pulumi.CustomTimeouts{Create: wait, Update: wait}))...)
}
