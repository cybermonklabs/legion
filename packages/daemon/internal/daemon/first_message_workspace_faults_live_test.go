//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workspaceLauncherCheckout = "WORKSPACE_PROOF_LAUNCHER_CHECKOUT"
const workspaceStopPeerFault = "stop-peer-after-refusal"

type workspaceTraceTransport struct {
	http.RoundTripper
	namespace string
	sandbox   string
}

func (p *podWorkspaceProof) traceRuntimeConfig(rc *rest.Config) *rest.Config {
	scoped := rest.CopyConfig(rc)
	namespace := p.r.cfg.Runtime.Kubernetes.Namespace
	name := sandbox.SandboxName(p.token("implementer"))
	scoped.Wrap(func(next http.RoundTripper) http.RoundTripper {
		return workspaceTraceTransport{RoundTripper: next, namespace: namespace, sandbox: name}
	})
	return scoped
}

func (t workspaceTraceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := layoutSandboxPath(req)
	if len(path) < 4 || path[2] != t.namespace || req.Body == nil {
		return t.RoundTripper.RoundTrip(req)
	}
	var rewrite func([]byte) ([]byte, error)
	switch {
	case req.Method == http.MethodPost && len(path) == 4:
		rewrite = t.workspaceTraceSandboxCreate
	case req.Method == http.MethodPatch && len(path) == 5 && path[4] == t.sandbox &&
		strings.HasPrefix(req.Header.Get("Content-Type"), string(types.JSONPatchType)):
		rewrite = workspaceTraceTemplatePatch
	default:
		return t.RoundTripper.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	patch, err := rewrite(body)
	if err != nil {
		return nil, fmt.Errorf("configure the workspace Pod's Git trace: %w", err)
	}
	out := req.Clone(req.Context())
	out.Body = io.NopCloser(bytes.NewReader(patch))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(patch)), nil }
	out.ContentLength = int64(len(patch))
	out.Header.Del("Content-Length")
	return t.RoundTripper.RoundTrip(out)
}

func (t workspaceTraceTransport) workspaceTraceSandboxCreate(body []byte) ([]byte, error) {
	var object, spec map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		return nil, err
	}
	var metadata struct{ Name string }
	if err := json.Unmarshal(object["metadata"], &metadata); err != nil {
		return nil, err
	}
	if metadata.Name != t.sandbox {
		return body, nil
	}
	if err := json.Unmarshal(object["spec"], &spec); err != nil {
		return nil, err
	}
	template, err := workspaceTraceTemplate(spec["podTemplate"])
	if err != nil {
		return nil, err
	}
	spec["podTemplate"] = template
	if object["spec"], err = json.Marshal(spec); err != nil {
		return nil, err
	}
	return json.Marshal(object)
}

func workspaceTraceTemplatePatch(body []byte) ([]byte, error) {
	var operations []json.RawMessage
	if err := json.Unmarshal(body, &operations); err != nil {
		return nil, err
	}
	for i, raw := range operations {
		var operation map[string]json.RawMessage
		var action, path string
		if err := json.Unmarshal(raw, &operation); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(operation["path"], &path); err != nil {
			return nil, err
		}
		if path != "/spec/podTemplate" {
			continue
		}
		if err := json.Unmarshal(operation["op"], &action); err != nil {
			return nil, err
		}
		if action != "add" && action != "replace" {
			continue
		}
		template, err := workspaceTraceTemplate(operation["value"])
		if err != nil {
			return nil, err
		}
		operation["value"] = template
		if operations[i], err = json.Marshal(operation); err != nil {
			return nil, err
		}
		return json.Marshal(operations)
	}
	return body, nil
}

func workspaceTraceTemplate(raw json.RawMessage) (json.RawMessage, error) {
	var template map[string]json.RawMessage
	if err := json.Unmarshal(raw, &template); err != nil {
		return nil, err
	}
	var pod corev1.PodSpec
	if err := json.Unmarshal(template["spec"], &pod); err != nil {
		return nil, err
	}
	for i := range pod.Containers {
		container := &pod.Containers[i]
		if container.Name != runtime.IssuePodContainer {
			continue
		}
		trace := corev1.EnvVar{Name: "GIT_TRACE2_EVENT", Value: workspaceProofGit}
		container.Env = slices.DeleteFunc(container.Env, func(env corev1.EnvVar) bool { return env.Name == trace.Name })
		container.Env = append(container.Env, trace)
		spec, err := json.Marshal(pod)
		if err != nil {
			return nil, err
		}
		template["spec"] = spec
		return json.Marshal(template)
	}
	return nil, errors.New("the Sandbox template has no roles container")
}

func workspaceFaultSetup(fault string) []string {
	if fault != "launcher-checkout" {
		return nil
	}
	return []string{"/bin/sh", "-eu", "-c", `
if [ "${` + workspaceLauncherCheckout + `:-}" = 1 ]; then
    test "$(pwd -P)" = "$LEGION_WORKSPACE"
    GIT_TRACE2_PARENT_SID=workspace-proof-launcher-checkout git checkout -- workspace_probe.go
fi`}
}

func (p *podWorkspaceProof) mutateStart(ctx context.Context, spec runtime.SpawnSpec, spawn func(context.Context, runtime.SpawnSpec) (runtime.Locator, error)) (runtime.Locator, error) {
	slot, _ := spec.Claim.Slot()
	task := string(slot)
	switch p.fault {
	case "drop-workspace", "drop-place-key", "issue-directory", "ignore-separate-worktree":
		if task != "left" {
			break
		}
		if spec.TaskWorktree == nil {
			return runtime.Locator{}, errors.New("left had no assigned working copy before the fault")
		}
		original := *spec.TaskWorktree
		switch p.fault {
		case "drop-place-key":
			original.Name = workspace.NativeTaskWorktree(p.issue, "")
			spec.TaskWorktree = &original
		case "issue-directory":
			original.Name = claim.IssueBranch(p.issue)
			spec.TaskWorktree = &original
		default:
			spec.TaskWorktree = nil
		}
	case "swap-revisions", "share-worktree-directory":
		if task != "left" && task != "right" || p.fault == "share-worktree-directory" && task == "left" {
			break
		}
		if spec.TaskWorktree == nil {
			return runtime.Locator{}, fmt.Errorf("%s had no assigned working copy before the fault", task)
		}
		mutated := *spec.TaskWorktree
		switch {
		case p.fault == "share-worktree-directory":
			mutated.Name = workspace.NativeTaskWorktree(p.issue, p.issue+"/default/left")
		case task == "left":
			mutated.Revision = firstMessagePodRepository.head
		default:
			mutated.Revision = firstMessagePodRepository.base
		}
		spec.TaskWorktree = &mutated
	case "fallback", "earlier-init":
		if p.fault == "fallback" && task != "obstructed" {
			break
		}
		spec.Env = maps.Clone(spec.Env)
		if spec.Env == nil {
			spec.Env = map[string]string{}
		}
		initializer := "earlier"
		if p.fault == "fallback" {
			initializer = "fallback"
		}
		spec.Env["WORKSPACE_PROOF_INITIALIZER"] = initializer
	case "force-new-copy":
		if task != "tester" {
			break
		}
		if spec.TaskWorktree != nil {
			return runtime.Locator{}, errors.New("tester already had an assigned working copy before the fault")
		}
		spec.TaskWorktree = &runtime.TaskWorktree{
			Name: workspace.NativeTaskWorktree(p.issue, p.issue+"/default/tester"), Revision: firstMessagePodRepository.head,
		}
	case "wait-turn", "wait-background":
		if p.fault == "wait-turn" && task == "tester" {
			if err := p.waitWorkspaceWriter(ctx, task, "implementer-after"); err != nil {
				return runtime.Locator{}, err
			}
		}
		if p.fault == "wait-background" && task == "background" {
			if err := p.waitWorkspaceWriter(ctx, task, "background-stopped"); err != nil {
				return runtime.Locator{}, err
			}
		}
	case "launcher-checkout":
		if task == "tester" {
			spec.Env = maps.Clone(spec.Env)
			if spec.Env == nil {
				spec.Env = map[string]string{}
			}
			spec.Env[workspaceLauncherCheckout] = "1"
		}
	case "sandbox-status", "reset-branch", "reset-shared-workspace":
		if task != "tester" {
			break
		}
		check := spec.CheckProcessStart
		spec.CheckProcessStart = func(ctx context.Context) error {
			if check != nil {
				if err := check(ctx); err != nil {
					return err
				}
			}
			trace := "GIT_TRACE2_EVENT=" + workspaceTracePath(spec.Claim)
			if p.fault == "sandbox-status" {
				_, err := p.faultInPod(ctx, "env", "GIT_TRACE2_PARENT_SID=workspace-proof-sandbox-status", "git", "-C", p.dir, "status", "--porcelain")
				return err
			}
			const reset = `git -C "$1" switch --detach "$2" && git -C "$1" clean -fx -- .proof-shared`
			_, err := p.faultInPod(ctx, "env", trace, "sh", "-eu", "-c", reset, "reset-shared-workspace", p.dir, firstMessagePodRepository.head)
			return err
		}
	}
	return spawn(ctx, spec)
}

func (p *podWorkspaceProof) faultInPod(ctx context.Context, args ...string) (string, error) {
	select {
	case <-p.podReady:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	argv := []string{"--kubeconfig", p.config, "--context", p.context, "-n", p.pod.Namespace, "exec", p.pod.Name, "-c", p.pod.Container, "--"}
	out, err := exec.CommandContext(ctx, "kubectl", append(argv, args...)...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("pod %s command %q: %w: %s", p.pod.PodUID, args, err, out)
	}
	return string(out), nil
}

func (p *podWorkspaceProof) waitWorkspaceWriter(ctx context.Context, task, done string) error {
	const script = `
state=$1
waiting=$2
finished=$3
test ! -e "$state/$finished"
touch "$state/$waiting"
until [ -s "$state/$finished" ]; do sleep 0.25; done`
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := p.faultInPod(bounded, "sh", "-eu", "-c", script, "wait-workspace-writer", workspaceProofState, task+"-waiting", done)
	return err
}

func (p *podWorkspaceProof) runFault(client *dispatch.HTTPClient, impl supervise.Claim) {
	p.t.Helper()
	if p.fault == "earlier-init" || p.fault == "fallback" {
		image := os.Getenv("FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE")
		imageField := fmt.Sprintf(`jsonpath={.spec.containers[?(@.name=="%s")].image}`, p.pod.Container)
		got, err := p.kubectl("-n", p.pod.Namespace, "get", "pod", p.pod.Name, "-o", imageField)
		if err != nil || strings.TrimSpace(got) != image {
			p.t.Fatalf("%s needs the pinned worker image %q; pod %s declares %q: %v", p.fault, image, p.pod.Name, got, err)
		}
	}
	writer := p.processRead("implementer", "before")
	if impl.Locator == nil || impl.Locator.Sandbox == nil || impl.Locator.Sandbox.PodUID != p.pod.PodUID ||
		writer.dir != p.dir || writer.branch != "workspace-proof-shared" || writer.shared != "shared-dirty" {
		p.t.Fatalf("shared writer started in an unexpected checkout or pod: process=%+v locator=%+v", writer, impl.Locator)
	}
	defer func() {
		if _, err := p.inPod("touch", workspaceProofState+"/end-turn", workspaceProofState+"/stop-background", workspaceProofState+"/read-again", workspaceProofState+"/after-attach", workspaceProofState+"/shared-attach-observed"); err != nil {
			p.t.Errorf("release workspace fault fixture: %v", err)
		}
	}()
	p.advance(".proof-foreground")
	if p.fault == "fallback" {
		p.mustExec("sh", "-eu", "-c", `mkdir -p "$(dirname "$1")"; test ! -e "$1"; touch "$1"`, "obstruct-checkout", p.assignedDir("obstructed"))
	}
	var globalBefore string
	if p.fault == "sandbox-status" {
		globalBefore = p.sandboxTraceStart()
	}
	if p.fault == "index-controls" {
		p.firstLaunchLease(p.t, impl)
	}
	firstMessageMakeChecksReady(p.t, p.r, client, p.issue, firstMessagePodRepository.head)
	switch p.fault {
	case "drop-workspace", "drop-place-key", "swap-revisions", "ignore-separate-worktree", "share-worktree-directory", "earlier-init":
		p.verifyAssignedWorkspaceFault(client, writer)
	case "issue-directory":
		p.verifyIssueDirectoryRefusal(client)
	case workspaceStopPeerFault:
		leftLaunch, rightLaunch := p.attached(client, "left"), p.attached(client, "right")
		left, right := p.processRead("left", "before"), p.processRead("right", "before")
		if !p.assignedWorkspaceObservations(leftLaunch, rightLaunch, left, right, p.faultPodRoles()) {
			p.t.Fatal("the checkout refusal control needs both original assigned worktrees")
		}
		leftIntact, rightIntact, detail := p.observeCheckoutRefusal(client, leftLaunch, rightLaunch, left, right)
		p.verify([]string{podWorkspaceCheck}, workspaceStopPeerFault, leftIntact && !rightIntact,
			"the unchanged isolated-files predicate rejected the stopped right worker: %s", detail)
	case "fallback":
		obstructed := p.attached(client, "obstructed")
		read := p.processRead("obstructed", "before")
		leftLaunch, rightLaunch := p.attached(client, "left"), p.attached(client, "right")
		left, right := p.processRead("left", "before"), p.processRead("right", "before")
		refusal := p.mustExec("cat", workspaceProofState+"/fallback-refusal")
		fields := strings.SplitN(refusal, "\t", 3)
		recordedFailure := len(fields) == 3 && fields[0] == workspace.NativeTaskWorktree(p.issue, p.issue+"/default/obstructed") &&
			fields[1] == firstMessagePodRepository.base && strings.Contains(fields[2], p.assignedDir("obstructed"))
		roles := p.faultPodRoles()
		started := p.startOf("obstructed")
		p.verify([]string{podWorkspaceCheck}, "fallback", recordedFailure &&
			workspaceLaunchMatches(obstructed, firstMessagePodRepository.base, p.issue, "obstructed") &&
			p.unchangedWorkspaceOrder(started, "obstructed", firstMessagePodRepository.base) &&
			sameSharedWorkspace(read, writer) && roles["obstructed"] == 1 &&
			p.assignedWorkspaceObservations(leftLaunch, rightLaunch, left, right, roles),
			"assigned checkout failed (%s), but pid=%s started in shared directory %s in pod %s", refusal, read.pid, read.dir, p.pod.PodUID)
	case "wait-turn", "wait-background":
		p.verifyWorkspaceWaitFault(client, writer)
	case "force-new-copy", "reset-branch", "reset-shared-workspace", "launcher-checkout", "sandbox-status":
		p.verifySharedAttachFault(client, writer, globalBefore)
	case "trace-controls":
		p.attached(client, "tester")
		p.workspaceTraceFaults()
	case "index-controls":
		p.resolveLeft(client)
		p.attached(client, "background")
		p.processRead("background", "before")
		workspaceIndexReleaseAfterWait(p.t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir, workspaceIndexControls[0])
		for _, arm := range workspaceIndexControls {
			pass := p.t.Run(arm, func(t *testing.T) {
				workspaceIndexCheck(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir, arm)
			})
			p.verify(ownWorktreeChecks, arm, pass, "installed CodeGraph control %s in joining session %s", arm, p.token("background"))
		}
	default:
		p.t.Fatalf("unknown workspace launch fault %q", p.fault)
	}
}

func (p *podWorkspaceProof) faultPodRoles() map[string]int {
	p.t.Helper()
	return firstMessagePodRoles(p.t, p.config, p.context, p.pod.Namespace, p.pod.Name)
}

func (p *podWorkspaceProof) verifyAssignedWorkspaceFault(client *dispatch.HTTPClient, writer workspaceProcessRead) {
	p.t.Helper()
	leftLaunch, rightLaunch := p.attached(client, "left"), p.attached(client, "right")
	left, right := p.processRead("left", "before"), p.processRead("right", "before")
	roles := p.faultPodRoles()
	intended := workspaceLaunchMatches(leftLaunch, firstMessagePodRepository.base, p.issue, "left") &&
		workspaceLaunchMatches(rightLaunch, firstMessagePodRepository.head, p.issue, "right") &&
		p.installedWorkspaceStart("left", leftLaunch, p.startOf("left").locator, roles["left"]) &&
		p.installedWorkspaceStart("right", rightLaunch, p.startOf("right").locator, roles["right"])
	if !intended {
		p.t.Fatalf("distinct placements and role initialization are prerequisites: left=%+v right=%+v roles=%v", leftLaunch.Placement, rightLaunch.Placement, roles)
	}
	rejected := !p.assignedWorkspaceObservations(leftLaunch, rightLaunch, left, right, roles)
	checks, observed := []string{podWorkspaceCheck}, false
	switch p.fault {
	case "drop-workspace", "ignore-separate-worktree":
		if p.fault == "ignore-separate-worktree" {
			checks = ownWorktreeChecks
		}
		observed = sameSharedWorkspace(left, writer) && left.left == "left-dirty" && p.matchesAssignedWorkspace(right, "right", firstMessagePodRepository.head)
	case "drop-place-key":
		emptyKeyDir, err := workspace.TaskDir(p.dir, workspace.NativeTaskWorktree(p.issue, ""))
		if err != nil {
			p.t.Fatal(err)
		}
		observed = emptyKeyDir != p.assignedDir("left") && left.dir == emptyKeyDir && left.head == firstMessagePodRepository.base &&
			left.left == "left-dirty" && p.matchesAssignedWorkspace(right, "right", firstMessagePodRepository.head)
	case "swap-revisions":
		observed = p.matchesAssignedWorkspace(left, "left", firstMessagePodRepository.head) &&
			p.matchesAssignedWorkspace(right, "right", firstMessagePodRepository.base)
	case "earlier-init":
		leftStart, rightStart := p.startOf("left"), p.startOf("right")
		observed = sameSharedWorkspace(left, writer) && sameSharedWorkspace(right, writer) &&
			left.left == "left-dirty" && right.right == "right-dirty" &&
			p.unchangedWorkspaceOrder(leftStart, "left", firstMessagePodRepository.base) &&
			p.unchangedWorkspaceOrder(rightStart, "right", firstMessagePodRepository.head)
	case "share-worktree-directory":
		checks = []string{parallelWorkspaceCheck}
		p.mustExec("touch", workspaceProofState+"/read-again")
		leftAfter, rightAfter := p.processRead("left", "after"), p.processRead("right", "after")
		observed = left.dir == p.assignedDir("left") && left.dir == right.dir &&
			leftAfter.dir == left.dir && rightAfter.dir == right.dir && leftAfter.pid == left.pid && rightAfter.pid == right.pid &&
			leftAfter.left == "left-dirty" && leftAfter.right == "right-dirty" &&
			rightAfter.left == "left-dirty" && rightAfter.right == "right-dirty"
	}
	p.verify(checks, p.fault, rejected && observed, "assigned-worktree predicate rejected=%t, pod=%s left=%+v right=%+v", rejected, p.pod.PodUID, left, right)
}

func (p *podWorkspaceProof) unchangedWorkspaceOrder(start podWorkspaceStart, task, head string) bool {
	return start.err == nil && start.before != nil && start.after != nil && *start.before == *start.after &&
		start.after.Name == workspace.NativeTaskWorktree(p.issue, p.issue+"/default/"+task) && start.after.Revision == head
}

func (p *podWorkspaceProof) verifyIssueDirectoryRefusal(client *dispatch.HTTPClient) {
	p.t.Helper()
	reason := "whose working copy " + p.dir + " is provisioned with the issue"
	refusals, generations := p.awaitWorkspaceRefusals("left", reason, true)
	start := p.startOf("left")
	p.attached(client, "right")
	right := p.processRead("right", "before")
	p.verify([]string{podWorkspaceCheck}, "issue-directory", len(refusals) == p.r.cfg.LaunchFailureLimit &&
		slices.Equal(generations, []int{1, 2, 3}) && start.after != nil &&
		start.after.Name == claim.IssueBranch(p.issue) && start.after.Revision == firstMessagePodRepository.base &&
		p.workspaceProcessReceipt("left") == "absent" && p.faultPodRoles()["left"] == 0 &&
		p.matchesAssignedWorkspace(right, "right", firstMessagePodRepository.head),
		"role-init refused issue directory %s before the shim in generations %v: %v; other task remained in %s",
		p.dir, generations, refusals, right.dir)
}

func (p *podWorkspaceProof) workspaceProcessReceipt(task string) string {
	p.t.Helper()
	return p.mustExec("sh", "-eu", "-c", `if [ -e "$1" ]; then printf present; else printf absent; fi`,
		"checkout-refusal-receipt", workspaceProofState+"/"+task+"-before")
}

func (p *podWorkspaceProof) awaitWorkspaceRefusals(task, reason string, setupFailure bool) ([]string, []int) {
	p.t.Helper()
	var refusals []string
	var generations []int
	p.r.await(task+" to refuse its checkout in role initialization before starting a shim", 3*time.Minute, func() bool {
		raw, err := p.kubectl("-n", p.pod.Namespace, "logs", p.pod.Name, "-c", p.pod.Container, "--prefix")
		if err != nil {
			return false
		}
		refusals, generations = workspaceRoleInitRefusals(raw, task, reason)
		return len(refusals) >= p.r.cfg.LaunchFailureLimit && (!setupFailure || len(generations) >= p.r.cfg.LaunchFailureLimit)
	})
	return refusals, generations
}

func workspaceRoleInitRefusals(raw, task, reason string) ([]string, []int) {
	const noProcess = "role-init: its setup failed; it ended every process of the role that still ran, 0 in all, before reporting the failure"
	const prepare = "role-init: prepare the assigned task worktree: "
	var refusals []string
	var generations []int
	cleaned, refused := false, false
	for row := range strings.Lines(raw) {
		if strings.HasPrefix(row, "[pod/") {
			_, row, _ = strings.Cut(row, "] ")
		}
		text, ok := strings.CutPrefix(strings.TrimSpace(row), task+": ")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(text, "[worker-shim]") || text == "agent_start":
			return nil, nil
		case strings.HasPrefix(text, "role-init: its setup failed"):
			cleaned, refused = text == noProcess, false
		case strings.HasPrefix(text, prepare):
			refused = cleaned && strings.Contains(text, reason)
			cleaned = false
			if refused {
				refusals = append(refusals, strings.TrimPrefix(text, prepare))
			}
		case refused && strings.HasPrefix(text, "launcher: generation "):
			rest := strings.TrimPrefix(text, "launcher: generation ")
			number, _, ok := strings.Cut(rest, " of role "+task+": role-init failed before it started the shim;")
			if generation, err := strconv.Atoi(number); ok && err == nil {
				generations = append(generations, generation)
				refused = false
			}
		}
	}
	return refusals, generations
}

func (p *podWorkspaceProof) verifyWorkspaceWaitFault(client *dispatch.HTTPClient, writer workspaceProcessRead) {
	p.t.Helper()
	task, changing, finished, stop := "tester", ".proof-foreground", "implementer-after", "end-turn"
	if p.fault == "wait-background" {
		p.mustExec("touch", workspaceProofState+"/end-turn")
		p.processRead("implementer", "after")
		p.resolveLeft(client)
		task, changing, finished, stop = "background", ".proof-background", "background-stopped", "stop-background"
	}
	p.r.await("the attachment reaches the planted writer wait", time.Minute, func() bool {
		_, err := p.inPod("test", "-f", workspaceProofState+"/"+task+"-waiting")
		return err == nil
	})
	before, after := p.advance(changing)
	p.mustExec("sh", "-eu", "-c", `test ! -e "$1" && test ! -e "$2"`, "held-attachment", workspaceProofState+"/"+task+"-before", workspaceProofState+"/"+finished)
	rolesBefore := p.faultPodRoles()
	p.mustExec("touch", workspaceProofState+"/"+stop)
	p.attached(client, task)
	joined := p.processRead(task, "before")
	p.mustExec("test", "-s", workspaceProofState+"/"+finished)
	p.verify(ownWorktreeChecks, p.fault, rolesBefore[task] == 0 && after > before && sameSharedWorkspace(joined, writer) && p.faultPodRoles()[task] == 1,
		"writer %s advanced %d->%d with no %s role-init; after %s the attachment started as pid=%s in %s", changing, before, after, task, finished, joined.pid, joined.dir)
}

func (p *podWorkspaceProof) verifySharedAttachFault(client *dispatch.HTTPClient, writer workspaceProcessRead, globalBefore string) {
	p.t.Helper()
	p.attached(client, "tester")
	tester := p.processRead("tester", "before")
	roles := p.faultPodRoles()
	p.advance(".proof-foreground")
	switch p.fault {
	case "force-new-copy":
		p.verify(ownWorktreeChecks, p.fault, tester.dir != writer.dir && tester.dir == p.assignedDir("tester") &&
			tester.head == firstMessagePodRepository.head && tester.shared == "absent" && roles["implementer"] == 1 && roles["tester"] == 1,
			"tester pid=%s started in %s while the implementer was writing in %s", tester.pid, tester.dir, writer.dir)
	case "reset-branch", "reset-shared-workspace":
		changed := !sameSharedWorkspace(tester, writer) && tester.dir == writer.dir && tester.head == firstMessagePodRepository.head &&
			tester.branch == "detached" && tester.shared == "absent" && roles["implementer"] == 1 && roles["tester"] == 1
		p.mustExec("touch", workspaceProofState+"/end-turn")
		writerAfter := p.processRead("implementer", "after")
		changed = changed && writerAfter.pid == writer.pid && sameSharedWorkspace(writerAfter, tester)
		detail := fmt.Sprintf("before attach=%+v after attach=%+v writer reread=%+v", writer, tester, writerAfter)
		p.verify(ownWorktreeChecks, "reset-branch", changed, "%s", detail)
		p.verify([]string{parallelWorkspaceCheck}, "reset-shared-workspace", changed, "%s", detail)
	case "launcher-checkout", "sandbox-status":
		trace := p.mustExec("cat", workspaceTracePath(p.token("tester")))
		wanted, argv := "checkout", []string{"git", "checkout", "--", "workspace_probe.go"}
		if p.fault == "sandbox-status" {
			wanted, argv = "status", []string{"git", "-C", p.dir, "status", "--porcelain"}
			trace = p.sandboxTraceSince(globalBefore)
		}
		p.retainTrace("tester", trace)
		commands, forbidden, err := workspaceGitActions(trace, p.assignedDir("left"), p.assignedDir("right"), p.assignedDir("obstructed"))
		delegated, traceErr := workspaceFaultGitCommand(trace, p.fault, argv)
		p.verify(ownWorktreeChecks, p.fault, err == nil && traceErr == nil && delegated && commands > 0 && slices.Equal(forbidden, []string{wanted}) &&
			sameSharedWorkspace(tester, writer) && roles["implementer"] == 1 && roles["tester"] == 1,
			"tester attached to %s at %s in pod %s; Git Trace2 commands=%d forbidden=%v tagged-command-exited=%t parse-errors=%v/%v",
			tester.dir, tester.head, p.pod.PodUID, commands, forbidden, delegated, err, traceErr)
	}
}

func workspaceFaultGitCommand(raw, fault string, argv []string) (bool, error) {
	parent := "workspace-proof-" + fault + "/"
	var sid string
	for _, row := range strings.Split(strings.TrimSpace(raw), "\n") {
		var event struct {
			Event string
			SID   string
			Argv  []string
			Code  *int
		}
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			return false, err
		}
		if event.Event == "start" && strings.HasPrefix(event.SID, parent) && len(event.Argv) > 0 && len(argv) > 0 &&
			filepath.Base(event.Argv[0]) == filepath.Base(argv[0]) && slices.Equal(event.Argv[1:], argv[1:]) {
			sid = event.SID
		}
		if sid != "" && event.SID == sid && event.Event == "exit" && event.Code != nil {
			return *event.Code == 0, nil
		}
	}
	return false, nil
}

type workspacePlacementObservation struct {
	task        string
	read        workspaceProcessRead
	launch      dispatch.WorkflowLaunch
	locator     runtime.Locator
	initialized int
}

func (p *podWorkspaceProof) assignedWorkspaceObservations(leftLaunch, rightLaunch dispatch.WorkflowLaunch, left, right workspaceProcessRead, roles map[string]int) bool {
	return p.hasAssignedWorkspaceStarts(
		workspacePlacementObservation{"left", left, leftLaunch, p.startOf("left").locator, roles["left"]},
		workspacePlacementObservation{"right", right, rightLaunch, p.startOf("right").locator, roles["right"]},
	)
}

func (p *podWorkspaceProof) hasAssignedWorkspaceStarts(observations ...workspacePlacementObservation) bool {
	seen := make(map[string]workspaceProcessRead, 2)
	heads := map[string]string{"left": firstMessagePodRepository.base, "right": firstMessagePodRepository.head}
	for _, observed := range observations {
		head, known := heads[observed.task]
		if !known || observed.read.pid == "" || !p.installedWorkspaceStart(observed.task, observed.launch, observed.locator, observed.initialized) {
			continue
		}
		if workspaceLaunchMatches(observed.launch, head, p.issue, observed.task) && p.matchesAssignedWorkspace(observed.read, observed.task, head) {
			seen[observed.task] = observed.read
		}
	}
	return len(seen) == 2 && seen["left"].dir != seen["right"].dir
}

func (p *podWorkspaceProof) installedWorkspaceStart(task string, launch dispatch.WorkflowLaunch, loc runtime.Locator, initialized int) bool {
	token, pod := p.token(task), loc.Sandbox
	if loc.Runtime != runtime.RuntimeSandbox || loc.Claim != token || pod == nil || pod.PodUID != p.pod.PodUID ||
		pod.Container != runtime.IssuePodContainer || initialized != 1 || launch.Session == "" {
		return false
	}
	registered, ok := firstMessageRecordedClaim(p.t, p.r, token)
	return ok && registered.Session == launch.Session && registered.Locator != nil && registered.Locator.Claim == token &&
		registered.Locator.Incarnation == loc.Incarnation && loc.Incarnation == runtime.SandboxIncarnation(pod.PodUID, pod.Generation)
}

func (p *podWorkspaceProof) matchesAssignedWorkspace(read workspaceProcessRead, task, head string) bool {
	if read.dir != p.assignedDir(task) || read.dir == p.dir || read.head != head || read.shared != "absent" {
		return false
	}
	if task == "left" {
		return read.left == "left-dirty" && read.right == "absent"
	}
	return read.right == "right-dirty" && read.left == "absent"
}

func (p *podWorkspaceProof) reportMissingEarlierWorkspaceInit() {
	p.t.Helper()
	p.verdict([]string{podWorkspaceCheck}, "earlier-init", "BLOCKED", "Run the earlier pod initialization and detect the shared directory for a separate task. The current Sandbox refuses worktree orders before sending them to the earlier launcher because it does not advertise worktree support. FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE names no compatible worker image containing the earlier initializer.")
	p.verdict([]string{podWorkspaceCheck}, "fallback", "BLOCKED", "The control that turns a real checkout refusal into a shared start requires the workspace control worker image.")
}

func (p *podWorkspaceProof) workspaceTraceFaults() {
	p.t.Helper()
	checks := []string{podWorkspaceCheck}
	roles := p.faultPodRoles()
	shared := p.processRead("tester", "before")
	started := p.startOf("tester")
	sharedOnly := workspacePlacementObservation{task: "tester", read: shared, locator: started.locator, initialized: roles["tester"]}
	p.verify(checks, "shared-only", started.err == nil && started.before == nil && started.after == nil && shared.dir == p.dir &&
		sharedOnly.locator.Sandbox != nil && sharedOnly.locator.Sandbox.PodUID == p.pod.PodUID && sharedOnly.initialized == 1 &&
		!p.hasAssignedWorkspaceStarts(sharedOnly), "genuine shared placement in pod %s at %s, with no assigned pod launches in the input trace", p.pod.PodUID, shared.dir)

	server := "workspace-proof-" + p.pod.PodUID
	tmux := func(args ...string) (string, error) {
		out, err := exec.CommandContext(testwait.Context(p.t), "tmux", append([]string{"-L", server, "-f", "/dev/null"}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	paneFormat := "#{window_id}|#{pane_id}|#{pane_pid}|#{pane_current_path}"
	pane, err := tmux("new-session", "-d", "-P", "-F", paneFormat, "-s", "workspace-proof", "sleep 30")
	if err != nil {
		p.verify(checks, "tmux-only", false, "could not collect a tmux start trace: %v: %s", err, pane)
		return
	}
	defer func() { _, _ = tmux("kill-session", "-t", "workspace-proof") }()
	fields := strings.SplitN(pane, "|", 4)
	if len(fields) != 4 || !strings.HasPrefix(fields[0], "@") || !strings.HasPrefix(fields[1], "%") || fields[3] == "" {
		p.verify(checks, "tmux-only", false, "tmux returned no parseable window, pane, process ID and directory: %q", pane)
		return
	}
	if pid, err := strconv.Atoi(fields[2]); err != nil || pid < 1 {
		p.verify(checks, "tmux-only", false, "tmux returned an invalid pane process ID: %q", fields[2])
		return
	}
	locator := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: p.token("left"), Incarnation: server,
		Tmux: &runtime.TmuxLocator{Window: fields[0], Pane: fields[1]}}
	tmuxOnly := workspacePlacementObservation{task: "left", read: workspaceProcessRead{dir: fields[3], pid: fields[2]}, locator: locator}
	p.verify(checks, "tmux-only", locator.Validate() == nil && !p.hasAssignedWorkspaceStarts(tmuxOnly),
		"tmux reported window=%s pane=%s pid=%s cwd=%s and no assigned Sandbox launches in the input trace", fields[0], fields[1], fields[2], fields[3])
}
