package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A reviewer starts only in an issue pod at or above the contract floor: a pod a daemon below the
// floor made waits for its update round. A pod at the floor also waits if it
// lacks the configured worker image. A tester still starts in either old pod.
// A reviewer starts in a pod at the floor on the configured image.
// A refusal must name the kept pod and change nothing in it.
func TestAReviewersLaunchIntoAPodBelowTheFloorWaitsForItsRound(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 240, Floor: 230, FirstFloor: 219}
	for _, tc := range []struct {
		recorded string
		oldImage bool
		refused  bool
	}{{"225", false, true}, {"230", false, false}, {"230", true, true}} {
		t.Run(fmt.Sprintf("contract %s, old image %t", tc.recorded, tc.oldImage), func(t *testing.T) {
			t.Parallel()
			g, r2, loc := recordedAt(t, tc.recorded, contracts)
			if tc.oldImage {
				r2.image = nextImage
			}
			g.clearActions()
			g.launcher(otherToken)
			reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			started, err := r2.Spawn(g.ctx, reviewer)
			if !tc.refused {
				if err != nil || started.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("the reviewer's launch into a pod at the floor = %+v, %v; want it started in pod %s", started, err, loc.Sandbox.PodUID)
				}
				return
			}
			var refusal *runtime.AwaitingPodRound
			if !errors.As(err, &refusal) || refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID || refusal.Pod.Claim != otherToken {
				t.Fatalf("the reviewer's launch into a pod recorded at %s = %v, want a runtime.AwaitingPodRound naming the reviewer in pod %s", tc.recorded, err, loc.Sandbox.PodUID)
			}
			if writes := g.writes(); len(writes) > 0 {
				t.Errorf("the refused launch wrote %+v, want nothing of the pod touched", writes)
			}
			tester := workerSpec(t)
			tester.Generation, tester.BootToken, tester.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
			kept, err := r2.Resume(g.ctx, &loc, tester)
			if err != nil || kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the tester's launch into the pod below the floor = %+v, %v; want it kept, pod %s", kept, err, loc.Sandbox.PodUID)
			}
		})
	}
}

// TestAPodReviewerUsesTheIssueWorkspace holds the launch head, base and directory
// to the reviewer's issue. Other roles get the same workspace but not the review
// endpoints. The runtime refuses attempts to set these launch values.
func TestAPodReviewerUsesTheIssueWorkspace(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.DefaultBranch = "release/v7"
	reviewer.ReviewHead = head
	reviewer.ReviewBase = "1123456789abcdef0123456789abcdef01234567"
	env := map[string]string{}
	for _, entry := range r.mainEnvironment(launchOf(t, r, reviewer)) {
		env[entry.Name] = entry.Value
	}
	review, err := WorkspaceDir(reviewer.Repository, reviewer.Issue)
	if err != nil {
		t.Fatal(err)
	}
	pairs := slices.Concat(gitConfigPairs, [][2]string{{"core.fsmonitor", "false"}, {"core.hooksPath", "/dev/null"}})
	want := map[string]string{
		"LEGION_WORKSPACE": review, "LEGION_DEFAULT_BRANCH": "release/v7", workspace.ReviewHeadEnv: head,
		workspace.ReviewBaseEnv: reviewer.ReviewBase,
		"GIT_CONFIG_GLOBAL":     "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": strconv.Itoa(len(pairs)),
	}
	for i, pair := range pairs {
		want["GIT_CONFIG_KEY_"+strconv.Itoa(i)], want["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = pair[0], pair[1]
	}
	for name, value := range want {
		if env[name] != value {
			t.Errorf("the reviewer's %s = %q, want %q", name, env[name], value)
		}
	}
	reviewer.ReviewHead = ""
	for _, entry := range r.mainEnvironment(launchOf(t, r, reviewer)) {
		if entry.Name == workspace.ReviewHeadEnv {
			t.Errorf("a reviewer given no head is told %s=%q", entry.Name, entry.Value)
		}
	}

	tester := workerSpec(t)
	tester.ReviewHead = head
	env = map[string]string{}
	for _, entry := range r.mainEnvironment(launchOf(t, r, tester)) {
		env[entry.Name] = entry.Value
	}
	located, err := workspace.Location(TreeRoot, tester.Repository, tester.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if env["LEGION_WORKSPACE"] != located.Dir {
		t.Errorf("the tester's LEGION_WORKSPACE = %q, want the issue's workspace %s", env["LEGION_WORKSPACE"], located.Dir)
	}
	if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(gitConfigPairs)) {
		t.Errorf("the tester's GIT_CONFIG_COUNT = %q, want the %d pairs every role's git reads", env["GIT_CONFIG_COUNT"], len(gitConfigPairs))
	}
	for _, name := range []string{"LEGION_DEFAULT_BRANCH", workspace.ReviewHeadEnv, "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		if value, told := env[name]; told {
			t.Errorf("the tester is told %s=%q, which is the reviewer's alone", name, value)
		}
	}

	for _, name := range []string{"LEGION_DEFAULT_BRANCH", workspace.ReviewHeadEnv, "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_KEY_" + strconv.Itoa(len(pairs)-1)} {
		spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
		spec.Env[name] = "x"
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "Env sets "+name) {
			t.Errorf("prepare of a reviewer's spec that sets %s = %v, want a refusal naming it", name, err)
		}
	}
}

// TestAReviewersRelaunchInItsPodIsToldTheNewHead keeps the issue pod but sends the
// new generation the new head. The first generation's head is not carried on.
func TestAReviewersRelaunchInItsPodIsToldTheNewHead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.ReviewHead = "1111111111111111111111111111111111111111"
	loc := g.spawn(reviewer)
	if got := startEnv(lastStart(t, g, otherToken))[workspace.ReviewHeadEnv]; got != reviewer.ReviewHead {
		t.Fatalf("the reviewer's first generation was told %s=%q, want %s", workspace.ReviewHeadEnv, got, reviewer.ReviewHead)
	}

	const moved = "2222222222222222222222222222222222222222"
	reviewer.Generation, reviewer.BootToken, reviewer.ResumeSessionFile, reviewer.ReviewHead = 2, "boot-reviewer-g2", resumeSession, moved
	relaunched, err := g.r.Resume(g.ctx, &loc, reviewer)
	if err != nil {
		t.Fatalf("Resume the reviewer at the moved head: %v", err)
	}
	if relaunched.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the reviewer's relaunch moved it from pod %s to %s, want its pod kept", loc.Sandbox.PodUID, relaunched.Sandbox.PodUID)
	}
	start := lastStart(t, g, otherToken)
	if got := startEnv(start)[workspace.ReviewHeadEnv]; start.Generation != 2 || got != moved {
		t.Fatalf("the reviewer's generation %d was told %s=%q, want generation 2 told %s", start.Generation, workspace.ReviewHeadEnv, got, moved)
	}
}
