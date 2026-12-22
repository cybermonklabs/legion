package sandbox

// The cover of a pod by a stop of a project's pause, on the launch's
// side: a launch removes a pod in which a project's pause stopped a role only after a launcher of
// the pod has read every head of its disk and found nothing that origin lacks. The daemon says
// whether a stop of a pause covers the pod (Options.PauseStopCovers); here a stand-in answers that
// one stop covers P, the pod of each case. Two acts of a launch's own are held to it: (k) the
// replacement of P for a reason of the launch's own, the reviewer's launcher Secret bound to
// another pod (launcherBound), which reaches no update round; and (l) the suspension of P's
// Sandbox that relabels it for the issue's new tree (ensureSandbox), with no process of the old
// tree left in P. Each act is tried with a commit origin lacks that no bookmark names, which only a
// read that counts side heads counts (A's ordinary launcher read, runtime.WorkspaceWorkOf); with a
// launcher whose replies affirm neither that read nor the all-head read asked in its place, as a
// launcher older than those reads gives; and with a clean read that counts side heads. The first
// two keep P: the launch touches nothing and waits for P's update round (runtime.AwaitingPodRound).
// The third lets the act go on, and its line names P's uid, the read's scope and what it found. A
// stop made during the replacement's own read, after its first question found none, keeps P too,
// since that read began before the stop; the relabel makes no read of its own, so it asks once. A
// control has no stop cover P, and the act goes on as it does where no pause stopped a role.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// stoppedHead is the working-copy commit each launcher's read here names.
const stoppedHead = "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d"

// The launcher's answers to a read: unbookmarkedRead finds tookCommit, a commit origin lacks that no
// bookmark names, in a read that counts side heads, as a launcher of this release answers;
// unaffirmedRead finds nothing and affirms neither side heads nor the all-head read, as a launcher
// older than those reads answers both the ordinary read and the all-head read asked in its place
// (launcherRead); cleanRead counts side heads and finds nothing.
var (
	unbookmarkedRead = shimwire.WorkspaceWorkResult{OK: true, Head: stoppedHead, Count: 1, Commits: []string{tookCommit}, SideHeads: true}
	unaffirmedRead   = shimwire.WorkspaceWorkResult{OK: true, Head: stoppedHead}
	cleanRead        = shimwire.WorkspaceWorkResult{OK: true, Head: stoppedHead, SideHeads: true}
)

// stopAsk is one question a launch asked the daemon's PauseStopCovers: the issue and the pod.
type stopAsk struct{ issue, pod string }

// pauseStops is a PauseStopCovers that answers as the daemon's reading of the stops of a
// project's pauses answers where one stop names one pod and nothing keeps that pod now: a read of
// every head for the pod the case names (cover), from the question the stop is made at on, and no
// stop for any other pod. It counts and records each question.
type pauseStops struct {
	mu    sync.Mutex
	pod   string
	from  int
	asked []stopAsk
}

// cover has a stop name pod from the from-th question on, counted from 1.
func (p *pauseStops) cover(pod string, from int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pod, p.from = pod, from
}

func (p *pauseStops) covers(_ context.Context, _ claim.Token, issue, pod string) (runtime.PauseStopAnswer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, stopAsk{issue: issue, pod: pod})
	if pod != "" && pod == p.pod && len(p.asked) >= p.from {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopReadEveryHead}, nil
	}
	return runtime.PauseStopAnswer{Outcome: runtime.PauseStopNone}, nil
}

func (p *pauseStops) questions() []stopAsk {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// The question of the daemon at which the stop over P of a case is made (stoppedLaunchCase.stopAt).
const (
	// noStop is the control: no stop covers P.
	noStop = 0
	// stopBefore is a stop made before the launch: the first question finds it.
	stopBefore = 1
	// stopDuringRead is a stop made during the launch's read, after its first question found none:
	// the second question finds it.
	stopDuringRead = 2
)

// stoppedLaunchCase is one reading of the stops over P and the read of P's disk a launch makes
// before its act: the launcher's answer, the question the stop over P is made at (noStop,
// stopBefore, stopDuringRead), whether P is not live (notLive: its workspace-init failed, so no
// launcher of it reads anything), whether the launch keeps P, what the read of every head's line
// says it found (launchRead.attrs), or, for a stop made during the read, what the launch's
// ordinary read found, and, for a read that could not be made, what its error says (because).
type stoppedLaunchCase struct {
	name    string
	answer  shimwire.WorkspaceWorkResult
	stopAt  int
	notLive bool
	keeps   bool
	found   string
	because string
}

var stoppedLaunchCases = []stoppedLaunchCase{
	{name: "a_commit_no_bookmark_names", answer: unbookmarkedRead, stopAt: stopBefore, keeps: true, found: "found work"},
	{name: "a_launcher_that_does_not_affirm_the_read_of_every_head", answer: unaffirmedRead, stopAt: stopBefore, keeps: true, found: "failed", because: "did not affirm"},
	{name: "a_clean_read_of_every_head", answer: cleanRead, stopAt: stopBefore, found: "found no work"},
	{name: "a_stop_made_during_the_read", answer: cleanRead, stopAt: stopDuringRead, keeps: true, found: "found no work"},
	{name: "a_pod_that_is_not_live", answer: cleanRead, stopAt: stopBefore, notLive: true, keeps: true, found: "failed", because: "is not live"},
	{name: "control:_no_stop_covers_the_pod", answer: oneCommitRead, stopAt: noStop},
	{name: "control:_no_stop_covers_the_pod_that_is_not_live", answer: cleanRead, stopAt: noStop, notLive: true},
}

// failWorkspaceInit has P, the pod name, show its workspace-init failed past its restart grace
// (initRestartGrace), so it is not live (podLiveness), and waits for the runtime's pod store to
// hold it so.
func failWorkspaceInit(g *rig, name string) {
	g.t.Helper()
	g.editPod(name, "the pod store to see P's failed workspace-init", func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{
			Name: initContainer, RestartCount: initRestartGrace + 1,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}}
	})
	if g.r.livePod(g.sandbox(name), g.r.storedPod(name)) {
		g.t.Fatalf("P, %s, is live after its failed workspace-init, so this case proves nothing", name)
	}
}

// withStoppedLaunch hands the runtime stops as its PauseStopCovers, has its log written as JSON to
// logs, and has every fake launcher read the workspace and answer answer.
func withStoppedLaunch(stops *pauseStops, logs *lockedLog, answer shimwire.WorkspaceWorkResult) []rigOption {
	return withStoppedLaunchOf(stops, logs, func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult { return answer })
}

// withStoppedLaunchOf is withStoppedLaunch with each launcher's answer made from the read it
// answers (withWorkspaceReadOf).
func withStoppedLaunchOf(stops *pauseStops, logs *lockedLog, answer func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult) []rigOption {
	return []rigOption{withWorkspaceReadOf(answer), withOptions(func(o *Options) {
		o.PauseStopCovers = stops.covers
		o.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})}
}

// readScopes is the scope of each workspace read the launchers of tokens were sent, in order: true
// for the read of every head, false for the ordinary read.
func readScopes(g *rig, tokens ...claim.Token) []bool {
	var scopes []bool
	for _, token := range tokens {
		for _, frame := range g.sent(token) {
			if read, ok := frame.(shimwire.WorkspaceWork); ok {
				scopes = append(scopes, read.AllHeads)
			}
		}
	}
	return scopes
}

// wantStoppedRead holds the launch of tc over pod P of issue to its questions to the daemon about
// P, to the reads it sent the launchers of tokens, and to its lines. ordinary is the scopes of the
// reads the act makes of its own with no stop over P (false for the ordinary read): one for a
// replacement of a live pod (launchTaken), none for a relabel or for a pod that is not live. An act
// that makes a read of its own asks the daemon again after that read where its first question
// found no stop; one that makes none asks once.
//
//   - A stop made before the launch: one question, the cover's read of P's disk with no second,
//     ordinary read of the act's own, and one line of that read, which names P's uid, the read's
//     scope and what it found: the keep's line where tc keeps P, the clean read's otherwise. The
//     read is one ordinary frame where the launcher's answer counts side heads or finds work, and
//     that frame then the all-head read asked in its place where a clean answer counts no side
//     heads (launcherRead). Over a P that is not live no read is sent, and the keep's line names a
//     read of every head that failed.
//   - A stop made during the read (a replacement's alone): two questions, the first answered no and
//     the second, after the ordinary read, yes; and one line that says the stop came during the
//     read, which names P's uid and the ordinary read and what it found.
//   - No stop: the questions above, each answered no, the act's own reads, and no line of a covered
//     pod.
func wantStoppedRead(t *testing.T, g *rig, logs *lockedLog, stops *pauseStops, tc stoppedLaunchCase, issue, pod string, ordinary []bool, tokens ...claim.Token) {
	t.Helper()
	asks := 1
	if len(ordinary) > 0 && tc.stopAt != stopBefore {
		asks = 2
	}
	if asked, want := stops.questions(), slices.Repeat([]stopAsk{{issue: issue, pod: pod}}, asks); !slices.Equal(asked, want) {
		t.Errorf("the launch asked the daemon whether a pause's stop covers %+v, want %+v", asked, want)
	}
	kept, clean, during := logged(t, logs, pauseStopReadKeptLine), logged(t, logs, pauseStopReadCleanLine), logged(t, logs, pauseStopDuringReadLine)
	wantScopes := ordinary
	if tc.stopAt == stopBefore && !tc.notLive {
		wantScopes = []bool{false}
		if !tc.answer.SideHeads && !tc.answer.Changed && tc.answer.Count == 0 {
			wantScopes = append(wantScopes, true)
		}
	}
	if scopes := readScopes(g, tokens...); !slices.Equal(scopes, wantScopes) {
		t.Errorf("the launchers were sent reads of the scopes %v (true for every head), want %v", scopes, wantScopes)
	}
	switch tc.stopAt {
	case noStop:
		if len(kept)+len(clean)+len(during) != 0 {
			t.Errorf("the launch logged %+v, %+v and %+v, want no read of a pod a pause's stop covers", kept, clean, during)
		}
	case stopDuringRead:
		if len(during) != 1 || len(kept)+len(clean) != 0 {
			t.Errorf("the launch logged the stops during the read %+v, the keeps %+v and the clean reads %+v, want one line of the stop made during its read", during, kept, clean)
			return
		}
		line := during[0]
		if line["uid"] != pod || line["workspaceReadPod"] != pod || line["workspaceRead"] != tc.found || line["workspaceReadScope"] != "ordinary" {
			t.Errorf("the line of the stop made during the read is %+v, want of pod %s, naming the ordinary read and that it %s", line, pod, tc.found)
		}
	default:
		lines, other, want := clean, kept, "clean read"
		if tc.keeps {
			lines, other, want = kept, clean, "keep"
		}
		if len(lines) != 1 || len(other)+len(during) != 0 {
			t.Errorf("the launch logged the keeps %+v, the clean reads %+v and the stops during the read %+v, want one line of its read of P, the %s", kept, clean, during, want)
			return
		}
		line := lines[0]
		if line["uid"] != pod || line["workspaceReadPod"] != pod || line["workspaceReadScope"] != "allHeads" || line["workspaceRead"] != tc.found {
			t.Errorf("the read's line is %+v, want of pod %s, of scope allHeads, and that it %s", line, pod, tc.found)
		}
		if tc.because != "" && !strings.Contains(stringOf(line["workspaceReadError"]), tc.because) {
			t.Errorf("the read's line names the error %v, want one that says %q", line["workspaceReadError"], tc.because)
		}
	}
}

// stringOf is a logged value as text, "" for none.
func stringOf(value any) string {
	text, _ := value.(string)
	return text
}

// wantWaitsForP holds err, a launch's answer, to the refusal that keeps P and waits for its update
// round: runtime.AwaitingPodRound naming P, with why the pause's stop keeps it.
func wantWaitsForP(t *testing.T, err error, pod string) {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || refusal.Pod.Sandbox.PodUID != pod || !strings.Contains(refusal.Reason, "a project's pause stopped a role in pod") {
		t.Fatalf("the launch answered %v, want a wait for the update round of P, %s, which a pause's stop keeps", err, pod)
	}
}

// wantPKept holds the issue's pod, the pod named name, to P, pod, kept: there, still P, and not
// being deleted.
func wantPKept(t *testing.T, g *rig, name, pod string) {
	t.Helper()
	switch p := g.pod(name); {
	case p == nil:
		t.Errorf("the issue has no pod after the kept launch, want P, %s, kept", pod)
	case string(p.UID) != pod || p.DeletionTimestamp != nil:
		t.Errorf("the issue's pod after the kept launch is %s (being deleted: %t), want P, %s, kept", p.UID, p.DeletionTimestamp != nil, pod)
	}
}

// sandboxState is the Sandbox name as a failure names it: its tree label and its mode.
func sandboxState(g *rig, name string) string {
	s := g.sandbox(name)
	if s == nil {
		return "no Sandbox"
	}
	return fmt.Sprintf("the Sandbox of tree %s, %s", s.Labels[labelTree], s.mode())
}

// suspensions is how many of g's writes suspend the Sandbox name.
func suspensions(t *testing.T, g *rig, name string) int {
	t.Helper()
	count := 0
	for _, step := range steps(t, g.writes(), name) {
		if step == "suspend" {
			count++
		}
	}
	return count
}

// relabelsOf is how many of g's writes are patches of a Sandbox that relabel it for a tree.
func relabelsOf(g *rig) int {
	relabels := 0
	for _, w := range g.writes() {
		if w.resource == "sandboxes" && w.verb == "patch" && strings.Contains(w.patch, labelPatchPath(labelTree)) {
			relabels++
		}
	}
	return relabels
}

// (k) The reviewer's start would replace P, the pod the tester runs in, because the reviewer's
// launcher Secret binds another pod (launcherBound): a reason of the launch's own, which reaches no
// update round. A pause's stop covers P, so a launcher of P reads every head of its disk first. The
// unbookmarked commit and the reply that does not affirm the read each keep P: the launch writes,
// records and patches nothing, and waits for P's update round. The clean read lets the replacement
// go on, and the daemon is told of that read, with no second, ordinary read made. A stop made
// while the launch makes its ordinary read, after its first question found none, keeps P the same
// way, though that read found nothing: it began before the stop. A P that is not live, its
// workspace-init failed, runs no launcher that could read its disk, so a stop over it keeps it with
// no read sent: the read could not be made. The controls, with no stop over P, replace P as before:
// a live P over the ordinary read, and a P that is not live with no read.
func TestALaunchReplacesAPodAPauseStoppedARoleInForItsOwnReasonOnlyOverACleanReadOfEveryHead(t *testing.T) {
	t.Parallel()
	for _, tc := range stoppedLaunchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stops pauseStops
			var took tookLaunches
			var recorded atomic.Int32
			logs := &lockedLog{}
			g := newRig(t, nil, append(withStoppedLaunch(&stops, logs, tc.answer), withOptions(func(o *Options) {
				o.LaunchTook = took.record
				o.LaunchTakes = func(context.Context, runtime.TakenPod) error { recorded.Add(1); return nil }
			}))...)
			testerLoc := g.spawn(workerSpec(t))
			name, pod := testerLoc.Sandbox.Name, testerLoc.Sandbox.PodUID
			if tc.notLive {
				failWorkspaceInit(g, name)
			}
			if tc.stopAt != noStop {
				stops.cover(pod, tc.stopAt)
			}
			editSecret(g, roleSecretName(name, claim.RoleReviewer), func(s *corev1.Secret) {
				s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
			})
			g.launcher(otherToken)
			g.clearActions()
			reviewerLoc, err := g.r.Spawn(g.ctx, testSpec(t, otherToken, claim.RoleReviewer, testTree))
			if tc.keeps {
				wantPKept(t, g, name, pod)
				if wrote := g.sandboxWrites(); len(wrote) != 0 {
					t.Errorf("the kept launch wrote %v, want nothing", wrote)
				}
				if n := recorded.Load(); n != 0 || len(took.all()) != 0 {
					t.Errorf("the kept launch had the daemon record %d replacements and was told %+v, want none", n, took.all())
				}
				wantWaitsForP(t, err, pod)
			} else {
				if err != nil {
					t.Fatalf("the reviewer's start = %v, want P replaced", err)
				}
				if reviewerLoc.Sandbox.PodUID == pod || suspensions(t, g, name) != 1 {
					t.Fatalf("the reviewer started in pod %s after %d suspensions, want one suspension and a pod in P's place, %s", reviewerLoc.Sandbox.PodUID, suspensions(t, g, name), pod)
				}
				repo := workerSpec(t).Repository.String()
				switch {
				case tc.notLive:
					took.want(t, runtime.TakenPod{Claim: otherToken, Issue: testTree, PodUID: pod, Act: runtime.PodAct(pod), Repository: repo}, "not live", "not live")
				case tc.stopAt == stopBefore:
					want := readTaken(otherToken, pod, runtime.PodAct(pod), repo)
					want.Work = runtime.WorkspaceWork{Head: stoppedHead, PodUID: pod}
					took.want(t, want, "not bound", "")
				default:
					took.want(t, readTaken(otherToken, pod, runtime.PodAct(pod), repo), "not bound", "")
				}
			}
			ordinary := []bool{false}
			if tc.notLive {
				ordinary = nil
			}
			wantStoppedRead(t, g, logs, &stops, tc, testTree, pod, ordinary, workerToken, otherToken)
		})
	}
}

// (l) A child of a closed tree, re-admitted as a root of its own, finds the Sandbox its old tree
// left Running, with P, the old tree's pod, live and no process of the old tree left in it, so the
// launch would suspend the Sandbox to relabel it for the issue's new tree (ensureSandbox). A pause's
// stop covers P, so a launcher of P reads every head of its disk first. The unbookmarked commit and
// the reply that does not affirm the read each keep P: the launch sends no patch at all, neither the
// relabel nor the suspension, and waits for P's update round. The clean read lets the relabel
// suspend the Sandbox, once. The relabel makes no read of its own, so it asks the daemon once, and
// a stop made after that question comes during no read of the relabel's: the case of a stop made
// during the read is the replacement's alone. A P that is not live, its workspace-init failed,
// runs no launcher that could read its disk, so a stop over it keeps it with no read sent and no
// patch. The controls, with no stop over P, suspend it with no read, as before, live or not.
func TestARelabelSuspendsAPodAPauseStoppedARoleInOnlyOverACleanReadOfEveryHead(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	for _, tc := range stoppedLaunchCases {
		if tc.stopAt == stopDuringRead {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stops pauseStops
			logs := &lockedLog{}
			g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeRunning, oldTree)},
				withStoppedLaunch(&stops, logs, tc.answer)...)
			g.eventually("the old tree's pod in the runtime's pod store", func() bool {
				stored, pod := g.r.storedPod(name), g.pod(name)
				return stored != nil && pod != nil && stored.UID == pod.UID
			})
			pod := string(g.pod(name).UID)
			if tc.notLive {
				failWorkspaceInit(g, name)
			}
			if tc.stopAt != noStop {
				stops.cover(pod, tc.stopAt)
			}
			g.launcher(orphan)
			g.clearActions()
			spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
			spec.Tree = "LEGION-209"
			loc, err := g.r.Spawn(g.ctx, spec)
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
			} else {
				if err != nil {
					t.Fatalf("the orphan root's launch = %v, want the Sandbox relabelled and P suspended", err)
				}
				if relabels != 1 || suspensions(t, g, name) != 1 {
					t.Fatalf("the launch sent %d relabels and %d suspensions (%v), want the one patch that relabels the Sandbox and suspends it", relabels, suspensions(t, g, name), g.writes())
				}
				if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue("LEGION-209") || loc.Sandbox.PodUID == pod {
					t.Fatalf("the issue has %s and the launch runs in pod %s, want the Sandbox relabelled for LEGION-209 and a pod in P's place, %s", sandboxState(g, name), loc.Sandbox.PodUID, pod)
				}
			}
			wantStoppedRead(t, g, logs, &stops, tc, "LEGION-209", pod, nil, orphan)
		})
	}
}

// (k) at the daemon's record: no stop covers P at either of the launch's readings of the stops, and
// the launch's own ordinary read of P finds a commit origin lacks, so it has the daemon record what
// the replacement takes (Options.LaunchTakes) before anything takes P. A stop of a project's pause
// that covers P commits after the launch's second reading and before that record, which reads it in
// its own transaction and refuses the act (runtime.ErrPauseStopCovers). The launch keeps P: it
// patches nothing, is told of no replacement, and waits for P's update round, and one line names
// P's uid and the ordinary read that found the commit. The control is a record that fails for
// another reason, which fails the launch as before, with P kept and no wait for a round.
func TestALaunchKeepsAPodWhoseReplacementsRecordAPauseStopRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		waits   bool
	}{
		{name: "a stop committed before the record", refusal: fmt.Errorf("record the replacement: %w", runtime.ErrPauseStopCovers), waits: true},
		{name: "control: a record that cannot be written", refusal: errors.New("the store is unreachable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stops pauseStops
			var took tookLaunches
			var recorded atomic.Int32
			logs := &lockedLog{}
			g := newRig(t, nil, append(withStoppedLaunch(&stops, logs, oneCommitRead), withOptions(func(o *Options) {
				o.LaunchTook = took.record
				o.LaunchTakes = func(context.Context, runtime.TakenPod) error { recorded.Add(1); return tc.refusal }
			}))...)
			testerLoc := g.spawn(workerSpec(t))
			name, pod := testerLoc.Sandbox.Name, testerLoc.Sandbox.PodUID
			editSecret(g, roleSecretName(name, claim.RoleReviewer), func(s *corev1.Secret) {
				s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
			})
			g.launcher(otherToken)
			g.clearActions()
			_, err := g.r.Spawn(g.ctx, testSpec(t, otherToken, claim.RoleReviewer, testTree))

			wantPKept(t, g, name, pod)
			if wrote := g.sandboxWrites(); len(wrote) != 0 {
				t.Errorf("the launch whose record was refused wrote %v, want nothing", wrote)
			}
			if n := recorded.Load(); n != 1 || len(took.all()) != 0 {
				t.Errorf("the launch asked the daemon to record %d replacements and told it of %+v, want the one record asked and nothing told", n, took.all())
			}
			if asked, want := stops.questions(), slices.Repeat([]stopAsk{{issue: testTree, pod: pod}}, 2); !slices.Equal(asked, want) {
				t.Errorf("the launch asked the daemon whether a pause's stop covers %+v, want %+v: its first reading and its reading after the ordinary read", asked, want)
			}
			atRecord := logged(t, logs, pauseStopAtRecordLine)
			if !tc.waits {
				var refusal *runtime.AwaitingPodRound
				if err == nil || errors.As(err, &refusal) || !strings.Contains(err.Error(), "the store is unreachable") {
					t.Fatalf("the launch whose record failed answered %v, want the record's failure and no wait for a round", err)
				}
				if len(atRecord) != 0 {
					t.Errorf("the launch logged %+v, want no keep for a pause's stop", atRecord)
				}
				return
			}
			wantWaitsForP(t, err, pod)
			if len(atRecord) != 1 {
				t.Fatalf("the launch logged %+v, want one line of the stop the record refused", atRecord)
			}
			if line := atRecord[0]; line["uid"] != pod || line["workspaceReadPod"] != pod || line["workspaceReadScope"] != "ordinary" || line["workspaceRead"] != "found work" {
				t.Errorf("the line of the stop the record refused is %+v, want of pod %s, naming the ordinary read and that it found work", line, pod)
			}
		})
	}
}

// debugLog is a log written as JSON to logs from Debug up, so a test reads a keep's Debug line.
func debugLog(logs *lockedLog) *slog.Logger {
	return slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// stopAnswers is a PauseStopCovers that answers a launch's questions in turn from answers, the last
// of them again once they run out, and a PauseStopKept that keeps each keep the runtime hands it.
// It records each question.
type stopAnswers struct {
	mu      sync.Mutex
	answers []runtime.PauseStopAnswer
	asked   []stopAsk
	kept    []runtime.KeptPod
}

func (s *stopAnswers) covers(_ context.Context, _ claim.Token, issue, pod string) (runtime.PauseStopAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := s.answers[min(len(s.asked), len(s.answers)-1)]
	s.asked = append(s.asked, stopAsk{issue: issue, pod: pod})
	return answer, nil
}

func (s *stopAnswers) record(_ context.Context, kept runtime.KeptPod) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept = append(s.kept, kept)
}

func (s *stopAnswers) questions() []stopAsk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func (s *stopAnswers) keeps() []runtime.KeptPod {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.kept)
}

// keptStops answers a launch as the daemon does over P, a pod one stop of a project's pause covers
// (internal/daemon's pauseStopCovers), and takes each keep the runtime hands it as the daemon
// records the issue's decline of the pod (internal/daemon's recordPauseStopKept): a read of every
// head while no keep stands, and a keep now, with no read, while one does. changed ends the keep,
// as a live claim's turn or a start of a claim's process ends the decline.
type keptStops struct {
	mu     sync.Mutex
	pod    string
	stands bool
	kept   []runtime.KeptPod
}

// keptStopsWhy is keptStops' reason for a keep now.
const keptStopsWhy = "the issue's decline of the pod stands"

// cover has the stop cover pod.
func (k *keptStops) cover(pod string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pod = pod
}

func (k *keptStops) covers(_ context.Context, _ claim.Token, _, pod string) (runtime.PauseStopAnswer, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case pod == "" || pod != k.pod:
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopNone}, nil
	case k.stands:
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopKeepNow, Why: keptStopsWhy}, nil
	}
	return runtime.PauseStopAnswer{Outcome: runtime.PauseStopReadEveryHead}, nil
}

func (k *keptStops) record(_ context.Context, kept runtime.KeptPod) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.kept = append(k.kept, kept)
	k.stands = true
}

// changed ends the keep that stands.
func (k *keptStops) changed() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stands = false
}

func (k *keptStops) keeps() []runtime.KeptPod {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.kept)
}

// stagedAct is a launch's own act over P, the issue's pod, staged and not yet launched: the rig,
// P's Sandbox name and uid, the issue, the launching claim, the claims whose launchers a read of P
// can go through, spawn, which starts the act's launch once more, and touched, how many of the
// rig's writes so far would end P.
type stagedAct struct {
	g         *rig
	name, pod string
	issue     string
	token     claim.Token
	tokens    []claim.Token
	spawn     func() error
	touched   func() int
}

// stageOwnReplacement stages (k): the tester runs in P, and the reviewer's launcher Secret binds
// another pod (launcherBound), so the reviewer's start would replace P for a reason of its own.
func stageOwnReplacement(t *testing.T, opts []rigOption) stagedAct {
	t.Helper()
	g := newRig(t, nil, opts...)
	testerLoc := g.spawn(workerSpec(t))
	name, pod := testerLoc.Sandbox.Name, testerLoc.Sandbox.PodUID
	editSecret(g, roleSecretName(name, claim.RoleReviewer), func(s *corev1.Secret) {
		s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
	})
	g.launcher(otherToken)
	g.clearActions()
	return stagedAct{g: g, name: name, pod: pod, issue: testTree, token: otherToken, tokens: []claim.Token{workerToken, otherToken},
		spawn: func() error {
			_, err := g.r.Spawn(g.ctx, testSpec(t, otherToken, claim.RoleReviewer, testTree))
			return err
		},
		touched: func() int { return len(g.sandboxWrites()) }}
}

// stageRelabel stages (l): the Sandbox a closed tree left Running holds P, live, with no process of
// the old tree in it, so a launch of the re-admitted root would suspend the Sandbox to relabel it
// for the issue's new tree.
func stageRelabel(t *testing.T, opts []rigOption) stagedAct {
	t.Helper()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeRunning, oldTree)}, opts...)
	g.eventually("the old tree's pod in the runtime's pod store", func() bool {
		stored, pod := g.r.storedPod(name), g.pod(name)
		return stored != nil && pod != nil && stored.UID == pod.UID
	})
	pod := string(g.pod(name).UID)
	g.launcher(orphan)
	g.clearActions()
	spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
	spec.Tree = "LEGION-209"
	return stagedAct{g: g, name: name, pod: pod, issue: "LEGION-209", token: orphan, tokens: []claim.Token{orphan},
		spawn: func() error {
			_, err := g.r.Spawn(g.ctx, spec)
			return err
		},
		touched: func() int { return relabelsOf(g) + suspensions(t, g, name) }}
}

// wantKeptNowForP holds err, a launch's answer, to the refusal of a launch that keeps P because the
// daemon keeps it now: runtime.AwaitingPodRound naming P, with the daemon's reason, why.
func wantKeptNowForP(t *testing.T, err error, pod, why string) {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || refusal.Pod.Sandbox.PodUID != pod || !strings.Contains(refusal.Reason, why) {
		t.Fatalf("the launch answered %v, want a wait for the update round of P, %s, which the daemon keeps now: %s", err, pod, why)
	}
}

// The daemon keeps P now (runtime.PauseStopKeepNow), as it does while a pause of the project is in
// force and a sibling's machine is in a decision, which can be the pause's stop of that sibling,
// not yet owed or recorded. The launch keeps P for that answer with no read of its own: it touches
// nothing of P, has the daemon record nothing, and waits for P's update round with the daemon's
// reason; it logs one line at Debug, which names P's uid, the read it made before the answer and
// that reason, and no line of a read of every head. At the replacement's first reading (k) and at
// the relabel's one reading (l) it sends no read at all. At the replacement's second reading, after
// an ordinary read that found nothing, it has made that read alone and writes no record of what
// the replacement takes. The control answers that no stop covers P at either reading, and the
// replacement goes on over its ordinary read.
//
// Where the runtime reads a keep now as no stop, each kept case replaces or relabels P.
func TestALaunchKeepsAPodTheDaemonKeepsNowWithNoReadOfItsOwn(t *testing.T) {
	t.Parallel()
	keep := runtime.PauseStopAnswer{Outcome: runtime.PauseStopKeepNow,
		Why: "a project's pause is in force and the machine of the tester is in a decision, which can be the pause's stop of it, not yet published"}
	none := runtime.PauseStopAnswer{Outcome: runtime.PauseStopNone}
	for _, tc := range []struct {
		name    string
		stage   func(*testing.T, []rigOption) stagedAct
		answers []runtime.PauseStopAnswer
		keeps   bool
		reads   []bool
		read    string
	}{
		{name: "the replacement's first reading", stage: stageOwnReplacement, answers: []runtime.PauseStopAnswer{keep}, keeps: true, read: "none"},
		{name: "the replacement's second reading", stage: stageOwnReplacement, answers: []runtime.PauseStopAnswer{none, keep}, keeps: true,
			reads: []bool{false}, read: "found no work"},
		{name: "the relabel's one reading", stage: stageRelabel, answers: []runtime.PauseStopAnswer{keep}, keeps: true, read: "none"},
		{name: "control: no stop at either reading", stage: stageOwnReplacement, answers: []runtime.PauseStopAnswer{none, none}, reads: []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stops := &stopAnswers{answers: tc.answers}
			var recorded atomic.Int32
			logs := &lockedLog{}
			act := tc.stage(t, []rigOption{withWorkspaceRead(cleanRead), withOptions(func(o *Options) {
				o.PauseStopCovers, o.PauseStopKept = stops.covers, stops.record
				o.LaunchTakes = func(context.Context, runtime.TakenPod) error { recorded.Add(1); return nil }
				o.Log = debugLog(logs)
			})})
			err := act.spawn()

			if asked, want := stops.questions(), slices.Repeat([]stopAsk{{issue: act.issue, pod: act.pod}}, len(tc.answers)); !slices.Equal(asked, want) {
				t.Errorf("the launch asked the daemon whether a pause's stop covers %+v, want %+v", asked, want)
			}
			if scopes := readScopes(act.g, act.tokens...); !slices.Equal(scopes, tc.reads) {
				t.Errorf("the launchers were sent reads of the scopes %v (true for every head), want %v", scopes, tc.reads)
			}
			keptNow := logged(t, logs, pauseStopKeptNowLine)
			if !tc.keeps {
				if err != nil {
					t.Fatalf("the reviewer's start = %v, want P replaced", err)
				}
				if act.touched() == 0 || len(keptNow) != 0 {
					t.Fatalf("the launch wrote %v and logged %+v, want P replaced and no keep", act.g.sandboxWrites(), keptNow)
				}
				return
			}
			wantKeptNowForP(t, err, act.pod, keep.Why)
			wantPKept(t, act.g, act.name, act.pod)
			if n := act.touched(); n != 0 {
				t.Errorf("the kept launch made %d writes that would end P (%v), want none", n, act.g.writes())
			}
			if n, kept := recorded.Load(), stops.keeps(); n != 0 || len(kept) != 0 {
				t.Errorf("the kept launch had the daemon record %d replacements and the keeps %+v, want none", n, kept)
			}
			if read := len(logged(t, logs, pauseStopReadKeptLine)) + len(logged(t, logs, pauseStopReadCleanLine)) + len(logged(t, logs, pauseStopDuringReadLine)); read != 0 {
				t.Errorf("the kept launch logged %d lines of a read of P or a stop during one, want none", read)
			}
			if len(keptNow) != 1 {
				t.Fatalf("the kept launch logged %+v, want one line of the daemon's keep", keptNow)
			}
			if line := keptNow[0]; line["level"] != "DEBUG" || line["uid"] != act.pod || line["reason"] != keep.Why || line["workspaceRead"] != tc.read {
				t.Errorf("the line of the daemon's keep is %+v, want at Debug, of pod %s, with the daemon's reason and the read before it: %s", line, act.pod, tc.read)
			}
		})
	}
}

// A launch keeps P, a pod a stop of a project's pause covers, over the launcher's read of every
// head of its disk, which finds the commit no bookmark names: it hands the daemon the keep
// (Options.PauseStopKept), with its claim, the issue, P's uid, the moment the read began and the
// work it found, and logs the keep's Warn line. The claim's wait tries the same launch again, and
// the daemon, whose decline of P stands, keeps P now: the try sends no read, logs no second Warn
// line, hands the daemon nothing and waits for P's update round again. Once something that can
// change what the read finds has happened (a live claim's turn, say), the daemon has the launcher
// read every head again, and that read keeps P again. Each act of a launch's own is tried: the
// replacement for its own reason (k) and the relabel (l), after which no update round may come.
//
// Where the runtime hands the daemon no keep, every try reads every head of P's disk again.
func TestALaunchThatKeepsACoveredPodReadsItsDiskAgainOnlyOnceTheDaemonSaysItMayHaveChanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stage func(*testing.T, []rigOption) stagedAct
	}{
		{name: "the replacement for the launch's own reason", stage: stageOwnReplacement},
		{name: "the relabel for the issue's new tree", stage: stageRelabel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stops := &keptStops{}
			logs := &lockedLog{}
			act := tc.stage(t, []rigOption{withWorkspaceRead(unbookmarkedRead), withOptions(func(o *Options) {
				o.PauseStopCovers, o.PauseStopKept = stops.covers, stops.record
				o.Log = debugLog(logs)
			})})
			stops.cover(act.pod)
			want := func(try string, reads, warned, kept, keptNow int) {
				t.Helper()
				wantPKept(t, act.g, act.name, act.pod)
				if n := act.touched(); n != 0 {
					t.Errorf("%s made %d writes that would end P (%v), want none", try, n, act.g.writes())
				}
				if scopes := readScopes(act.g, act.tokens...); !slices.Equal(scopes, slices.Repeat([]bool{false}, reads)) {
					t.Errorf("after %s the launchers were sent reads of the scopes %v (true for the all-head read), want %d reads that count side heads, one ordinary frame each", try, scopes, reads)
				}
				if lines := logged(t, logs, pauseStopReadKeptLine); len(lines) != warned {
					t.Errorf("after %s the launch logged the keep over a read %d times, want %d", try, len(lines), warned)
				}
				if got := stops.keeps(); len(got) != kept {
					t.Errorf("after %s the launch handed the daemon the keeps %+v, want %d", try, got, kept)
				}
				if lines := logged(t, logs, pauseStopKeptNowLine); len(lines) != keptNow {
					t.Errorf("after %s the launch logged the daemon's keep now %d times, want %d", try, len(lines), keptNow)
				}
			}

			wantWaitsForP(t, act.spawn(), act.pod)
			want("the first try", 1, 1, 1, 0)
			if kept := stops.keeps(); len(kept) == 1 {
				got := kept[0]
				if got.Claim != act.token || got.Issue != act.issue || got.PodUID != act.pod || !got.At.Equal(act.g.r.now()) ||
					got.Err != nil || got.Work.Count != 1 || !slices.Equal(got.Work.Commits, []string{tookCommit}) {
					t.Errorf("the keep handed the daemon is %+v, want the claim %s, the issue %s, P (%s), the read's moment %s and the commit %s",
						got, act.token, act.issue, act.pod, act.g.r.now(), tookCommit)
				}
			}

			wantKeptNowForP(t, act.spawn(), act.pod, keptStopsWhy)
			want("the try with nothing changed", 1, 1, 1, 1)

			stops.changed()
			wantWaitsForP(t, act.spawn(), act.pod)
			want("the try after a change", 2, 2, 2, 1)
		})
	}
}
