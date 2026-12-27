package sandbox

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

func (l *tookLaunches) want(t *testing.T, want runtime.TakenPod, why, because string) {
	t.Helper()
	l.wantRead(t, want, why, fmt.Sprintf("why no read could be made naming %q (\"\" for a read made)", because), func(err error) bool {
		return (err == nil) == (because == "") && (err == nil || strings.Contains(err.Error(), because))
	})
}

func (l *tookLaunches) wantRead(t *testing.T, want runtime.TakenPod, why, read string, accepts func(error) bool) {
	t.Helper()
	taken := l.all()
	if len(taken) != 1 {
		t.Fatalf("the daemon was handed %d replacements %+v, want the one this launch made", len(taken), taken)
	}
	got := taken[0]
	if got.Operation == "" || got.Why == "" || !strings.Contains(got.Why, why) || !accepts(got.Err) {
		t.Fatalf("the daemon was handed %+v, want an operation of its own, why it was made (naming %q), and %s", got, why, read)
	}
	got.Operation, got.Why, got.Err = "", "", nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the daemon was handed %+v, want %+v", got, want)
	}
}

func readTaken(claim claim.Token, pod string, act runtime.RecordedAct, repo string) runtime.TakenPod {
	return runtime.TakenPod{Claim: claim, Issue: testTree, PodUID: pod, Act: act, Repository: repo,
		Work: runtime.WorkspaceWork{Head: oneCommitRead.Head, Commits: []string{tookCommit}, Count: 1, PodUID: pod, SideHeadsRead: true}}
}

func noReadSent(t *testing.T, g *rig, tokens ...claim.Token) {
	t.Helper()
	for _, token := range tokens {
		for _, frame := range g.sent(token) {
			if _, ok := frame.(shimwire.WorkspaceWork); ok {
				t.Fatalf("the launcher of %s was sent a workspace read, want none: no process of the pod could make it", token)
			}
		}
	}
}

func TestALaunchThatReplacesAPodWhoseStreamMovedSaysWhatItTook(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withWorkspaceRead(oneCommitRead))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) {
		moveStream(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, 1)
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose launchers dial a stream this daemon does not serve", loc.Sandbox.PodUID)
	}
	took.want(t, readTaken(workerToken, loc.Sandbox.PodUID, runtime.PodAct(loc.Sandbox.PodUID), workerSpec(t).Repository.String()), "", "")
}

func TestALaunchThatReplacesASandboxOfTheSupersededDiskShapeSaysWhatItTook(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := supersededIssue(t, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
	g.connectRunning(otherToken, 1)
	loc := g.spawn(workerSpec(t))
	if loc.Sandbox.PodUID == "uid-pod-old" {
		t.Fatalf("the launch kept the pod uid-pod-old of the superseded disk shape, want a pod of the Sandbox it created")
	}
	want := readTaken(workerToken, "uid-pod-old", runtime.VolumeAct("uid-sandbox-superseded"), "")
	want.WithPod = true
	took.want(t, want, "disk shape", "")
}

func launchOwnDecision(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	if _, err := r.recordEnding(g.ctx, g.sandbox(name), g.pod(name), true, launchReplacement, ""); err != nil {
		t.Fatalf("record a launch's own decision over the pod of %s: %v", name, err)
	}
	g.eventually("the store to hold the launch's own decision", func() bool {
		s, err := r.storedSandbox(name)
		return err == nil && s != nil && s.Annotations[displacedAnnotation] == string(g.pod(name).UID) &&
			s.Annotations[roundDisplacedAnnotation] == ""
	})
}

// TestALaunchThatCannotReadAKeptPodsTemplateSaysWhatItTook holds that a pod whose stored template
// says nothing of what it was built with is replaced, and that the launch which carries out an
// update round's decision hands the daemon no take of its own: launchTaken answers nil for a
// round's replacement (relaunch.go:656, "if took == \"\" || kind == roundReplacement"), because the
// daemon writes that replacement's record itself before it calls the runtime
// (daemon/podupdate.go:660 by claim, :1291 by issue).
func TestALaunchThatCannotReadAKeptPodsTemplateSaysWhatItTook(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withWorkspaceRead(oneCommitRead))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) {
		withBrokerAndOverlay(o)
		o.LaunchTook = took.record
	})
	g.connectRunning(otherToken, 1)
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatalf("the pod has drifted from nothing, so this case proves nothing")
	}
	roundDecides(t, g, r2, testTree, loc.Sandbox.PodUID)
	forgetPodContainers(t, g, r2, loc.Sandbox.Name)
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose stored template says nothing of what it was built with", loc.Sandbox.PodUID)
	}
	if taken := took.all(); len(taken) != 0 {
		t.Fatalf("the launch handed the daemon %+v, want nothing: it carried out an update round's decision, and the daemon records its own round's replacement (relaunch.go:656)", taken)
	}
}

// TestALaunchsOwnReplacementReadsThroughALauncherThatCan holds what it held as
// TestALaunchIntoAPodWithUnboundLaunchersReadsThroughALauncherThatCan: the take a launch hands the
// daemon for the pod it replaced carries a workspace read made through a launcher that can read,
// where the shim of the role that launches cannot. Only the decision moved. A launch into a pod
// whose launchers are not bound to it now writes nothing and waits for that pod's round
// (relaunch.go:255-261), which TestALaunchRefusesToEvictAPodWhoseLaunchersAreNotBoundToIt and
// TestOnlyAPodsUnboundLaunchersHoldItsLaunchNotAFailedRead assert, so a take of that launch no
// longer exists to read with. The launch's own decision over a live pod, the displaced-pod mark
// whose eviction has not landed, is the replacement that still records a take.
func TestALaunchsOwnReplacementReadsThroughALauncherThatCan(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
	testerLoc := g.spawn(workerSpec(t))
	launchOwnDecision(t, g, g.r, testerLoc.Sandbox.Name)
	reviewerLoc := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewerLoc.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the reviewer's start kept the pod %s, which a launch's own decision names", testerLoc.Sandbox.PodUID)
	}
	took.want(t, readTaken(otherToken, testerLoc.Sandbox.PodUID, runtime.PodAct(testerLoc.Sandbox.PodUID), workerSpec(t).Repository.String()), "the daemon decided to replace the pod", "")
}

// TestALaunchsOwnReplacementWithNoReaderSaysNoReadCouldBeMade holds what it held as
// TestALaunchIntoAPodWithUnboundLaunchersAndNoReaderSaysNoReadCouldBeMade: where no launcher of
// the pod reads a workspace, the take says which read could not be made and names the issue and
// the pod. Only the decision moved, for the reason above.
func TestALaunchsOwnReplacementWithNoReaderSaysNoReadCouldBeMade(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	g := newRig(t, nil, withOptions(func(o *Options) { o.LaunchTook = took.record }))
	testerLoc := g.spawn(workerSpec(t))
	launchOwnDecision(t, g, g.r, testerLoc.Sandbox.Name)
	reviewerLoc := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	if reviewerLoc.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the reviewer's start kept the pod %s, which a launch's own decision names", testerLoc.Sandbox.PodUID)
	}
	pod := testerLoc.Sandbox.PodUID
	took.wantRead(t, runtime.TakenPod{Claim: otherToken, Issue: testTree, PodUID: pod, Act: runtime.PodAct(pod),
		Repository: workerSpec(t).Repository.String(), Work: runtime.WorkspaceWork{PodUID: pod}},
		"the daemon decided to replace the pod", "a read that no reader of pod "+pod+" can make", func(err error) bool {
			var noReader *runtime.NoWorkspaceReaderError
			return errors.Is(err, runtime.ErrNoWorkspaceReader) && errors.As(err, &noReader) && noReader.Issue == testTree && noReader.PodUID == pod
		})
	noReadSent(t, g, workerToken, otherToken)
}

func TestALaunchsOwnReplacementReadsWithTheMergedHeadsItsSpecCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		heads   []string
		because string
	}{
		{name: "the heads the record names", heads: []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}},
		{name: "more heads than a frame carries", heads: headsOverTheBound(), because: "malformed frame"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var took tookLaunches
			g := newRig(t, nil, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
			testerLoc := g.spawn(workerSpec(t))
			editSecret(g, roleSecretName(testerLoc.Sandbox.Name, claim.RoleReviewer), func(s *corev1.Secret) {
				s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
			})
			spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			spec.MergedHeads = tc.heads
			launchOwnDecision(t, g, g.r, testerLoc.Sandbox.Name)
			if reviewerLoc := g.spawn(spec); reviewerLoc.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
				t.Fatalf("the reviewer's start kept the pod %s, which a launch's own decision names", testerLoc.Sandbox.PodUID)
			}
			pod := testerLoc.Sandbox.PodUID
			want := readTaken(otherToken, pod, runtime.PodAct(pod), workerSpec(t).Repository.String())
			if tc.because != "" {
				want.Work = runtime.WorkspaceWork{PodUID: pod}
				took.want(t, want, "the daemon decided to replace the pod", tc.because)
				if sent := g.workspaceReadsSent(); len(sent) != 0 {
					t.Fatalf("the pod's launchers were sent %+v, want no read: its frame is over the bound", sent)
				}
				return
			}
			took.want(t, want, "the daemon decided to replace the pod", "")
			if sent := g.workspaceReadsSent(); len(sent) != 1 || !slices.Equal(sent[0].MergedHeads, tc.heads) {
				t.Fatalf("the pod's launchers were sent %+v, want the one read, carrying the spec's merged heads %q", sent, tc.heads)
			}
		})
	}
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
	if _, err := g.r.suspendOver(g.ctx, g.sandbox(loc.Sandbox.Name), g.pod(loc.Sandbox.Name), daemonEnd{}); err != nil {
		t.Fatalf("suspend the issue's Sandbox: %v", err)
	}
	g.eventually("the suspended pod to go", func() bool { return g.r.storedPod(loc.Sandbox.Name) == nil })
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.mode() != modeSuspended || len(s.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("after its suspension the issue's Sandbox is %+v, want it Suspended with its kept volume", s)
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
		g, loc := suspendedKept(t, false, withWorkspaceRead(oneCommitRead))
		old := g.sandbox(loc.Sandbox.Name).UID
		r2 := secondRuntime(t, g, func(o *Options) { o.LaunchTook = took.record })()
		_, err := relaunchKept(g, r2, loc)
		newSandbox(t, g, loc, old, err)
		took.want(t, volumeTaken(old), "the volume it keeps", "no live pod")
		noReadSent(t, g, workerToken)
	})
	t.Run("the volume carries the reset mark", func(t *testing.T) {
		var took tookLaunches
		g, loc := suspendedKept(t, true, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
		if mark := g.sandbox(loc.Sandbox.Name).Annotations[volumeResetAnnotation]; mark == "" {
			t.Fatal("the suspension wrote no reset mark, so this case proves nothing")
		}
		old := g.sandbox(loc.Sandbox.Name).UID
		_, err := relaunchKept(g, g.r, loc)
		newSandbox(t, g, loc, old, err)
		took.want(t, volumeTaken(old), "the volume it keeps", "no live pod")
		noReadSent(t, g, workerToken)
	})
	t.Run("control: the launch keeps the volume", func(t *testing.T) {
		var took tookLaunches
		g, loc := suspendedKept(t, false, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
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
			takes.want(t, volumeTaken(old), "the volume it keeps", "no live pod")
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

func TestALaunchOverAPodThatIsNotLiveSaysNoReadCouldBeMade(t *testing.T) {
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
	}, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = took.record }))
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
	took.want(t, runtime.TakenPod{Claim: workerToken, Issue: testTree, PodUID: "uid-pod-dead", Act: runtime.PodAct("uid-pod-dead")}, "not live", "not live")
	noReadSent(t, g, workerToken)
}
