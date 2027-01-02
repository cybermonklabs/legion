//go:build e2e

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const workspaceOwnPodTask = "task-d"
const workspaceOwnPodMarker = "task-d-unpushed-marker"

func (p *podWorkspaceProof) ownPodEnabled() bool {
	return (p.fault == "" || p.fault == "ignore-separate-pod") && os.Getenv("FIRST_MESSAGE_POD_OWN_TASK_POD") == "1"
}

func (p *podWorkspaceProof) recordOwnPodWait() {
	p.verdict(ownWorktreeChecks, "separate-pod", "BLOCKED", "A task with its own pod runs in that pod. Task D awaits the native separate-pod launcher.")
	p.verdict(ownWorktreeChecks, "ignore-separate-pod", "BLOCKED", "Task D must first start in its own pod before the ignored-placement control can be proved.")
	for _, observation := range []string{"separate-pod", "separate-pod-sign-in", "separate-pod-recovery", "sibling-remains-in-issue-pod", "ignore-separate-pod"} {
		p.verdict([]string{parallelWorkspaceCheck}, observation, "BLOCKED", "The installed case requires the native separate-pod launcher for task D.")
	}
}

func (p *podWorkspaceProof) scriptOwnPod() {
	p.model.script(p.token(workspaceOwnPodTask), workspaceOwnPodTask, "", []issueCreateStep{
		{id: "task-d-whoami", command: "dispatch api --path /api/v1/whoami"},
		{id: "task-d-marker", command: "pwd -P && printf '%s\\n' '" + workspaceOwnPodMarker + "' > .proof-task-d"},
	})
}

func (p *podWorkspaceProof) observedPod(locator *runtime.SandboxLocator) corev1.Pod {
	p.t.Helper()
	out, err := p.kubectl("-n", locator.Namespace, "get", "pod", locator.Name, "-o", "json")
	if err != nil {
		p.t.Fatalf("read Kubernetes pod for task D: %v: %s", err, out)
	}
	var pod corev1.Pod
	if err := json.Unmarshal([]byte(out), &pod); err != nil || string(pod.UID) != locator.PodUID {
		p.t.Fatalf("task D's locator names %s/%s UID %s but Kubernetes names UID %s: %v", locator.Namespace, locator.Name, locator.PodUID, pod.UID, err)
	}
	return pod
}

func sandboxOwnerUID(pod corev1.Pod) string {
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Sandbox" {
			return string(owner.UID)
		}
	}
	return ""
}

func (p *podWorkspaceProof) observeOwnPod(client *dispatch.HTTPClient, sibling supervise.Claim, read workspaceProcessRead) {
	p.t.Helper()
	attempt, launch := p.taskLaunch(client, workspaceOwnPodTask)
	token := p.token(workspaceOwnPodTask)
	d := firstMessagePodClaim(p.t, p.r, token)
	if d.Locator == nil || d.Locator.Sandbox == nil || d.Session != launch.Session {
		p.t.Fatalf("task D has no registered Sandbox process for Dispatch session %s: %+v", launch.Session, d.Locator)
	}
	loc := d.Locator.Sandbox
	pod, issue := p.observedPod(loc), p.observedPod(p.pod)
	checks := append([]string{parallelWorkspaceCheck}, ownWorktreeChecks...)
	placement := launch.Placement != nil && launch.Placement.Workspace == "pod" && attempt.Definition.ID == workspaceOwnPodTask &&
		strings.HasPrefix(launch.Placement.PlaceKey, p.issue+"/") && sandboxOwnerUID(pod) != "" && sandboxOwnerUID(issue) != "" &&
		sandboxOwnerUID(pod) != sandboxOwnerUID(issue) && loc.PodUID != p.pod.PodUID
	p.verify(checks, "separate-pod", placement, "task D pod=%s owner=%s and sibling pod=%s owner=%s for issue %s", loc.PodUID,
		sandboxOwnerUID(pod), p.pod.PodUID, sandboxOwnerUID(issue), p.issue)
	if !placement {
		return
	}
	p.recordWorkspacePodPair(issue, pod, launch.Session)
	p.r.await("task D signs in and writes its own local marker", 3*time.Minute, func() bool { return p.model.finished(token) })
	result := p.model.results(token)
	who, err := issueCreateWhoami(result["task-d-whoami"].Output, launch.Session)
	p.verify([]string{parallelWorkspaceCheck}, "separate-pod-sign-in", err == nil && who.Project == p.r.cfg.Project,
		"task D Dispatch project=%s session=%s at pod=%s with error=%v", who.Project, who.Session, loc.PodUID, err)
	write := result["task-d-marker"]
	if write.IsError || !strings.Contains(write.Output, "EXIT=0") {
		p.t.Fatalf("task D did not write its local marker: %s", write.Output)
	}
	cwd, _, _ := strings.Cut(write.Output, "\n")
	if !strings.HasPrefix(cwd, "/") {
		p.t.Fatalf("task D did not record its own process directory: %q", write.Output)
	}
	p.model.script(token, workspaceOwnPodTask, "", []issueCreateStep{
		{id: "task-d-recovered-marker", command: "cat .proof-task-d"},
	})
	if out, err := p.kubectl("-n", loc.Namespace, "delete", "pod", loc.Name, "--wait=true", "--timeout=90s"); err != nil {
		p.t.Fatalf("delete only task D's disposable pod %s: %v: %s", loc.PodUID, err, out)
	}
	var recovered supervise.Claim
	p.r.await("task D registers again in a replacement pod", 5*time.Minute, func() bool {
		var found bool
		recovered, found = firstMessageRecordedClaim(p.t, p.r, token)
		return found && recovered.Locator != nil && recovered.Locator.Sandbox != nil && recovered.Locator.Sandbox.PodUID != loc.PodUID
	})
	next := recovered.Locator.Sandbox
	_ = p.observedPod(next)
	out, replayErr := p.kubectl("-n", next.Namespace, "exec", next.Name, "-c", next.Container, "--", "cat", cwd+"/.proof-task-d")
	p.verify([]string{parallelWorkspaceCheck}, "separate-pod-recovery", recovered.Session == d.Session &&
		recovered.Locator.Incarnation != d.Locator.Incarnation && replayErr == nil && strings.TrimSpace(out) == workspaceOwnPodMarker,
		"task D old-pod=%s new-pod=%s old-session=%s new-session=%s marker=%q error=%v", loc.PodUID, next.PodUID,
		d.Session, recovered.Session, strings.TrimSpace(out), replayErr)
	actualSibling := firstMessagePodClaim(p.t, p.r, sibling.Token)
	actualPod := p.observedPod(actualSibling.Locator.Sandbox)
	branch := p.mustExec("git", "-C", p.dir, "symbolic-ref", "--short", "HEAD")
	file := p.mustExec("cat", p.dir+"/.proof-shared")
	before, after := p.advance(".proof-background")
	p.verify([]string{parallelWorkspaceCheck}, "sibling-remains-in-issue-pod", string(actualPod.UID) == p.pod.PodUID &&
		actualSibling.Locator.Incarnation == sibling.Locator.Incarnation && actualSibling.Session == sibling.Session &&
		branch == read.branch && file == read.shared,
		"sibling pod=%s process=%s branch=%s file=%s background=%d->%d", actualPod.UID,
		actualSibling.Locator.Incarnation, branch, file, before, after)
}

func (p *podWorkspaceProof) verifyIgnoredOwnPod(client *dispatch.HTTPClient) {
	p.t.Helper()
	launch := p.attached(client, workspaceOwnPodTask)
	token := p.token(workspaceOwnPodTask)
	p.r.await("the faulted task D writes a marker in the issue pod", 3*time.Minute, func() bool { return p.model.finished(token) })
	result := p.model.results(token)
	who, err := issueCreateWhoami(result["task-d-whoami"].Output, launch.Session)
	write := result["task-d-marker"]
	cwd, _, _ := strings.Cut(write.Output, "\n")
	marker := p.mustExec("cat", p.dir+"/.proof-task-d")
	loc := p.startOf(workspaceOwnPodTask).locator.Sandbox
	p.verify(append([]string{parallelWorkspaceCheck}, ownWorktreeChecks...), "ignore-separate-pod",
		launch.Placement != nil && launch.Placement.Workspace == "pod" && loc != nil && loc.PodUID == p.pod.PodUID &&
			err == nil && who.Project == p.r.cfg.Project && !write.IsError && cwd == p.dir && marker == workspaceOwnPodMarker,
		"Dispatch assigned task D a pod, but its worker session=%s wrote %q in %s in the default pod=%s", launch.Session, marker, cwd, p.pod.PodUID)
}

func (p *podWorkspaceProof) recordWorkspacePodPair(issue, task corev1.Pod, session string) {
	p.t.Helper()
	type podRecord struct {
		Namespace  string `json:"namespace"`
		Name       string `json:"name"`
		UID        string `json:"uid"`
		SandboxUID string `json:"sandbox_uid"`
	}
	record := func(pod corev1.Pod) podRecord {
		return podRecord{Namespace: pod.Namespace, Name: pod.Name, UID: string(pod.UID), SandboxUID: sandboxOwnerUID(pod)}
	}
	pair := struct {
		Issue    string    `json:"issue"`
		Task     string    `json:"task"`
		Session  string    `json:"session"`
		Default  podRecord `json:"default_pod"`
		Explicit podRecord `json:"task_pod"`
	}{Issue: p.issue, Task: workspaceOwnPodTask, Session: session, Default: record(issue), Explicit: record(task)}
	out, err := json.Marshal(pair)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(p.log.Name()), "workspace-own-pod-pair.json"), out, 0o600); err != nil {
		p.t.Fatal(err)
	}
}
