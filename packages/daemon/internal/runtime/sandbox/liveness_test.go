package sandbox

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// An issue pod's roles container carries the launcher's liveness probe: an exec of `legion
// launcher alive` over the heartbeat the launcher keeps under the role homes volume, which fails
// once the heartbeat is a minute old, every thirty seconds, three failures in a row before the
// kubelet restarts the container, and an exec that has not answered in ten seconds counted as a
// failure. Every role's launch of the pod renders the same probe. The controller's pod carries
// none: its launcher keeps no heartbeat in the single-role form.
func TestTheRolesContainerCarriesTheLaunchersLivenessProbe(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{r.tools.Legion, "launcher", "alive", "--heartbeat", RoleHomesDir + "/" + launcher.HeartbeatFile, "--max-age", "1m0s"}
	for _, spec := range []runtime.SpawnSpec{rootSpec(t), workerSpec(t), childSpec(t)} {
		l := launchOf(t, r, spec)
		probe := containerNamed(t, r.podTemplate(l).Spec, runtime.IssuePodContainer).LivenessProbe
		switch {
		case probe == nil || probe.Exec == nil:
			t.Fatalf("%s's launch renders the roles container's liveness probe %+v, want an exec of %q", spec.Role, probe, want)
		case !slices.Equal(probe.Exec.Command, want):
			t.Errorf("%s's launch probes with %q, want %q", spec.Role, probe.Exec.Command, want)
		case probe.PeriodSeconds != 30 || probe.TimeoutSeconds != 10 || probe.FailureThreshold != 3:
			t.Errorf("%s's launch probes every %ds with a timeout of %ds and %d failures, want every 30s, 10s and 3",
				spec.Role, probe.PeriodSeconds, probe.TimeoutSeconds, probe.FailureThreshold)
		}
	}
	controller := r.podTemplate(launchOf(t, r, controllerSpec(t))).Spec
	for _, c := range slices.Concat(controller.InitContainers, controller.Containers) {
		if c.LivenessProbe != nil {
			t.Errorf("the controller's pod's container %s carries the liveness probe %+v, want none", c.Name, c.LivenessProbe)
		}
	}
}

// The probe opens no update round over the pods running when it arrives: a pod an earlier release
// built — its template and its live spec without the probe, its template recording that release's
// shape — reads no drift against a runtime whose pods carry it, since a running pod cannot be given
// a probe and the next pod of the issue carries it anyway.
func TestAPodBuiltBeforeTheLivenessProbeReadsNoDrift(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(shapedOptions))
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	unprobed := func(spec *corev1.PodSpec) bool {
		dropped := false
		for i := range spec.Containers {
			dropped = dropped || spec.Containers[i].LivenessProbe != nil
			spec.Containers[i].LivenessProbe = nil
		}
		return dropped
	}
	s := g.sandbox(name)
	if !unprobed(&s.Spec.PodTemplate.Spec) {
		t.Fatalf("the template of %s carries no liveness probe to take away", name)
	}
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.update(g.pod(name), func(p *corev1.Pod) { unprobed(&p.Spec) })
	holdPodShape(t, g, g.r, name, shapedGVisorShape)
	g.eventually("the stores to hold "+name+" built without the probe", func() bool {
		stored, err := g.r.storedSandbox(name)
		pod := g.r.storedPod(name)
		return err == nil && stored != nil && pod != nil && !unprobed(&stored.Spec.PodTemplate.Spec) && !unprobed(pod.Spec.DeepCopy())
	})
	if drifted := driftOf(t, g, g.r, loc); len(drifted) > 0 {
		t.Errorf("PodDrift = %q of a pod built before the liveness probe, want nothing", drifted)
	}
}
