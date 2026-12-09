package sandbox

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestLaunchOverlaysUsesNewPodConfigurationWithoutARetainedLivePod(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"absent", "released kept volume", "ended", "unowned"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			configured := func(current bool) func(*Options) {
				return func(o *Options) {
					keptVolumes(SandboxMicroVM)(o)
					operatorTells(o, sharedOverlay)
					mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
					mountOverlay(o, "role-tester", testerOverlay, "tester.yml")
					o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
					if current {
						operatorTells(o, projectOverlay, sharedOverlay)
						mountOverlay(o, "operator-project", projectOverlay, "project.yml")
						mountOverlay(o, "arm-alpha", armOverlay, "alpha.yml")
						o.ExperimentVariants = alphaArms()
					}
				}
			}
			g := newRig(t, nil, withWaitsToTheDeadline(), withOptions(configured(state == "absent")))
			spec := workerSpec(t)
			var loc runtime.Locator
			if state != "absent" {
				loc = g.spawn(spec)
				r2 := restartedOver(t, g, loc, configured(true))
				switch state {
				case "released kept volume":
					if released, err := r2.ReleaseIssue(g.ctx, testTree, testTree, authorized, nil); err != nil || !released {
						t.Fatalf("ReleaseIssue = %t, %v, want the pod released", released, err)
					}
					g.eventually("the overlay reader to see the released Sandbox without a pod", func() bool {
						v, err := r2.view(loc.Sandbox.Name)
						return err == nil && v.sandbox != nil && v.sandbox.mode() == modeSuspended && v.pod == nil
					})
				case "ended":
					g.editPod(loc.Sandbox.Name, "the pod store to see the ended pod", func(p *corev1.Pod) {
						p.Status.Phase = corev1.PodFailed
					})
				case "unowned":
					g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) { p.OwnerReferences[0].UID = "another-sandbox" })
					g.eventually("the overlay reader to see the same-named unowned pod", func() bool {
						v, err := r2.view(loc.Sandbox.Name)
						return err == nil && v.pod == nil && v.stranger != nil
					})
				}
			}
			spec.Variants = alphaArms()[:1]
			got, err := g.r.LaunchOverlays(g.ctx, spec.Claim, spec.Role, spec.Variants)
			want := []string{projectOverlay, sharedOverlay, testerOverlay, armOverlay}
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("LaunchOverlays with %s pod = %q, %v, want new-pod list %q", state, got, err, want)
			}
			if state == "unowned" {
				return
			}
			if state == "absent" {
				g.spawn(spec)
			} else {
				g.relaunchOnNewPod(loc, &spec)
			}
			if told := startEnv(lastStart(t, g, spec.Claim))["PI_CONFIG_FILES"]; told != strings.Join(got, ":") {
				t.Errorf("new launch PI_CONFIG_FILES = %q, want queried list %q", told, got)
			}
		})
	}
}

func TestLaunchOverlaysUsesNewPodConfigurationForASuspendedSandboxWithItsOldPodStillPresent(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline(), withOptions(func(o *Options) {
		operatorTells(o, sharedOverlay)
	}))
	loc := g.spawn(workerSpec(t))
	g2, _ := g.suspendedCopy(loc.Sandbox.Name, withWaitsToTheDeadline(), withOptions(func(o *Options) {
		operatorTells(o, projectOverlay)
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
	}))
	if v, err := g2.r.view(loc.Sandbox.Name); err != nil || v.pod == nil || v.sandbox == nil || v.sandbox.mode() != modeSuspended {
		t.Fatalf("suspended view = %+v, %v, want the old owned pod still present", v, err)
	}
	got, err := g2.r.LaunchOverlays(g2.ctx, workerToken, claim.RoleTester, nil)
	if want := []string{projectOverlay, testerOverlay}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("LaunchOverlays = %q, %v, want the new-pod list %q, not the suspended pod's record", got, err, want)
	}
}

func TestLaunchOverlaysOnlyReadsTheRetainedPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline(), withOptions(func(o *Options) {
		operatorTells(o, sharedOverlay)
		mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
	}))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	start := lastStart(t, g, spec.Claim)
	// The rig's controller and launchers can replace the claim's Sandbox or pod in the stores at any
	// moment. A try during which either pointer changed cannot tell which object LaunchOverlays
	// read, so it tries again. A try during which neither changed had LaunchOverlays read those very
	// objects (the test holds them, so no replacement can take their address), and each must still
	// equal its copy.
	g.eventually("a LaunchOverlays call during which neither store replaced the claim's Sandbox or pod", func() bool {
		object, err := g.r.storedObject(loc.Sandbox.Name)
		pod := g.r.storedPod(loc.Sandbox.Name)
		if err != nil || object == nil || pod == nil {
			t.Fatalf("cached Sandbox = %+v, %v, pod = %+v, want both cached", object, err, pod)
		}
		objectCopy, podCopy := object.DeepCopy(), pod.DeepCopy()
		g.clearActions()
		got, err := g.r.LaunchOverlays(g.ctx, spec.Claim, spec.Role, spec.Variants)
		if err != nil || !slices.Equal(got, []string{sharedOverlay}) {
			t.Fatalf("LaunchOverlays = %q, %v, want the recorded shared overlay", got, err)
		}
		if actions := g.requests(); len(actions) != 0 {
			t.Fatalf("LaunchOverlays sent API requests: %+v", actions)
		}
		objectNow, err := g.r.storedObject(loc.Sandbox.Name)
		if err != nil {
			t.Fatal(err)
		}
		if objectNow != object || g.r.storedPod(loc.Sandbox.Name) != pod {
			return false
		}
		if !reflect.DeepEqual(objectCopy, object) {
			t.Fatalf("LaunchOverlays changed its informer view of the Sandbox: before %+v, after %+v", objectCopy, object)
		}
		if !reflect.DeepEqual(podCopy, pod) {
			t.Fatalf("LaunchOverlays changed its informer view of the pod: before %+v, after %+v", podCopy, pod)
		}
		return true
	})
	if next := lastStart(t, g, spec.Claim); !reflect.DeepEqual(start, next) {
		t.Errorf("LaunchOverlays changed the launcher's start: before %+v, after %+v", start, next)
	}
}

func TestLaunchOverlaysRefusesFailedFeedsAndUnreadableRetainedTemplates(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"sandbox feed", "pod feed", "sandbox decoding", "role template"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withWaitsToTheDeadline())
			spec := workerSpec(t)
			loc := g.spawn(spec)
			switch failure {
			case "sandbox feed":
				g.r.sandboxFeed.record(errors.New("the API server refuses the Sandbox watch"), g.r.now())
			case "pod feed":
				g.r.podFeed.record(errors.New("the API server refuses the pod watch"), g.r.now())
			case "sandbox decoding":
				object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, loc.Sandbox.Name)
				if err != nil {
					t.Fatal(err)
				}
				bad := object.(*unstructured.Unstructured).DeepCopy()
				if err := unstructured.SetNestedField(bad.Object, int64(7), "spec", "operatingMode"); err != nil {
					t.Fatal(err)
				}
				if err := g.dyn.Tracker().Update(sandboxGVR, bad, testNamespace); err != nil {
					t.Fatal(err)
				}
				g.eventually("the overlay reader to see the undecodable Sandbox", func() bool {
					_, err := g.r.storedSandbox(loc.Sandbox.Name)
					return err != nil
				})
			case "role template":
				forgetPodContainers(t, g, g.r, loc.Sandbox.Name)
			}
			start := lastStart(t, g, spec.Claim)
			g.clearActions()
			if got, err := g.r.LaunchOverlays(g.ctx, spec.Claim, spec.Role, spec.Variants); err == nil || got != nil {
				t.Errorf("LaunchOverlays after %s failure = %q, %v, want no list and an error", failure, got, err)
			}
			if actions := g.writes(); len(actions) != 0 {
				t.Errorf("failed query changed the cluster: %+v", actions)
			}
			if next := lastStart(t, g, spec.Claim); !reflect.DeepEqual(start, next) {
				t.Errorf("failed query sent a new launch: before %+v, after %+v", start, next)
			}
		})
	}
}
