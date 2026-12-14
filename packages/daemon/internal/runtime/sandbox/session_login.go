package sandbox

import (
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) PodSessionLogin(loc runtime.SandboxLocator) privacy.Login {
	if r.pods == nil || loc.Namespace != r.namespace || loc.Name == "" || loc.PodUID == "" {
		return privacy.LoginUnknown
	}
	pod := r.storedPod(loc.Name)
	if pod == nil || string(pod.UID) != loc.PodUID || pod.Labels[labelProject] != r.project || pod.DeletionTimestamp != nil {
		return privacy.LoginUnknown
	}
	return podSessionLogin(&pod.Spec)
}

func podSessionLogin(spec *corev1.PodSpec) privacy.Login {
	private, public := false, false
	evidence := false
	for i := range spec.Volumes {
		volume := &spec.Volumes[i]
		if volume.Name == privateSessionVolume {
			evidence = true
		}
		if volume.Name == providersVolume && volume.Secret != nil {
			for _, item := range volume.Secret.Items {
				evidence = evidence || item.Path == ompsessions.DSNFileName
			}
		}
	}
	for i := range spec.Containers {
		container := &spec.Containers[i]
		proxyFlags := 0
		for _, name := range sessionProxyFlagNames {
			if value, ok := flagValue(container.Command, name); ok && value != "" {
				proxyFlags++
			}
		}
		if proxyFlags != 0 && proxyFlags != len(sessionProxyFlagNames) {
			return privacy.LoginUnknown
		}
		public = public || proxyFlags == len(sessionProxyFlagNames)
		for j := range container.VolumeMounts {
			mount := &container.VolumeMounts[j]
			for k := range spec.Volumes {
				volume := &spec.Volumes[k]
				if mount.Name != volume.Name {
					continue
				}
				if volume.Name == privateSessionVolume {
					csi := volume.CSI
					if csi == nil || csi.Driver != "secrets-store-gke.csi.k8s.io" || csi.ReadOnly == nil || !*csi.ReadOnly || csi.VolumeAttributes["secretProviderClass"] == "" || !mount.ReadOnly || mount.MountPath == "" {
						return privacy.LoginUnknown
					}
					private = true
				}
				if volume.Name == providersVolume && volume.Secret != nil {
					for _, item := range volume.Secret.Items {
						public = public || item.Path == ompsessions.DSNFileName
					}
				}
			}
		}
	}
	if private && !public {
		return privacy.LoginPrivate
	}
	if public && !private {
		return privacy.LoginPublic
	}
	if !evidence && len(spec.Containers) == 1 {
		container := &spec.Containers[0]
		if container.Name == cacheContainer && len(container.Command) > 2 && container.Command[1] == "workspace-init" && container.Command[2] == "cache" {
			return privacy.LoginNone
		}
	}
	return privacy.LoginUnknown
}
