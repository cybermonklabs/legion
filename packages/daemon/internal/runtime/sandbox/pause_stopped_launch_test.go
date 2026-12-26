package sandbox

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

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const stoppedHead = "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d"

var (
	unbookmarkedRead = shimwire.WorkspaceWorkResult{OK: true, Head: stoppedHead, Count: 1, Commits: []string{tookCommit}, AllHeads: true}
	unaffirmedRead   = shimwire.WorkspaceWorkResult{OK: true, Head: stoppedHead}
	cleanRead        = shimwire.WorkspaceWorkResult{OK: true, Head: stoppedHead, AllHeads: true}
)

type stopAsk struct{ issue, pod string }

type pauseStops struct {
	mu    sync.Mutex
	pod   string
	from  int
	asked []stopAsk
}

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

const (
	noStop         = 0
	stopBefore     = 1
	stopDuringRead = 2
)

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
	{name: "a_stop_made_during_the_read", answer: unaffirmedRead, stopAt: stopDuringRead, keeps: true, found: "found no work"},
	{name: "a_pod_that_is_not_live", answer: cleanRead, stopAt: stopBefore, notLive: true, keeps: true, found: "failed", because: "is not live"},
	{name: "control:_no_stop_covers_the_pod", answer: oneCommitRead, stopAt: noStop},
	{name: "control:_no_stop_covers_the_pod_that_is_not_live", answer: cleanRead, stopAt: noStop, notLive: true},
}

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

func withStoppedLaunch(stops *pauseStops, logs *logtest.Buffer, answer shimwire.WorkspaceWorkResult) []rigOption {
	return withStoppedLaunchOf(stops, logs, func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult { return answer })
}

func withStoppedLaunchOf(stops *pauseStops, logs *logtest.Buffer, answer func(shimwire.WorkspaceWork) shimwire.WorkspaceWorkResult) []rigOption {
	return []rigOption{withWorkspaceReadOf(answer), withOptions(func(o *Options) {
		o.PauseStopCovers = stops.covers
		o.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	})}
}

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

func wantStoppedRead(t *testing.T, g *rig, logs *logtest.Buffer, stops *pauseStops, tc stoppedLaunchCase, issue, pod string, ordinary []bool, tokens ...claim.Token) {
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
		wantScopes = []bool{true}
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

func stringOf(value any) string {
	text, _ := value.(string)
	return text
}

func wantWaitsForP(t *testing.T, err error, pod string) {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || refusal.Pod.Sandbox.PodUID != pod || !strings.Contains(refusal.Reason, "a project's pause stopped a role in pod") {
		t.Fatalf("the launch answered %v, want a wait for the update round of P, %s, which a pause's stop keeps", err, pod)
	}
}

func wantPKept(t *testing.T, g *rig, name, pod string) {
	t.Helper()
	switch p := g.pod(name); {
	case p == nil:
		t.Errorf("the issue has no pod after the kept launch, want P, %s, kept", pod)
	case string(p.UID) != pod || p.DeletionTimestamp != nil:
		t.Errorf("the issue's pod after the kept launch is %s (being deleted: %t), want P, %s, kept", p.UID, p.DeletionTimestamp != nil, pod)
	}
}

func sandboxState(g *rig, name string) string {
	s := g.sandbox(name)
	if s == nil {
		return "no Sandbox"
	}
	return fmt.Sprintf("the Sandbox of tree %s, %s", s.Labels[labelTree], s.mode())
}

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

func relabelsOf(g *rig) int {
	relabels := 0
	for _, w := range g.writes() {
		if w.resource == "sandboxes" && w.verb == "patch" && strings.Contains(w.patch, labelPatchPath(labelTree)) {
			relabels++
		}
	}
	return relabels
}

func TestALaunchReplacesAPodAPauseStoppedARoleInForItsOwnReasonOnlyOverACleanReadOfEveryHead(t *testing.T) {
	t.Parallel()
	for _, tc := range stoppedLaunchCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stops pauseStops
			var took tookLaunches
			var recorded atomic.Int32
			logs := &logtest.Buffer{}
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
					want.Work = runtime.WorkspaceWork{Head: stoppedHead, PodUID: pod, SideHeadsRead: true}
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
			logs := &logtest.Buffer{}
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
			logs := &logtest.Buffer{}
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

func debugLog(logs *logtest.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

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

type keptStops struct {
	mu     sync.Mutex
	pod    string
	stands bool
	kept   []runtime.KeptPod
}

const keptStopsWhy = "the issue's decline of the pod stands"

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

type stagedAct struct {
	g         *rig
	name, pod string
	issue     string
	token     claim.Token
	tokens    []claim.Token
	spawn     func() error
	touched   func() int
}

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

func wantKeptNowForP(t *testing.T, err error, pod, why string) {
	t.Helper()
	var refusal *runtime.AwaitingPodRound
	if !errors.As(err, &refusal) || refusal.Pod.Sandbox.PodUID != pod || !strings.Contains(refusal.Reason, why) {
		t.Fatalf("the launch answered %v, want a wait for the update round of P, %s, which the daemon keeps now: %s", err, pod, why)
	}
}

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
			logs := &logtest.Buffer{}
			act := tc.stage(t, []rigOption{withWorkspaceRead(unaffirmedRead), withOptions(func(o *Options) {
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
			logs := &logtest.Buffer{}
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
				if scopes := readScopes(act.g, act.tokens...); !slices.Equal(scopes, slices.Repeat([]bool{true}, reads)) {
					t.Errorf("after %s the launchers were sent reads of the scopes %v (true for every head), want %d reads of every head", try, scopes, reads)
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
