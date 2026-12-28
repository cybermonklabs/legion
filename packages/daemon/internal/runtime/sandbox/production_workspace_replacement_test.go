package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestPinnedProductionTesterLeavesIncompatibleReviewerPodUnread(t *testing.T) {
	t.Parallel()
	const oldPod = "uid-pod-old"
	for _, tc := range []struct {
		name   string
		pinned bool
	}{
		{name: "pinned_production_waits", pinned: true},
		{name: "ordinary_launch_reaches_the_same_replacement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var taken tookLaunches
			g := supersededIssue(t, withWorkspaceRead(oneCommitRead), withOptions(func(o *Options) { o.LaunchTook = taken.record }))
			g.connectRunning(otherToken, 1)
			g.eventually("the old reviewer's launcher to report its child", func() bool {
				state, connected := g.r.launchers.state(otherToken, oldPod)
				return connected && state.Child != nil && state.Child.Generation == 1
			})
			prior, err := g.r.launcherWorkspaceRead(g.ctx, testTree, oldPod, nil)
			baseline := len(g.workspaceReadsSent())
			if err != nil || baseline != 1 || prior.PodUID != oldPod || !slices.Contains(prior.Commits, tookCommit) {
				t.Fatalf("the old Pod's workspace reader did not observe the fixture's unpublished commit: %d reads, %+v, %v", baseline, prior, err)
			}

			taskKey := "generated/production/1/default/second"
			sum := sha256.Sum256([]byte(taskKey))
			worker, err := claim.AgentToken(testProject, testTree, claim.Agent(fmt.Sprintf("task-%x", sum[:12])))
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, worker, claim.RoleTester, testTree)
			if tc.pinned {
				spec.ReviewHead = strings.Repeat("b", 40)
				spec.WaitForPodRound = true
			}
			g.launcher(worker)
			loc, err := g.r.Spawn(g.ctx, spec)
			reads, replacements := len(g.workspaceReadsSent()), taken.all()
			if !tc.pinned {
				if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID == oldPod || reads != baseline+1 || len(replacements) != 1 {
					t.Fatalf("ordinary launch did not replace the old Pod through the disk path: reads %d to %d, replacements %+v, locator %+v, error %v",
						baseline, reads, replacements, loc, err)
				}
				want := readTaken(worker, oldPod, runtime.VolumeAct("uid-sandbox-superseded"), "")
				want.WithPod = true
				taken.want(t, want, "disk shape", "")
				return
			}
			if reads != baseline || len(replacements) != 0 {
				t.Fatalf("production tester %s inspected or began replacing the live reviewer Pod %s: workspace reads %d to %d, replacement notices %d, resulting locator %+v, error %v",
					worker, oldPod, baseline, reads, len(replacements), loc, err)
			}
			var wait *runtime.AwaitingPodRound
			if !errors.Is(err, runtime.ErrTaskPodHeld) || !errors.As(err, &wait) || wait.Pod.Sandbox == nil ||
				wait.Pod.Sandbox.PodUID != oldPod || wait.Pod.Claim != worker ||
				wait.Pod.Sandbox.Generation != spec.Generation || !strings.Contains(wait.Reason, "disk shape") {
				t.Fatalf("production did not wait for the exact Pod at the disk replacement decision: %+v, %v", wait, err)
			}
			if pod := g.r.storedPod(SandboxName(worker)); pod == nil || string(pod.UID) != oldPod {
				t.Fatalf("the live reviewer Pod %s no longer stands after production startup: %+v", oldPod, pod)
			}
			if state, connected := g.r.launchers.state(otherToken, oldPod); !connected || state.Child == nil || state.Child.Generation != 1 {
				t.Fatalf("the reviewer lost its running child in Pod %s: %+v, connected=%t", oldPod, state, connected)
			}
			drift, err := g.r.IssuePodDrift(g.ctx, testTree, oldPod, []claim.Role{claim.RoleReviewer})
			if err != nil || !drift.OpensRound() || !slices.Contains(drift.Kinds(), runtime.DriftSupersededDisk) {
				t.Fatalf("the Pod sweep could not see the superseded disk of %s in its template: %v, %v", oldPod, drift, err)
			}
			held := errors.New("a sibling still holds its turn")
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error { return held }); !errors.Is(err, held) {
				t.Fatalf("replacement under the sibling hold = %v, want the due check refusal", err)
			}
			if pod := g.r.storedPod(SandboxName(worker)); pod == nil || string(pod.UID) != oldPod {
				t.Fatalf("the due check did not protect %s: %+v", oldPod, pod)
			}
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, stillDue); err != nil {
				t.Fatalf("replace the exact Pod when its round is due: %v", err)
			}
			spec.Generation++
			next, err := g.r.Spawn(g.ctx, spec)
			if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == oldPod {
				t.Fatalf("the pinned launch could not start after the exact Pod left: %+v, %v", next, err)
			}
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, oldPod, func(context.Context) error {
				return errors.New("the predecessor's due check must not run against its successor")
			}); err != nil {
				t.Fatal(err)
			}
			if pod := g.r.storedPod(SandboxName(worker)); pod == nil || string(pod.UID) != next.Sandbox.PodUID {
				t.Fatalf("the old round displaced the successor %s: %+v", next.Sandbox.PodUID, pod)
			}
			if got := len(g.workspaceReadsSent()); got != baseline {
				t.Fatalf("workspace reads after the due replacement and retry = %d, want %d", got, baseline)
			}
		})
	}
}

func TestPinnedProductionTesterAttachesToCompatibleReviewerPod(t *testing.T) {
	t.Parallel()
	round := errors.New("the production launch consulted the replacement round during an attach")
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.RoundPodEnds = func(context.Context, claim.Token, string, ghrepo.Repository) (bool, error) {
			return false, round
		}
	}))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	spec := workerSpec(t)
	spec.ReviewHead = strings.Repeat("b", 40)
	spec.WaitForPodRound = true
	g.launcher(spec.Claim)
	tester, err := g.r.Spawn(g.ctx, spec)
	if err != nil || tester.Sandbox == nil || tester.Sandbox.PodUID != reviewer.Sandbox.PodUID || len(g.workspaceReadsSent()) != 0 {
		t.Fatalf("the production tester did not attach without inspecting the reviewer's Pod %s: locator %+v, reads %v, error %v",
			reviewer.Sandbox.PodUID, tester, g.workspaceReadsSent(), err)
	}
}
