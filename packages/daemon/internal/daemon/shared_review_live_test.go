//go:build e2e

// The shared-review pod driver owns the worker stream until the script's final done handshake.
// The script runs the shared writable fixture as the actual reviewer in the issue pod. Agent
// Sandbox, gVisor, role-init, the image's tools, and Spawn/Resume are real. Only the model agent,
// store's initial-launch answers and credentials are stand-ins; no external write is made.
package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const sharedReviewLiveIssue = "REVIEW-1"
const sharedReviewLiveWait = 30 * time.Minute

// The stand-in retains its session in the test-owned issue checkout and records the actual
// runtime argv. On ResumeByAgent it resolves the given id itself, as that runtime path requires,
// refusing an absent/different session. It never opens the placeholder session DB. This proves
// runtime session routing, not a real Oh My Pi conversation or a model's reasoning.
const sharedReviewLiveAgent = `
set -eu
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

// TestSharedReviewerInKindLive hands the script the actual pod and fresh/relaunched launch
// records. The script commits A normally, observes the reviewer, then commits B normally so the
// checkout really moves. The second launch is Resume on the recorded stand-in session, generation
// 2 in the same issue pod. The driver's final wait is essential: a shim cannot start its agent
// without the still-live worker stream acknowledging its hello.
func TestSharedReviewerInKindLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores the operator's explicit live-proof inputs.
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
		"LEGION_E2E_POD", "LEGION_E2E_COMMITS", "LEGION_E2E_RESULT", "LEGION_E2E_MOVED", "LEGION_E2E_RELAUNCHED", "LEGION_E2E_DONE"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/shared-review-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is not the proof's throwaway kind context", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	path := writeBurstableLiveConfig(t, filepath.Join(env["LEGION_E2E_WORK"], "shared-review"), "REVIEW", env["LEGION_E2E_STREAM_HOST"],
		env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], sharedCloneLiveResources)
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	roots := startLiveRoots(ctx, t, cfg, log, burstableLiveRepository, "master", func(opts *sandbox.Options) {
		opts.Agent = []string{"/bin/sh", "-c", sharedReviewLiveAgent, "shared-review-agent"}
	})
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
	if len(moved) != 2 || !reviewround.IsHead(moved[0]) || moved[0] == head || moved[1] == "" {
		t.Fatalf("%s holds %q, want `<B> <recorded session>` with B other than A", env["LEGION_E2E_MOVED"], moved)
	}
	roots.launchInPod(pod, claim.RoleReviewer, 2, moved[0], base, &first, moved[1])
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RELAUNCHED"], where+" "+base+" "+moved[0]+" Resume generation=2 session="+moved[1])
	awaitLiveFile(ctx, t, env["LEGION_E2E_DONE"], sharedReviewLiveWait, "the final reviewer observation at B")
}

// launchInPod uses the runtime's normal launch/resume path and independent identity checks. A
// resumed generation replaces only its role in the same pod. No service/credential gate changes.
func (l *liveRoots) launchInPod(pod *corev1.Pod, role claim.Role, generation uint64, head, base string, prev *runtime.Locator, session string) runtime.Locator {
	l.t.Helper()
	token, err := claim.NewToken(l.project, sharedReviewLiveIssue, role)
	if err != nil {
		l.t.Fatal(err)
	}
	bootToken := fmt.Sprintf("boot-%s-%d", token, generation)
	l.mu.Lock()
	l.boots[bootToken] = token
	l.mu.Unlock()
	spec := liveRootSpec(l.project, sharedReviewLiveIssue, token, bootToken, l.prompt, l.repo, l.defaultBranch)
	spec.Role, spec.Generation, spec.ReviewHead, spec.ReviewBase = role, generation, head, base
	if session != "" {
		spec.ResumeSession, spec.ResumeByAgent = session, true
	}
	if err := runtime.ValidateSpawnSpec(spec, nil); err != nil {
		l.t.Fatalf("the %s's launch: %v", role, err)
	}
	started := time.Now()
	action := "Spawn"
	var loc runtime.Locator
	if session == "" {
		loc, err = l.rt.Spawn(l.ctx, spec)
	} else {
		action = "Resume"
		loc, err = l.rt.Resume(l.ctx, prev, spec)
	}
	if err != nil {
		l.t.Fatalf("%s %s generation %d: %v", action, token, generation, err)
	}
	if loc.Sandbox == nil || loc.Sandbox.PodUID != string(pod.UID) {
		l.t.Fatalf("%s %s generation %d ran in %+v, want pod %s uid %s", action, token, generation, loc.Sandbox, pod.Name, pod.UID)
	}
	fmt.Printf("ok %s %s generation %d in %s/%s head=%s base=%s session=%s in %s\n", action, role, generation,
		pod.Namespace, pod.Name, head, base, session, time.Since(started).Round(time.Second))
	return loc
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
