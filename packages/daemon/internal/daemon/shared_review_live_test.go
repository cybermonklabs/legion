//go:build e2e

// The shared-review pod driver owns the worker stream until the script's final done handshake.
// The script runs the shared writable fixture as the actual reviewer in the issue pod. Agent
// Sandbox, gVisor, role-init, the image's tools, and Spawn/Resume are real. Only the model agent,
// store's initial-launch answers and credentials are stand-ins; no external write is made. The
// resume-directory stages run the image's own Oh My Pi as the reviewer instead of the stand-in,
// through the script's wrapper (scripts/e2e/testdata/shared-review/real-omp.sh), under a
// file-storage home of its own and never the session database.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const sharedReviewLiveIssue = "REVIEW-1"
const sharedReviewLiveWait = 30 * time.Minute

// sharedReviewUnsupportedIssue is the issue whose pod a daemon below the review-shared-workspace
// entry makes, for the unsupported route (unsupportedResumeDirectory).
const sharedReviewUnsupportedIssue = "REVIEW-2"

// The spec.Env marker of a launch whose agent is the image's Oh My Pi rather than the stand-in:
// the path of the script's real-omp.sh in the pod, and what that wrapper does with the
// --resume-in-cwd the runtime sends. resume-in-cwd passes it on; drop-resume-in-cwd takes it out,
// the negative control; lacks-resume-in-cwd fails on it, as an Oh My Pi without the option does.
// Every launch without the marker keeps the stand-in.
const (
	realOmpVariable     = "LEGION_E2E_REAL_OMP"
	realOmpModeVariable = "LEGION_E2E_REAL_OMP_MODE"
)

// The stand-in retains its session in the test-owned issue checkout and records the actual
// runtime argv. On ResumeByAgent it resolves the given id itself, as that runtime path requires,
// refusing an absent/different session. It never opens the placeholder session DB. This proves
// runtime session routing, not a real Oh My Pi conversation or a model's reasoning. A launch
// whose spec.Env names realOmpVariable execs that wrapper instead, with the runtime's argv.
const sharedReviewLiveAgent = `
set -eu
if [ -n "${LEGION_E2E_REAL_OMP:-}" ]; then exec sh "$LEGION_E2E_REAL_OMP" agent "$@"; fi
[ "${LEGION_ROLE:-}" = reviewer ] || exec sleep infinity
record="$LEGION_WORKSPACE/.c53-reviewer-agent"
printf '%s\n' "$@" >"$record.argv"
mode=fresh
session=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
while [ "$#" -gt 0 ]; do
  case $1 in
    --session-id) shift; session=$1 ;;
    --resume) shift; session=$1; mode=resumed ;;
    --resume=*) session=${1#*=}; mode=resumed ;;
  esac
  shift
done
if [ "$mode" = resumed ]; then
  [ -n "$session" ] && [ -f "$record" ] && grep -qx "session=$session" "$record" || {
    echo 'review fixture agent: recorded session is missing or different' >&2
    exit 1
  }
fi
printf 'session=%s\nmode=%s\nhead=%s\nbase=%s\n' "$session" "$mode" "${LEGION_REVIEW_HEAD:-}" "${LEGION_REVIEW_BASE:-}" >"$record.part"
mv "$record.part" "$record"
exec sleep infinity
`

// sharedReviewAgent is every runtime of the proof's agent: sharedReviewLiveAgent.
func sharedReviewAgent(opts *sandbox.Options) {
	opts.Agent = []string{"/bin/sh", "-c", sharedReviewLiveAgent, "shared-review-agent"}
}

// TestSharedReviewerInKindLive hands the script the actual pod and fresh/relaunched launch
// records. The script commits A normally, observes the reviewer, then commits B normally so the
// checkout really moves. The second launch is Resume on the recorded stand-in session, generation
// 2 in the same issue pod. Then the resume-directory stage resumes the image's Oh My Pi in that
// pod from sessions recorded elsewhere (resumeDirectoryInPod), and the unsupported route runs once
// in a second issue pod (unsupportedResumeDirectory). The driver's final wait is essential: a
// shim cannot start its agent without the still-live worker stream acknowledging its hello.
func TestSharedReviewerInKindLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the operator's explicit live-proof inputs.
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
		"LEGION_E2E_POD", "LEGION_E2E_COMMITS", "LEGION_E2E_RESULT", "LEGION_E2E_MOVED", "LEGION_E2E_RELAUNCHED", "LEGION_E2E_DONE",
		"LEGION_E2E_RESUME_DIRECTORY"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/shared-review-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is not the proof's throwaway kind context", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	path := writeBurstableLiveConfig(t, filepath.Join(env["LEGION_E2E_WORK"], "shared-review"), "REVIEW", env["LEGION_E2E_STREAM_HOST"],
		env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], sharedCloneLiveResources)
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	roots := startLiveRoots(ctx, t, cfg, log, burstableLiveRepository, "master", sharedReviewAgent)
	pod := roots.launch(sharedReviewLiveIssue)
	if liveString(pod.Spec.RuntimeClassName) != "gvisor" {
		t.Fatalf("pod %s runs under %q, want gvisor", pod.Name, liveString(pod.Spec.RuntimeClassName))
	}
	where := pod.Namespace + "/" + pod.Name
	roots.launchInPod(pod, claim.RoleImplementer, 1, "", "", nil, "")
	writeSharedReviewLiveFile(t, env["LEGION_E2E_POD"], where)

	commits := strings.Fields(awaitLiveFile(ctx, t, env["LEGION_E2E_COMMITS"], sharedReviewLiveWait, "fixture base and A"))
	if len(commits) != 2 || !reviewround.IsHead(commits[0]) || !reviewround.IsHead(commits[1]) {
		t.Fatalf("%s holds %q, want `<base> <head>`, two full commit IDs", env["LEGION_E2E_COMMITS"], commits)
	}
	base, head := commits[0], commits[1]
	first := roots.launchInPod(pod, claim.RoleReviewer, 1, head, base, nil, "")
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RESULT"], where+" "+base+" "+head+" Spawn generation=1")

	moved := strings.Fields(awaitLiveFile(ctx, t, env["LEGION_E2E_MOVED"], sharedReviewLiveWait, "fixture B and the observed reviewer session"))
	if len(moved) != 2 || !reviewround.IsHead(moved[0]) || moved[0] == head {
		t.Fatalf("%s holds %q, want `<B> <recorded session>` with B other than A", env["LEGION_E2E_MOVED"], moved)
	}
	second := roots.launchInPod(pod, claim.RoleReviewer, 2, moved[0], base, &first, moved[1])
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RELAUNCHED"], where+" "+base+" "+moved[0]+" Resume generation=2 session="+moved[1])
	last := roots.resumeDirectoryInPod(env["LEGION_E2E_RESUME_DIRECTORY"], pod, second, moved[0], base)
	roots.missingCommitInPod(env["LEGION_E2E_RESUME_DIRECTORY"], pod, last, moved[1])
	roots.unsupportedResumeDirectory(cfg, log, env["LEGION_E2E_RESUME_DIRECTORY"], env["LEGION_E2E_IMAGE"])
	awaitLiveFile(ctx, t, env["LEGION_E2E_DONE"], sharedReviewLiveWait, "the final reviewer observation at B")
}

// launchInPod uses the runtime's normal launch/resume path and independent identity checks. A
// resumed generation replaces only its role in the same pod. No service/credential gate changes.
func (l *liveRoots) launchInPod(pod *corev1.Pod, role claim.Role, generation uint64, head, base string, prev *runtime.Locator, session string) runtime.Locator {
	l.t.Helper()
	loc, err := l.startInPod(pod, podLaunch{rt: l.rt, issue: sharedReviewLiveIssue, role: role, generation: generation, head: head, base: base, prev: prev, session: session})
	if err != nil {
		l.t.Fatal(err)
	}
	return loc
}

// podLaunch is one launch startInPod makes: through rt, of role's claim of issue at generation,
// told the recorded head and base, a Resume of prev by session when session is set, which the
// agent's own command resolves (ResumeByAgent), and a Spawn otherwise, with env as its spec.Env
// and InPlaceOfResume as supervise's startFresh sets it.
type podLaunch struct {
	rt              *sandbox.Runtime
	issue           string
	role            claim.Role
	generation      uint64
	head, base      string
	prev            *runtime.Locator
	session         string
	env             map[string]string
	inPlaceOfResume bool
}

// startInPod makes launch in pod and answers its locator, or what refused it: a launch that ran
// elsewhere than pod is refused here too.
func (l *liveRoots) startInPod(pod *corev1.Pod, launch podLaunch) (runtime.Locator, error) {
	l.t.Helper()
	token, err := claim.NewToken(l.project, launch.issue, launch.role)
	if err != nil {
		return runtime.Locator{}, err
	}
	bootToken := fmt.Sprintf("boot-%s-%d", token, launch.generation)
	l.mu.Lock()
	l.boots[bootToken] = token
	l.mu.Unlock()
	spec := liveRootSpec(l.project, launch.issue, token, bootToken, l.prompt, l.repo, l.defaultBranch)
	spec.Role, spec.Generation, spec.ReviewHead, spec.ReviewBase = launch.role, launch.generation, launch.head, launch.base
	spec.Env, spec.InPlaceOfResume = launch.env, launch.inPlaceOfResume
	if launch.session != "" {
		spec.ResumeSession, spec.ResumeByAgent = launch.session, true
	}
	if err := runtime.ValidateSpawnSpec(spec, nil); err != nil {
		return runtime.Locator{}, fmt.Errorf("the %s's launch: %w", launch.role, err)
	}
	started := time.Now()
	action := "Spawn"
	var loc runtime.Locator
	if launch.session == "" {
		loc, err = launch.rt.Spawn(l.ctx, spec)
	} else {
		action = "Resume"
		loc, err = launch.rt.Resume(l.ctx, launch.prev, spec)
	}
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("%s %s generation %d: %w", action, token, launch.generation, err)
	}
	if loc.Sandbox == nil || loc.Sandbox.PodUID != string(pod.UID) {
		return runtime.Locator{}, fmt.Errorf("%s %s generation %d ran in %+v, want pod %s uid %s", action, token, launch.generation, loc.Sandbox, pod.Name, pod.UID)
	}
	fmt.Printf("ok %s %s generation %d in %s/%s head=%s base=%s session=%s in %s\n", action, launch.role, launch.generation,
		pod.Namespace, pod.Name, launch.head, launch.base, launch.session, time.Since(started).Round(time.Second))
	return loc, nil
}

// resumeDirectoryInPod is the resume-directory stage in the issue pod, once the script has
// observed the stand-in at B. As setup the script has recorded two reviewer sessions with the
// image's Oh My Pi, through real-omp.sh in the reviewer's role shell: one in the former ordinary
// workspace of another owner and repository for the issue, which stays on the volume, and one at
// the retired review clone's path, under the empty filesystem the recording generation's
// role-init covered the reviews directory with, which no later generation sees. Each stage is a
// Resume of the reviewer through the runtime at the next generation, by the session's id with
// ResumeByAgent, the one resume form a pod with no session database can make (the launcher is
// told no session to look up), its agent the wrapper running the image's Oh My Pi. The driver
// waits for that Oh My Pi to answer get_state on the worker stream, which it does once it runs
// its session in the directory it runs it in, and then tells the script, which reads the
// agent's /proc and HEAD as the reviewer. The former workspace is resumed first without the
// option, the negative control that must run there, then with it; the retired clone with the
// option and then without it, both of which run in the workspace.
func (l *liveRoots) resumeDirectoryInPod(dir string, pod *corev1.Pod, prev runtime.Locator, head, base string) runtime.Locator {
	l.t.Helper()
	sessions := filepath.Join(dir, "sessions")
	recorded := strings.Fields(awaitLiveFile(l.ctx, l.t, sessions, sharedReviewLiveWait,
		"the real Oh My Pi wrapper and the sessions it recorded at the retired review clone and in the former workspace"))
	if len(recorded) != 3 {
		l.t.Fatalf("%s holds %q, want `<wrapper> <retired clone session> <former workspace session>`", sessions, recorded)
	}
	wrapper, retired, former := recorded[0], recorded[1], recorded[2]
	token, err := claim.NewToken(l.project, sharedReviewLiveIssue, claim.RoleReviewer)
	if err != nil {
		l.t.Fatal(err)
	}
	after := connSequence(l.listener, token)
	for i, stage := range []struct{ name, session, mode string }{
		{"former-workspace-control", former, "drop-resume-in-cwd"},
		{"former-workspace", former, "resume-in-cwd"},
		{"retired-review-clone", retired, "resume-in-cwd"},
		{"retired-review-clone-without-option", retired, "drop-resume-in-cwd"},
	} {
		generation := uint64(3 + i)
		loc, err := l.startInPod(pod, podLaunch{rt: l.rt, issue: sharedReviewLiveIssue, role: claim.RoleReviewer, generation: generation,
			head: head, base: base, prev: &prev, session: stage.session, env: map[string]string{realOmpVariable: wrapper, realOmpModeVariable: stage.mode}})
		if err != nil {
			l.t.Fatal(err)
		}
		after = awaitAgentState(l.ctx, l.t, l.listener, token, after, stage.name)
		l.handshake(dir, stage.name, fmt.Sprintf("%s/%s generation=%d session=%s mode=%s", pod.Namespace, pod.Name, generation, stage.session, stage.mode))
		prev = loc
	}
	return prev
}

// The tester's missing-commit stage (missingCommitInPod): the head of a closed octocat/Hello-World
// pull request whose fork is deleted, whose parent is the repository's master tip, which the
// issue pod's workspace stands on; and an id GitHub does not hold.
const (
	sharedReviewMissingHead = "58160206eef3b206f4ac14f4fa47d3c6de93a9e2"
	sharedReviewMissingBase = "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d"
	sharedReviewAbsentHead  = "1234567890123456789012345678901234567890"
)

// missingCommitInPod is the tester's missing-commit stage, once the script has read that the
// shared store lacks sharedReviewMissingHead and has written missing-commit-ready: a Resume of the
// stand-in reviewer by its session at generation 7, told that head over sharedReviewMissingBase,
// whose role-init must fetch the head from GitHub before the agent starts; then a Resume at
// generation 8 told sharedReviewAbsentHead, whose role-init must stop with its cause. The driver
// hands the script each launch and what Resume answered, and waits for its observation.
func (l *liveRoots) missingCommitInPod(dir string, pod *corev1.Pod, prev runtime.Locator, session string) {
	l.t.Helper()
	awaitLiveFile(l.ctx, l.t, filepath.Join(dir, "missing-commit-ready"), sharedReviewLiveWait, "the script's read that the store lacks the missing head")
	loc, err := l.startInPod(pod, podLaunch{rt: l.rt, issue: sharedReviewLiveIssue, role: claim.RoleReviewer, generation: 7,
		head: sharedReviewMissingHead, base: sharedReviewMissingBase, prev: &prev, session: session})
	if err != nil {
		l.t.Fatal(err)
	}
	l.handshake(dir, "missing-commit", fmt.Sprintf("%s/%s generation=7 session=%s head=%s base=%s", pod.Namespace, pod.Name, session,
		sharedReviewMissingHead, sharedReviewMissingBase))
	answer := "resume=started"
	if _, err := l.startInPod(pod, podLaunch{rt: l.rt, issue: sharedReviewLiveIssue, role: claim.RoleReviewer, generation: 8,
		head: sharedReviewAbsentHead, base: sharedReviewMissingBase, prev: &loc, session: session}); err != nil {
		answer = "resume=refused error=" + strings.Join(strings.Fields(err.Error()), " ")
	}
	l.handshake(dir, "missing-commit-absent", fmt.Sprintf("%s/%s generation=8 session=%s head=%s base=%s %s", pod.Namespace, pod.Name, session,
		sharedReviewAbsentHead, sharedReviewMissingBase, answer))
}

// unsupportedResumeDirectory shows the unsupported route once: an Oh My Pi resume into a kept pod
// that cannot show its Oh My Pi takes --resume-in-cwd is refused before anything starts, and the
// fresh Spawn that supervise's startFresh makes in its place (SessionLossResumeDirectoryUnknown)
// runs in the workspace. The kind driver runs no supervisor, so it makes that Spawn itself: the
// same spec with no resume field and InPlaceOfResume set.
//
// A maker runtime whose contract is one below the task-branch-adoption entry and at or above
// the reviewer-own-clone floor makes the issue's pod on the configured image, on a worker stream
// of its own, and starts the architect and a stand-in reviewer there, so the template records that
// maker. The stage uses the issue's own branch and no merged heads: lacking task-branch adoption
// and merged-head handling therefore holds no launch (taskBranchWaitsForItsPod, mergedHeadsDrift).
// Then the daemon restarts as a later release configured on another worker image would: the
// maker and its stream end, so the pod's launchers and shims dial again, and a resumer runtime,
// with the daemon's own contracts (sandboxContracts) and the same image under another reference
// (imageByAnotherReference), listens at the same address. It must read the pod as made below the
// entry on another image. Every reviewer launch of the route runs the wrapper as an Oh My Pi that
// lacks the option (lacks-resume-in-cwd), which fails on --resume-in-cwd. For the session the
// script recorded in the launch directory and for the one it recorded in the issue's former
// workspace, a Resume by the id must answer runtime.ErrResumeDirectoryUnknown and leave the
// reviewer's connection as it was, and the Spawn after it must start an Oh My Pi that answers
// get_state. The script reads that nothing started at the refusal and that the fresh agent runs
// in the workspace.
func (l *liveRoots) unsupportedResumeDirectory(cfg config.Config, log *slog.Logger, dir, image string) {
	t := l.t
	t.Helper()
	issue := sharedReviewUnsupportedIssue
	entry, floor := api.DaemonAPITaskBranchAdoption(), api.DaemonAPIFloor()
	maker := entry - 1
	if maker < floor {
		t.Fatalf("the task-branch-adoption entry is %d and the floor %d: no contract below the entry is at or above the floor", entry, floor)
	}
	listening, endListener := context.WithCancel(l.ctx)
	defer endListener()
	makerStream, makerStreamEnded := l.listen(listening, cfg, log, "tcp://"+cfg.Bind+":0")
	making, endMaker := context.WithCancel(l.ctx)
	defer endMaker()
	makerRT, _, err := burstableLiveRuntime(making, cfg, l.restConfig, makerStream, l.leakCheckAPI, log, l.repo, sharedReviewAgent,
		func(o *sandbox.Options) { o.Contracts.Daemon = maker })
	if err != nil {
		t.Fatalf("the maker runtime at contract %d: %v", maker, err)
	}
	pod := l.spawnRoot(makerRT, issue)
	stood, err := l.startInPod(pod, podLaunch{rt: makerRT, issue: issue, role: claim.RoleReviewer, generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	writeSharedReviewLiveFile(t, filepath.Join(dir, "unsupported-pod"), fmt.Sprintf("%s/%s maker=%d entry=%d floor=%d", pod.Namespace, pod.Name, maker, entry, floor))
	sessionsFile := filepath.Join(dir, "unsupported-sessions")
	recorded := strings.Fields(awaitLiveFile(l.ctx, t, sessionsFile, sharedReviewLiveWait,
		"the wrapper and the sessions recorded in the launch directory and in the former workspace of "+issue))
	if len(recorded) != 3 {
		t.Fatalf("%s holds %q, want `<wrapper> <launch directory session> <former workspace session>`", sessionsFile, recorded)
	}
	wrapper := recorded[0]

	address := makerStream.Addr()
	endMaker()
	endListener()
	<-makerStreamEnded
	resuming, endResumer := context.WithCancel(l.ctx)
	defer endResumer()
	resumerStream, _ := l.listen(resuming, cfg, log, address)
	other := imageByAnotherReference(t, image)
	resumer, _, err := burstableLiveRuntime(resuming, cfg, l.restConfig, resumerStream, l.leakCheckAPI, log, l.repo, sharedReviewAgent,
		func(o *sandbox.Options) { o.Image = other })
	if err != nil {
		t.Fatalf("the resumer runtime on %s: %v", other, err)
	}
	made, live := resumer.IssuePodContract(issue)
	if !live || !made.Present || made.Recorded != strconv.Itoa(maker) || made.Pod != string(pod.UID) {
		t.Fatalf("the resumer reads the pod of %s as %+v (live %t); want pod %s recording its maker at %d", issue, made, live, pod.UID, maker)
	}
	if got := resumer.IssuePodImage(issue); got != runtime.PodImageOther {
		t.Fatalf("the resumer configured on %s reads the pod of %s on image state %v; want it on another image", other, issue, got)
	}
	fmt.Printf("   the resumer, at contract %d on %s, reads pod %s as made at contract %s, below the entry %d, on another image\n",
		api.DaemonAPIVersion(), other, pod.UID, made.Recorded, entry)
	token, err := claim.NewToken(l.project, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	after := awaitConn(l.ctx, t, resumerStream, token, "the stand-in reviewer's shim to dial the restarted daemon")
	env := map[string]string{realOmpVariable: wrapper, realOmpModeVariable: "lacks-resume-in-cwd"}
	prev, running, generation := stood, uint64(1), uint64(1)
	for i, recordedIn := range []string{"launch-directory", "former-workspace"} {
		generation++
		_, err := l.startInPod(pod, podLaunch{rt: resumer, issue: issue, role: claim.RoleReviewer, generation: generation, prev: &prev,
			session: recorded[1+i], env: env})
		if !errors.Is(err, runtime.ErrResumeDirectoryUnknown) {
			t.Fatalf("the resume of the session recorded in the %s = %v; want runtime.ErrResumeDirectoryUnknown", recordedIn, err)
		}
		if now := connSequence(resumerStream, token); now != after {
			t.Fatalf("the refused resume of the session recorded in the %s moved the reviewer's connection from %d to %d; want nothing started", recordedIn, after, now)
		}
		l.handshake(dir, "refused-"+recordedIn, fmt.Sprintf("%s/%s generation=%d running=%d cause=%s error=%s",
			pod.Namespace, pod.Name, generation, running, supervise.SessionLossResumeDirectoryUnknown, err))
		generation++
		fresh, err := l.startInPod(pod, podLaunch{rt: resumer, issue: issue, role: claim.RoleReviewer, generation: generation, env: env, inPlaceOfResume: true})
		if err != nil {
			t.Fatalf("the fresh Spawn in place of the resume of the session recorded in the %s: %v", recordedIn, err)
		}
		after = awaitAgentState(l.ctx, t, resumerStream, token, after, "the fresh agent in place of the "+recordedIn+" resume")
		l.handshake(dir, "fresh-"+recordedIn, fmt.Sprintf("%s/%s generation=%d", pod.Namespace, pod.Name, generation))
		prev, running = fresh, generation
	}
}

// spawnRoot launches the root architect of issue through rt's Spawn, as launch does through the
// proof's own runtime, and returns the issue pod as the API server holds it once the launch
// returned.
func (l *liveRoots) spawnRoot(rt *sandbox.Runtime, issue string) *corev1.Pod {
	l.t.Helper()
	token, err := claim.NewToken(l.project, issue, claim.RoleArchitect)
	if err != nil {
		l.t.Fatal(err)
	}
	bootToken := "boot-" + string(token)
	l.mu.Lock()
	l.boots[bootToken] = token
	l.mu.Unlock()
	loc, err := rt.Spawn(l.ctx, liveRootSpec(l.project, issue, token, bootToken, l.prompt, l.repo, l.defaultBranch))
	if err != nil {
		l.t.Fatalf("Spawn %s: %v", token, err)
	}
	pods, err := l.clients.CoreV1().Pods(l.namespace).List(l.ctx, metav1.ListOptions{})
	if err != nil {
		l.t.Fatal(err)
	}
	for i := range pods.Items {
		if string(pods.Items[i].UID) == loc.Sandbox.PodUID {
			return &pods.Items[i]
		}
	}
	l.t.Fatalf("no pod in %s has the launched uid %s", l.namespace, loc.Sandbox.PodUID)
	return nil
}

// listen is a worker stream at addr that admits the boot tokens l launches with, as
// startLiveRoots's does, and a channel closed once its events have ended, after ctx ends. An
// address another stream held a moment ago may still be held, so the bind is tried again for up
// to 30 seconds.
func (l *liveRoots) listen(ctx context.Context, cfg config.Config, log *slog.Logger, addr string) (*stream.Listener, <-chan struct{}) {
	l.t.Helper()
	resolve := func(presented string) (claim.Token, uint64, bool, bool, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		token, ok := l.boots[presented]
		if !ok {
			return "", 0, false, false, nil
		}
		return token, 1, false, true, nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		listener, err := stream.Listen(ctx, addr, resolve, stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: log})
		if err == nil {
			ended := make(chan struct{})
			go func() {
				for range listener.Events() {
				}
				close(ended)
			}()
			return listener, ended
		}
		if time.Now().After(deadline) {
			l.t.Fatalf("the worker stream at %s: %v", addr, err)
		}
		time.Sleep(time.Second)
	}
}

// connSequence is the number of token's live connection on listener, and 0 where it has none.
func connSequence(listener *stream.Listener, token claim.Token) uint64 {
	if conn, ok := listener.Conn(token); ok {
		return conn.Sequence()
	}
	return 0
}

// awaitConn waits for a live connection of token on listener, for up to five minutes, and answers
// its number.
func awaitConn(ctx context.Context, t *testing.T, listener *stream.Listener, token claim.Token, what string) uint64 {
	t.Helper()
	waiting, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	conn, err := listener.Await(waiting, token)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return conn.Sequence()
}

// awaitAgentState waits, for up to five minutes, for the shim of token's newest launch to connect
// to listener after the connection numbered after, and for its Oh My Pi to answer get_state there,
// which it does once it runs the session it started or resumed in the directory it runs it in. It
// answers that connection's number.
func awaitAgentState(ctx context.Context, t *testing.T, listener *stream.Listener, token claim.Token, after uint64, what string) uint64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	last := errors.New("no connection after it")
	for {
		if conn, ok := listener.Conn(token); ok && conn.Sequence() > after {
			asking, cancel := context.WithTimeout(ctx, time.Minute)
			_, err := conn.GetState(asking)
			cancel()
			if err == nil {
				return conn.Sequence()
			}
			last = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no Oh My Pi of %s answered get_state on a connection after number %d within five minutes: %v", what, token, after, last)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", what, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// handshake tells the script, in the file name under dir, the launch it is to observe, and waits
// for its name.done once it has observed it.
func (l *liveRoots) handshake(dir, name, line string) {
	l.t.Helper()
	writeSharedReviewLiveFile(l.t, filepath.Join(dir, name), line)
	awaitLiveFile(l.ctx, l.t, filepath.Join(dir, name+".done"), sharedReviewLiveWait, "its observation of "+name)
}

// imageByAnotherReference is image, a reference by digest, as a reference to the same digest with
// a tag beside it. A runtime configured with it reads every pod made on image as made on another
// image (imageDrift), as a daemon of a later release configured on a later worker image reads a
// pod an earlier one made. The resumer makes no pod: each of its launches keeps the pod the maker
// made.
func imageByAnotherReference(t *testing.T, image string) string {
	t.Helper()
	name, digest, ok := strings.Cut(image, "@sha256:")
	if !ok || strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		t.Fatalf("the worker image %q is not a reference by digest alone", image)
	}
	return name + ":c53-resume-in-cwd@sha256:" + digest
}

// Write whole and rename, so a script never reads a partially written handshake.
func writeSharedReviewLiveFile(t *testing.T, path, line string) {
	t.Helper()
	if err := os.WriteFile(path+".part", []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".part", path); err != nil {
		t.Fatal(err)
	}
}
