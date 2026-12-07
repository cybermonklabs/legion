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

// A reviewer starts only in an issue pod at or above the contract floor that runs the configured
// worker image: a pod a daemon below the floor made waits for its update round, and the refusal
// gives the floor's reason, also where the pod runs another image. A pod at the floor on another
// image waits too, and its refusal gives the image's reason. A tester still starts in either old
// pod. A reviewer starts in a pod at the floor on the configured image. A refusal must name the
// kept pod and change nothing in it.
func TestAReviewersLaunchIntoAPodBelowTheFloorOrOnAnotherImageWaitsForItsRound(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 240, Floor: 230, FirstFloor: 219}
	const floorReason, imageReason = "contract 225, below the floor 230", "reviewer needs configured image " + nextImage + "; pod runs " + testImage
	for _, tc := range []struct {
		recorded       string
		oldImage       bool
		refused        bool
		reason, notSay string
	}{
		{"225", false, true, floorReason, "reviewer needs configured image"},
		{"225", true, true, floorReason, "reviewer needs configured image"},
		{"230", false, false, "", ""},
		{"230", true, true, imageReason, "below the floor"},
	} {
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
			if !strings.Contains(refusal.Reason, "needs replacement before review: "+tc.reason+"; its update round replaces it") || strings.Contains(refusal.Reason, tc.notSay) {
				t.Errorf("the refusal's reason is %q, want it to give %q and not %q", refusal.Reason, tc.reason, tc.notSay)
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

func TestAPodRejectsOverridesOfItsReviewEvidenceInputs(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewGitExecEnv} {
		spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
		spec.Env[name] = "x"
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "Env sets "+name) {
			t.Errorf("prepare of a reviewer's spec that sets %s = %v, want a refusal naming it", name, err)
		}
	}
}

// A pod's reviewer is told the issue's workspace as every role is, the pull request's head and
// base the daemon recorded (workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, from the spec's
// ReviewHead and ReviewBase), and its own git configuration: none global or system, and, after
// the pairs every role's git reads, the fsmonitor off, the hooks at /dev/null and no automatic
// maintenance (workspace.ReviewGitConfig), which git takes since it reads them last. Its role-init,
// not the runtime, tells it workspace.ReviewGitExecEnv, and nothing tells it LEGION_DEFAULT_BRANCH.
// A reviewer given no head is told neither commit. A tester given a head and a base is told none
// of the reviewer's variables.
func TestAPodReviewerIsToldTheIssueWorkspaceItsRecordedCommitsAndItsGit(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	environment := func(spec runtime.SpawnSpec) map[string]string {
		t.Helper()
		env := map[string]string{}
		for _, entry := range r.mainEnvironment(launchOf(t, r, spec)) {
			env[entry.Name] = entry.Value
		}
		return env
	}
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.ReviewHead, reviewer.ReviewBase = head, base
	located, err := workspace.Location(TreeRoot, reviewer.Repository, reviewer.Issue)
	if err != nil {
		t.Fatal(err)
	}
	pairs := slices.Concat(gitConfigPairs, workspace.ReviewGitConfig())
	want := map[string]string{
		"LEGION_WORKSPACE": located.Dir, workspace.ReviewHeadEnv: head, workspace.ReviewBaseEnv: base,
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": strconv.Itoa(len(pairs)),
	}
	for i, pair := range pairs {
		want["GIT_CONFIG_KEY_"+strconv.Itoa(i)], want["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = pair[0], pair[1]
	}
	env := environment(reviewer)
	for name, value := range want {
		if env[name] != value {
			t.Errorf("the reviewer's %s = %q, want %q", name, env[name], value)
		}
	}
	for _, name := range []string{workspace.ReviewGitExecEnv, "LEGION_DEFAULT_BRANCH"} {
		if value, told := env[name]; told {
			t.Errorf("the reviewer's launch tells it %s=%q, which no runtime sets", name, value)
		}
	}
	reviewer.ReviewHead, reviewer.ReviewBase = "", ""
	for name, value := range environment(reviewer) {
		if name == workspace.ReviewHeadEnv || name == workspace.ReviewBaseEnv {
			t.Errorf("a reviewer given no head is told %s=%q", name, value)
		}
	}

	tester := workerSpec(t)
	tester.ReviewHead, tester.ReviewBase = head, base
	env = environment(tester)
	if env["LEGION_WORKSPACE"] != located.Dir {
		t.Errorf("the tester's LEGION_WORKSPACE = %q, want the issue's workspace %s", env["LEGION_WORKSPACE"], located.Dir)
	}
	if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(gitConfigPairs)) {
		t.Errorf("the tester's GIT_CONFIG_COUNT = %q, want the %d pairs every role's git reads", env["GIT_CONFIG_COUNT"], len(gitConfigPairs))
	}
	for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewGitExecEnv, "LEGION_DEFAULT_BRANCH", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		if value, told := env[name]; told {
			t.Errorf("the tester is told %s=%q, which is the reviewer's alone", name, value)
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
