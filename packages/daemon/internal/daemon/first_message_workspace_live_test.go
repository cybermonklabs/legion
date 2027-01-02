//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
elif [ "$name" = left ] || [ "$name" = right ]; then
    while [ ! -f "$state/read-again" ]; do
        if [ "$name" = left ]; then printf 'left\n' >> .proof-left-writes; fi
        sleep 0.25
    done
fi
record after
if [ "$name" = left ] || [ "$name" = right ]; then
    while [ ! -f "$state/after-attach" ]; do sleep 0.25; done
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
	dir, err := rolestart.WorkspaceDir(burstableLiveRepository, issue)
	if err != nil {
		t.Fatal(err)
	}
	p := &podWorkspaceProof{t: t, r: r, issue: issue, dir: dir, config: kubeconfig, context: kubecontext, log: log,
		starts: map[claim.Token]podWorkspaceStart{}, fault: fault, podReady: make(chan struct{})}
	t.Cleanup(p.cleanupPod)
	arm := fault
	if arm == "" {
		arm = "workspace"
	}
	p.model = serveIssueCreateStandin(t, host, filepath.Join(evidence, arm+"-model-requests.jsonl"))
	files := []kindPodModelFile{{name: "probe.sh", mountPath: workspaceProofScript, contents: workspaceProbe}}
	if fault == "" {
		launcher, err := os.ReadFile("/opt/codegraph/bin/codegraph")
		if err != nil {
			t.Fatalf("read the installed CodeGraph launcher: %v", err)
		}
		files = append(files, workspaceIndexModelFiles(p.dir, string(launcher))...)
		if !p.ownPodEnabled() {
			p.recordOwnPodWait()
		} else {
			p.scriptOwnPod()
		}
	}
	for _, name := range []string{"implementer", "tester", "reviewer", "left", "right", "background", "obstructed"} {
		steps := []issueCreateStep{{id: "workspace-" + name, command: "bash " + workspaceProofScript + " " + name}}
		if name == "background" && fault == "" {
			for _, index := range []string{workspaceIndexReadOnly, workspaceIndexBuild, workspaceIndexIncomplete, workspaceIndexUnreadable} {
				steps = append(steps, issueCreateStep{id: index, command: workspaceIndexJoiningCommand(index)})
			}
		}
		p.model.script(p.token(name), name, "", steps)
	}
	configureKindPodModel(t, r, client, p.model.url, "workspace", files...)
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Volumes[len(pod.Volumes)-1].ConfigMap.DefaultMode = new(int32(0o555))
	pod.Env["GIT_TRACE2_EVENT"] = workspaceProofGit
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

func (p *podWorkspaceProof) cleanupPod() {
	p.t.Helper()
	if p.pod == nil || p.owner == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	args := []string{"--kubeconfig", p.config, "--context", p.context, "-n", p.pod.Namespace}
	if p.t.Failed() {
		command := append(append([]string(nil), args...), "logs", p.pod.Name, "--all-containers=true", "--prefix")
		out, err := exec.CommandContext(ctx, "kubectl", command...).CombinedOutput()
		arm := p.fault
		if arm == "" {
			arm = "workspace"
		}
		if writeErr := os.WriteFile(filepath.Join(filepath.Dir(p.log.Name()), arm+"-pod.log"), out, 0o600); writeErr != nil {
			p.t.Errorf("retain pod log: %v", writeErr)
		}
		p.t.Logf("read failed arm's pod log: %v", err)
	}
	out, err := exec.CommandContext(ctx, "kubectl", append(args, "delete", "sandbox", p.owner, "--ignore-not-found", "--timeout=90s")...).CombinedOutput()
	if err != nil {
		p.t.Errorf("delete proof sandbox %s: %v: %s", p.owner, err, out)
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
	tasks := []dispatch.WorkflowTask{
		task("left", claim.RoleImplementer, &worktree, []string{"implementer"}, nil),
		task("right", claim.RoleTester, &worktree, []string{"implementer"}, []string{"implementer"}),
		task("obstructed", claim.RoleImplementer, &worktree, []string{"implementer"}, nil),
		task("background", claim.RoleTester, nil, []string{"left"}, []string{"left"}),
	}
	if p.ownPodEnabled() {
		pod := "pod"
		tasks = append(tasks, task(workspaceOwnPodTask, claim.RoleImplementer, &pod, []string{"implementer"}, nil))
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
	count := func() int {
		words := strings.Fields(p.mustExec("wc", "-l", filepath.Join(p.dir, path)))
		if len(words) == 0 {
			p.t.Fatalf("no write count for %s", path)
		}
		n, err := strconv.Atoi(words[0])
		if err != nil {
			p.t.Fatal(err)
		}
		return n
	}
	before, after := count(), 0
	p.r.await("writer advances "+path, 10*time.Second, func() bool {
		after = count()
		return after > before
	})
	return before, after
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

func (p *podWorkspaceProof) resolveLeft(client *dispatch.HTTPClient) {
	p.t.Helper()
	attempt, launch := p.taskLaunch(client, "left")
	var binding string
	p.r.await("the daemon saves the left task's binding", time.Minute, func() bool {
		local, found, err := p.r.st.LatestTaskLaunch(p.t.Context(), p.issue, attempt.TaskKey, attempt.ID)
		if err != nil {
			p.t.Fatal(err)
		}
		binding = local.BindingID
		return found && local.Session == launch.Session && binding != ""
	})
	done, err := client.SubmitRunReport(p.t.Context(), p.issue, attempt.ID, report.Submission{Launch: launch.Number, BindingID: binding,
		Session: launch.Session, Facts: report.Facts{Summary: "The first separate worktree is ready", Commit: firstMessagePodRepository.base, Body: `{}`}})
	if err != nil || !done.ForLaunch(p.issue, attempt.ID, launch.Number, launch.Session) {
		p.t.Fatalf("report the first separate worktree: %+v %v", done, err)
	}
}

func (p *podWorkspaceProof) run(client *dispatch.HTTPClient, impl supervise.Claim) {
	p.t.Helper()
	slot, ok := impl.Token.Slot()
	if !ok {
		p.t.Fatalf("the implementer's claim %s has no pod slot", impl.Token)
	}
	writer := p.processRead("implementer", "before")
	if writer.dir != p.dir || writer.branch != "workspace-proof-shared" || writer.shared != "shared-dirty" {
		p.t.Fatalf("shared writer fixture started in an unexpected checkout: %+v, want %s", writer, p.dir)
	}
	leaseObserved := p.t.Run("first-launch-lease", func(t *testing.T) {
		roles := firstMessagePodRoles(t, p.config, p.context, p.pod.Namespace, p.pod.Name)
		if roles["implementer"] != 1 || roles["tester"] != 0 || roles["reviewer"] != 0 {
			t.Fatalf("first launch was not the only worker before any attach: %v", roles)
		}
		workspaceIndexAwaitHeld(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir, string(slot), p.pod.Generation)
	})
	badDir := p.assignedDir("obstructed")
	p.mustExec("sh", "-eu", "-c", `mkdir -p "$(dirname "$1")"; test ! -e "$1"; touch "$1"`, "obstruct-checkout", badDir)
	p.advance(".proof-foreground")
	p.advance(".proof-background")
	firstMessageMakeChecksReady(p.t, p.r, client, p.issue, firstMessagePodRepository.head)
	p.attached(client, "tester")
	p.attached(client, "reviewer")
	tester, reviewer := p.processRead("tester", "before"), p.processRead("reviewer", "before")
	foregroundBefore, foregroundAfter := p.advance(".proof-foreground")
	roles := firstMessagePodRoles(p.t, p.config, p.context, p.pod.Namespace, p.pod.Name)
	p.verify(ownWorktreeChecks, "concurrent-shared", tester.dir == writer.dir && reviewer.dir == writer.dir &&
		roles["implementer"] > 0 && roles["tester"] > 0 && roles["reviewer"] > 0,
		"pod=%s active-role-inits=%v writer-turn=%d->%d shared=%s tester=%s reviewer=%s", p.pod.PodUID,
		roles, foregroundBefore, foregroundAfter, writer.dir, tester.dir, reviewer.dir)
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
	p.workspaceTraceFaults(leftLaunch, rightLaunch, left, right, roles)
	p.verify([]string{parallelWorkspaceCheck}, "concurrent-distinct-worktrees", assigned, "both installed tasks read their own directories in pod %s", p.pod.PodUID)

	var missed podWorkspaceStart
	p.r.await("the installed launcher answers the inaccessible worktree", 3*time.Minute, func() bool {
		missed = p.startOf("obstructed")
		return missed.err != nil || missed.locator.Sandbox != nil
	})
	var unavailable runtime.MissingCheckout
	receipt := p.mustExec("sh", "-eu", "-c", `if [ -e "$1" ]; then printf present; else printf absent; fi`,
		"checkout-refusal-receipt", workspaceProofState+"/obstructed-before")
	p.verify([]string{podWorkspaceCheck}, "refused-checkout", missed.locator.Sandbox == nil &&
		errors.As(missed.err, &unavailable) && errors.Is(missed.err, runtime.ErrNoProcessStarted) && receipt == "absent",
		"path=%s returned locator=%+v error=%v process-receipt=%s", badDir, missed.locator, missed.err, receipt)
	p.mustExec("touch", workspaceProofState+"/read-again")
	leftAfter, rightAfter := p.processRead("left", "after"), p.processRead("right", "after")

	p.resolveLeft(client)
	p.attached(client, "background")
	background := p.processRead("background", "before")
	p.mustExec("touch", workspaceProofState+"/after-attach")
	leftAfterAttach, rightAfterAttach := p.processRead("left", "after-attach"), p.processRead("right", "after-attach")
	p.verify([]string{podWorkspaceCheck}, "isolated-files", leftAfter == left && rightAfter == right &&
		leftAfterAttach == left && rightAfterAttach == right &&
		left.left == "left-dirty" && left.right == "absent" && left.shared == "absent" &&
		right.right == "right-dirty" && right.left == "absent" && right.shared == "absent",
		"independent process re-reads after the checkout refusal and later attach: left=%+v right=%+v", leftAfterAttach, rightAfterAttach)
	bgBefore, bgAfter := p.advance(".proof-background")
	preserved := sameSharedWorkspace(tester, writer) && sameSharedWorkspace(reviewer, writer) &&
		sameSharedWorkspace(writerAfter, writer) && sameSharedWorkspace(background, writer)
	p.verify(ownWorktreeChecks, "background-attach", preserved, "later tester=%s background writes=%d->%d", background.dir, bgBefore, bgAfter)
	p.verify(ownWorktreeChecks, "branch-file-preserved", preserved, "shared branch=%s head=%s dirty file=%s", writer.branch, writer.head, writer.shared)
	p.verify([]string{podWorkspaceCheck}, "shared-attach", preserved, "writer and each attach read %s at %s with %s and writer advances %d->%d",
		writer.dir, writer.head, writer.shared, bgBefore, bgAfter)
	p.verify([]string{parallelWorkspaceCheck}, "shared-workspace-preserved", preserved, "shared branch=%s local file=%s", writer.branch, writer.shared)
	if p.ownPodEnabled() {
		p.observeOwnPod(client, impl, writer)
	}
	p.mustExec("touch", workspaceProofState+"/stop-background")
	p.verifySharedAttachTrace()
	if leaseObserved {
		p.verifyIndex()
	} else {
		p.verdict(ownWorktreeChecks, workspaceIndexReadOnly, "FAIL", "The first launch did not expose a readable held CodeGraph lease and build record.")
	}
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

func (p *podWorkspaceProof) verifySharedAttachTrace() {
	p.t.Helper()
	for _, role := range []string{"tester", "reviewer", "background"} {
		start := p.startOf(role)
		if start.before != nil || start.after != nil || start.locator.Sandbox == nil || start.locator.Sandbox.PodUID != p.pod.PodUID {
			p.verify(ownWorktreeChecks, "git-trace", false, "%s did not start with shared placement in the issue pod: %+v", role, start)
			return
		}
		raw := p.mustExec("cat", workspaceTracePath(p.token(role)))
		commands, forbidden, err := workspaceGitActions(raw)
		p.t.Logf("shared-attach Git Trace2 role=%s commands=%d forbidden=%v parse-error=%v", role, commands, forbidden, err)
		if err != nil || commands == 0 || len(forbidden) != 0 {
			p.verify(ownWorktreeChecks, "git-trace", false, "role=%s commands=%d forbidden=%v parse-error=%v", role, commands, forbidden, err)
			return
		}
	}
	p.verify(ownWorktreeChecks, "git-trace", true, "runtime and role-init traces show no Git checkout, switch, reset or status in the three shared attaches")
}

func (p *podWorkspaceProof) verifyIndex() {
	p.t.Helper()
	for _, arm := range []string{workspaceIndexReadOnly, workspaceIndexBuild, workspaceIndexIncomplete, workspaceIndexUnreadable} {
		pass := p.t.Run(arm, func(t *testing.T) {
			if arm == workspaceIndexReadOnly {
				workspaceIndexReleaseAfterWait(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir)
			}
			workspaceIndexCheck(t, p.kubectl, p.pod.Namespace, p.pod.Name, p.dir, arm)
		})
		p.verify(ownWorktreeChecks, arm, pass, "installed CodeGraph observation %s, in joining session %s", arm, p.token("background"))
	}
}

func workspaceTracePath(token claim.Token) string {
	slot, _ := token.Slot()
	return workspaceProofState + "/git-" + string(slot) + ".jsonl"
}

func workspaceGitActions(raw string) (int, []string, error) {
	var forbidden []string
	commands := 0
	for _, row := range strings.Split(strings.TrimSpace(raw), "\n") {
		var event struct{ Event, Name string }
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			return 0, nil, fmt.Errorf("unreadable Git Trace2 event: %w", err)
		}
		if event.Event != "cmd_name" {
			continue
		}
		commands++
		switch event.Name {
		case "status", "checkout", "switch", "reset":
			forbidden = append(forbidden, event.Name)
		}
	}
	return commands, forbidden, nil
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
