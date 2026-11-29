package gcp

import (
	"strconv"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// dispatchMergeWindowPort is the port the merge window's conflict worker serves its API on
// (cmd/merge-window, MERGE_WINDOW_LISTEN's default).
const dispatchMergeWindowPort = 8780

// dispatchMergeWindowGitDir is where the worker keeps its clones (MERGE_WINDOW_GIT_DIR's default).
const dispatchMergeWindowGitDir = "/var/lib/merge-window"

// dispatchMergeWindowName is the worker's Deployment, Service and NetworkPolicy, and its pods'
// app label: <hostname>-merge-window, beside the listener's <hostname>-listener.
func dispatchMergeWindowName(s dispatchSettings) string {
	return s.hostname + "-merge-window"
}

// dispatchMergeWindowURL is the address the app calls the worker at, its
// DISPATCH_MERGE_WINDOW_WORKER_URL.
func dispatchMergeWindowURL(s dispatchSettings) string {
	return "http://" + clusterLocal(dispatchMergeWindowName(s), s.namespace) + ":" + strconv.Itoa(dispatchMergeWindowPort)
}

// dispatchMergeWindowPod is the worker's pod: the image's own non-root user, no account token,
// no Dispatch secret and no writable path but its clones. The clones live on a generic ephemeral
// volume of 20 GiB, created and deleted with the pod, because Autopilot rejects a pod whose
// ephemeral storage, an emptyDir's included, is over 10 GiB (autopilotPodMaxEphemeralStorage).
func dispatchMergeWindowPod(image string) corev1.PodSpecArgs {
	probe := &corev1.ProbeArgs{HttpGet: &corev1.HTTPGetActionArgs{Path: pulumi.String("/livez"), Port: pulumi.Int(dispatchMergeWindowPort)}}
	return corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext: &corev1.PodSecurityContextArgs{
			RunAsUser: pulumi.Int(10001), RunAsGroup: pulumi.Int(10001), FsGroup: pulumi.Int(10001), RunAsNonRoot: pulumi.Bool(true),
			SeccompProfile: &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")},
		},
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("merge-window"), Image: pulumi.String(image), Resources: sizedResources("2", "4Gi", "1Gi"),
			Ports:         corev1.ContainerPortArray{corev1.ContainerPortArgs{ContainerPort: pulumi.Int(dispatchMergeWindowPort)}},
			LivenessProbe: probe, ReadinessProbe: probe,
			VolumeMounts: corev1.VolumeMountArray{corev1.VolumeMountArgs{Name: pulumi.String("git"), MountPath: pulumi.String(dispatchMergeWindowGitDir)}},
			SecurityContext: &corev1.SecurityContextArgs{
				AllowPrivilegeEscalation: pulumi.Bool(false), ReadOnlyRootFilesystem: pulumi.Bool(true),
				Capabilities: &corev1.CapabilitiesArgs{Drop: pulumi.StringArray{pulumi.String("ALL")}},
			},
		}},
		Volumes: corev1.VolumeArray{corev1.VolumeArgs{Name: pulumi.String("git"), Ephemeral: &corev1.EphemeralVolumeSourceArgs{
			VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplateArgs{Spec: corev1.PersistentVolumeClaimSpecArgs{
				AccessModes: pulumi.StringArray{pulumi.String("ReadWriteOnce")},
				Resources:   &corev1.VolumeResourceRequirementsArgs{Requests: pulumi.StringMap{"storage": pulumi.String("20Gi")}},
			}},
		}}},
	}
}
