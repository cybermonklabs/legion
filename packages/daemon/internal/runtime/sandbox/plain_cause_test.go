package sandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func rolesReservation() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("6Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("19Gi"), corev1.ResourceEphemeralStorage: resource.MustParse("80Gi")},
	}
}

func reservedIssuePod(t *testing.T, reservation corev1.ResourceRequirements) *rig {
	t.Helper()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	pod := podObject(name, recorded, sandboxUID, labels, runningStatus())
	pod.Spec.Containers = []corev1.Container{{Name: runtime.IssuePodContainer, Resources: reservation}}
	return newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), pod}, withoutController())
}

func bytesOf(quantity string) int64 {
	q := resource.MustParse(quantity)
	return q.Value()
}

func (g *rig) leaveTheStore() {
	g.t.Helper()
	name := SandboxName(workerToken)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		g.t.Fatal(err)
	}
	g.eventually("the pod store to drop the deleted pod", func() bool { return g.r.storedPod(name) == nil })
}

func TestPlainCauseAnEvictionWithNoDisruptionTargetIsMarkedWithTheCauseItsMessageNames(t *testing.T) {
	t.Parallel()
	checkSelfEvictions(t, []selfEviction{
		{name: "the pod's own limit", message: "Pod ephemeral local storage usage exceeds the total limit of containers 10Gi. ",
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("10Gi")}, words: evictedForItsOwnUse},
		{name: "a container's limit", message: `Container roles exceeded its local ephemeral storage limit "40Gi". `,
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("40Gi")}},
		{name: "an emptyDir's sizeLimit", message: `Usage of EmptyDir volume "role-homes" exceeds the limit "4Gi". `,
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("4Gi")}},
		{name: "a limit sentence whose limit does not parse, read from the spec",
			message: `Container roles exceeded its local ephemeral storage limit "unreadable". `,
			want:    runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("80Gi")}},
		{name: "a node disk-pressure sentence with no container over its request gets no cause", message: lowOnDisk, words: evictedForItsOwnUse},
		{name: "a node's refusal at admission", message: "The node had condition: [DiskPressure]. ", words: evictedForItsOwnUse},
		{name: "a node memory-pressure message naming this pod's container over its request",
			message: lowOnMemory + rolesOverMemoryRequest,
			want: runtime.DeathCause{Kind: runtime.DeathMemoryRequest, Container: runtime.IssuePodContainer,
				Use: bytesOf("9437188Ki"), Request: bytesOf("8Gi")},
			words: evictedOverRequest[runtime.DeathMemoryRequest]},
		{name: "a node disk-pressure message naming this pod's container over its request",
			message: lowOnDisk + rolesOverDiskRequest,
			want: runtime.DeathCause{Kind: runtime.DeathDiskRequest, Container: runtime.IssuePodContainer,
				Use: bytesOf("7Gi"), Request: bytesOf("6Gi")},
			words: evictedOverRequest[runtime.DeathDiskRequest]},
		{name: "a message naming over its request a container that is not this pod's",
			message: lowOnDisk + "Container planner was using 12Gi, request is 1Gi, has larger consumption of ephemeral-storage. "},
	})
}

func TestPGDiskADiskLimitEvictionCarriesWhetherTheLimitCountedTheTestDatabase(t *testing.T) {
	t.Parallel()
	const podLimit = "Pod ephemeral local storage usage exceeds the total limit of containers 10Gi. "
	roleHomes := corev1.Volume{Name: roleHomesVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	inEmptyDir := corev1.Volume{Name: testPGVolume, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	onItsOwnDisk := corev1.Volume{Name: testPGVolume, VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{
		VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("20Gi")}},
		}},
	}}}
	checkSelfEvictions(t, []selfEviction{
		{name: "the test database in an emptyDir", message: podLimit, volumes: []corev1.Volume{roleHomes, inEmptyDir},
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("10Gi"), TestDatabaseCounted: true}},
		{name: "the test database in an emptyDir, the limit read from the spec",
			message: `Container roles exceeded its local ephemeral storage limit "unreadable". `, volumes: []corev1.Volume{roleHomes, inEmptyDir},
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("80Gi"), TestDatabaseCounted: true}},
		{name: "the test database on a disk of its own", message: podLimit, volumes: []corev1.Volume{roleHomes, onItsOwnDisk},
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("10Gi")}},
		{name: "no test database", message: podLimit, volumes: []corev1.Volume{roleHomes},
			want: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: bytesOf("10Gi")}},
	})
}

type selfEviction struct {
	name, message string
	volumes       []corev1.Volume
	want          runtime.DeathCause
	words         string
}

func checkSelfEvictions(t *testing.T, cases []selfEviction) {
	t.Helper()
	for _, tc := range cases {
		for _, gone := range []bool{false, true} {
			name := tc.name
			if gone {
				name += ", the pod gone from the store"
			}
			t.Run(name, func(t *testing.T) {
				g := reservedIssuePod(t, rolesReservation())
				status := endedPodStatus(evictedReason)
				status.Message = tc.message
				g.update(g.pod(SandboxName(workerToken)), func(p *corev1.Pod) {
					p.Spec.Volumes = append(p.Spec.Volumes, tc.volumes...)
					p.Status = status
				})
				if end := g.awaitEndReadingRecord(recorded); tc.words != "" && end.words != tc.words {
					t.Fatalf("read the end in the words %q, want %q", end.words, tc.words)
				}
				if gone {
					g.leaveTheStore()
				}

				obs := g.observed(rolesLocator(workerToken, recorded))

				if obs.Kind != runtime.Gone || obs.EndReading != "" || obs.Cause != tc.want {
					t.Fatalf("observed %s EndReading=%q Cause=%+v (%s), want Gone read neither way with the cause %+v",
						obs.Kind, obs.EndReading, obs.Cause, obs.Detail, tc.want)
				}
			})
		}
	}
}

func TestPlainCauseAnOOMKilledRolesContainerCarriesItsMemoryLimit(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	memoryLimit := runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: bytesOf("19Gi")}
	for _, tc := range []struct {
		name     string
		status   corev1.PodStatus
		launcher *shimwire.LauncherState
		want     runtime.DeathCause
	}{
		{name: "the container ended OOMKilled",
			status: oneContainerStatus(corev1.PodRunning, endedContainer(runtime.IssuePodContainer, outOfMemoryEnd)), want: memoryLimit},
		{name: "the pod ended with its container OOMKilled",
			status: oneContainerStatus(corev1.PodFailed, endedContainer(runtime.IssuePodContainer, outOfMemoryEnd)), want: memoryLimit},
		{name: "the kubelet restarted it and the role's launcher reports no child",
			status:   oneContainerStatus(corev1.PodRunning, restartedContainer(runtime.IssuePodContainer, outOfMemoryEnd)),
			launcher: &shimwire.LauncherState{}, want: memoryLimit},
		{name: "the container ended with reason Error",
			status: oneContainerStatus(corev1.PodRunning, endedContainer(runtime.IssuePodContainer, erroredEnd))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := reservedIssuePod(t, rolesReservation())
			g.editPod(name, "the pod store to see "+tc.name, func(p *corev1.Pod) { p.Status = tc.status })
			if tc.launcher != nil {
				g.reportLauncher(workerToken, *tc.launcher)
			}

			obs := g.observed(rolesLocator(workerToken, recorded))

			if obs.Kind != runtime.Gone || obs.Cause != tc.want {
				t.Fatalf("observed %s Cause=%+v (%s), want Gone with the cause %+v", obs.Kind, obs.Cause, obs.Detail, tc.want)
			}
		})
	}
	t.Run("a container the spec gives no memory limit", func(t *testing.T) {
		unlimited := rolesReservation()
		delete(unlimited.Limits, corev1.ResourceMemory)
		g := reservedIssuePod(t, unlimited)
		g.editPod(name, "the pod store to see the ended pod", func(p *corev1.Pod) {
			p.Status = oneContainerStatus(corev1.PodFailed, endedContainer(runtime.IssuePodContainer, outOfMemoryEnd))
		})

		obs := g.observed(rolesLocator(workerToken, recorded))

		if obs.Kind != runtime.Gone || !obs.OutOfMemory || obs.Cause != (runtime.DeathCause{}) {
			t.Fatalf("observed %s OutOfMemory=%t Cause=%+v (%s), want Gone marked out of memory with no cause: there is no limit to name",
				obs.Kind, obs.OutOfMemory, obs.Cause, obs.Detail)
		}
	})
}

const lowOnMemory = "The node was low on resource: memory. Threshold quantity: 100Mi, available: 59860Ki. "

const lowOnDisk = "The node was low on resource: ephemeral-storage. Threshold quantity: 10Gi, available: 3Gi. "

const (
	rolesOverMemoryRequest = "Container roles was using 9437188Ki, request is 8Gi, has larger consumption of memory. "
	rolesOverDiskRequest   = "Container roles was using 7Gi, request is 6Gi, has larger consumption of ephemeral-storage. "
)

func TestPlainCauseANodePressureEvictionNamingThisPodsContainerIsItsOwnUse(t *testing.T) {
	t.Parallel()
	const act = "the daemon suspended the pod's sandbox to close or release its issue"
	ownMemory := runtime.DeathCause{Kind: runtime.DeathMemoryRequest, Container: runtime.IssuePodContainer,
		Use: bytesOf("9437188Ki"), Request: bytesOf("8Gi")}
	ownDisk := runtime.DeathCause{Kind: runtime.DeathDiskRequest, Container: runtime.IssuePodContainer,
		Use: bytesOf("7Gi"), Request: bytesOf("6Gi")}
	for _, tc := range []struct {
		name, message string
		intended      bool
		gone          bool
		reading       runtime.PodEndReading
		want          runtime.DeathCause
	}{
		{name: "the message names this pod's container over its memory request",
			message: lowOnMemory + rolesOverMemoryRequest, want: ownMemory},
		{name: "the same for memory, the pod gone from the store", gone: true,
			message: lowOnMemory + rolesOverMemoryRequest, want: ownMemory},
		{name: "the message names a container that is not this pod's over its memory request",
			message: lowOnMemory + "Container planner was using 16082620Ki, request is 768Mi, has larger consumption of memory. ",
			reading: runtime.PodEndNotOurs},
		{name: "the memory message names no container", message: lowOnMemory, reading: runtime.PodEndNotOurs},
		{name: "the daemon was ending the pod", intended: true, reading: runtime.PodEndOurs,
			message: lowOnMemory + rolesOverMemoryRequest},
		{name: "the message names this pod's container over its ephemeral-storage request",
			message: lowOnDisk + rolesOverDiskRequest, want: ownDisk},
		{name: "the same for disk, the pod gone from the store", gone: true,
			message: lowOnDisk + rolesOverDiskRequest, want: ownDisk},
		{name: "the message names a container that is not this pod's over its ephemeral-storage request",
			message: lowOnDisk + "Container planner was using 12Gi, request is 1Gi, has larger consumption of ephemeral-storage. ",
			reading: runtime.PodEndNotOurs},
		{name: "the pod's disk use was in an emptyDir, which names no container", message: lowOnDisk, reading: runtime.PodEndNotOurs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := reservedIssuePod(t, rolesReservation())
			if tc.intended {
				g.r.meanToEndPod(recorded, act)
			}
			status := endedPodStatus(evictedReason, disruptionTarget("TerminationByKubelet"))
			status.Message = tc.message
			g.update(g.pod(SandboxName(workerToken)), func(p *corev1.Pod) { p.Status = status })
			if end := g.awaitEndReadingRecord(recorded); end.reading != tc.reading {
				t.Fatalf("read %+v of the evicted pod, want the reading %q", end, tc.reading)
			}
			if tc.gone {
				g.leaveTheStore()
			}

			obs := g.observed(rolesLocator(workerToken, recorded))

			if obs.Kind != runtime.Gone || obs.EndReading != tc.reading || obs.Cause != tc.want {
				t.Fatalf("observed %s EndReading=%q Cause=%+v (%s), want Gone EndReading=%q with the cause %+v",
					obs.Kind, obs.EndReading, obs.Cause, obs.Detail, tc.reading, tc.want)
			}
		})
	}
}
