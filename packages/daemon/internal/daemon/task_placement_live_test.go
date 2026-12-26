//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const taskPlacementIssue = "PLACE-1"

const taskPlacementAgent = `
set -eu
record=/legion/placement-"$LEGION_ROLE"
{
  printf '%s\n' "$POD_UID"
  pwd -P
  printf '%s\n' "${LEGION_WORKSPACE:-}"
} >"$record.part"
mv "$record.part" "$record"
exec sleep infinity
`

type taskPlacementProcess struct {
	Pod       string `json:"pod"`
	Cwd       string `json:"cwd"`
	Workspace string `json:"workspace"`
	Alive     bool   `json:"alive"`
}

type taskPlacementPod struct {
	Sandbox     string   `json:"sandbox"`
	Directories []string `json:"directories"`
	TaskBranch  string   `json:"task_branch"`
}

type taskPlacementExpected struct {
	WorktreeCopy string `json:"worktree_copy"`
	PodCopy      string `json:"pod_copy"`
	PodBranch    string `json:"pod_branch"`
}

type taskPlacementObservations struct {
	Revision  string                          `json:"revision"`
	Expected  taskPlacementExpected           `json:"expected"`
	Processes map[string]taskPlacementProcess `json:"processes"`
	Pods      map[string]taskPlacementPod     `json:"pods"`
	Sandboxes []string                        `json:"sandboxes"`
}

//nolint:paralleltest // fixtureenv.Live restores the operator's explicit live-proof inputs.
func TestTaskPlacementInKindLive(t *testing.T) {
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK", "LEGION_E2E_RESULT", "LEGION_E2E_PLACEMENT_ARM"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/task-placement-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-legion-task-placement-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is not the proof's throwaway kind context", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	arm := env["LEGION_E2E_PLACEMENT_ARM"]
	switch arm {
	case "placed", "drop-worktree", "drop-pod":
	default:
		t.Fatalf("unknown placement arm %q", arm)
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	path := writeBurstableLiveConfig(t, filepath.Join(env["LEGION_E2E_WORK"], "task-placement"), "PLACE", env["LEGION_E2E_STREAM_HOST"],
		env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], sharedCloneLiveResources)
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	roots := startLiveRoots(testwait.Context(t, testwait.Span(40*time.Minute)), t, cfg, log, sharedCloneLiveRepository, "master", func(opts *sandbox.Options) {
		opts.Agent = []string{"/bin/sh", "-c", taskPlacementAgent, "task-placement-agent"}
	})
	issue := spawnTaskPlacement(roots, claim.RoleArchitect, runtime.Place{Kind: runtime.PlaceIssue})
	issuePod := listTaskPlacementPods(roots)[issue.Sandbox.PodUID]
	if issuePod == nil {
		t.Fatalf("no issue pod with UID %s to read the revision", issue.Sandbox.PodUID)
	}
	located, err := workspace.Location(sandbox.TreeRoot, roots.repo, taskPlacementIssue)
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.TrimSpace(execTaskPlacementPod(roots, issuePod.Name, "git", "-C", located.Clone,
		"rev-parse", "--verify", "refs/remotes/origin/"+roots.defaultBranch+"^{commit}"))
	if revision == "" {
		t.Fatalf("pod %s did not record origin's default-branch revision", issuePod.Name)
	}

	result, worktree, pod := taskPlacementLaunches(t, located, roots.repo.String(), revision, arm)
	b := spawnTaskPlacement(roots, claim.RoleImplementer, worktree)
	d := spawnTaskPlacement(roots, claim.RoleTester, pod)

	pods := listTaskPlacementPods(roots)
	result.Processes = map[string]taskPlacementProcess{
		"issue": readTaskPlacementProcess(roots, pods, claim.RoleArchitect, issue),
		"b":     readTaskPlacementProcess(roots, pods, claim.RoleImplementer, b),
		"d":     readTaskPlacementProcess(roots, pods, claim.RoleTester, d),
	}
	result.Pods = make(map[string]taskPlacementPod, len(pods))
	result.Sandboxes = listTaskPlacementSandboxes(roots)
	for uid, pod := range pods {
		dirs := execTaskPlacementPod(roots, pod.Name, "find", workspace.WorkspaceRoot(sandbox.TreeRoot),
			"-mindepth", "1", "-maxdepth", "3", "-type", "d", "-print")
		result.Pods[uid] = taskPlacementPodOf(t, pod, strings.Fields(dirs))
	}
	writeTaskPlacementEvidence(t, env["LEGION_E2E_RESULT"], result)
}

func taskPlacementLaunches(t *testing.T, located workspace.Workspace, repo, revision, arm string) (taskPlacementObservations, runtime.Place, runtime.Place) {
	t.Helper()
	bound := func(workspace, task string) runtime.Place {
		placement := report.Placement{Workspace: workspace, PlaceKey: taskPlacementIssue, Repository: repo, Revision: revision}
		if workspace != string(runtime.PlaceIssue) {
			placement.PlaceKey += "/" + task
		}
		place, err := taskPlace(placement, task, taskPlacementIssue)
		if err != nil {
			t.Fatalf("the place of task %s bound to %s: %v", task, workspace, err)
		}
		return place
	}
	worktree, pod := bound("worktree", "task-b"), bound("pod", "task-d")
	worktreeCopy, err := workspace.TaskLocation(located, worktree.Branch)
	if err != nil {
		t.Fatal(err)
	}
	podCopy, err := workspace.TaskLocation(located, pod.Branch)
	if err != nil {
		t.Fatal(err)
	}
	result := taskPlacementObservations{
		Revision: revision,
		Expected: taskPlacementExpected{WorktreeCopy: worktreeCopy.Dir, PodCopy: podCopy.Dir, PodBranch: pod.Branch},
	}
	if arm == "drop-worktree" {
		worktree = bound("issue", "task-b")
	}
	if arm == "drop-pod" {
		pod = bound("issue", "task-d")
	}
	return result, worktree, pod
}

func taskPlacementPodOf(t *testing.T, pod *corev1.Pod, dirs []string) taskPlacementPod {
	t.Helper()
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "Sandbox" {
		t.Fatalf("pod %s has no Sandbox controller owner", pod.Name)
	}
	init := slices.IndexFunc(pod.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == "workspace-init" })
	if init < 0 {
		t.Fatalf("pod %s has no workspace-init container", pod.Name)
	}
	command := pod.Spec.InitContainers[init].Command
	var branch string
	if at := slices.Index(command, "--task-branch"); at >= 0 {
		if at+1 >= len(command) || command[at+1] == "" {
			t.Fatalf("pod %s workspace-init has no task branch after --task-branch", pod.Name)
		}
		branch = command[at+1]
	}
	return taskPlacementPod{Sandbox: owner.Name, Directories: dirs, TaskBranch: branch}
}

func writeTaskPlacementEvidence(t *testing.T, path string, result taskPlacementObservations) {
	t.Helper()
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTaskPlacementEvidenceForJudge(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("tmux/tmux")
	located, err := workspace.Location(sandbox.TreeRoot, repo, taskPlacementIssue)
	if err != nil {
		t.Fatal(err)
	}
	const issueDir = "/legion/workspaces/tmux/tmux/place-1"
	const bDir = issueDir + ".place-1-task-b-e7a3b87c12cf"
	const dDir = issueDir + ".place-1-task-d-2ecdd753b961"
	const dBranch = "legion/PLACE-1.place-1-task-d-2ecdd753b961"
	const issueSandbox, taskSandbox = "legion-place-place-1", "legion-place-place-1-pod-01234567890123456789abcd"
	for _, arm := range []string{"drop-worktree", "drop-pod", "placed"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			result, b, d := taskPlacementLaunches(t, located, repo.String(), placedRevision, arm)
			process := func(uid, dir string) taskPlacementProcess {
				return taskPlacementProcess{Pod: uid, Cwd: dir, Workspace: issueDir, Alive: true}
			}
			pod := func(name string, taskArgs ...string) *corev1.Pod {
				return &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{
						Name: name, Kind: "Sandbox", Controller: new(true),
					}}},
					Spec: corev1.PodSpec{InitContainers: []corev1.Container{{
						Name: "workspace-init", Command: append([]string{"legion", "workspace-init", "provision"}, taskArgs...),
					}}},
				}
			}
			parents := []string{"/legion/workspaces/tmux", "/legion/workspaces/tmux/tmux"}
			result.Processes = map[string]taskPlacementProcess{
				"issue": process("issue-uid", issueDir), "b": process("issue-uid", bDir), "d": process("task-uid", dDir),
			}
			issueDirs := append(slices.Clone(parents), issueDir)
			if b.Kind == runtime.PlaceIssue {
				result.Processes["b"] = process("issue-uid", issueDir)
			} else {
				issueDirs = append(issueDirs, bDir)
			}
			result.Pods = map[string]taskPlacementPod{"issue-uid": taskPlacementPodOf(t, pod(issueSandbox), issueDirs)}
			result.Sandboxes = []string{issueSandbox}
			if d.Kind == runtime.PlaceIssue {
				result.Processes["d"] = process("issue-uid", issueDir)
			} else {
				result.Sandboxes = append(result.Sandboxes, taskSandbox)
				result.Pods["task-uid"] = taskPlacementPodOf(t, pod(taskSandbox, "--task-branch", dBranch), append(parents, issueDir, dDir))
			}
			path := filepath.Join(t.TempDir(), "observations.json")
			writeTaskPlacementEvidence(t, path, result)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, body); err != nil {
				t.Fatal(err)
			}
			t.Logf("placement-evidence %s %s", arm, compact.Bytes())
		})
	}
}

func spawnTaskPlacement(l *liveRoots, role claim.Role, place runtime.Place) runtime.Locator {
	l.t.Helper()
	token, err := claim.NewToken(l.project, taskPlacementIssue, role)
	if err != nil {
		l.t.Fatal(err)
	}
	bootToken := "boot-" + string(token)
	l.mu.Lock()
	l.boots[bootToken] = token
	l.mu.Unlock()
	spec := liveRootSpec(l.project, taskPlacementIssue, token, bootToken, l.prompt, l.repo, l.defaultBranch)
	spec.Role, spec.PhaseCommits, spec.Place = role, builtinCommits(role), place
	loc, err := l.rt.Spawn(l.ctx, spec)
	if err != nil {
		l.t.Fatalf("Spawn %s at %+v: %v", token, place, err)
	}
	if loc.Sandbox == nil || loc.Sandbox.PodUID == "" {
		l.t.Fatalf("Spawn %s returned no Sandbox pod UID", token)
	}
	return loc
}

func readTaskPlacementProcess(l *liveRoots, pods map[string]*corev1.Pod, role claim.Role, loc runtime.Locator) taskPlacementProcess {
	l.t.Helper()
	pod := pods[loc.Sandbox.PodUID]
	if pod == nil {
		l.t.Fatalf("no %s pod with UID %s", role, loc.Sandbox.PodUID)
	}
	record := testwait.Until(l.t, "the "+string(role)+" agent's placement record in pod "+pod.Name, func() (string, bool) {
		out := execTaskPlacementPod(l, pod.Name, "sh", "-c", `if [ -f "$1" ]; then cat "$1"; fi`, "sh", "/legion/placement-"+string(role))
		return out, out != ""
	})
	fields := strings.Split(strings.TrimSuffix(record, "\n"), "\n")
	if len(fields) != 3 || fields[0] != string(pod.UID) {
		l.t.Fatalf("pod %s UID %s returned invalid %s placement record %q", pod.Name, pod.UID, role, record)
	}
	obs, err := l.rt.Probe(l.ctx, loc)
	if err != nil {
		l.t.Fatalf("probe %s in pod %s: %v", role, pod.Name, err)
	}
	switch obs.Kind {
	case runtime.Alive, runtime.Gone, runtime.NotRecordedProcess:
	default:
		l.t.Fatalf("cannot establish whether %s is running in pod %s: %s: %s", role, pod.Name, obs.Kind, obs.Detail)
	}
	return taskPlacementProcess{Pod: fields[0], Cwd: fields[1], Workspace: fields[2], Alive: obs.Kind == runtime.Alive}
}

func listTaskPlacementPods(l *liveRoots) map[string]*corev1.Pod {
	l.t.Helper()
	list, err := l.clients.CoreV1().Pods(l.namespace).List(l.ctx, metav1.ListOptions{LabelSelector: "legion.dev/issue=" + taskPlacementIssue})
	if err != nil {
		l.t.Fatalf("list the pods of %s: %v", taskPlacementIssue, err)
	}
	pods := make(map[string]*corev1.Pod, len(list.Items))
	for i := range list.Items {
		pod := &list.Items[i]
		pods[string(pod.UID)] = pod
	}
	return pods
}

func listTaskPlacementSandboxes(l *liveRoots) []string {
	l.t.Helper()
	client, err := dynamic.NewForConfig(l.restConfig)
	if err != nil {
		l.t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}
	list, err := client.Resource(gvr).Namespace(l.namespace).List(l.ctx, metav1.ListOptions{LabelSelector: "legion.dev/issue=" + taskPlacementIssue})
	if err != nil {
		l.t.Fatalf("list the Sandboxes of %s: %v", taskPlacementIssue, err)
	}
	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.GetName())
	}
	return names
}

func execTaskPlacementPod(l *liveRoots, pod string, argv ...string) string {
	l.t.Helper()
	args := append([]string{"--kubeconfig", os.Getenv("LEGION_E2E_KUBECONFIG"), "--context", os.Getenv("LEGION_E2E_KUBE_CONTEXT"),
		"-n", l.namespace, "exec", pod, "-c", runtime.IssuePodContainer, "--"}, argv...)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(l.ctx, "kubectl", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		l.t.Fatalf("kubectl exec %q in pod %s: %v: %s", argv, pod, err, stderr.String())
	}
	return stdout.String()
}
