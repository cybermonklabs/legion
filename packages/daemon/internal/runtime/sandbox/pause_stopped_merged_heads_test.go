package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const squashMergedHead = "5a7c9e1b3d5f7a9c1e3b5d7f9a1c3e5b7d9f1a3c"

func diskStandingOn(commit string) func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
	return func(read shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult {
		answer := shimwire.WorkspaceWorkResult{OK: true, Head: commit, AllHeads: read.AllHeads}
		if !slices.Contains(read.MergedHeads, commit) {
			answer.Count, answer.Commits = 1, []string{commit}
		}
		return answer
	}
}

var squashMergedLaunchCases = []struct {
	name   string
	onDisk string
	keeps  bool
}{
	{name: "the_squash-merged_head", onDisk: squashMergedHead},
	{name: "control:_a_commit_that_is_no_merged_head", onDisk: tookCommit, keeps: true},
}

func wantEveryHeadReadSentTheMergedHead(t *testing.T, g *rig, logs *lockedLog, pod string, keeps bool) {
	t.Helper()
	if sent := g.workspaceReadsSent(); len(sent) != 1 || !sent[0].AllHeads || !slices.Equal(sent[0].MergedHeads, []string{squashMergedHead}) {
		t.Errorf("P's launchers were sent the reads %+v, want one read of every head sent the merged head %s", sent, squashMergedHead)
	}
	line, found := pauseStopReadCleanLine, "found no work"
	if keeps {
		line, found = pauseStopReadKeptLine, "found work"
	}
	lines := logged(t, logs, line)
	if len(lines) != 1 {
		t.Fatalf("the launch logged %q %d times, want once: %+v", line, len(lines), lines)
	}
	read := lines[0]
	if read["uid"] != pod || read["workspaceReadPod"] != pod || read["workspaceReadScope"] != "allHeads" || read["workspaceRead"] != found {
		t.Errorf("the read's line is %+v, want of pod %s, of scope allHeads, and that it %s", read, pod, found)
	}
	if heads := fmt.Sprint(read["workspaceMergedHeads"]); !strings.Contains(heads, squashMergedHead) {
		t.Errorf("the read's line names the merged heads sent %s, want the spec's merged head %s", heads, squashMergedHead)
	}
}

// (k) over a squash-merged head: the reviewer's start would replace P, the pod the tester runs in,
// because the reviewer's launcher Secret binds another pod (launcherBound). A pause's stop covers
// P, so a launcher of P reads every head of its disk first, sent the merged head the reviewer's spec
// carries. P's one commit that origin lacks is that head, so the read finds nothing, the
// replacement goes on, and the daemon is handed that read. The control's commit that is no merged
// head keeps P: the launch writes, records and patches nothing, and waits for P's update round.
func TestALaunchReplacesAPodAPauseStoppedARoleInOnTheSquashMergedHeadForItsOwnReason(t *testing.T) {
	t.Parallel()
	for _, tc := range squashMergedLaunchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stops pauseStops
			var took tookLaunches
			var recorded atomic.Int32
			logs := &lockedLog{}
			act := stageOwnReplacement(t, append(withStoppedLaunchOf(&stops, logs, diskStandingOn(tc.onDisk)), withOptions(func(o *Options) {
				o.LaunchTook = took.record
				o.LaunchTakes = func(context.Context, runtime.TakenPod) error { recorded.Add(1); return nil }
			})))
			g, name, pod := act.g, act.name, act.pod
			stops.cover(pod, stopBefore)
			spec := testSpec(t, act.token, claim.RoleReviewer, act.issue)
			spec.MergedHeads = []string{squashMergedHead}
			reviewerLoc, err := g.r.Spawn(g.ctx, spec)
			wantEveryHeadReadSentTheMergedHead(t, g, logs, pod, tc.keeps)
			if tc.keeps {
				wantPKept(t, g, name, pod)
				if wrote := g.sandboxWrites(); len(wrote) != 0 {
					t.Errorf("the kept launch wrote %v, want nothing", wrote)
				}
				if n := recorded.Load(); n != 0 || len(took.all()) != 0 {
					t.Errorf("the kept launch had the daemon record %d replacements and was told %+v, want none", n, took.all())
				}
				wantWaitsForP(t, err, pod)
				return
			}
			if err != nil {
				t.Fatalf("the reviewer's start = %v, want P replaced", err)
			}
			if reviewerLoc.Sandbox.PodUID == pod || suspensions(t, g, name) != 1 {
				t.Fatalf("the reviewer started in pod %s after %d suspensions, want one suspension and a pod in P's place, %s", reviewerLoc.Sandbox.PodUID, suspensions(t, g, name), pod)
			}
			took.want(t, runtime.TakenPod{Claim: otherToken, Issue: testTree, PodUID: pod, Act: runtime.PodAct(pod),
				Repository: workerSpec(t).Repository.String(), Work: runtime.WorkspaceWork{Head: squashMergedHead, PodUID: pod}}, "not bound", "")
		})
	}
}

// (l) over a squash-merged head: a child of a closed tree, re-admitted as a root of its own, finds
// the Sandbox its old tree left Running, with P live and no process of the old tree in it, so the
// launch would suspend the Sandbox to relabel it for the issue's new tree (ensureSandbox). A pause's
// stop covers P, so a launcher of P reads every head of its disk first, sent the merged head the
// launch's spec carries. P's one commit that origin lacks is that head, so the read finds nothing
// and the relabel suspends the Sandbox, once. The control's commit that is no merged head keeps P:
// the launch sends neither the relabel nor the suspension, and waits for P's update round.
func TestARelabelSuspendsAPodAPauseStoppedARoleInOnTheSquashMergedHead(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	for _, tc := range squashMergedLaunchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stops pauseStops
			logs := &lockedLog{}
			g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeRunning, oldTree)},
				withStoppedLaunchOf(&stops, logs, diskStandingOn(tc.onDisk))...)
			g.eventually("the old tree's pod in the runtime's pod store", func() bool {
				stored, pod := g.r.storedPod(name), g.pod(name)
				return stored != nil && pod != nil && stored.UID == pod.UID
			})
			pod := string(g.pod(name).UID)
			stops.cover(pod, stopBefore)
			g.launcher(orphan)
			g.clearActions()
			spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
			spec.Tree = "LEGION-209"
			spec.MergedHeads = []string{squashMergedHead}
			loc, err := g.r.Spawn(g.ctx, spec)
			wantEveryHeadReadSentTheMergedHead(t, g, logs, pod, tc.keeps)
			relabels := relabelsOf(g)
			if tc.keeps {
				if relabels != 0 || suspensions(t, g, name) != 0 {
					t.Errorf("the kept launch sent %d relabels and %d suspensions (%v), want neither", relabels, suspensions(t, g, name), g.writes())
				}
				if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue(testTree) || s.mode() != modeRunning {
					t.Errorf("after the kept launch the issue has %s, want the old tree's Sandbox Running and labelled for %s, as it was", sandboxState(g, name), testTree)
				}
				wantPKept(t, g, name, pod)
				wantWaitsForP(t, err, pod)
				return
			}
			if err != nil {
				t.Fatalf("the orphan root's launch = %v, want the Sandbox relabelled and P suspended", err)
			}
			if relabels != 1 || suspensions(t, g, name) != 1 {
				t.Fatalf("the launch sent %d relabels and %d suspensions (%v), want the one patch that relabels the Sandbox and suspends it", relabels, suspensions(t, g, name), g.writes())
			}
			if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue("LEGION-209") || loc.Sandbox.PodUID == pod {
				t.Fatalf("the issue has %s and the launch runs in pod %s, want the Sandbox relabelled for LEGION-209 and a pod in P's place, %s", sandboxState(g, name), loc.Sandbox.PodUID, pod)
			}
		})
	}
}
