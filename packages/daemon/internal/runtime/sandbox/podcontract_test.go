package sandbox

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestTheIssuePodsContractIsReadAsALaunchKeepsThePod(t *testing.T) {
	t.Parallel()
	const boot = 120 * time.Second
	for _, tc := range []struct {
		name            string
		unstarted       time.Duration
		kept            bool
		change          func(t *testing.T, g *rig, name string)
		live, annotated bool
	}{
		{name: "a live pod whose Sandbox records the contract", live: true, annotated: true},
		{
			name: "a live pod whose Sandbox records no contract",
			change: func(t *testing.T, g *rig, name string) {
				editStoredSandbox(t, g, name, "its template's contract taken out", func(u *unstructured.Unstructured) {
					unstructured.RemoveNestedField(u.Object, "spec", "podTemplate", "metadata", "annotations", contractAnnotation)
				}, func(u *unstructured.Unstructured) bool {
					_, present, _ := unstructured.NestedString(u.Object, "spec", "podTemplate", "metadata", "annotations", contractAnnotation)
					return !present
				})
			},
			live: true,
		},
		{
			name: "a suspended Sandbox",
			change: func(t *testing.T, g *rig, name string) {
				editStoredSandbox(t, g, name, "suspended", func(u *unstructured.Unstructured) {
					_ = unstructured.SetNestedField(u.Object, modeSuspended, "spec", "operatingMode")
				}, func(u *unstructured.Unstructured) bool {
					mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
					return mode == modeSuspended
				})
			},
		},
		{
			name: "an ended pod",
			change: func(t *testing.T, g *rig, name string) {
				g.editPod(name, "the pod store to hold the pod failed", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
			},
		},
		{
			name: "a pod whose init container failed",
			change: func(t *testing.T, g *rig, name string) {
				g.editPod(name, "the pod store to hold the failed init container", func(p *corev1.Pod) {
					p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: initContainer, RestartCount: initRestartGrace + 1,
						State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}}}
				})
			},
		},
		{name: "a pod on an ephemeral volume its node has not started 3 minutes after its creation", unstarted: 3 * time.Minute},
		{name: "a pod on a kept volume its node has not started 5 minutes after its creation", unstarted: 5 * time.Minute, kept: true, live: true, annotated: true},
		{name: "a pod on a kept volume its node has not started 8 minutes after its creation", unstarted: 8 * time.Minute, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(func(o *Options) {
				keptVolumes(SandboxMicroVM, childIssue)(o)
				o.BootTimeout = boot
			}))
			spec, issue := childSpec(t), childIssue
			if tc.kept {
				spec, issue = workerSpec(t), testTree
			}
			name := SandboxName(spec.Claim)
			var pod string
			if tc.unstarted > 0 {
				g.autoStart.Store(false)
				awaitingItsRoleLauncher(t, g, spec)
				unstarted := g.pod(name)
				g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
				g.eventually("the store to see the pod on its node", func() bool {
					stored := g.r.storedPod(name)
					return stored != nil && stored.Spec.NodeName == unstartedNode
				})
				if kept := ownsKeptVolume(g.sandbox(name)); kept != tc.kept {
					t.Fatalf("the issue's Sandbox owns a kept volume: %t, want %t", kept, tc.kept)
				}
				g.advance(tc.unstarted)
				pod = string(unstarted.UID)
			} else {
				pod = g.spawn(spec).Sandbox.PodUID
			}
			if tc.change != nil {
				tc.change(t, g, name)
			}
			contract, live := g.r.IssuePodContract(issue)
			if live != tc.live {
				t.Fatalf("IssuePodContract(%s) = %+v, live %t; want live %t", issue, contract, live, tc.live)
			}
			if !live {
				return
			}
			if contract.Pod != pod || contract.Present != tc.annotated || (contract.Recorded != "") != tc.annotated {
				t.Fatalf("IssuePodContract(%s) = %+v; want pod %s, the contract present %t", issue, contract, pod, tc.annotated)
			}
		})
	}
}

func TestALivePodIsNamedOnlyWhereItsConnectedLauncherTakesNoRunOfTheProgram(t *testing.T) {
	t.Parallel()
	const program = shimwire.AgentProgramClaudeCode
	for _, tc := range []struct {
		name     string
		programs []string
		asked    string
		of       claim.Token
		gives    bool
		noStart  bool
		change   func(t *testing.T, g *rig, name string)
		lacks    bool
	}{
		{name: "a launcher that names no program", asked: program, lacks: true},
		{name: "a launcher that names the program", programs: []string{program}, asked: program},
		{name: "a launcher that names the program, and gives the agent's reports to the daemon", programs: []string{program}, gives: true, asked: program, lacks: true},
		{name: "a launcher of v54.2.0, whose image has no dispatch task start", programs: []string{program}, noStart: true, asked: program, lacks: true},
		{name: "a launcher that names another program", programs: []string{program}, asked: "another-program", lacks: true},
		{name: "a role of the issue whose launcher is not connected", asked: program, of: implementerToken},
		{name: "an ended pod whose launcher is still connected", asked: program, change: func(t *testing.T, g *rig, name string) {
			g.editPod(name, "the pod store to hold the pod failed", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, func(g *rig, _ *Options) {
				g.agentPrograms, g.givesReports, g.lacksTaskStart = tc.programs, tc.gives, tc.noStart
			})
			spec := workerSpec(t)
			if pod, lacks := g.r.PodLacksProgram(spec.Claim, tc.asked); pod != "" || lacks {
				t.Fatalf("an issue with no pod has the pod %q without the program: %t", pod, lacks)
			}
			pod := g.spawn(spec).Sandbox.PodUID
			if launcherSessionOf(g, spec.Claim) == nil {
				t.Fatal("the started role has no connected launcher")
			}
			token := spec.Claim
			if tc.of != "" {
				token = tc.of
			}
			if tc.change != nil {
				tc.change(t, g, SandboxName(spec.Claim))
			}
			want := ""
			if tc.lacks {
				want = pod
			}
			if got, lacks := g.r.PodLacksProgram(token, tc.asked); got != want || lacks != tc.lacks {
				t.Fatalf("PodLacksProgram(%s, %s) = %q, %t, want %q, %t", token, tc.asked, got, lacks, want, tc.lacks)
			}
		})
	}
}

func editStoredSandbox(t *testing.T, g *rig, name, what string, edit func(*unstructured.Unstructured), stored func(*unstructured.Unstructured) bool) {
	t.Helper()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	next := object.(*unstructured.Unstructured).DeepCopy()
	edit(next)
	if err := g.dyn.Tracker().Update(sandboxGVR, next, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to hold the Sandbox "+what, func() bool {
		u, err := g.r.storedObject(name)
		return err == nil && u != nil && stored(u)
	})
}
