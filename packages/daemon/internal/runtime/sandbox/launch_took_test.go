package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const tookCommit = "f2f134541b30dfa5160a5d1ce5e17b76c967c661"

var oneCommitRead = shimwire.WorkspaceWorkResult{OK: true, Head: "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d", Count: 1, Commits: []string{tookCommit}}

type tookLaunches struct {
	mu    sync.Mutex
	taken []runtime.TakenPod
}

func (l *tookLaunches) record(_ context.Context, taken runtime.TakenPod) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taken = append(l.taken, taken)
}

func (l *tookLaunches) all() []runtime.TakenPod {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.taken)
}

func (l *tookLaunches) want(t *testing.T, want runtime.TakenPod, why string) {
	t.Helper()
	taken := l.all()
	if len(taken) != 1 {
		t.Fatalf("the daemon was handed %d replacements %+v, want the one this launch made", len(taken), taken)
	}
	got := taken[0]
	if got.Operation == "" || got.Why == "" || !strings.Contains(got.Why, why) {
		t.Fatalf("the daemon was handed %+v, want an operation and a reason naming %q", got, why)
	}
	got.Operation, got.Why = "", ""
	if got != want {
		t.Fatalf("the daemon was handed %+v, want %+v", got, want)
	}
}

func takenBy(token claim.Token, pod string, act runtime.RecordedAct, repo string) runtime.TakenPod {
	return runtime.TakenPod{Claim: token, Issue: testTree, PodUID: pod, Act: act, Repository: repo}
}

func TestALaunchThatReplacesAPodWhoseStreamMovedSaysWhatItTook(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatal("the reviewer did not start alongside the tester")
	}
	r2 := restartedOver(t, g, loc, func(o *Options) {
		moveStream(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, reviewer.Sandbox.Generation)
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose launchers dial a stream this daemon does not serve", loc.Sandbox.PodUID)
	}
	took.want(t, takenBy(workerToken, loc.Sandbox.PodUID, runtime.PodAct(loc.Sandbox.PodUID), workerSpec(t).Repository.String()), "")
}

func TestNativeTaskRechecksReplacementAfterRecordingTheTake(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unchanged", "pod became running", "sandbox changed", "sandbox changed at write"} {
		t.Run(change, func(t *testing.T) {
			g := newRig(t, nil)
			spec := workerSpec(t)
			original := g.spawn(spec)
			name := original.Sandbox.Name
			g.editPod(name, "the original pod to be waiting for its node", notReadyToStart(*g.now.Load()))
			g.advance(2 * g.r.bootTimeout)

			var takes int
			g.r.launchTakes = func(_ context.Context, take runtime.TakenPod) error {
				takes++
				if take.PodUID != original.Sandbox.PodUID {
					t.Fatalf("the take named %s, want the original Pod %s", take.PodUID, original.Sandbox.PodUID)
				}
				switch change {
				case "pod became running":
					g.update(g.pod(name), func(pod *corev1.Pod) {
						pod.Status = runningStatusOf(pod.Spec)
						pod.ResourceVersion = nextRigVersion()
					})
				case "sandbox changed":
					object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
					if err != nil {
						return err
					}
					s := object.(*unstructured.Unstructured).DeepCopy()
					if err := unstructured.SetNestedField(s.Object, true, "spec", "service"); err != nil {
						return err
					}
					s.SetResourceVersion(nextRigVersion())
					return g.dyn.Tracker().Update(sandboxGVR, s, testNamespace)
				}
				return nil
			}
			suspend := errors.New("the launch attempted to suspend its judged Sandbox")
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := a.(k8stesting.PatchAction)
				if patch.GetName() == name && modePatched(t, string(patch.GetPatch()), modeSuspended) {
					if change == "sandbox changed at write" {
						object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
						if err != nil {
							return true, nil, err
						}
						current := object.(*unstructured.Unstructured).DeepCopy()
						version := current.GetResourceVersion()
						current.SetResourceVersion(nextRigVersion())
						if err := g.dyn.Tracker().Update(sandboxGVR, current, testNamespace); err != nil {
							return true, nil, err
						}
						var submitted string
						switch patch.GetPatchType() {
						case types.JSONPatchType:
							var ops []jsonPatchOp
							if err := json.Unmarshal(patch.GetPatch(), &ops); err != nil {
								return true, nil, err
							}
							for _, op := range ops {
								if op.Op == "test" && op.Path == "/metadata/resourceVersion" {
									submitted, _ = op.Value.(string)
								}
							}
						case types.MergePatchType:
							var body struct{ Metadata metav1.ObjectMeta }
							if err := json.Unmarshal(patch.GetPatch(), &body); err != nil {
								return true, nil, err
							}
							submitted = body.Metadata.ResourceVersion
						}
						if version == "" || submitted != version {
							return true, nil, suspend
						}
						return true, nil, apierrors.NewConflict(sandboxGVR.GroupResource(), name, errors.New("the judged revision changed"))
					}
					return true, nil, suspend
				}
				return false, nil, nil
			})
			spec = nextGeneration(spec, 2)
			spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
				t.Error("the replacement check reached task preparation")
				return nil
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if takes != 1 {
				t.Fatalf("the launch reached %d take callbacks, want one before reporting %v", takes, err)
			}
			want := runtime.ErrTaskPodHeld
			if change == "unchanged" {
				want = suspend
			}
			if !errors.Is(err, want) {
				t.Fatalf("replace after %s: %v, want %v", change, err, want)
			}
		})
	}
}

func TestFirstNativeTaskStartRechecksItsSandboxAndPod(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"controller reports suspension", "controller creates a pod"} {
		t.Run(change, func(t *testing.T) {
			spec := workerSpec(t)
			name := SandboxName(spec.Claim)
			createsPod := change == "controller creates a pod"
			var objects []k8sruntime.Object
			if createsPod {
				objects = append(objects, sandboxObject(t, name, "uid-running", modeRunning, claimLabels(spec.Role)))
			}
			var g *rig
			var reads int
			var podUID types.UID
			var reported string
			g = newRig(t, objects, withoutController(), withPodReads(func(ctx context.Context, read string) error {
				if read != name {
					return nil
				}
				reads++
				switch {
				case reads <= 2 && g.pod(name) != nil:
					t.Fatal("the launch did not judge an empty Sandbox")
				case reads == 2 && !createsPod:
					s := g.sandbox(name)
					if s == nil || s.mode() != modeSuspended || len(s.Status.Conditions) != 0 {
						t.Fatalf("first start did not create a suspended Sandbox without status: %+v", s)
					}
					s.Status.Conditions = []metav1.Condition{{Type: conditionSuspended, Status: metav1.ConditionTrue,
						ObservedGeneration: s.Generation, LastTransitionTime: metav1.NewTime(rigNow), Reason: "PodTerminated"}}
					object, err := encodeSandbox(*s)
					if err != nil {
						return err
					}
					object.SetResourceVersion(nextRigVersion())
					updated, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).UpdateStatus(ctx, object, metav1.UpdateOptions{})
					if err != nil {
						return err
					}
					reported = updated.GetResourceVersion()
					if reported == s.ResourceVersion || updated.GetGeneration() != s.Generation {
						t.Fatalf("status update: resource version %s to %s, generation %d to %d", s.ResourceVersion, reported, s.Generation, updated.GetGeneration())
					}
					go g.control(g.trackerChanges())
				case reads == 3 && createsPod:
					g.createPod(g.sandbox(name))
					podUID = g.pod(name).UID
				}
				return nil
			}))
			g.launcher(spec.Claim)
			refused := errors.New("the task confirmation refused")
			spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { return refused }
			_, err := g.r.Spawn(g.ctx, spec)
			if createsPod {
				if podUID == "" || !errors.Is(err, runtime.ErrTaskPodHeld) || g.sandbox(name).mode() != modeRunning {
					t.Fatalf("start after pod %q appeared: %v, want the launch held and the Sandbox still running", podUID, err)
				}
				if pod := g.pod(name); pod == nil || pod.UID != podUID || pod.DeletionTimestamp != nil {
					t.Fatalf("the launch did not leave the new pod %s intact: %+v", podUID, pod)
				}
			} else if reported == "" || !errors.Is(err, refused) {
				t.Fatalf("start after status update to %q: %v, want it to reach task confirmation", reported, err)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != "" {
				t.Fatalf("a refused start sent commands %q", commands)
			}
		})
	}
}

func TestMovedStreamProtectsAnUnrecordedRunningReviewer(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r := restartedOver(t, g, loc, func(o *Options) {
		moveStream(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, 1)
	if state, ok := r.launchers.State(otherToken, loc.Sandbox.PodUID); !ok || state.Child == nil || state.Child.Generation != 1 {
		t.Fatal("the reviewer was not running on the original pod")
	}
	if g.sandbox(loc.Sandbox.Name).Annotations[addressesAnnotation(claim.RoleReviewer)] != "" {
		t.Fatal("the reviewer unexpectedly had a launch record")
	}
	g.clearActions()
	spec := nextGeneration(workerSpec(t), 2)
	spec.ResumeSessionFile = resumeSession
	fresh, err := r.Resume(g.ctx, &loc, spec)
	if !errors.Is(err, runtime.ErrSiblingInUse) || fresh.Sandbox != nil || len(took.all()) != 0 || len(g.writes()) != 0 {
		t.Fatalf("unrecorded reviewer allowed displacement, error %v, receipts %d, writes %d", err, len(took.all()), len(g.writes()))
	}
}

func recordSupersededReviewer(t *testing.T, g *rig, generation uint64) {
	t.Helper()
	g.connectRunning(otherToken, 1)
	session := launcherSessionOf(g, otherToken)
	s := g.sandbox(SandboxName(otherToken))
	if session == nil || s == nil || session.PodUID != string(g.pod(s.Name).UID) {
		t.Fatal("reviewer is not connected to the superseded pod")
	}
	if err := g.r.recordAddresses(g.ctx, s, claim.RoleReviewer, generation, false, false, "", session, false); err != nil {
		t.Fatal(err)
	}
}

func TestSupersededDiskRejectsGenerationMismatch(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := supersededIssue(t, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
	recordSupersededReviewer(t, g, 2)
	g.launcher(workerToken)
	g.clearActions()
	loc, err := g.r.Spawn(g.ctx, workerSpec(t))
	if !errors.Is(err, runtime.ErrSiblingInUse) || loc.Sandbox != nil || len(took.all()) != 0 || len(g.writes()) != 0 || len(g.workspaceReadsSent()) != 0 {
		t.Fatalf("conflicting reviewer generation returned %v, %v, receipts %d, writes %d, reads %d", loc.Sandbox, err, len(took.all()), len(g.writes()), len(g.workspaceReadsSent()))
	}
}

func TestALaunchThatReplacesASandboxOfTheSupersededDiskShapeSaysWhatItTook(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := supersededIssue(t, withOptions(func(o *Options) { o.LaunchTook = took.record }))
	recordSupersededReviewer(t, g, 1)
	loc := g.spawn(workerSpec(t))
	if loc.Sandbox.PodUID == "uid-pod-old" {
		t.Fatalf("the launch kept the pod uid-pod-old of the superseded disk shape, want a pod of the Sandbox it created")
	}
	want := takenBy(workerToken, "uid-pod-old", runtime.VolumeAct("uid-sandbox-superseded"), "")
	want.WithPod = true
	took.want(t, want, "disk shape")
}

func TestALaunchThatCannotReadAKeptPodsTemplateSaysWhatItTook(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewer.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatal("the reviewer did not start alongside the tester")
	}
	r2 := restartedOver(t, g, loc, func(o *Options) {
		withBrokerAndOverlay(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, reviewer.Sandbox.Generation)
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatalf("the pod has drifted from nothing, so this case proves nothing")
	}
	forgetPodContainers(t, g, r2, loc.Sandbox.Name)
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose stored template says nothing of what it was built with", loc.Sandbox.PodUID)
	}
	took.want(t, takenBy(workerToken, loc.Sandbox.PodUID, runtime.PodAct(loc.Sandbox.PodUID), workerSpec(t).Repository.String()), "stored template")
}

func TestALaunchIntoAPodWithUnboundLaunchersReportsTheReplacedPod(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withOptions(func(o *Options) { o.LaunchTook = took.record }))
	testerLoc := g.spawn(workerSpec(t))
	editSecret(g, roleSecretName(testerLoc.Sandbox.Name, claim.RoleReviewer), func(s *corev1.Secret) {
		s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
	})
	reviewerLoc := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewerLoc.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the reviewer's start kept the pod %s, whose reviewer launcher binds another pod", testerLoc.Sandbox.PodUID)
	}
	if pod := g.pod(reviewerLoc.Sandbox.Name); pod == nil || string(pod.UID) != reviewerLoc.Sandbox.PodUID {
		t.Fatalf("reviewer launch returned pod UID %s, but Kubernetes has %+v", reviewerLoc.Sandbox.PodUID, pod)
	}
	took.want(t, takenBy(otherToken, testerLoc.Sandbox.PodUID, runtime.PodAct(testerLoc.Sandbox.PodUID), workerSpec(t).Repository.String()), "not bound")
}

func suspendedKept(t *testing.T, failInit bool, options ...rigOption) (*rig, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil, append([]rigOption{withOptions(keptVolumes(SandboxMicroVM))}, options...)...)
	loc := g.spawn(workerSpec(t))
	if failInit {
		g.editPod(loc.Sandbox.Name, "the pod store to see the failed workspace-init", func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{
				Name: initContainer, RestartCount: initRestartGrace + 1,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
			}}}
		})
	}
	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	g.eventually("the replaced pod to go", func() bool { return g.r.storedPod(loc.Sandbox.Name) == nil })
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() != modeSuspended || len(s.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("after ReplacePod the issue's Sandbox is %+v, want it Suspended with its kept volume", s)
	}
	return g, loc
}

func relaunchKept(g *rig, r *Runtime, loc runtime.Locator) (runtime.Locator, error) {
	spec := workerSpec(g.t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	g.launcher(spec.Claim)
	return r.Resume(g.ctx, &loc, spec)
}

func volumeTaken(sandbox types.UID) runtime.TakenPod {
	return runtime.TakenPod{Claim: workerToken, Issue: testTree, Act: runtime.VolumeAct(string(sandbox))}
}

func TestALaunchThatDeletesAKeptVolumeWithNoPodSaysWhatItTook(t *testing.T) {
	t.Parallel()
	newSandbox := func(t *testing.T, g *rig, loc runtime.Locator, old types.UID, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if s := g.sandbox(loc.Sandbox.Name); s == nil || s.UID == old {
			t.Fatalf("after the launch the issue's Sandbox is %+v, want a new Sandbox in place of %s", s, old)
		}
	}
	t.Run("the launch keeps no volume now", func(t *testing.T) {
		var took tookLaunches
		g, loc := suspendedKept(t, false)
		old := g.sandbox(loc.Sandbox.Name).UID
		r2 := secondRuntime(t, g, func(o *Options) { o.LaunchTook = took.record })()
		_, err := relaunchKept(g, r2, loc)
		newSandbox(t, g, loc, old, err)
		took.want(t, volumeTaken(old), "the volume it keeps")
	})
	t.Run("the volume carries the reset mark", func(t *testing.T) {
		var took tookLaunches
		g, loc := suspendedKept(t, true, withOptions(func(o *Options) { o.LaunchTook = took.record }))
		if mark := g.sandbox(loc.Sandbox.Name).Annotations[volumeResetAnnotation]; mark == "" {
			t.Fatal("the suspension wrote no reset mark, so this case proves nothing")
		}
		old := g.sandbox(loc.Sandbox.Name).UID
		_, err := relaunchKept(g, g.r, loc)
		newSandbox(t, g, loc, old, err)
		took.want(t, volumeTaken(old), "the volume it keeps")
	})
	t.Run("control: the launch keeps the volume", func(t *testing.T) {
		var took tookLaunches
		g, loc := suspendedKept(t, false, withOptions(func(o *Options) { o.LaunchTook = took.record }))
		old := g.sandbox(loc.Sandbox.Name).UID
		if _, err := relaunchKept(g, g.r, loc); err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if s := g.sandbox(loc.Sandbox.Name); s == nil || s.UID != old || len(s.Spec.VolumeClaimTemplates) != 1 {
			t.Fatalf("after the launch the issue's Sandbox is %+v, want Sandbox %s with its kept volume", s, old)
		}
		if taken := took.all(); len(taken) != 0 {
			t.Fatalf("the daemon was handed %+v, want nothing: the launch keeps the volume and its Sandbox", taken)
		}
	})
}

func TestARecordedVolumeDeleteIsMadeOnlyOnceItsSandboxIsGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		stopAtRecord bool
		refuseDelete bool
		want         runtime.ActState
	}{
		{name: "the launch stops before it deletes the Sandbox", stopAtRecord: true, want: runtime.ActUncertain},
		{name: "the API server refuses the Sandbox's delete", refuseDelete: true, want: runtime.ActUncertain},
		{name: "the launch deletes the Sandbox", want: runtime.ActMade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var takes tookLaunches
			record := func(ctx context.Context, taken runtime.TakenPod) error {
				takes.record(ctx, taken)
				if tc.stopAtRecord {
					return errors.New("the daemon stops")
				}
				return nil
			}
			g, loc := suspendedKept(t, true, withOptions(func(o *Options) { o.LaunchTakes = record }))
			old := g.sandbox(loc.Sandbox.Name).UID
			if tc.refuseDelete {
				g.dyn.PrependReactor("delete", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					return true, nil, errors.New("the api server refuses the delete")
				})
			}
			_, err := relaunchKept(g, g.r, loc)
			if stopped := tc.stopAtRecord || tc.refuseDelete; stopped != (err != nil) {
				t.Fatalf("Resume = %v, want it to fail=%t", err, stopped)
			}
			takes.want(t, volumeTaken(old), "the volume it keeps")
			state, decided := runtime.ActUncertain, false
			if err := g.r.ReadAct(g.ctx, testTree, takes.all()[0].Act,
				func(_ context.Context, read runtime.ActState) error { state, decided = read, true; return nil }); err != nil || !decided {
				t.Fatalf("ReadAct = %v, decided=%t; want the act read", err, decided)
			}
			if state != tc.want {
				t.Fatalf("the act that deletes Sandbox %s reads %d, want %d", old, state, tc.want)
			}
		})
	}
}

func TestALaunchOverAPodThatIsNotLiveReportsTheReplacedPod(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	oldSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName(name), Namespace: testNamespace, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: name, UID: "uid-sandbox-kept",
		}}},
		Data: map[string][]byte{provisionTokenKey: []byte("ghs_old")},
	}
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, name, "uid-sandbox-kept", modeRunning, labels),
		podObject(name, "uid-pod-dead", "uid-sandbox-kept", labels, corev1.PodStatus{
			Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(workerContainer, 137, "Error")},
		}),
		oldSecret,
	}, withOptions(func(o *Options) { o.LaunchTook = took.record }))
	g.suspendDelay.Store(int64(50 * time.Millisecond))
	g.launcher(workerToken)
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
	dead := sandboxLocator(workerToken, "uid-pod-dead")
	loc, err := g.r.Resume(g.ctx, &dead, spec)
	if err != nil {
		t.Fatal(err)
	}
	if loc.Sandbox.PodUID == "uid-pod-dead" {
		t.Fatalf("the Resume kept the failed pod uid-pod-dead")
	}
	took.want(t, runtime.TakenPod{Claim: workerToken, Issue: testTree, PodUID: "uid-pod-dead", Act: runtime.PodAct("uid-pod-dead")}, "not live")
}
