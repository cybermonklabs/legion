//go:build e2e

// The shared-review live proof's pod driver (scripts/e2e/shared-review-kind.sh, which builds it
// with `-tags e2e`, owns the throwaway kind cluster, and makes every read of the reviewer in the
// issue pod with kubectl). Its legion.yaml is read by the daemon's own loader, and the Agent
// Sandbox runtime the daemon's own sandboxOptions builds launches one issue's root architect, its
// implementer and its reviewer, all in the issue's one pod, through Agent Sandbox's controller and
// the gvisor runtime class, as the shared clone proof launches its roots (startLiveRoots;
// burstable_kind_test.go builds the runtime). The commits the reviewer is launched at are the
// script's, made as the implementer in the pod's issue workspace, so they are in the shared object
// store with no push and no credential: the driver and the script hand each other what each made
// through files, as the issue-pod start proof's do (TestTwoIssuePodsStartLive). What the proof
// stands in for lies outside the review read, as the shared clone proof's does: each agent is a
// sleep stub, the store answers as the daemon's does for an issue's first launch, and the roles'
// gh files hold a placeholder token.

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
)

// sharedReviewLiveIssue is the issue the proof launches its three roles of, in its one pod.
const sharedReviewLiveIssue = "REVIEW-1"

// sharedReviewLiveWait bounds each of the driver's waits on the script: for the commits it makes as
// the implementer, for the moved head it makes once its reads at the first head are done, and for
// the end of its reads at the moved head.
const sharedReviewLiveWait = 30 * time.Minute

// TestSharedReviewerInKindLive writes the proof's legion.yaml and launches the root architect of
// sharedReviewLiveIssue on burstableLiveRepository, which makes the issue's pod, then its
// implementer in that pod, and writes `<namespace>/<pod>` to LEGION_E2E_POD. It waits for the
// script to write `<base> <head>` to LEGION_E2E_COMMITS, launches the reviewer in the same pod at
// that head over that base, as the daemon gives a reviewer the recorded pull request's
// (runtime.SpawnSpec's ReviewHead and ReviewBase), and writes `<namespace>/<pod> <base> <head>` to
// LEGION_E2E_RESULT. It then waits for the script to write the moved head to LEGION_E2E_MOVED,
// launches the reviewer's next generation at it, which stops the first, and writes
// `<namespace>/<pod> <base> <moved head>` to LEGION_E2E_RELAUNCHED. Last it waits for the script to
// write LEGION_E2E_DONE once its reads at the moved head are done: a role's shim starts its agent
// only once this process's worker stream acknowledges its hello, and the stream ends with this
// test, so the driver serves it through every read the script makes in the pod. Each file is
// written whole and renamed into place.
func TestSharedReviewerInKindLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
		"LEGION_E2E_POD", "LEGION_E2E_COMMITS", "LEGION_E2E_RESULT", "LEGION_E2E_MOVED", "LEGION_E2E_RELAUNCHED", "LEGION_E2E_DONE"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/shared-review-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>); the proof runs only on the cluster its script creates", env["LEGION_E2E_KUBE_CONTEXT"])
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
	roots := startLiveRoots(ctx, t, cfg, log, burstableLiveRepository, "master")
	started := time.Now()
	pod := roots.launch(sharedReviewLiveIssue)
	fmt.Printf("ok launched %s/%s for %s's architect on %s in %s: runtimeClassName %s, node %s\n", pod.Namespace, pod.Name, sharedReviewLiveIssue,
		burstableLiveRepository, time.Since(started).Round(time.Second), liveString(pod.Spec.RuntimeClassName), pod.Spec.NodeName)
	if liveString(pod.Spec.RuntimeClassName) != "gvisor" {
		t.Fatalf("pod %s runs under %q, want gvisor", pod.Name, liveString(pod.Spec.RuntimeClassName))
	}
	where := pod.Namespace + "/" + pod.Name
	roots.launchInPod(pod, claim.RoleImplementer, 1, "", "")
	writeSharedReviewLiveFile(t, env["LEGION_E2E_POD"], where)

	commits := strings.Fields(awaitSharedReviewLiveFile(ctx, t, env["LEGION_E2E_COMMITS"], "the base and the recorded head the script commits as the implementer"))
	if len(commits) != 2 || !reviewround.IsHead(commits[0]) || !reviewround.IsHead(commits[1]) {
		t.Fatalf("%s holds %q, want `<base> <head>`, two full commit IDs", env["LEGION_E2E_COMMITS"], commits)
	}
	base, head := commits[0], commits[1]
	roots.launchInPod(pod, claim.RoleReviewer, 1, head, base)
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RESULT"], where+" "+base+" "+head)

	moved := awaitSharedReviewLiveFile(ctx, t, env["LEGION_E2E_MOVED"], "the moved head the script commits once its reads at "+head+" are done")
	if !reviewround.IsHead(moved) || moved == head {
		t.Fatalf("%s holds %q, want a full commit ID other than %s", env["LEGION_E2E_MOVED"], moved, head)
	}
	roots.launchInPod(pod, claim.RoleReviewer, 2, moved, base)
	writeSharedReviewLiveFile(t, env["LEGION_E2E_RELAUNCHED"], where+" "+base+" "+moved)
	awaitSharedReviewLiveFile(ctx, t, env["LEGION_E2E_DONE"], "the end of its reads as the reviewer at "+moved)
}

// launchInPod launches generation of role for the issue whose root made pod, through the runtime's
// Spawn, at head over base where head is set, as the daemon gives a reviewer the recorded pull
// request's commits, and fails unless the launch ran in pod. A generation after the first stops the
// role's earlier one before it starts (the sandbox runtime's relaunch).
func (l *liveRoots) launchInPod(pod *corev1.Pod, role claim.Role, generation uint64, head, base string) {
	l.t.Helper()
	issue := sharedReviewLiveIssue
	token, err := claim.NewToken(l.project, issue, role)
	if err != nil {
		l.t.Fatal(err)
	}
	bootToken := fmt.Sprintf("boot-%s-%d", token, generation)
	l.mu.Lock()
	l.boots[bootToken] = token
	l.mu.Unlock()
	spec := liveRootSpec(l.project, issue, token, bootToken, l.prompt, l.repo, l.defaultBranch)
	spec.Role, spec.Generation, spec.ReviewHead, spec.ReviewBase = role, generation, head, base
	if err := runtime.ValidateSpawnSpec(spec, nil); err != nil {
		l.t.Fatalf("the %s's launch: %v", role, err)
	}
	started := time.Now()
	loc, err := l.rt.Spawn(l.ctx, spec)
	if err != nil {
		l.t.Fatalf("Spawn %s generation %d: %v", token, generation, err)
	}
	if loc.Sandbox == nil || loc.Sandbox.PodUID != string(pod.UID) {
		l.t.Fatalf("Spawn %s generation %d ran in %+v, want pod %s (uid %s)", token, generation, loc.Sandbox, pod.Name, pod.UID)
	}
	at := ""
	if head != "" {
		at = " at " + head + " over " + base
	}
	fmt.Printf("ok launched %s generation %d in %s/%s%s in %s\n", role, generation, pod.Namespace, pod.Name, at, time.Since(started).Round(time.Second))
}

// writeSharedReviewLiveFile writes line to path whole, through a file beside it renamed into
// place, so the script never reads part of it.
func writeSharedReviewLiveFile(t *testing.T, path, line string) {
	t.Helper()
	if err := os.WriteFile(path+".part", []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".part", path); err != nil {
		t.Fatal(err)
	}
}

// awaitSharedReviewLiveFile answers the trimmed content of the file at path once it holds any,
// within sharedReviewLiveWait. The script writes the file whole and renames it into place, so a
// read never sees part of it; what names what the file is to hold.
func awaitSharedReviewLiveFile(ctx context.Context, t *testing.T, path, what string) string {
	t.Helper()
	deadline := time.Now().Add(sharedReviewLiveWait)
	for {
		content, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(content)) != "" {
			return strings.TrimSpace(string(content))
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read %s: %v", path, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s holds nothing after %s: the script wrote no %s", path, sharedReviewLiveWait, what)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s, %s: %v", path, what, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}
