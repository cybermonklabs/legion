package sandbox

import (
	"cmp"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	workDiskPath         = "/work"
	workDiskDevice       = "/dev/work-disk"
	workDiskMountVolume  = "work-mount"
	workDiskStateVolume  = "workdisk-state"
	workDiskStatePath    = "/var/run/workdisk"
	workDiskFormat       = "legion.dev/workdisk-format"
	workDiskLeanDir      = "/work/.legion-lean"
	workDiskMounter      = "workdisk-mount"
	workDiskFill         = "workdisk"
	workDiskSeed         = "workdisk-seed"
	workDiskSeedDeadline = 3 * time.Minute
	workDiskLauncher     = "/usr/local/libexec/legion-workdisk-launcher"
	workDiskSeedTool     = "/usr/local/libexec/legion-seed-lean"
)

const (
	blockWorkProbeName   = "legion-block-work-probe"
	blockWorkProbeScript = `seed=$1; shift; for tool in "$seed" "$1"; do test -x "$tool" || { printf 'the worker image Block work runs has no executable %s\n' "$tool" >&2; exit 1; }; done; exec "$@"`
)

func (l launch) blockWork() *BlockWork {
	if _, issue := l.kind.(issuePod); !issue || l.microVM == nil || l.virtual != nil || l.pool || l.keepsVolume() {
		return nil
	}
	cfg := l.microVM.BlockWork
	if !cfg.selectsIssue(l.spec.Issue) {
		return nil
	}
	return cfg
}

func (cfg *BlockWork) selectsIssue(issue string) bool {
	return cfg != nil && (len(cfg.Issues) == 0 || slices.Contains(cfg.Issues, issue))
}

func (cfg *BlockWork) workerImage(projectImage string) string {
	if cfg == nil {
		return projectImage
	}
	return cmp.Or(cfg.WorkerImage, projectImage)
}

func hasIssueBlockWork(spec *corev1.PodSpec) bool {
	return slices.ContainsFunc(spec.Volumes, func(v corev1.Volume) bool {
		if v.Name != issueVolume || v.Ephemeral == nil || v.Ephemeral.VolumeClaimTemplate == nil {
			return false
		}
		mode := v.Ephemeral.VolumeClaimTemplate.Spec.VolumeMode
		return mode != nil && *mode == corev1.PersistentVolumeBlock
	})
}

func (r *Runtime) blockWorkForLabel(issueLabel string) *BlockWork {
	vm := r.sandboxConfig.MicroVM
	if vm == nil || vm.BlockWork == nil || vm.KeepVolume || r.sandboxConfig.ofIssueLabel(issueLabel) != SandboxMicroVM {
		return nil
	}
	cfg := vm.BlockWork
	if len(cfg.Issues) != 0 && !slices.ContainsFunc(cfg.Issues, func(issue string) bool {
		return labelValue(issue) == issueLabel
	}) {
		return nil
	}
	return cfg
}

func blockWorkImageOtherThan(spec *corev1.PodSpec, image string) *workerImageMismatch {
	for _, c := range spec.Containers {
		if c.Name == (issuePod{}).container() && c.Image != image {
			return &workerImageMismatch{container: c.Name, image: c.Image, expected: image}
		}
	}
	for _, c := range spec.InitContainers {
		if (c.Name == initContainer || c.Name == workDiskSeed) && c.Image != image {
			return &workerImageMismatch{container: c.Name, image: c.Image, expected: image}
		}
	}
	return nil
}

func workDiskSeedAllowance(spec *corev1.PodSpec) time.Duration {
	if slices.ContainsFunc(spec.InitContainers, func(c corev1.Container) bool { return c.Name == workDiskSeed }) {
		return workDiskSeedDeadline
	}
	return 0
}

func workDiskMount(path string, propagation corev1.MountPropagationMode) corev1.VolumeMount {
	return corev1.VolumeMount{Name: workDiskMountVolume, MountPath: path, MountPropagation: &propagation}
}

func workDiskClaimOwnerEnv(name, path string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: path}}}
}

func (r *Runtime) withIssueBlockWork(l launch, cfg *BlockWork, spec *corev1.PodSpec) {
	spec.Volumes = append(spec.Volumes,
		corev1.Volume{Name: workDiskMountVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: new(resource.MustParse("16Mi")),
		}}},
		corev1.Volume{Name: workDiskStateVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			Medium: corev1.StorageMediumMemory, SizeLimit: new(resource.MustParse("1Mi")),
		}}},
	)
	workerImage := cfg.workerImage(r.image)
	for _, c := range []*corev1.Container{&spec.InitContainers[0], &spec.Containers[0]} {
		c.Image = workerImage
		for i, m := range c.VolumeMounts {
			if m.Name == issueVolume && m.MountPath == TreeRoot {
				c.VolumeMounts[i] = workDiskMount(TreeRoot, corev1.MountPropagationHostToContainer)
			}
		}
	}
	checkout := &spec.InitContainers[0]
	checkout.Command = append([]string{"/bin/sh", "-ec",
		`"$@" && date -u +%Y-%m-%dT%H:%M:%S.%NZ > /legion/.legion-workspace-ready`, "workspace-init"}, checkout.Command...)
	main := &spec.Containers[0]
	main.Command = append([]string{workDiskLauncher}, main.Command...)
	main.VolumeMounts = append(main.VolumeMounts, workDiskMount(workDiskPath, corev1.MountPropagationHostToContainer))
	main.Env = slices.DeleteFunc(main.Env, func(e corev1.EnvVar) bool {
		return e.Name == "ELAN_HOME" || e.Name == "LEGION_WORKDISK_RECORD" || e.Name == "LEGION_WORKDISK_POD_UID"
	})
	main.Env = append(main.Env,
		corev1.EnvVar{Name: "ELAN_HOME", Value: workDiskLeanDir + "/elan"},
		corev1.EnvVar{Name: "LEGION_WORKDISK_RECORD", Value: workDiskLeanDir},
		workDiskClaimOwnerEnv("LEGION_WORKDISK_POD_UID", "metadata.uid"),
	)
	mountResources := corev1.ResourceList{
		corev1.ResourceCPU:              resource.MustParse("100m"),
		corev1.ResourceMemory:           resource.MustParse("256Mi"),
		corev1.ResourceEphemeralStorage: resource.MustParse("128Mi"),
	}
	mounter := corev1.Container{
		Name: workDiskMounter, Image: cfg.Image, Command: []string{"/usr/local/bin/workdisk", "issue"},
		Resources: corev1.ResourceRequirements{Requests: mountResources, Limits: mountResources.DeepCopy()},
		SecurityContext: &corev1.SecurityContext{
			Privileged: new(true), RunAsUser: new(int64(0)), RunAsGroup: new(int64(0)), RunAsNonRoot: new(false),
		},
		Env: []corev1.EnvVar{
			workDiskClaimOwnerEnv("WORKDISK_FORMAT", "metadata.annotations['"+workDiskFormat+"']"),
			workDiskClaimOwnerEnv("WORKDISK_POD_UID", "metadata.uid"),
		},
		VolumeDevices: []corev1.VolumeDevice{{Name: issueVolume, DevicePath: workDiskDevice}},
		VolumeMounts: []corev1.VolumeMount{
			workDiskMount(workDiskPath, corev1.MountPropagationBidirectional),
			{Name: workDiskStateVolume, MountPath: workDiskStatePath},
		},
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
	fillResources := corev1.ResourceList{
		corev1.ResourceCPU:              resource.MustParse("50m"),
		corev1.ResourceMemory:           resource.MustParse("64Mi"),
		corev1.ResourceEphemeralStorage: resource.MustParse("64Mi"),
	}
	fill := corev1.Container{
		Name: workDiskFill, Image: cfg.Image, Command: []string{"/usr/local/bin/workdisk", "fill"},
		RestartPolicy:            new(corev1.ContainerRestartPolicyAlways),
		Resources:                corev1.ResourceRequirements{Requests: fillResources, Limits: fillResources.DeepCopy()},
		SecurityContext:          restrictedContainer(),
		Env:                      []corev1.EnvVar{workDiskClaimOwnerEnv("WORKDISK_POD_UID", "metadata.uid")},
		VolumeMounts:             []corev1.VolumeMount{workDiskMount(workDiskPath, corev1.MountPropagationHostToContainer)},
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
	seed := corev1.Container{
		Name: workDiskSeed, Image: workerImage, Command: []string{workDiskSeedTool},
		Env: []corev1.EnvVar{
			workDiskClaimOwnerEnv("LEGION_WORKDISK_POD_UID", "metadata.uid"),
			{Name: "LEGION_ISSUE", Value: l.spec.Issue},
		},
		VolumeMounts: []corev1.VolumeMount{
			workDiskMount(workDiskPath, corev1.MountPropagationHostToContainer),
			workDiskMount(TreeRoot, corev1.MountPropagationHostToContainer),
		},
		Resources: l.kind.resources(r), SecurityContext: restrictedContainer(),
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
	}
	spec.InitContainers = slices.Concat([]corev1.Container{mounter, fill}, spec.InitContainers, []corev1.Container{seed})
	*spec.TerminationGracePeriodSeconds += 30
}
