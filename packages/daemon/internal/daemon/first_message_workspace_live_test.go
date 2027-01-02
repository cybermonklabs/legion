//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	podWorkspaceCheck      = "v-pod-workspace"
	ownWorktreeCheck       = "v-own-worktree"
	ownWorktreeCombined    = "v-own-worktree-combined"
	parallelWorkspaceCheck = "v-parallel"
	workspaceProofState    = "/legion/scratch/workspace-proof"
	workspaceProofScript   = "/etc/legion-workspace/probe.sh"
	workspaceProofGit      = workspaceProofState + "/git.jsonl"
)

var ownWorktreeChecks = []string{ownWorktreeCheck, ownWorktreeCombined}

const workspaceProbe = `set -eu
state=/legion/scratch/workspace-proof
name=$1
mkdir -p "$state"
record() {
    {
        pwd -P
        git rev-parse HEAD
        git symbolic-ref --quiet --short HEAD || printf 'detached\n'
        for file in .proof-shared .proof-left .proof-right; do
            if [ -f "$file" ]; then cat "$file"; else printf 'absent\n'; fi
        done
        printf '%s\n' "$$"
    } > "$state/$name-$1.tmp"
    mv "$state/$name-$1.tmp" "$state/$name-$1"
}
case "$name" in
    implementer)
        git switch -c workspace-proof-shared
        printf 'package fixture\nfunc WorkspaceProofSymbol() {}\n' > workspace_probe.go
        git add workspace_probe.go
        git -c user.name=Fixture -c user.email=fixture@example.test commit -m 'Index query fixture'
        printf 'shared-dirty\n' > .proof-shared
        setsid sh -c 'while [ ! -f "$1/stop-background" ]; do printf "%s\n" "$2" >> .proof-background; sleep 0.25; done
            printf "%s\n" "$$" > "$1/background-stopped"' \
            writer "$state" "$$" </dev/null >/dev/null 2>&1 &
        printf '%s\n' "$!" > "$state/background-pid"
        ;;
    left|right)
        printf '%s-dirty\n' "$name" > ".proof-$name"
        ;;
esac
record before
if [ "$name" = implementer ]; then
    while [ ! -f "$state/end-turn" ]; do printf 'foreground\n' >> .proof-foreground; sleep 0.25; done
elif [ "$name" = tester ] || [ "$name" = reviewer ]; then
    while [ ! -f "$state/shared-attach-observed" ]; do sleep 0.25; done
elif [ "$name" = left ] || [ "$name" = right ]; then
    while [ ! -f "$state/read-again" ]; do
        if [ "$name" = left ]; then printf 'left\n' >> .proof-left-writes; fi
        sleep 0.25
    done
fi
record after
if [ "$name" = left ] || [ "$name" = right ]; then
    while [ ! -f "$state/after-attach" ]; do
        if [ "$name" = left ]; then printf 'left\n' >> .proof-left-writes; fi
        sleep 0.25
    done
    record after-attach
fi
`

type podWorkspaceProof struct {
	t        *testing.T
	r        *rig
	issue    string
	dir      string
	config   string
	context  string
	log      *os.File
	pod      *runtime.SandboxLocator
	podReady chan struct{}
	owner    string
	fault    string
	model    *issueCreateStandin
	runtime  *sandbox.Runtime

	mu     sync.Mutex
	starts map[claim.Token]podWorkspaceStart
}

type podWorkspaceStart struct {
	before, after *runtime.TaskWorktree
	locator       runtime.Locator
	err           error
}

func newPodWorkspaceProof(t *testing.T, r *rig, client *kubernetes.Clientset, host, issue, kubeconfig, kubecontext, fault string) *podWorkspaceProof {
	t.Helper()
	if os.Getenv("FIRST_MESSAGE_POD_WORKSPACE_PROOF") != "1" {
		return nil
	}
	evidence := os.Getenv("FIRST_MESSAGE_POD_EVIDENCE_DIR")
	if evidence == "" {
		t.Fatal("FIRST_MESSAGE_POD_EVIDENCE_DIR is required for the workspace proof")
	}
	log, err := os.OpenFile(filepath.Join(evidence, "workspace-verdicts.tsv"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	repository := ghrepo.MustParse(strings.ToLower(firstMessagePodRepository.name))
	dir, err := rolestart.WorkspaceDir(repository, issue)
	if err != nil {
		t.Fatal(err)
	}
	p := &podWorkspaceProof{t: t, r: r, issue: issue, dir: dir, config: kubeconfig, context: kubecontext, log: log,
		starts: map[claim.Token]podWorkspaceStart{}, fault: fault, podReady: make(chan struct{})}
	t.Cleanup(p.cleanupProject)
	arm := fault
	if arm == "" {
		arm = "workspace"
	}
	p.model = serveIssueCreateStandin(t, host, filepath.Join(evidence, arm+"-model-requests.jsonl"))
	files := []kindPodModelFile{{name: "probe.sh", mountPath: workspaceProofScript, contents: workspaceProbe}}
	if fault == "" || fault == "index-controls" {
		launcher, err := os.ReadFile("/opt/codegraph/bin/codegraph")
		if err != nil {
			t.Fatalf("read the installed CodeGraph launcher: %v", err)
		}
		files = append(files, workspaceIndexModelFiles(p.dir, string(launcher))...)
	}
	if fault == "" {
		if !p.ownPodEnabled() {
			p.recordOwnPodWait()
		} else {
			p.scriptOwnPod()
		}
	}
	for _, name := range []string{"implementer", "tester", "reviewer", "left", "right", "background", "obstructed"} {
		steps := []issueCreateStep{{id: "workspace-" + name, command: "bash " + workspaceProofScript + " " + name}}
		if name == "background" && (fault == "" || fault == "index-controls") {
			arms := []string{workspaceIndexReadOnly}
			if fault == "index-controls" {
				arms = workspaceIndexControls
			}
			for _, index := range arms {
				steps = append(steps, issueCreateStep{id: index, command: workspaceIndexJoiningCommand(index)})
			}
		}
		p.model.script(p.token(name), name, "", steps)
	}
	configureKindPodModel(t, r, client, p.model.url, "workspace", files...)
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Volumes[len(pod.Volumes)-1].ConfigMap.DefaultMode = new(int32(0o555))
	r.cfg.Runtime.Kubernetes.Setup = append(r.cfg.Runtime.Kubernetes.Setup, workspaceFaultSetup(fault)...)
	return p
}

func (p *podWorkspaceProof) usePod(locator *runtime.SandboxLocator, pod *corev1.Pod) {
	p.t.Helper()
	p.pod = locator
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Sandbox" && owner.UID != "" {
			p.owner = owner.Name
			p.t.Logf("issue-pod owner=%s owner-uid=%s pod=%s pod-uid=%s", p.owner, owner.UID, pod.Name, pod.UID)
			break
		}
	}
	close(p.podReady)
	if p.owner == "" {
		p.t.Fatalf("issue pod %s has no Agent Sandbox owner: %+v", pod.Name, pod.OwnerReferences)
	}
}

func (p *podWorkspaceProof) captureEarlyPodFailure(token claim.Token) {
	p.t.Helper()
	if !p.t.Failed() || p.pod != nil {
		return
	}
	arm := p.fault
	if arm == "" {
		arm = "workspace"
	}
	name := sandbox.SandboxName(token)
	args := []string{"--kubeconfig", p.config, "--context", p.context, "-n", p.r.cfg.Runtime.Kubernetes.Namespace}
	var capture strings.Builder
	for _, query := range [][]string{
		{"get", "events", "--field-selector", "involvedObject.kind=Pod,involvedObject.name=" + name,
			"-o", "custom-columns=TIME:.metadata.creationTimestamp,POD_UID:.involvedObject.uid,REASON:.reason,MESSAGE:.message"},
		{"get", "pod", name, "-o", "jsonpath={.metadata.uid}{'\\n'}{.status}"},
		{"logs", name, "--all-containers=true", "--prefix", "--tail=200"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		output, err := exec.CommandContext(ctx, "kubectl", append(args, query...)...).CombinedOutput()
		cancel()
		fmt.Fprintf(&capture, "%s: %v\n%s\n", strings.Join(query, " "), err, output)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(p.log.Name()), arm+"-startup.txt"), []byte(capture.String()), 0o600); err != nil {
		p.t.Errorf("retain pod startup evidence: %v", err)
	}
}

func (p *podWorkspaceProof) cleanupProject() {
	p.t.Helper()
	project, err := claim.ProjectToken(p.r.cfg.Project)
	if err != nil {
		p.t.Errorf("identify the proof project for cleanup: %v", err)
		return
	}
	args := []string{"--kubeconfig", p.config, "--context", p.context, "-n", p.r.cfg.Runtime.Kubernetes.Namespace}
	if p.t.Failed() && p.pod != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := exec.CommandContext(ctx, "kubectl", append(args, "logs", p.pod.Name, "--all-containers=true", "--prefix")...).CombinedOutput()
		cancel()
		arm := p.fault
		if arm == "" {
			arm = "workspace"
		}
		if writeErr := os.WriteFile(filepath.Join(filepath.Dir(p.log.Name()), arm+"-pod.log"), out, 0o600); writeErr != nil {
			p.t.Errorf("retain pod log: %v", writeErr)
		}
		p.t.Logf("read failed arm's pod log: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	selector := "legion.dev/project=" + project
	out, err := exec.CommandContext(ctx, "kubectl", append(args, "delete", "sandboxes", "-l", selector, "--ignore-not-found", "--cascade=foreground", "--timeout=90s")...).CombinedOutput()
	if err != nil {
		p.t.Errorf("delete the proof project's Sandboxes: %v: %s", err, out)
		return
	}
	p.t.Logf("deleted proof project Sandboxes: %s", out)
	out, err = exec.CommandContext(ctx, "kubectl", append(args, "get", "pods", "-l", selector, "-o", "name")...).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		p.t.Errorf("the proof project must leave no pods for the next arm: %v: %s", err, out)
	}
}

func (p *podWorkspaceProof) tasks() []dispatch.WorkflowTask {
	if p == nil {
		return nil
	}
	roles := stepplan.BuiltinRoles()
	worktree := "worktree"
	task := func(id string, role claim.Role, workspace *string, needs, attests []string) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: id, Agent: id, Role: string(role), Type: string(roles[string(role)].Type), Workspace: workspace,
			Needs: needs, Attests: attests, Merges: new(false)}
	}
	obstructedNeeds := []string{"implementer"}
	if p.fault == "" || p.fault == workspaceStopPeerFault {
		obstructedNeeds = append(obstructedNeeds, "reviewer")
	}
	tasks := []dispatch.WorkflowTask{
		task("left", claim.RoleImplementer, &worktree, []string{"implementer"}, nil),
		task("right", claim.RoleTester, &worktree, []string{"implementer"}, []string{"implementer"}),
		task("obstructed", claim.RoleImplementer, &worktree, obstructedNeeds, nil),
		task("background", claim.RoleTester, nil, []string{"left"}, []string{"left"}),
		task("obstructed-check", claim.RoleTester, nil, []string{"obstructed"}, []string{"obstructed"}),
	}
	if p.ownPodEnabled() {
		pod := "pod"
		tasks = append(tasks, task(workspaceOwnPodTask, claim.RoleImplementer, &pod, []string{"implementer"}, nil))
		tasks = append(tasks, task("pod-check", claim.RoleTester, nil, []string{workspaceOwnPodTask}, []string{workspaceOwnPodTask}))
	}
	return tasks
}

func (p *podWorkspaceProof) token(task string) claim.Token {
	p.t.Helper()
	token, err := claim.AgentToken(p.r.project, p.issue, claim.Agent(task))
	if err != nil {
		p.t.Fatal(err)
	}
	return token
}

func (p *podWorkspaceProof) verdict(checks []string, name, verdict, detail string) {
	p.t.Helper()
	detail = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(detail)
	p.t.Logf("%s %s %s", verdict, name, detail)
	for _, check := range checks {
		if _, err := fmt.Fprintf(p.log, "%s\t%s\t%s\t%s\n", check, name, verdict, detail); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *podWorkspaceProof) verify(checks []string, name string, ok bool, format string, args ...any) {
	p.t.Helper()
	detail := fmt.Sprintf(format, args...)
	if ok {
		p.verdict(checks, name, "PASS", detail)
	} else {
		p.verdict(checks, name, "FAIL", detail)
		p.t.Errorf("%s: %s", name, detail)
	}
}

func (p *podWorkspaceProof) kubectl(args ...string) (string, error) {
	argv := append([]string{"--kubeconfig", p.config, "--context", p.context}, args...)
	out, err := exec.CommandContext(testwait.Context(p.t), "kubectl", argv...).CombinedOutput()
	return string(out), err
}

func (p *podWorkspaceProof) inPod(args ...string) (string, error) {
	argv := append([]string{"-n", p.pod.Namespace, "exec", p.pod.Name, "-c", p.pod.Container, "--"}, args...)
	return p.kubectl(argv...)
}

func (p *podWorkspaceProof) mustExec(args ...string) string {
	p.t.Helper()
	out, err := p.inPod(args...)
	if err != nil {
		p.t.Fatalf("pod %s command %q: %v: %s", p.pod.PodUID, args, err, out)
	}
	return strings.TrimSpace(out)
}

type workspaceProcessRead struct {
	dir, head, branch, shared, left, right, pid string
}

func (p *podWorkspaceProof) processRead(task, point string) workspaceProcessRead {
	p.t.Helper()
	var raw string
	p.r.await("live process "+task+" records its checkout at "+point, 3*time.Minute, func() bool {
		var err error
		raw, err = p.inPod("cat", workspaceProofState+"/"+task+"-"+point)
		return err == nil
	})
	rows := strings.Split(strings.TrimSpace(raw), "\n")
	if len(rows) != 7 || rows[0] == "" || len(rows[1]) != 40 {
		p.t.Fatalf("could not read %s's %s checkout evidence: %q", task, point, raw)
	}
	if _, err := strconv.Atoi(rows[6]); err != nil {
		p.t.Fatalf("could not read %s's process ID: %q", task, raw)
	}
	read := workspaceProcessRead{rows[0], rows[1], rows[2], rows[3], rows[4], rows[5], rows[6]}
	p.t.Logf("process-read %s %s pod=%s pid=%s cwd=%s head=%s branch=%s shared=%s left=%s right=%s", task, point,
		p.pod.PodUID, read.pid, read.dir, read.head, read.branch, read.shared, read.left, read.right)
	return read
}

func (p *podWorkspaceProof) advance(path string) (int, int) {
	p.t.Helper()
	path = filepath.Join(p.dir, path)
	before, after := p.lineCount(path), 0
	p.r.await("writer advances "+path, 10*time.Second, func() bool {
		after = p.lineCount(path)
		return after > before
	})
	return before, after
}

func (p *podWorkspaceProof) lineCount(path string) int {
	p.t.Helper()
	words := strings.Fields(p.mustExec("wc", "-l", path))
	if len(words) == 0 {
		p.t.Fatalf("no write count for %s", path)
	}
	n, err := strconv.Atoi(words[0])
	if err != nil {
		p.t.Fatal(err)
	}
	return n
}

func (p *podWorkspaceProof) taskLaunch(client *dispatch.HTTPClient, id string) (dispatch.WorkflowAttempt, dispatch.WorkflowLaunch) {
	p.t.Helper()
	var attempt dispatch.WorkflowAttempt
	var launch dispatch.WorkflowLaunch
	p.r.await("Dispatch confirms the task "+id, 3*time.Minute, func() bool {
		snapshot, err := client.WorkflowSnapshot(testwait.Context(p.t), p.issue)
		if err != nil {
			p.t.Fatal(err)
		}
		for _, a := range snapshot.Attempts {
			if a.Current && a.Definition.ID == id && len(a.Launches) == 1 && a.Launches[0].Session != "" {
				attempt, launch = a, a.Launches[0]
				return true
			}
		}
		return false
	})
	return attempt, launch
}

func (p *podWorkspaceProof) attached(client *dispatch.HTTPClient, id string) dispatch.WorkflowLaunch {
	p.t.Helper()
	_, launch := p.taskLaunch(client, id)
	c := firstMessagePodClaim(p.t, p.r, p.token(id))
	loc := c.Locator.Sandbox
	if c.Session != launch.Session || loc == nil || loc.PodUID != p.pod.PodUID || loc.Container != runtime.IssuePodContainer {
		p.t.Fatalf("task %s launch session=%s and registered session=%s have locator %+v, want Sandbox pod %s", id,
			launch.Session, c.Session, loc, p.pod.PodUID)
	}
	p.t.Logf("registered-role %s launch=%d generation=%d session=%s pod=%s", id, launch.Number, loc.Generation, c.Session, loc.PodUID)
	return launch
}

func (p *podWorkspaceProof) completeWorkspaceTask(client *dispatch.HTTPClient, task string, facts report.Facts) {
	p.t.Helper()
	attempt, launch := p.taskLaunch(client, task)
	var binding string
	p.r.await("the daemon saves the "+task+" task's binding", time.Minute, func() bool {
		local, found, err := p.r.st.LatestTaskLaunch(p.t.Context(), p.issue, attempt.TaskKey, attempt.ID)
		if err != nil {
			p.t.Fatal(err)
		}
		binding = local.BindingID
		return found && local.Session == launch.Session && binding != ""
	})
	done, err := client.SubmitRunReport(p.t.Context(), p.issue, attempt.ID, report.Submission{
		Launch: launch.Number, BindingID: binding, Session: launch.Session, Facts: facts,
	})
	if err != nil || !done.ForLaunch(p.issue, attempt.ID, launch.Number, launch.Session) ||
		(done.Status != report.Accepted && done.Status != report.Applied) {
		p.t.Fatalf("report task %s: %+v %v", task, done, err)
	}
}

func (p *podWorkspaceProof) resolveLeft(client *dispatch.HTTPClient) {
	p.t.Helper()
	p.completeWorkspaceTask(client, "left", report.Facts{Summary: "The first separate worktree is ready", Commit: firstMessagePodRepository.base, Body: `{}`})
}

func (p *podWorkspaceProof) run(client *dispatch.HTTPClient, impl supervise.Claim) {
	p.t.Helper()
	writer := p.processRead("implementer", "before")
	if writer.dir != p.dir || writer.branch != "workspace-proof-shared" || writer.shared != "shared-dirty" {
		p.t.Fatalf("shared writer fixture started in an unexpected checkout: %+v, want %s", writer, p.dir)
	}
	leaseObserved := p.t.Run("first-launch-lease", func(t *testing.T) {
		p.firstLaunchLease(t, impl)
	})
	p.advance(".proof-foreground")
	p.advance(".proof-background")
	globalBefore := p.sandboxTraceStart()
	firstMessageMakeChecksReady(p.t, p.r, client, p.issue, firstMessagePodRepository.head)
	p.attached(client, "tester")
	p.attached(client, "reviewer")
	tester, reviewer := p.processRead("tester", "before"), p.processRead("reviewer", "before")
	foregroundBefore, foregroundAfter := p.advance(".proof-foreground")
	roles := firstMessagePodRoles(p.t, p.config, p.context, p.pod.Namespace, p.pod.Name)
	p.mustExec("touch", workspaceProofState+"/shared-attach-observed")
	testerAfter, reviewerAfter := p.processRead("tester", "after"), p.processRead("reviewer", "after")
	p.verify(ownWorktreeChecks, "concurrent-shared", tester.dir == writer.dir && reviewer.dir == writer.dir &&
		testerAfter == tester && reviewerAfter == reviewer &&
		roles["implementer"] == 1 && roles["tester"] == 1 && roles["reviewer"] == 1,
		"pod=%s live-role-inits=%v writer-turn=%d->%d writer=%s tester=%s reviewer=%s at %s", p.pod.PodUID,
		roles, foregroundBefore, foregroundAfter, writer.pid, tester.pid, reviewer.pid, writer.dir)
	firstTraceOK := p.sharedAttachTrace(globalBefore, "tester", "reviewer")
	p.mustExec("touch", workspaceProofState+"/end-turn")
	writerAfter := p.processRead("implementer", "after")

	leftLaunch, rightLaunch := p.attached(client, "left"), p.attached(client, "right")
	left, right := p.processRead("left", "before"), p.processRead("right", "before")
	roles = firstMessagePodRoles(p.t, p.config, p.context, p.pod.Namespace, p.pod.Name)
	assigned := p.assignedWorkspaceObservations(leftLaunch, rightLaunch, left, right, roles)
	p.verify([]string{podWorkspaceCheck}, "assigned-worktrees", assigned,
		"pod=%s left=%s %s (%+v) right=%s %s (%+v)", p.pod.PodUID, left.dir, left.head, leftLaunch.Placement,
		right.dir, right.head, rightLaunch.Placement)
	p.verify(ownWorktreeChecks, "separate-worktree", assigned, "task B is in %s and shared task A is in %s", left.dir, writer.dir)
	if os.Getenv("FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE") == "" {
		p.reportMissingEarlierWorkspaceInit()
	}
	p.verify([]string{parallelWorkspaceCheck}, "concurrent-distinct-worktrees", assigned, "both installed tasks read their own directories in pod %s", p.pod.PodUID)

	leftIntact, rightIntact, detail := p.observeCheckoutRefusal(client, leftLaunch, rightLaunch, left, right)
	leftWrites := filepath.Join(left.dir, ".proof-left-writes")
	backgroundWrites := filepath.Join(p.dir, ".proof-background")
	leftBefore, bgBefore := p.lineCount(leftWrites), p.lineCount(backgroundWrites)
	globalBefore = p.sandboxTraceStart()

	p.resolveLeft(client)
	p.attached(client, "background")
	background := p.processRead("background", "before")
	leftEnd, bgEnd := p.lineCount(leftWrites), p.lineCount(backgroundWrites)
	backgroundTraceOK := p.sharedAttachTrace(globalBefore, "background")
	p.mustExec("touch", workspaceProofState+"/after-attach")
	leftAfterAttach, rightAfterAttach := p.processRead("left", "after-attach"), p.processRead("right", "after-attach")
	p.verify([]string{podWorkspaceCheck}, "isolated-files", leftIntact && rightIntact &&
		leftAfterAttach == left && rightAfterAttach == right &&
		left.left == "left-dirty" && left.right == "absent" && left.shared == "absent" &&
		right.right == "right-dirty" && right.left == "absent" && right.shared == "absent",
		"%s; separate process reads after later attach: left=%+v right=%+v", detail, leftAfterAttach, rightAfterAttach)
	p.verify(ownWorktreeChecks, "git-trace", firstTraceOK && backgroundTraceOK, "runtime, launcher and pod-wide Git traces for the three shared attaches")
	preserved := sameSharedWorkspace(tester, writer) && sameSharedWorkspace(reviewer, writer) &&
		sameSharedWorkspace(writerAfter, writer) && sameSharedWorkspace(background, writer)
	p.verify(ownWorktreeChecks, "background-attach", preserved && bgEnd > bgBefore,
		"later tester=%s background writes=%d->%d", background.dir, bgBefore, bgEnd)
	p.verify(ownWorktreeChecks, "branch-file-preserved", preserved, "shared branch=%s head=%s dirty file=%s", writer.branch, writer.head, writer.shared)
	p.verify([]string{podWorkspaceCheck}, "shared-attach", preserved && bgEnd > bgBefore && leftEnd > leftBefore,
		"each attach read %s at %s with %s; during the later attach shared writes=%d->%d and separate writes=%d->%d",
		writer.dir, writer.head, writer.shared, bgBefore, bgEnd, leftBefore, leftEnd)
	p.verify([]string{parallelWorkspaceCheck}, "shared-workspace-preserved", preserved, "shared branch=%s local file=%s", writer.branch, writer.shared)
	if p.ownPodEnabled() {
		p.observeOwnPod(client, impl, writer)
	}
	p.mustExec("touch", workspaceProofState+"/stop-background")
	if leaseObserved {
		p.verifyIndex()
	} else {
		p.verdict(ownWorktreeChecks, workspaceIndexReadOnly, "FAIL", "The first launch did not expose a readable held CodeGraph lease and build record.")
	}
}

func (p *podWorkspaceProof) observeCheckoutRefusal(client *dispatch.HTTPClient, leftLaunch, rightLaunch dispatch.WorkflowLaunch, left, right workspaceProcessRead) (bool, bool, string) {
	p.t.Helper()
	peer := func(task string, launch dispatch.WorkflowLaunch) (string, runtime.Locator) {
		attempt, current := p.taskLaunch(client, task)
		c := firstMessagePodClaim(p.t, p.r, p.token(task))
		loc := *c.Locator
		if current.Number != launch.Number || current.Session != launch.Session || c.Session != launch.Session ||
			loc.Sandbox.PodUID != p.pod.PodUID || loc.Sandbox.Container != runtime.IssuePodContainer {
			p.t.Fatalf("%s changed before the checkout was opened: launch %+v, locator %+v", task, current, loc)
		}
		p.r.await(task+" to be alive before opening the obstructed checkout", time.Minute, func() bool {
			return p.workspacePeerState(loc) == runtime.Alive
		})
		p.t.Logf("before opening obstructed task: role=%s attempt=%s launch=%d session=%s incarnation=%s pod=%s generation=%d",
			task, attempt.ID, launch.Number, launch.Session, loc.Incarnation, loc.Sandbox.PodUID, loc.Sandbox.Generation)
		return attempt.ID, loc
	}
	leftAttempt, leftLoc := peer("left", leftLaunch)
	rightAttempt, rightLoc := peer("right", rightLaunch)
	held, err := client.WorkflowSnapshot(p.t.Context(), p.issue)
	if err != nil {
		p.t.Fatal(err)
	}
	heldObstructed := false
	for _, task := range held.Tasks {
		if task.ID == "obstructed" {
			heldObstructed = !task.Ready && !task.LaunchReady
		}
	}
	if !heldObstructed || p.startOf("obstructed").after != nil {
		p.t.Fatal("the obstructed checkout became eligible before both peer processes were read")
	}
	badDir := p.assignedDir("obstructed")
	p.mustExec("sh", "-eu", "-c", `mkdir -p "$(dirname "$1")"; test ! -e "$1"; touch "$1"`, "obstruct-checkout", badDir)
	p.completeWorkspaceTask(client, "reviewer", report.Facts{
		Summary: "Open the held checkout after reading both peer processes", Commit: firstMessagePodRepository.head, Verdict: "pass", Body: `{}`,
	})

	refusals, _ := p.awaitWorkspaceRefusals("obstructed", filepath.Join(badDir, ".git")+": not a directory", false)
	var rejected supervise.Claim
	p.r.await("the daemon to keep the obstructed role's checkout failure", time.Minute, func() bool {
		var found bool
		rejected, found = firstMessageRecordedClaim(p.t, p.r, p.token("obstructed"))
		return found && rejected.Budgets.LaunchFailures == p.r.cfg.LaunchFailureLimit
	})
	missed := p.startOf("obstructed")
	if len(refusals) != p.r.cfg.LaunchFailureLimit || missed.after == nil ||
		missed.after.Name != workspace.NativeTaskWorktree(p.issue, p.issue+"/default/obstructed") ||
		missed.after.Revision != firstMessagePodRepository.base || p.workspaceProcessReceipt("obstructed") != "absent" ||
		p.faultPodRoles()["obstructed"] != 0 || rejected.EndedWork.Death != runtime.DeathMissingCheckout ||
		rejected.EndedWork.Generation != rejected.Generation {
		p.t.Fatalf("checkout %s did not refuse before every shim: start=%+v ended=%+v refusals=%v", badDir, missed, rejected.EndedWork, refusals)
	}
	if p.fault == "" {
		p.verdict([]string{podWorkspaceCheck}, "refused-checkout", "PASS",
			fmt.Sprintf("assigned checkout %s at %s reported %s on generation %d and refused before any shim in all %d attempts: %v",
				badDir, missed.after.Revision, rejected.EndedWork.Death, rejected.EndedWork.Generation, len(refusals), refusals))
	} else if p.fault == workspaceStopPeerFault {
		if err := p.runtime.Stop(testwait.Context(p.t), rightLoc); err != nil {
			p.t.Fatalf("plant the checkout refusal's stop of right: %v", err)
		}
		p.r.await("the original right worker to stop", time.Minute, func() bool {
			state := p.workspacePeerState(rightLoc)
			return state == runtime.Gone || state == runtime.NotRecordedProcess
		})
	}

	p.mustExec("touch", workspaceProofState+"/read-again")
	leftIntact, leftDetail := p.readWorkspacePeerAfterRefusal(client, "left", leftAttempt, leftLaunch, leftLoc, left)
	rightIntact, rightDetail := p.readWorkspacePeerAfterRefusal(client, "right", rightAttempt, rightLaunch, rightLoc, right)
	return leftIntact, rightIntact, fmt.Sprintf("after %d pre-shim refusals: %s; %s", len(refusals), leftDetail, rightDetail)
}

func (p *podWorkspaceProof) workspacePeerState(loc runtime.Locator) runtime.ObservationKind {
	p.t.Helper()
	observation, err := p.runtime.Probe(testwait.Context(p.t), loc)
	if err != nil {
		p.t.Fatal(err)
	}
	return observation.Kind
}

func (p *podWorkspaceProof) readWorkspacePeerAfterRefusal(client *dispatch.HTTPClient, task, attemptID string, launch dispatch.WorkflowLaunch, loc runtime.Locator, before workspaceProcessRead) (bool, string) {
	p.t.Helper()
	target := fmt.Sprintf("%s pod=%s generation=%d attempt=%s launch=%d session=%s", task, loc.Sandbox.PodUID, loc.Sandbox.Generation,
		attemptID, launch.Number, launch.Session)
	if state := p.workspacePeerState(loc); state != runtime.Alive {
		return false, fmt.Sprintf("%s original process=%s", target, state)
	}
	after := p.processRead(task, "after")
	snapshot, err := client.WorkflowSnapshot(p.t.Context(), p.issue)
	if err != nil {
		p.t.Fatal(err)
	}
	sameLaunch := false
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == attemptID && attempt.Current && len(attempt.Launches) == 1 {
			current := attempt.Launches[0]
			sameLaunch = current.Number == launch.Number && current.Session == launch.Session && !current.Retired && current.EndedAt == nil
		}
	}
	c, found := firstMessageRecordedClaim(p.t, p.r, p.token(task))
	sameClaim := found && c.Session == launch.Session && c.Locator != nil && c.Locator.Sandbox != nil &&
		c.Locator.Incarnation == loc.Incarnation && *c.Locator.Sandbox == *loc.Sandbox
	return sameLaunch && sameClaim && before == after,
		fmt.Sprintf("%s same launch=%t same registered process=%t before=%+v after=%+v", target, sameLaunch, sameClaim, before, after)
}

func workspaceLaunchMatches(launch dispatch.WorkflowLaunch, head, issue, id string) bool {
	return launch.Placement != nil && launch.Placement.Workspace == "worktree" && launch.Placement.Revision == head &&
		strings.HasPrefix(launch.Placement.PlaceKey, issue+"/") && strings.HasSuffix(launch.Placement.PlaceKey, id)
}

func sameSharedWorkspace(read, writer workspaceProcessRead) bool {
	return read.dir == writer.dir && read.head == writer.head && read.branch == writer.branch && read.shared == writer.shared
}

func (p *podWorkspaceProof) assignedDir(id string) string {
	p.t.Helper()
	path, err := workspace.TaskDir(p.dir, workspace.NativeTaskWorktree(p.issue, p.issue+"/default/"+id))
	if err != nil {
		p.t.Fatal(err)
	}
	return path
}

func (p *podWorkspaceProof) sandboxTraceStart() string {
	p.t.Helper()
	argv := []string{"git", "-C", p.dir, "rev-parse", "--show-toplevel"}
	if got := p.mustExec(append([]string{"env", "GIT_TRACE2_PARENT_SID=workspace-proof-sandbox-trace"}, argv...)...); got != p.dir {
		p.t.Fatalf("Git trace probe returned workspace %q, want %q", got, p.dir)
	}
	trace := p.mustExec("cat", workspaceProofGit)
	if matched, err := workspaceFaultGitCommand(trace, "sandbox-trace", argv); err != nil || !matched {
		p.t.Fatalf("the pod-wide Git trace did not record the tagged sandbox probe and its successful exit: %v", err)
	}
	return trace
}

func (p *podWorkspaceProof) sandboxTraceSince(before string) string {
	p.t.Helper()
	after := p.mustExec("cat", workspaceProofGit)
	trace, ok := strings.CutPrefix(after, before)
	if !ok {
		p.t.Fatal("pod-wide Git trace was replaced while a shared role attached")
	}
	return strings.TrimSpace(trace)
}

func (p *podWorkspaceProof) retainTrace(name, raw string) {
	p.t.Helper()
	if p.fault != "" {
		name = p.fault + "-" + name
	}
	path := filepath.Join(filepath.Dir(p.log.Name()), "git-"+name+".jsonl")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *podWorkspaceProof) sharedAttachTrace(before string, roles ...string) bool {
	p.t.Helper()
	ok := true
	for _, role := range roles {
		start := p.startOf(role)
		if start.before != nil || start.after != nil || start.err != nil || start.locator.Sandbox == nil || start.locator.Sandbox.PodUID != p.pod.PodUID {
			p.t.Logf("%s did not start with shared placement in the issue pod: %+v", role, start)
			ok = false
		}
		raw := p.mustExec("cat", workspaceTracePath(p.token(role)))
		p.retainTrace(role, raw)
		commands, forbidden, err := workspaceGitActions(raw)
		p.t.Logf("shared-attach Git Trace2 role=%s commands=%d forbidden=%v parse-error=%v", role, commands, forbidden, err)
		ok = ok && err == nil && commands > 0 && len(forbidden) == 0
	}
	raw := p.sandboxTraceSince(before)
	p.retainTrace("pod-"+strings.Join(roles, "-"), raw)
	commands, forbidden, err := workspaceGitActions(raw, p.assignedDir("left"), p.assignedDir("right"), p.assignedDir("obstructed"))
	p.t.Logf("shared-attach pod-wide Git Trace2 roles=%v commands=%d forbidden=%v parse-error=%v", roles, commands, forbidden, err)
	return ok && err == nil && len(forbidden) == 0
}

func (p *podWorkspaceProof) firstLaunchLease(t *testing.T, impl supervise.Claim) {
	t.Helper()
	slot, ok := impl.Token.Slot()
	if !ok {
		t.Fatalf("the implementer's claim %s has no pod slot", impl.Token)
	}
	roles := firstMessagePodRoles(t, p.config, p.context, p.pod.Namespace, p.pod.Name)
	if roles["implementer"] != 1 || roles["tester"] != 0 || roles["reviewer"] != 0 {
		t.Fatalf("first launch was not the only worker before any attach: %v", roles)
	}
	workspaceIndexAwaitHeld(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir, string(slot), p.pod.Generation)
}

func (p *podWorkspaceProof) verifyIndex() {
	p.t.Helper()
	pass := p.t.Run(workspaceIndexReadOnly, func(t *testing.T) {
		workspaceIndexReleaseAfterWait(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir)
		workspaceIndexCheck(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir, workspaceIndexReadOnly)
	})
	p.verify(ownWorktreeChecks, workspaceIndexReadOnly, pass, "installed CodeGraph read by joining session %s", p.token("background"))
}

func workspaceTracePath(token claim.Token) string {
	slot, _ := token.Slot()
	return workspaceProofState + "/git-" + string(slot) + ".jsonl"
}

func workspaceGitActions(raw string, otherWorktrees ...string) (int, []string, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil, nil
	}
	worktrees := make(map[string]string)
	var commands []struct{ sid, name string }
	for _, row := range strings.Split(strings.TrimSpace(raw), "\n") {
		var event struct{ Event, Name, SID, Worktree string }
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			return 0, nil, fmt.Errorf("unreadable Git Trace2 event: %w", err)
		}
		switch event.Event {
		case "def_repo":
			worktrees[event.SID] = event.Worktree
		case "cmd_name":
			commands = append(commands, struct{ sid, name string }{event.SID, event.Name})
		}
	}
	var forbidden []string
	for _, command := range commands {
		switch command.name {
		case "status", "checkout", "switch", "reset":
			excluded := false
			for _, path := range otherWorktrees {
				excluded = excluded || (worktrees[command.sid] == path)
			}
			if !excluded {
				forbidden = append(forbidden, command.name)
			}
		}
	}
	return len(commands), forbidden, nil
}

func (p *podWorkspaceProof) startOf(task string) podWorkspaceStart {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.starts[p.token(task)]
}

type podWorkspaceRuntime struct {
	*sandbox.Runtime
	proof *podWorkspaceProof
}

func (r *podWorkspaceRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	before := spec.TaskWorktree
	spawn := func(ctx context.Context, actual runtime.SpawnSpec) (runtime.Locator, error) {
		actual.Env = maps.Clone(actual.Env)
		if actual.Env == nil {
			actual.Env = map[string]string{}
		}
		actual.Env["GIT_TRACE2_EVENT"] = workspaceTracePath(actual.Claim)
		locator, err := r.Runtime.Spawn(ctx, actual)
		r.proof.mu.Lock()
		r.proof.starts[actual.Claim] = podWorkspaceStart{before, actual.TaskWorktree, locator, err}
		r.proof.mu.Unlock()
		r.proof.t.Logf("sandbox-spawn role=%s claim=%s worktree=%+v locator=%+v error=%v", actual.Role, actual.Claim, actual.TaskWorktree, locator.Sandbox, err)
		return locator, err
	}
	return r.proof.mutateStart(ctx, spec, spawn)
}
