//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sharedReviewLiveIssue = "REVIEW-1"
const sharedReviewLiveWait = 30 * time.Minute

const sharedReviewUnsupportedIssue = "REVIEW-2"

const (
	realOmpVariable     = "LEGION_E2E_REAL_OMP"
	realOmpModeVariable = "LEGION_E2E_REAL_OMP_MODE"
)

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

func sharedReviewAgent(opts *sandbox.Options) {
	opts.Agent = []string{"/bin/sh", "-c", sharedReviewLiveAgent, "shared-review-agent"}
}

//nolint:paralleltest // fixtureenv.Live restores the operator's explicit live-proof inputs.
func TestSharedReviewerInKindLive(t *testing.T) {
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
	if len(commits) != 2 || !commitid.Valid(commits[0]) || !commitid.Valid(commits[1]) {
		t.Fatalf("%s holds %q, want `<base> <head>`, two full commit IDs", env["LEGION_E2E_COMMITS"], commits)
	}
	base, head := commits[0], commits[1]
	first := roots.launchInPod(pod, claim.RoleReviewer, 1, head, base, nil, "")
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RESULT"], where+" "+base+" "+head+" Spawn generation=1")

	moved := strings.Fields(awaitLiveFile(ctx, t, env["LEGION_E2E_MOVED"], sharedReviewLiveWait, "fixture B and the observed reviewer session"))
	if len(moved) != 2 || !commitid.Valid(moved[0]) || moved[0] == head {
		t.Fatalf("%s holds %q, want `<B> <recorded session>` with B other than A", env["LEGION_E2E_MOVED"], moved)
	}
	second := roots.launchInPod(pod, claim.RoleReviewer, 2, moved[0], base, &first, moved[1])
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RELAUNCHED"], where+" "+base+" "+moved[0]+" Resume generation=2 session="+moved[1])
	roots.resumeDirectoryInPod(env["LEGION_E2E_RESUME_DIRECTORY"], pod, second, moved[0], base)
	awaitLiveFile(ctx, t, env["LEGION_E2E_DONE"], sharedReviewLiveWait, "the final reviewer observation at B")
}

func (l *liveRoots) launchInPod(pod *corev1.Pod, role claim.Role, generation uint64, head, base string, prev *runtime.Locator, session string) runtime.Locator {
	l.t.Helper()
	loc, err := l.startInPod(pod, podLaunch{rt: l.rt, issue: sharedReviewLiveIssue, role: role, generation: generation, head: head, base: base, prev: prev, session: session})
	if err != nil {
		l.t.Fatal(err)
	}
	return loc
}

type podLaunch struct {
	rt         *sandbox.Runtime
	issue      string
	role       claim.Role
	generation uint64
	head, base string
	prev       *runtime.Locator
	session    string
	env        map[string]string
}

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
	spec.PhaseCommits = builtinCommits(launch.role)
	spec.Env = launch.env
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

func (l *liveRoots) resumeDirectoryInPod(dir string, pod *corev1.Pod, prev runtime.Locator, head, base string) {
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
}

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
	var listener *stream.Listener
	var err error
	if !testwait.Holds(30*time.Second, time.Second, func() bool {
		listener, err = stream.Listen(ctx, addr, stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: log})
		return err == nil
	}) {
		l.t.Fatalf("the worker stream at %s: %v", addr, err)
	}
	ended := make(chan struct{})
	go func() {
		for range listener.Events() {
		}
		close(ended)
	}()
	return listener, ended
}

func connSequence(listener *stream.Listener, token claim.Token) uint64 {
	if conn, ok := listener.Conn(token); ok {
		return conn.Sequence()
	}
	return 0
}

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

func (l *liveRoots) handshake(dir, name, line string) {
	l.t.Helper()
	writeSharedReviewLiveFile(l.t, filepath.Join(dir, name), line)
	awaitLiveFile(l.ctx, l.t, filepath.Join(dir, name+".done"), sharedReviewLiveWait, "its observation of "+name)
}

func imageByAnotherReference(t *testing.T, image string) string {
	t.Helper()
	name, digest, ok := strings.Cut(image, "@sha256:")
	if !ok || strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		t.Fatalf("the worker image %q is not a reference by digest alone", image)
	}
	return name + ":c53-resume-in-cwd@sha256:" + digest
}

func writeSharedReviewLiveFile(t *testing.T, path, line string) {
	t.Helper()
	if err := os.WriteFile(path+".part", []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".part", path); err != nil {
		t.Fatal(err)
	}
}
