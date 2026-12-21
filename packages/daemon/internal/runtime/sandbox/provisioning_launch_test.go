package sandbox

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"

	corev1 "k8s.io/api/core/v1"
)

// stillInitAnotherRepositoryWarning is what a launch logs when it replaces a pod still before its
// launchers that fills a clone of another repository than the launch's.
const stillInitAnotherRepositoryWarning = "sandbox runtime: replacing a pod still in workspace-init that fills a clone of another repository than its issue's"

// A stop can cancel a start before it takes the claim's lock, even while the pod is provisioning.
func TestAStopOfAClaimWhoseLaunchWaitsOnAProvisioningPodActsAtOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	logs := &lockedLog{}
	machine, _, _ := loggedSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
	}, logs)
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	g.pendingPod(SandboxName(spec.Claim), initializing)
	select {
	case err := <-launched:
		t.Fatalf("the launch ended while its pod still provisioned: %v", err)
	case <-time.After(g.opts.BootTimeout + time.Second):
	}
	// A resume, which cancels no start, waits behind the launch, and says so as it starts to.
	resumed := make(chan error, 1)
	go func() {
		resumed <- machine.Handle(g.ctx, supervise.RequestResume{Claim: spec.Claim, By: supervise.SuspendedByOperator})
	}()
	g.eventually("the resume's line that it waits for the launch", func() bool {
		said := logs.String()
		return strings.Contains(said, "supervise: this request waits for the decision the claim's machine is making") &&
			strings.Contains(said, "request=resume") && strings.Contains(said, "deciding=supervise.RequestSpawn")
	})

	stopped := make(chan error, 1)
	go func() {
		stopped <- machine.Handle(g.ctx, supervise.RequestStop{Claim: spec.Claim, By: supervise.SuspendedByOperator, Asked: true})
	}()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop = %v, want the claim stopped", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stop still waits 10 s behind the claim's launch on a pod that provisions")
	}
	if err := testwait.Receive(t, "the launch", launched); err == nil {
		t.Error("the launch the stop cancelled answered nil, want its cut-short error")
	}
	if got := machine.Claim(); got.State != supervise.StateRetired {
		t.Fatalf("claim after the stop = %s, want retired", got.State)
	}
	testwait.Receive(t, "the resume", resumed)
}

// A stop cancels the start in flight only where it can act once it holds the machine's lock, since
// a start it cut and then refused would leave the claim launching with no process until the next
// boot. So these stops cancel nothing, and the launch runs on and starts the role: a stop of a
// tree's root, which only the tree's close ends; the controller's stop of a claim the operator's
// suspension holds; a stop nobody asked (Asked false), which is the daemon's own; and a stop whose
// source is neither the operator nor the controller.
func TestAStopThatCannotActCancelsNoStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
		held bool
		stop func(claim.Token) supervise.RequestStop
	}{
		{name: "a tree's root", spec: rootSpec, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByOperator, Asked: true}
		}},
		{name: "the controller's stop under the operator's hold", spec: workerSpec, held: true, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByController, Asked: true}
		}},
		{name: "a stop nobody asked", spec: workerSpec, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByOperator}
		}},
		{name: "a stop of the daemon's own", spec: workerSpec, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByDaemon, Asked: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			g.autoStart.Store(false)
			spec := tc.spec(t)
			restored := supervise.Claim{
				Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
			}
			if tc.held {
				restored.SuspensionHeld, restored.SuspensionHeldBy = true, supervise.SuspendedByOperator
			}
			machine, _, _ := loggedSandboxMachine(t, g, spec, restored, io.Discard)
			launched := make(chan error, 1)
			go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
			name := SandboxName(spec.Claim)
			g.pendingPod(name, initializing)
			select {
			case err := <-launched:
				t.Fatalf("the launch ended while its pod still provisioned: %v", err)
			case <-time.After(g.opts.BootTimeout + time.Second):
			}

			stopped := make(chan error, 1)
			go func() { stopped <- machine.Handle(g.ctx, tc.stop(spec.Claim)) }()
			select {
			case err := <-launched:
				t.Fatalf("the stop cut the launch short: %v", err)
			case <-time.After(2 * time.Second):
			}
			g.update(g.pod(name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
			g.launcher(spec.Claim)
			if err := testwait.Receive(t, "the launch", launched); err != nil {
				t.Fatalf("the launch = %v, want the role started in the pod the stop left alone", err)
			}
			testwait.Receive(t, "the stop", stopped)
		})
	}
}

// No launcher has run in a pod still in workspace-init, so a launch can replace that pod
// when its issue has moved to a different repository. A pod with running launchers needs an
// update round to preserve the roles' work.
func TestALaunchReplacesAPodStillInWorkspaceInitForAnotherRepository(t *testing.T) {
	t.Parallel()
	moved := ghrepo.MustParse("sjawhar/legion-moved")
	for _, tc := range []struct {
		name     string
		repo     func(ghrepo.Repository) ghrepo.Repository
		renamed  bool
		started  bool
		replaces bool
	}{
		{name: "in workspace-init, the issue's repository moved", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, replaces: true},
		{name: "in workspace-init, the same repository", repo: func(r ghrepo.Repository) ghrepo.Repository { return r }},
		{name: "in workspace-init, the other name of a configured rename", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, renamed: true},
		{name: "past workspace-init, the issue's repository moved", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedLog{}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
				if tc.renamed {
					o.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion-smoke", moved.String()))
				}
			}), withTestBootTimeout())
			spec := workerSpec(t)
			name := SandboxName(spec.Claim)
			if tc.started {
				g.spawn(spec)
			} else {
				g.autoStart.Store(false)
				g.r.provisionBound = time.Second
				result := make(chan error, 1)
				go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
				g.pendingPod(name, initializing)
				if err := testwait.Receive(t, "the first try", result); err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") {
					t.Fatalf("Spawn = %v, want the launcher wait's timeout on a pod still in workspace-init", err)
				}
				g.autoStart.Store(true)
			}
			before := g.pod(name).UID

			next := spec
			next.Generation = 2
			next.Repository = tc.repo(spec.Repository)
			loc := g.spawn(next)
			if replaced := loc.Sandbox.PodUID != string(before); replaced != tc.replaces {
				t.Fatalf("the next try launched in pod %s, the earlier pod being %s: replaced %t, want %t", loc.Sandbox.PodUID, before, replaced, tc.replaces)
			}
			said := strings.Contains(logs.String(), stillInitAnotherRepositoryWarning)
			if said != tc.replaces {
				t.Errorf("the next try logged %q; want the replacement's warning said %t", logs.String(), tc.replaces)
			}
			if !tc.replaces {
				return
			}
			if repo, ok := fetchRepository(g.pod(name)); !ok || repo != moved {
				t.Errorf("the new pod's workspace-init fills %s (%t), want %s", repo, ok, moved)
			}
			if displaced := g.sandbox(name).Annotations[displacedAnnotation]; displaced == string(before) {
				t.Errorf("the Sandbox names the pod no role ran in, %s, displaced", before)
			}
			for _, want := range []string{"pod=" + name, "uid=" + string(before), "podRepository=" + spec.Repository.String(), "repository=" + moved.String()} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the try that replaced the pod logged %q, want it to say %q", logs.String(), want)
				}
			}
		})
	}
}
