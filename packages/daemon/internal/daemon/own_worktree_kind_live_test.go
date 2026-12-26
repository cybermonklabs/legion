//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	ownWorktreeKindScript = "scripts/e2e/own-worktree-kind.sh"
	// Every Git process in a pod's roles container reads the system configuration, so its
	// trace2.eventTarget traces the launcher's, role-init's and each agent's Git alike, whatever
	// environment a process hands its children. A directory target gives each process a file.
	ownWorktreeTraceDir = "/own-worktree-trace"
	ownWorktreeMarks    = ".own-worktree"
	// The worker image's own system settings (packages/daemon/docker/worker.Dockerfile), which the
	// mounted file replaces and so repeats.
	ownWorktreeGitConfig = "[core]\n\tpackedGitWindowSize = 32m\n\tpackedGitLimit = 256m\n\tdeltaBaseCacheLimit = 64m\n" +
		"[pack]\n\twindowMemory = 64m\n[trace2]\n\teventTarget = " + ownWorktreeTraceDir + "\n"
	ownWorktreeStart = 20 * time.Minute
	// r is issue-placed in every arm, so its relaunch at the foreground attach joins the issue copy
	// that a's process already works in.
	ownWorktreeJoiner = "r"
	// The joiner writes what it read here, in the copy, for the driver to take: the agent's output
	// cuts a line at the shell's limit, and the status is longer than that.
	ownWorktreeCodegraphStatus = "codegraph-status.json"
	ownWorktreeCodegraphLease  = "codegraph-lease"
	// One append-only file for every invocation of the joiner's step: generation, pid, start and
	// exit, one line each. The actions are read from it, and no invocation can overwrite another.
	ownWorktreeCodegraphRuns  = "codegraph-runs"
	ownWorktreeCodegraphBuild = "codegraph-build"
)

// ownWorktreeArm is the positive arm, or one deliberate-failure control of v-own-worktree, each
// planted as a setting of the fixture.
type ownWorktreeArm struct {
	testerCopy, waitForImplementer, resetFile, ignoreCopy, ignorePod, sandboxStatus, joinerBuilds bool
}

var ownWorktreeArms = map[string]ownWorktreeArm{
	"force-tester-copy":    {testerCopy: true},
	"wait-for-implementer": {waitForImplementer: true},
	"reset-file":           {resetFile: true},
	"ignore-copy":          {ignoreCopy: true},
	"ignore-pod":           {ignorePod: true},
	"sandbox-status":       {sandboxStatus: true},
	"joiner-builds":        {joinerBuilds: true},
	"placed":               {},
}

// Each task that runs at the same time as another holds a pod slot of its own, of the slots an
// issue pod has for its roles; j, which shares a's, never starts in the case.
var ownWorktreeSlots = map[string]string{
	"a": "implementer", "t": "tester", "r": "reviewer", "b": "merger", "c": "planner", "d": "architect", "j": "implementer",
}

type ownWorktreeProcess struct {
	Pod       string `json:"pod"`
	Cwd       string `json:"cwd"`
	Alive     bool   `json:"alive"`
	Attempt   string `json:"attempt,omitempty"`
	Launch    uint64 `json:"launch,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	// The placement Dispatch bound to this attempt's launch: the judge reads where a process ran
	// against this, never against a name it builds itself.
	Place      string `json:"place"`
	PlaceKey   string `json:"place_key"`
	PodName    string `json:"pod_name"`
	Workspace  string `json:"workspace"`
	Session    string `json:"session"`
	Generation uint64 `json:"generation"`
}

type ownWorktreeState struct {
	Head   string `json:"head"`
	Branch string `json:"branch"`
	File   string `json:"file"`
}

type ownWorktreeWhere struct {
	cwd, workspace, host, podUID, head string
	generation                         uint64
	at                                 time.Time
}

// ownWorktreeCodegraphReask is an ask the step answered from a completed invocation of the same
// process rather than by running the action again: the whole trace is kept, one query runs.
type ownWorktreeCodegraphReask struct {
	Invocation string `json:"invocation"`
	Generation uint64 `json:"generation"`
	PID        int    `json:"pid"`
	Repeated   string `json:"repeated"`
	At         string `json:"at"`
}

// ownWorktreeCodegraphRun is one action of one invocation of the joiner's step: which process made
// it, what it ran, and how that ended. The exit is -1 where the process never reported one.
type ownWorktreeCodegraphRun struct {
	// The invocation's own token, which the step writes once and uses on every line and log of
	// its own: a generation and a pid together do not identify an invocation, since one process
	// asked the step twice makes two under both.
	Invocation string `json:"invocation"`
	Generation uint64 `json:"generation"`
	PID        int    `json:"pid"`
	Action     string `json:"action"`
	Exit       int    `json:"exit"`
	Started    string `json:"started,omitempty"`
	Judged     bool   `json:"judged"`
}

// ownWorktreeCodegraph is what the joiner's first CodeGraph query found and did in its copy.
// Parsed says whether the status read as JSON at all: a status that did not parse is its own
// outcome, neither a pass nor an index that was never initialised.
type ownWorktreeCodegraph struct {
	Task        string `json:"task"`
	Status      string `json:"status"`
	Parsed      bool   `json:"parsed"`
	Unreadable  string `json:"unreadable,omitempty"`
	Initialized bool   `json:"initialized"`
	State       string `json:"state"`
	Action      string `json:"action"`
	Exit        int    `json:"exit"`
	// Every CodeGraph action the judged invocation ran, in order. Action above is the last of
	// these: a build followed by a read reports the read, so the judge reads this list rather than
	// that label alone.
	Actions []string `json:"actions"`
	// Every invocation of the step, the leftover racing process's included, and which of them the
	// judge reads: the one the daemon's live process made. A build in any of them must fail the
	// check even where the judged one read cleanly.
	Runs       []ownWorktreeCodegraphRun   `json:"runs"`
	Reasks     []ownWorktreeCodegraphReask `json:"reasks"`
	Generation uint64                      `json:"generation"`
	// The planted build's own last exit and how many times it ran, where the joiner built: -1 and
	// 0 for a joiner that never built. The exit is the index process's, never a loop's.
	BuildExit  int `json:"build_exit"`
	BuildTries int `json:"build_tries"`
	// Each action's own log, read from the copy, keyed by the file's name, and each invocation's
	// own status reading, keyed by its token.
	Logs     map[string]string `json:"logs"`
	Statuses map[string]string `json:"statuses"`
	// Whether the warm-up's lease was held when the joiner reached its query, and the lease and the
	// warm-up's build record as they stood then: they say whether a build of the issue copy was in
	// flight beside the joiner's read.
	LeaseHeld bool `json:"lease_held"`
	// Whether it was still held when the wait gave up, in which case the joiner ran nothing: a
	// CodeGraph call during a build fails with "database is locked".
	LeaseStillHeld bool   `json:"lease_still_held"`
	Lease          string `json:"lease"`
	Build          string `json:"build"`
	// What the action printed on both streams, which the driver reads from the copy: an exit that
	// is not 0 says nothing by itself.
	Log    string `json:"log"`
	Output string `json:"output"`
}

type ownWorktreeRun struct {
	t                                 *testing.T
	r                                 *rig
	arm                               ownWorktreeArm
	issue, evidence                   string
	kubeconfig, kubecontext, ns       string
	client                            *kubernetes.Clientset
	tasks                             *dispatch.HTTPClient
	standin                           *issueCreateStandin
	repo                              firstMessageRepository
	issueCopy, issuePod, issuePodName string
	revision, out                     string
	observations                      map[string]any
}

//nolint:paralleltest // each arm gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestOwnWorktreeInKindLive(t *testing.T) {
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_STREAM_HOST", "LEGION_E2E_IMAGE", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT",
		"OWN_WORKTREE_KIND_EVIDENCE_DIR", "OWN_WORKTREE_KIND_ARMS"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; %s sets it", name, ownWorktreeKindScript)
		}
	}
	for _, name := range strings.Fields(env["OWN_WORKTREE_KIND_ARMS"]) {
		arm, known := ownWorktreeArms[name]
		if !known {
			t.Fatalf("OWN_WORKTREE_KIND_ARMS names %q, which is no arm of %s", name, ownWorktreeKindScript)
		}
		//nolint:paralleltest // as above: one rig at a time.
		t.Run(name, func(t *testing.T) { runOwnWorktreeArm(t, env, name, arm) })
	}
}

func runOwnWorktreeArm(t *testing.T, env map[string]string, name string, arm ownWorktreeArm) {
	host, image := env["LEGION_E2E_STREAM_HOST"], env["LEGION_E2E_IMAGE"]
	kubeconfig, kubecontext := env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"]
	evidence := filepath.Join(env["OWN_WORKTREE_KIND_EVIDENCE_DIR"], name)
	if err := os.MkdirAll(evidence, 0o700); err != nil {
		t.Fatalf("make the %s arm's evidence directory: %v", name, err)
	}
	t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
	// Dispatch reads the default branch's head of a worktree or pod task's repository through its
	// GitHub App client; this stand-in answers it for the public repository the pods clone.
	github := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{repository: strings.ToLower(firstMessagePodRepository.name),
		base: firstMessagePodRepository.base})
	r := startFirstMessageRig(t, ownWorktreeKindScript, "Own working copy proof", func(o *rigOptions) { o.dispatchGitHub = github.url })
	repo := firstMessagePodRepository
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": repo.name}, nil)
	issue := firstMessageIssue(t, r, "Own working copy proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, kubeconfig, kubecontext, firstMessagePodBroker(t, kindBrokerFromEnv(t)))
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	taskClient := firstMessageTaskClient(t, r, podURLForward(t, host, r.scratch.base))
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
	// Nobody approves the issue's spec in scratch Dispatch, and the default spec gate holds every
	// implementer task, so a, b and d would never start.
	r.cfg.Gates.Design = config.DesignGateOff.Steps()
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("parse the test store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		t.Fatalf("derive the plain session database URL: %v", err)
	}
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t, testwait.Span(90*time.Minute))
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, host, sessionDSN))
	if _, err := client.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create session secret: %v", err)
	}
	t.Cleanup(func() {
		_ = client.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	standin := serveIssueCreateStandin(t, host, filepath.Join(evidence, "model-requests.jsonl"))
	configureKindPodModel(t, r, client, standin.url, "own-worktree")
	mountOwnWorktreeTrace(t, r, client)
	leakAPI := serveLiveLeakCheck(t)

	p := &ownWorktreeRun{t: t, r: r, arm: arm, issue: issue, evidence: evidence, kubeconfig: kubeconfig, kubecontext: kubecontext,
		ns: r.cfg.Runtime.Kubernetes.Namespace, client: client, tasks: taskClient, standin: standin, repo: repo}
	p.selectPlan(1, false)
	admitFirstMessageIssue(t, r, issue, repo)
	p.scriptTasks()
	serveFirstMessageGitHub(t, r, issue, repo)

	o := r.overrides()
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.StreamURL = external
			})
		if err == nil {
			r.built.mu.Lock()
			r.built.conns, r.built.address = listener, address
			r.built.mu.Unlock()
		}
		return rt, err
	}
	t.Cleanup(func() {
		sweepIssueCreateArm(t, issueCreateInputs{kubeconfig: kubeconfig, kubecontext: kubecontext}, p.ns, evidence)
	})
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	p.run(filepath.Join(env["OWN_WORKTREE_KIND_EVIDENCE_DIR"], name+".json"))
}

// mountOwnWorktreeTrace gives each pod of the run the system Git configuration that turns on Git
// Trace2, and the world-writable directory the trace goes to.
func mountOwnWorktreeTrace(t *testing.T, r *rig, client *kubernetes.Clientset) {
	t.Helper()
	name, ns := "own-worktree-git-"+r.project, r.cfg.Runtime.Kubernetes.Namespace
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"gitconfig": ownWorktreeGitConfig}}
	if _, err := client.CoreV1().ConfigMaps(ns).Create(testwait.Context(t), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CoreV1().ConfigMaps(ns).Delete(context.Background(), name, metav1.DeleteOptions{}) })
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Volumes = append(pod.Volumes,
		corev1.Volume{Name: "own-worktree-git", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}},
		corev1.Volume{Name: "own-worktree-trace", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	pod.VolumeMounts = append(pod.VolumeMounts,
		corev1.VolumeMount{Name: "own-worktree-git", MountPath: "/etc/gitconfig", SubPath: "gitconfig", ReadOnly: true},
		corev1.VolumeMount{Name: "own-worktree-trace", MountPath: ownWorktreeTraceDir})
}

// ownWorktreePlan is v-own-worktree's plan. Dispatch binds b and d, which have no input, to the
// head of the repository's default branch.
func (p *ownWorktreeRun) ownWorktreePlan(bInIssue bool) []dispatch.WorkflowTask {
	roles := stepplan.BuiltinRoles()
	task := func(id, role, workspace string, needs ...string) dispatch.WorkflowTask {
		w := dispatch.WorkflowTask{ID: id, Role: role, Type: string(roles[role].Type), Agent: ownWorktreeSlots[id], Needs: append([]string{}, needs...), Merges: new(false)}
		if role != "implementer" {
			w.Attests = slices.Clone(needs)
		}
		if workspace != "" {
			w.Workspace = &workspace
		}
		return w
	}
	t, b, d := "issue", "worktree", "pod"
	if p.arm.testerCopy {
		t = "worktree"
	}
	if p.arm.ignoreCopy || bInIssue {
		b = "issue"
	}
	if p.arm.ignorePod {
		d = "issue"
	}
	joiner := dispatch.WorkflowTask{ID: "j", Role: "joiner", Type: "joining", Agent: ownWorktreeSlots["j"],
		Needs: []string{"a", "t", "r", "b", "c", "d"}, Workspace: new("issue"), Merges: new(true)}
	return []dispatch.WorkflowTask{
		task("a", "implementer", ""), task("t", "tester", t), task("r", "reviewer", "issue"),
		task("b", "implementer", b), task("c", "reviewer", "issue", "b"), task("d", "implementer", d),
		joiner,
	}
}

func (p *ownWorktreeRun) selectPlan(generation uint64, bInIssue bool) {
	p.t.Helper()
	tasks := p.ownWorktreePlan(bInIssue)
	selected, err := p.tasks.PutTaskPlan(p.t.Context(), p.issue, workflow.PlanID(p.issue, generation), dispatch.TaskPlanWrite{
		Generation: generation, Source: "default", Group: "owner", Tasks: tasks,
	})
	if err != nil || len(selected.Tasks) != len(tasks) {
		p.t.Fatalf("select generation %d of %s's plan: plan %+v, error %v", generation, p.issue, selected, err)
	}
}

func (p *ownWorktreeRun) token(id string) claim.Token {
	p.t.Helper()
	token, err := claim.AgentToken(p.r.project, p.issue, claim.Agent(ownWorktreeSlots[id]))
	if err != nil {
		p.t.Fatal(err)
	}
	return token
}

// ownWorktreeWhereStep prints where the process that runs it works. Only an answer that carries the
// whole WHERE line is taken: a relaunch ends the turn of the process it replaces, and that
// process's unfinished tool call reaches the next one as an empty result in the same conversation.
func ownWorktreeWhereStep(id string) issueCreateStep {
	return issueCreateStep{id: id, accept: func(output string) bool { _, ok := parseOwnWorktreeWhere(output); return ok },
		command: `printf 'WHERE\t%s\t%s\t%s\t%s\t%s\t%s\n' "$(pwd -P)" "${LEGION_WORKSPACE:-}" "$(cat /proc/sys/kernel/hostname)" "${POD_UID:-}" "$(GIT_TRACE2_EVENT=0 git rev-parse HEAD 2>/dev/null)" "${LEGION_GENERATION:-}"`}
}

// ownWorktreeNextWhereStep is a WHERE step that only a process of a later generation than after
// answers. The claim's earlier process can still take a turn after the step is scripted, before the
// daemon stops it, and the next process resumes the same conversation.
func ownWorktreeNextWhereStep(id string, after uint64) issueCreateStep {
	step := ownWorktreeWhereStep(id)
	step.accept = func(output string) bool {
		w, ok := parseOwnWorktreeWhere(output)
		return ok && w.generation > after
	}
	return step
}

func parseOwnWorktreeWhere(output string) (ownWorktreeWhere, bool) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 7 || fields[0] != "WHERE" {
			continue
		}
		generation, err := strconv.ParseUint(fields[6], 10, 64)
		if err != nil {
			return ownWorktreeWhere{}, false
		}
		return ownWorktreeWhere{cwd: fields[1], workspace: fields[2], host: fields[3], podUID: fields[4], head: fields[5], generation: generation}, true
	}
	return ownWorktreeWhere{}, false
}

// ownWorktreeCodegraphStep is the joiner's first CodeGraph work, held until the driver marks the
// last attach window closed. The joiner reads: it waits while the warm-up's lease is held, reads
// the index status, and runs one read query. It builds nothing, as every role is told not to
// (packages/daemon/internal/prompts/roles/pod.md, "The codegraph index is Legion's").
//
// Every action it runs is written to the copy before it runs, so the evidence holds the whole
// sequence rather than the last label alone: a joiner that built the index and then read it would
// report a read, and the check must fire on the build it did first.
//
// builds plants that joiner, which the joiner-builds control needs: it runs the build until the
// build itself succeeds, waiting out whatever holds the index, and then reads, so the arm shows a
// build that exited 0 followed by a read that exited 0.
//
// It writes what it read in the copy, with the lease and the warm-up's build record as they stood
// at the read, and prints only what it ran last and how that ended: a line of the agent's output is
// cut at the shell's limit, which left the status unreadable as JSON.
//
// The relaunch that makes the joiner ends the turn of the process it replaces, and that process's
// unfinished tool call comes back to the next one as an empty result in the same conversation. Only
// an answer that carries the step's own last line is taken, so the step is asked again until a
// process has run it whole.
func ownWorktreeCodegraphStep(builds bool) issueCreateStep {
	// Each invocation names itself once, by a token of its own, and writes that token on every
	// line and in every log name. The generation and the pid go with it but do not identify it: a
	// process asked the step twice makes two invocations under one generation and one pid, and the
	// step is asked again whenever a process's answer did not arrive whole. The token is what keeps
	// two invocations apart, whether they are two processes racing into the same mark wait or one
	// process asked twice, and keeps an earlier build's log from being overwritten by a later read.
	run := `run() { printf '%s\t%s\t%s\tstart\t%s\t%s\n' "$v" "$g" "$$" "$1" "$(date -u +%FT%TZ)" >>"$m/` + ownWorktreeCodegraphRuns + `"; ` +
		`a=$1; shift; codegraph "$@" >"$m/codegraph-$v-$a.log" 2>&1; x=$?; ` +
		`printf '%s\t%s\t%s\texit\t%s\t%s\n' "$v" "$g" "$$" "$a" "$x" >>"$m/` + ownWorktreeCodegraphRuns + `"; return $x; }; `
	action := `run query query legion; e=$?`
	if builds {
		// b holds the index process's own exit, never the loop's: an until loop that gives up
		// still leaves 0 behind it, so a build that failed every try would read as one that
		// succeeded. The count of tries goes with it, since the runs hold one line per try.
		action = `i=0; b=1; while [ "$i" -lt 40 ]; do run index index; b=$?; i=$((i + 1)); ` +
			`[ "$b" = 0 ] && break; sleep 15; done; ` +
			`printf 'CODEGRAPH\tbuild-exit\t%s\n' "$b"; printf 'CODEGRAPH\tbuild-tries\t%s\n' "$i"; ` +
			`run query query legion; e=$?`
	}
	return issueCreateStep{id: "codegraph", timeout: 3600, command: `m="$LEGION_WORKSPACE/` + ownWorktreeMarks + `" && ` +
		`c="$LEGION_WORKSPACE/.codegraph" && g="${LEGION_GENERATION:-0}" && v="$g-$$-$(date -u +%s%N)" && ` +
		`timeout 3000 sh -c 'until [ -f "$1/codegraph-go" ]; do sleep 1; done' cg "$m" && ` +
		`held=no; i=0; while [ "$i" -lt 600 ] && [ -n "$(find "$c/legion-warm.lock" -mmin -1 2>/dev/null)" ]; do held=yes; i=$((i+1)); sleep 1; done; ` +
		`still=no; [ -n "$(find "$c/legion-warm.lock" -mmin -1 2>/dev/null)" ] && still=yes; ` +
		`printf 'CODEGRAPH\tgeneration\t%s\n' "$g"; ` +
		`printf 'CODEGRAPH\tlease\t%s\n' "$held"; printf 'CODEGRAPH\tlease-still-held\t%s\n' "$still"; ` +
		// The lease itself, not the path a find prints: what the warm-up wrote in it, with the
		// moment it last did.
		`{ if [ -f "$c/legion-warm.lock" ]; then stat -c '%n %y %s' "$c/legion-warm.lock"; cat "$c/legion-warm.lock"; fi; } >"$m/` + ownWorktreeCodegraphLease + `" 2>/dev/null; ` +
		`if [ -f "$c/legion-warm.build" ]; then cat "$c/legion-warm.build" >"$m/` + ownWorktreeCodegraphBuild + `"; else : >"$m/` + ownWorktreeCodegraphBuild + `"; fi; ` +
		`a=none; e=-1; ` +
		// A session reads once. Where this process already has a completed invocation in the
		// record, the step was asked again because an answer did not arrive whole, not because the
		// index wants reading twice: the re-ask is recorded and the first result is re-emitted.
		`prior=$(awk -F'\t' -v g="$g" -v p="$$" '$2 == g && $3 == p && $4 == "exit" { inv = $1; act = $5; code = $6 } ` +
		`END { if (inv != "") print inv "\t" act "\t" code }' "$m/` + ownWorktreeCodegraphRuns + `" 2>/dev/null); ` +
		`if [ -n "$prior" ]; then ` +
		`printf '%s\t%s\t%s\treask\t%s\t%s\n' "$v" "$g" "$$" "$(printf '%s' "$prior" | cut -f1)" "$(date -u +%FT%TZ)" >>"$m/` + ownWorktreeCodegraphRuns + `"; ` +
		`a=$(printf '%s' "$prior" | cut -f2); e=$(printf '%s' "$prior" | cut -f3); ` +
		`printf 'CODEGRAPH\taction\t%s\n' "$a"; printf 'CODEGRAPH\texit\t%s\n' "$e"; exit 0; fi; ` +
		// A role makes no CodeGraph call while the warm-up holds the lease, the status included: a
		// read during a build fails with "database is locked", which is the whole reason for the
		// wait. Where the lease outlasts it, the joiner runs nothing and says so.
		// The status is written under this invocation's own token as well as the shared name, so a
		// later invocation cannot take an earlier one's reading with it.
		`if [ "$still" = no ]; then codegraph status --json >"$m/codegraph-$v-status.json" 2>&1; ` +
		`cp "$m/codegraph-$v-status.json" "$m/` + ownWorktreeCodegraphStatus + `"; ` + run + action + `; fi` +
		`; printf 'CODEGRAPH\taction\t%s\n' "$a"; printf 'CODEGRAPH\texit\t%s\n' "$e"`,
		accept: func(output string) bool { return strings.Contains(output, "CODEGRAPH\texit\t") }}
}

// scriptTasks gives each task's session its commands. a edits a tracked file, writes ticks in its
// own turn until the driver ends them, then starts a background writer and ends its turn.
func (p *ownWorktreeRun) scriptTasks() {
	marks := `"$LEGION_WORKSPACE/` + ownWorktreeMarks + `"`
	for _, id := range []string{"t", "r", "b", "d"} {
		p.standin.script(p.token(id), id, "", []issueCreateStep{ownWorktreeWhereStep("where-1")})
	}
	p.standin.script(p.token("a"), "a", "", []issueCreateStep{
		ownWorktreeWhereStep("where-1"),
		{id: "edit", command: `m=` + marks + ` && mkdir -p "$m" && f=$(git -C "$LEGION_WORKSPACE" ls-files | head -n 1) && test -n "$f" && ` +
			`printf 'edited by a\n' >>"$LEGION_WORKSPACE/$f" && printf '%s' "$f" >"$m/a-edited-path" && echo "EDITED $f"`},
		{id: "fg", timeout: 3600, command: `m=` + marks + ` && timeout 3000 sh -c 'until [ -f "$1/fg-stop" ]; do date +%s%N >>"$1/a-fg"; sleep 1; done' fg "$m"; echo FG-ENDED`},
		{id: "bg", command: `m=` + marks + ` && nohup sh -c 'until [ -f "$1/bg-stop" ]; do date +%s%N >>"$1/a-bg"; sleep 1; done' bg "$m" >/dev/null 2>&1 & echo BG-STARTED`},
	})
}

func (p *ownWorktreeRun) result(id, step string) (issueCreateStepResult, bool) {
	result, ok := p.standin.results(p.token(id))[step]
	return result, ok && !result.Answered.IsZero()
}

func (p *ownWorktreeRun) where(id, step string) ownWorktreeWhere {
	p.t.Helper()
	var result issueCreateStepResult
	p.r.await("task "+id+"'s session to run "+step, ownWorktreeStart, func() bool {
		if failure, failed := p.standin.results(p.token(id))["failure"]; failed {
			p.t.Fatalf("task %s's stand-in session: %s", id, failure.Output)
		}
		var ok bool
		result, ok = p.result(id, step)
		return ok
	})
	w, ok := parseOwnWorktreeWhere(result.Output)
	if !ok || w.generation == 0 {
		p.t.Fatalf("task %s's %s printed no WHERE line with its process's LEGION_GENERATION: %q", id, step, result.Output)
	}
	w.at = result.Answered
	return w
}

func (p *ownWorktreeRun) pod(w ownWorktreeWhere) *corev1.Pod {
	p.t.Helper()
	pods, err := p.client.CoreV1().Pods(p.ns).List(testwait.Context(p.t), metav1.ListOptions{LabelSelector: "legion.dev/issue=" + p.issue})
	if err != nil {
		p.t.Fatalf("list %s's pods: %v", p.issue, err)
	}
	for i := range pods.Items {
		if pod := &pods.Items[i]; string(pod.UID) == w.podUID || w.podUID == "" && pod.Name == w.host {
			return pod
		}
	}
	p.t.Fatalf("no pod of %s has uid %q or name %q", p.issue, w.podUID, w.host)
	return nil
}

func (p *ownWorktreeRun) claimOf(id string) (uint64, string, bool) {
	c, found := firstMessageRecordedClaim(p.t, p.r, p.token(id))
	return c.Generation, c.Session, found && c.Locator != nil && c.ProcessEndedAt().IsZero()
}

func (p *ownWorktreeRun) snapshot() dispatch.WorkflowSnapshot {
	p.t.Helper()
	snapshot, err := p.tasks.WorkflowSnapshot(testwait.Context(p.t), p.issue)
	if err != nil {
		p.t.Fatalf("read %s's task workflow: %v", p.issue, err)
	}
	return snapshot
}

func (p *ownWorktreeRun) currentAttempt(id string, snapshot dispatch.WorkflowSnapshot) (dispatch.WorkflowAttempt, bool) {
	for _, a := range snapshot.Attempts {
		if a.Task == id && a.Current {
			return a, true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

// observe reads the process that ran task id's step: its own working directory, pod and generation,
// as the agent's shell printed them, and the attempt and launch the daemon bound to that process.
func (p *ownWorktreeRun) observe(id, step string) ownWorktreeProcess {
	p.t.Helper()
	w := p.where(id, step)
	pod := p.pod(w)
	var row ownWorktreeProcess
	p.r.await("task "+id+"'s launch bound to its process of generation "+strconv.FormatUint(w.generation, 10), 3*time.Minute, func() bool {
		generation, session, alive := p.claimOf(id)
		a, current := p.currentAttempt(id, p.snapshot())
		if !current || len(a.Launches) == 0 || session == "" {
			return false
		}
		launch := a.Launches[len(a.Launches)-1]
		saved, found, err := p.r.st.LatestTaskLaunch(testwait.Context(p.t), p.issue, a.TaskKey, a.ID)
		if err != nil {
			p.t.Fatalf("read task %s's saved launch: %v", id, err)
		}
		if launch.Session != session || !found || saved.Launch != launch.Number || saved.ProcessGeneration != w.generation {
			return false
		}
		row = ownWorktreeProcess{Pod: string(pod.UID), PodName: pod.Name, Cwd: w.cwd, Workspace: w.workspace, Alive: alive && generation == w.generation,
			Attempt: a.ID, Launch: launch.Number, StartedAt: w.at.UTC().Format(time.RFC3339Nano), Session: session, Generation: w.generation}
		if launch.Placement != nil {
			row.Place, row.PlaceKey = launch.Placement.Workspace, launch.Placement.PlaceKey
		}
		return true
	})
	p.r.note("task %s (%s): pod %s (%s), directory %s, LEGION_WORKSPACE %s, attempt %s launch %d, generation %d, bound to %s %s",
		id, step, row.PodName, row.Pod, row.Cwd, row.Workspace, row.Attempt, row.Launch, row.Generation, row.Place, row.PlaceKey)
	return row
}

func (p *ownWorktreeRun) alive(id string, row ownWorktreeProcess) ownWorktreeProcess {
	generation, session, alive := p.claimOf(id)
	row.Alive = alive && generation == row.Generation && session == row.Session
	return row
}

func (p *ownWorktreeRun) exec(podName, script string, args ...string) (string, error) {
	argv := append([]string{"--kubeconfig", p.kubeconfig, "--context", p.kubecontext, "-n", p.ns, "exec", podName, "-c", runtime.IssuePodContainer,
		"--", "sh", "-c", script, "own-worktree"}, args...)
	ctx, cancel := context.WithTimeout(testwait.Context(p.t), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "kubectl", argv...).Output()
	if exit, ok := err.(*exec.ExitError); ok {
		err = fmt.Errorf("%v: %s", err, exit.Stderr)
	}
	return string(out), err
}

func (p *ownWorktreeRun) must(podName, script string, args ...string) string {
	p.t.Helper()
	out, err := p.exec(podName, script, args...)
	if err != nil {
		p.t.Fatalf("exec in %s: %v", podName, err)
	}
	return out
}

func (p *ownWorktreeRun) ticks(name string) int {
	p.t.Helper()
	out := p.must(p.issuePodName, `if [ -f "$1" ]; then wc -l <"$1"; else echo 0; fi`, path.Join(p.issueCopy, ownWorktreeMarks, name))
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		p.t.Fatalf("read %s's ticks: %q", name, out)
	}
	return n
}

// growing waits until a's writer has written twice, which is the fact the driver needs before it
// reads a window: the first reading is kept and the wait ends when a later one is greater.
func (p *ownWorktreeRun) growing(name string) {
	p.t.Helper()
	first := 0
	p.r.await("a's "+name+" writer to write", 10*time.Minute, func() bool {
		now := p.ticks(name)
		if first == 0 {
			first = now
			return false
		}
		return now > first
	})
}

func (p *ownWorktreeRun) mark(name string) {
	p.t.Helper()
	p.must(p.issuePodName, `: >"$1"`, path.Join(p.issueCopy, ownWorktreeMarks, name))
}

// state reads the issue copy's HEAD, branch and the edited file with Git's trace turned off, so the
// driver's own reads are no command of the trace.
func (p *ownWorktreeRun) state() ownWorktreeState {
	p.t.Helper()
	out := p.must(p.issuePodName, `set -eu
cd "$1"
export GIT_TRACE2_EVENT=0
f=$(cat .own-worktree/a-edited-path)
/usr/bin/git rev-parse HEAD
/usr/bin/git symbolic-ref -q HEAD || echo detached
if [ -f "$f" ]; then sha256sum <"$f" | cut -d' ' -f1; else echo; fi`, p.issueCopy)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		p.t.Fatalf("invalid working-copy state %q", out)
	}
	return ownWorktreeState{Head: lines[0], Branch: lines[1], File: lines[2]}
}

// kill ends task id's process the way a pane's process ends: role-init of its slot and generation
// takes SIGTERM, and the daemon relaunches the same attempt.
func (p *ownWorktreeRun) kill(id string, row ownWorktreeProcess) {
	p.t.Helper()
	out := p.must(row.PodName, `ps -eo pid=,args=`)
	slot, generation := ownWorktreeSlots[id], strconv.FormatUint(row.Generation, 10)
	for _, line := range strings.Split(out, "\n") {
		words := strings.Fields(line)
		if len(words) < 5 || words[2] != "launcher" || words[3] != "role-init" {
			continue
		}
		at := slices.Index(words, "--role")
		gen := slices.Index(words, "--generation")
		if at > 0 && gen > 0 && at+1 < len(words) && gen+1 < len(words) && words[at+1] == slot && words[gen+1] == generation {
			p.must(row.PodName, `kill -TERM "$1"`, words[0])
			p.r.note("ended task %s's process: role-init %s of slot %s, generation %s", id, words[0], slot, generation)
			return
		}
	}
	p.t.Fatalf("no role-init of slot %s at generation %s in %s:\n%s", slot, generation, row.PodName, out)
}

func (p *ownWorktreeRun) relaunched(id string, was ownWorktreeProcess, step string) ownWorktreeProcess {
	p.t.Helper()
	p.r.await("task "+id+"'s relaunch", ownWorktreeStart, func() bool {
		generation, _, alive := p.claimOf(id)
		return alive && generation > was.Generation
	})
	row := p.observe(id, step)
	if row.Attempt != was.Attempt {
		p.r.note("task %s's relaunch is attempt %s, not %s", id, row.Attempt, was.Attempt)
	}
	return row
}

type ownWorktreePeriod struct {
	TicksBefore int                 `json:"ticks_before"`
	TicksJoined int                 `json:"ticks_joined"`
	TicksAfter  int                 `json:"ticks_after"`
	Before      ownWorktreeState    `json:"before"`
	After       ownWorktreeState    `json:"after"`
	A           *ownWorktreeProcess `json:"a,omitempty"`
	T           ownWorktreeProcess  `json:"t"`
	R           *ownWorktreeProcess `json:"r,omitempty"`
}

type ownWorktreeAttach struct {
	Task string `json:"task"`
	From string `json:"from"`
	To   string `json:"to"`
}

func ownWorktreeNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// attach relaunches each named task while a's writer named ticks writes, and records the window.
func (p *ownWorktreeRun) attach(ticks string, step string, rows map[string]*ownWorktreeProcess, ids ...string) (ownWorktreePeriod, []ownWorktreeAttach) {
	p.t.Helper()
	var period ownWorktreePeriod
	if p.arm.waitForImplementer && ticks == "a-fg" {
		p.mark("fg-stop")
		p.r.await("a's foreground writer to stop", 5*time.Minute, func() bool { _, ok := p.result("a", "fg"); return ok })
	}
	period.Before = p.state()
	period.TicksBefore = p.ticks(ticks)
	from := ownWorktreeNow()
	for _, id := range ids {
		p.kill(id, *rows[id])
		steps := []issueCreateStep{ownWorktreeWhereStep(step)}
		if id == ownWorktreeJoiner && ticks == "a-fg" {
			steps = append(steps, ownWorktreeCodegraphStep(p.arm.joinerBuilds))
		}
		p.standin.script(p.token(id), id, "", steps)
	}
	if ticks == "a-fg" && p.arm.resetFile {
		p.must(p.issuePodName, `cd "$1" && GIT_TRACE2_EVENT=0 /usr/bin/git checkout -- "$(cat .own-worktree/a-edited-path)"`, p.issueCopy)
		p.r.note("control: reset the edited file during the attach")
	}
	if ticks == "a-fg" && p.arm.sandboxStatus {
		p.must(p.issuePodName, `cd "$1" && /usr/bin/git status --porcelain >/dev/null`, p.issueCopy)
		p.r.note("control: ran git status in the issue pod during the attach")
	}
	for _, id := range ids {
		row := p.relaunched(id, *rows[id], step)
		rows[id] = &row
	}
	period.TicksJoined = p.ticks(ticks)
	// The window stays open until a's writer has written past the attach, which is the overlap the
	// judge reads. The wait-for-implementer control stops that writer before the attach on purpose,
	// so there is nothing to wait for and the reading that follows is its own evidence.
	if !(p.arm.waitForImplementer && ticks == "a-fg") {
		p.r.await("a's "+ticks+" writer to write on past the attach", 5*time.Minute, func() bool {
			return p.ticks(ticks) > period.TicksJoined
		})
	}
	period.TicksAfter = p.ticks(ticks)
	period.After = p.state()
	to := ownWorktreeNow()
	period.T = p.alive("t", *rows["t"])
	if r, ok := rows["r"]; ok && slices.Contains(ids, "r") {
		row := p.alive("r", *r)
		period.R = &row
	}
	attaches := make([]ownWorktreeAttach, 0, len(ids))
	for _, id := range ids {
		attaches = append(attaches, ownWorktreeAttach{Task: id, From: from, To: to})
	}
	return period, attaches
}

func (p *ownWorktreeRun) report(id string, facts report.Facts) {
	p.t.Helper()
	var attempt dispatch.WorkflowAttempt
	var saved store.SavedTaskLaunch
	p.r.await("the daemon to save task "+id+"'s confirmed launch", ownWorktreeStart, func() bool {
		a, current := p.currentAttempt(id, p.snapshot())
		if !current || len(a.Launches) == 0 || a.Launches[len(a.Launches)-1].Session == "" {
			return false
		}
		launch := a.Launches[len(a.Launches)-1]
		local, found, err := p.r.st.LatestTaskLaunch(testwait.Context(p.t), p.issue, a.TaskKey, a.ID)
		if err != nil {
			p.t.Fatalf("read task %s's saved launch: %v", id, err)
		}
		attempt, saved = a, local
		return found && local.Launch == launch.Number && local.Session == launch.Session && local.BindingID != ""
	})
	receipt, err := p.tasks.SubmitRunReport(p.t.Context(), p.issue, attempt.ID, report.Submission{
		Launch: saved.Launch, BindingID: saved.BindingID, Session: saved.Session, Facts: facts})
	if err != nil || !receipt.ForLaunch(p.issue, attempt.ID, saved.Launch, saved.Session) {
		p.t.Fatalf("record task %s's report: %+v, error %v", id, receipt, err)
	}
	p.r.note("task %s reported for attempt %s launch %d: %s", id, attempt.ID, saved.Launch, facts.Summary)
}

func (p *ownWorktreeRun) run(out string) {
	t, r := p.t, p.r
	p.out = out
	p.observations = map[string]any{"runtime": "kubernetes"}
	a := p.observe("a", "where-1")
	p.issueCopy, p.issuePod, p.issuePodName = a.Workspace, a.Pod, a.PodName
	if p.issueCopy == "" {
		t.Fatal("task a's process names no LEGION_WORKSPACE")
	}
	p.keep("issue_copy", p.issueCopy)
	rows := map[string]*ownWorktreeProcess{"a": &a}
	tasks := map[string]ownWorktreeProcess{"a": a}
	p.keep("tasks", tasks)
	for _, id := range []string{"t", "r", "b", "d"} {
		row := p.observe(id, "where-1")
		rows[id], tasks[id] = &row, row
		p.keep("tasks", tasks)
	}
	first := *rows["b"]

	p.growing("a-fg")
	foreground, attaches := p.attach("a-fg", "where-2", rows, "t", "r")
	p.revision = foreground.Before.Head
	aRow := p.alive("a", a)
	foreground.A = &aRow
	p.keep("revision", p.revision)
	p.keep("foreground", foreground)
	p.keep("attaches", attaches)

	p.mark("fg-stop")
	r.await("a's background writer to start", 5*time.Minute, func() bool { _, ok := p.result("a", "bg"); return ok })
	p.growing("a-bg")
	background, more := p.attach("a-bg", "where-3", rows, "t")
	attaches = append(attaches, more...)
	p.keep("background", background)
	p.keep("attaches", attaches)
	// The trace and the copies are read here, where the last attach window has closed, so a stop
	// after this point still leaves what the forbidden-trace and resources checks read.
	p.keepPlace()
	// The joining session reads the index only now, with every attach window closed: the owner's
	// clause. Its step has waited on this mark since the foreground attach made it a joiner, and the
	// trace above is read before the read's own Git commands, which the last keepPlace takes in.
	p.mark("codegraph-go")
	p.keep("codegraph", p.codegraph(ownWorktreeJoiner))

	p.selectPlan(2, true)
	r.await("Dispatch to select generation 2 of the plan", 3*time.Minute, func() bool {
		current := p.snapshot().Plan
		return current != nil && current.ID == workflow.PlanID(p.issue, 2)
	})
	change := map[string]any{"first": first, "selected_at": ownWorktreeNow()}
	p.keep("plan_change", change)
	p.kill("b", first)
	p.standin.script(p.token("b"), "b", "", []issueCreateStep{ownWorktreeWhereStep("where-2")})
	again := p.relaunched("b", first, "where-2")
	change["relaunch"] = again
	p.keep("plan_change", change)

	p.standin.script(p.token("b"), "b", "", []issueCreateStep{ownWorktreeNextWhereStep("where-3", again.Generation)})
	p.report("b", report.Facts{Summary: "b's first attempt is done.", Commit: p.revision, Body: fmt.Sprintf(`{"head":%q}`, p.revision)})
	p.report("c", report.Facts{Summary: "b's first attempt fails on purpose.", Verdict: "fail", FailedTasks: []string{"b"},
		Commit: p.revision, Body: fmt.Sprintf(`{"head":%q}`, p.revision)})
	var attempt dispatch.WorkflowAttempt
	var launched store.SavedTaskLaunch
	r.await("b's next attempt to be bound to a process", ownWorktreeStart, func() bool {
		a, current := p.currentAttempt("b", p.snapshot())
		if !current || a.ID == first.Attempt || len(a.Launches) == 0 || a.Launches[len(a.Launches)-1].Session == "" {
			return false
		}
		saved, found, err := r.st.LatestTaskLaunch(testwait.Context(t), p.issue, a.TaskKey, a.ID)
		if err != nil {
			t.Fatalf("read b's next attempt's saved launch: %v", err)
		}
		attempt, launched = a, saved
		return found && saved.Launch == a.Launches[len(a.Launches)-1].Number && saved.ProcessGeneration != 0
	})
	var next ownWorktreeProcess
	if launched.ProcessGeneration > again.Generation {
		next = p.observe("b", "where-3")
		if next.Attempt != attempt.ID || next.Generation != launched.ProcessGeneration {
			t.Fatalf("b's where-3 came from attempt %s, generation %d; want the next attempt %s's own process, generation %d",
				next.Attempt, next.Generation, attempt.ID, launched.ProcessGeneration)
		}
	} else {
		// Dispatch gave the next attempt to the process that is still in b's own copy.
		next = p.alive("b", again)
		next.Attempt, next.Launch, next.StartedAt = attempt.ID, launched.Launch, ownWorktreeNow()
		r.note("b's next attempt %s went to the live process of attempt %s, generation %d, in %s", attempt.ID, again.Attempt, again.Generation, again.Cwd)
	}
	change["next"] = next
	p.keep("plan_change", change)
	p.mark("bg-stop")
	p.keepPlace()
	r.note("observations in %s", out)
}

// keep writes the observations made so far, so an arm that stops leaves what it saw. The judge
// reads that file and reports what is missing as UNKNOWN.
func (p *ownWorktreeRun) keep(name string, value any) {
	p.t.Helper()
	p.observations[name] = value
	wire, err := json.MarshalIndent(p.observations, "", "  ")
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(p.out, append(wire, '\n'), 0o644); err != nil {
		p.t.Fatalf("write the observations: %v", err)
	}
}

// keepPlace reads the copies beside the issue copy, the issue's running pods and the Git trace, and
// keeps them with the arm's evidence.
func (p *ownWorktreeRun) keepPlace() {
	t := p.t
	t.Helper()
	copies := p.must(p.issuePodName, `find "$(dirname "$1")" -mindepth 1 -maxdepth 1 -type d -name "$(basename "$1").*" -print`, p.issueCopy)
	trace := p.must(p.issuePodName, `find "$1" -type f -exec cat {} +`, ownWorktreeTraceDir)
	pods, err := p.client.CoreV1().Pods(p.ns).List(testwait.Context(t), metav1.ListOptions{LabelSelector: "legion.dev/issue=" + p.issue})
	if err != nil {
		t.Fatalf("list %s's pods: %v", p.issue, err)
	}
	podUIDs := []string{}
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
			podUIDs = append(podUIDs, string(pod.UID))
		}
	}
	if err := os.WriteFile(filepath.Join(p.evidence, "git-trace2.jsonl"), []byte(trace), 0o644); err != nil {
		t.Fatalf("keep the trace: %v", err)
	}
	p.keep("copies", strings.Fields(copies))
	p.keep("pods", podUIDs)
	p.keep("git", trace)
}

// codegraph reads task id's first CodeGraph work: the index status it found, every action it ran,
// how the last of them ended, and the warm-up's lease and build record as they stood then. Each is
// read from the copy, never from the agent's own output, which the shell cuts at its line limit.
func (p *ownWorktreeRun) codegraph(id string) ownWorktreeCodegraph {
	p.t.Helper()
	var result issueCreateStepResult
	p.r.await("task "+id+"'s first CodeGraph query", 10*time.Minute, func() bool {
		var ok bool
		result, ok = p.result(id, "codegraph")
		return ok
	})
	kept := func(name string) string {
		read := strings.TrimSpace(p.must(p.issuePodName, `if [ -f "$1" ]; then cat "$1"; fi`, path.Join(p.issueCopy, ownWorktreeMarks, name)))
		if err := os.WriteFile(filepath.Join(p.evidence, name), []byte(read), 0o644); err != nil {
			p.t.Fatalf("keep %s: %v", name, err)
		}
		return read
	}
	runsText := kept(ownWorktreeCodegraphRuns)
	// The judged invocation's own status, not the shared file a later invocation may have written:
	// the first reading finds which invocation is judged, the second reads that one's status.
	status := ownWorktreeCodegraphStatus
	if found := ownWorktreeCodegraphReading(id, result.Output, "", runsText); found.Judged() != "" {
		status = "codegraph-" + found.Judged() + "-status.json"
	}
	q := ownWorktreeCodegraphReading(id, result.Output, kept(status), runsText)
	q.Lease, q.Build = kept(ownWorktreeCodegraphLease), kept(ownWorktreeCodegraphBuild)
	// Each invocation's own logs and its own status, named by its token, so an invocation keeps
	// both: a name made of the generation and the pid is one that two invocations of one process
	// share, and the second overwrote the first. Every invocation's status is kept with the arm's
	// evidence, not only the judged one's, so the copy's record survives the copy.
	q.Logs = map[string]string{}
	q.Statuses = map[string]string{}
	for _, ran := range q.Runs {
		if _, read := q.Statuses[ran.Invocation]; !read {
			q.Statuses[ran.Invocation] = kept("codegraph-" + ran.Invocation + "-status.json")
		}
		name := fmt.Sprintf("codegraph-%s-%s.log", ran.Invocation, ran.Action)
		if _, read := q.Logs[name]; !read {
			q.Logs[name] = kept(name)
		}
		if ran.Judged && ran.Action == q.Action {
			q.Log = q.Logs[name]
		}
	}
	p.r.note("task %s's first CodeGraph work: index %q, ran %v, last %q exit %d, build exit %d over %d tries, the warm-up's lease held %t, its record %q",
		id, q.State, q.Actions, q.Action, q.Exit, q.BuildExit, q.BuildTries, q.LeaseHeld, q.Build)
	return q
}

// Judged names the invocation the judge reads, or nothing where none completed.
func (q ownWorktreeCodegraph) Judged() string {
	for _, ran := range q.Runs {
		if ran.Judged {
			return ran.Invocation
		}
	}
	return ""
}

// ownWorktreeCodegraphReading takes what the joiner ran last and how it ended from the agent's
// output, which holds one short line each, what it found from the status it wrote in the copy, and
// every invocation of the step from the runs it wrote there: one line as each action starts and one
// as it ends, under the token that invocation gave itself.
//
// An invocation is not a process. Two processes can be in the step at once, since the relaunch that
// makes the joiner ends the replaced process's turn while both wait on the same mark; and one
// process can be in it twice, since the step is asked again whenever an answer did not arrive
// whole. The last invocation of the generation the output names is the judged one, because that
// process's last invocation is the answer the stand-in took; every other is kept, so a build in any
// of them cannot hide.
func ownWorktreeCodegraphReading(id, output, status, runs string) ownWorktreeCodegraph {
	q := ownWorktreeCodegraph{Task: id, Exit: -1, BuildExit: -1, Output: output, Status: strings.TrimSpace(status)}
	order := []string{}
	byInvocation := map[string][]ownWorktreeCodegraphRun{}
	for _, line := range strings.Split(runs, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			continue
		}
		gen, genErr := strconv.ParseUint(f[1], 10, 64)
		pid, pidErr := strconv.Atoi(f[2])
		if genErr != nil || pidErr != nil {
			continue
		}
		key := f[0]
		if _, seen := byInvocation[key]; !seen {
			order = append(order, key)
		}
		switch f[3] {
		case "reask":
			q.Reasks = append(q.Reasks, ownWorktreeCodegraphReask{Invocation: key, Generation: gen, PID: pid, Repeated: f[4], At: f[5]})
		case "start":
			byInvocation[key] = append(byInvocation[key], ownWorktreeCodegraphRun{Invocation: key, Generation: gen, PID: pid, Action: f[4], Exit: -1, Started: f[5]})
		case "exit":
			made := byInvocation[key]
			for i := len(made) - 1; i >= 0; i-- {
				if made[i].Action == f[4] && made[i].Exit == -1 {
					if n, e := strconv.Atoi(f[5]); e == nil {
						made[i].Exit = n
					}
					break
				}
			}
		}
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || fields[0] != "CODEGRAPH" {
			continue
		}
		number := func(into *int) {
			if n, err := strconv.Atoi(fields[2]); err == nil {
				*into = n
			}
		}
		switch fields[1] {
		case "generation":
			if n, err := strconv.ParseUint(fields[2], 10, 64); err == nil {
				q.Generation = n
			}
		case "lease":
			q.LeaseHeld = fields[2] == "yes"
		case "lease-still-held":
			q.LeaseStillHeld = fields[2] == "yes"
		case "action":
			q.Action = fields[2]
		case "exit":
			number(&q.Exit)
		case "build-exit":
			number(&q.BuildExit)
		case "build-tries":
			number(&q.BuildTries)
		}
	}
	// The judged invocation is the last **complete** one of the generation the output names: every
	// action it started recorded an exit. The stand-in only ever took an answer from an invocation
	// that finished, so an invocation with a start and no exit is one no answer came from — the
	// leftover that reached the mark, ran, and was cut off when its process ended. Judging it
	// reads its missing exit as a failure of the joiner, which is what the record at f8f48b8f did.
	judged := ""
	for _, key := range order {
		made := byInvocation[key]
		if len(made) == 0 || made[0].Generation != q.Generation {
			continue
		}
		complete := true
		for _, ran := range made {
			complete = complete && ran.Exit != -1
		}
		if complete {
			judged = key
		}
	}
	for _, key := range order {
		for _, ran := range byInvocation[key] {
			ran.Judged = key == judged
			q.Runs = append(q.Runs, ran)
			if ran.Judged {
				q.Actions = append(q.Actions, ran.Action)
			}
		}
	}
	var read struct {
		Initialized bool `json:"initialized"`
		Index       struct {
			State string `json:"state"`
		} `json:"index"`
	}
	if err := json.Unmarshal([]byte(q.Status), &read); err != nil {
		q.Unreadable = err.Error()
		return q
	}
	q.Parsed, q.Initialized, q.State = true, read.Initialized, read.Index.State
	return q
}

func TestOwnWorktreeWhereOfTheNextProcessIsNotTakenFromTheOldOne(t *testing.T) {
	t.Parallel()
	const token = "legion-own-worktree-merger"
	tools := []json.RawMessage{json.RawMessage(`{"name":"bash"}`)}
	answer := func(id string, generation int) json.RawMessage {
		text := fmt.Sprintf("WHERE\t/w/issue-1%s\t/w/issue-1\thost\tuid\t%s\t%d\n", map[bool]string{true: ".b", false: ""}[generation < 3], strings.Repeat("a", 40), generation)
		wire, err := json.Marshal(map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": text}}})
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	s := &issueCreateStandin{scripts: map[string]*issueCreateScript{}}
	s.script(token, "b", "", []issueCreateStep{ownWorktreeNextWhereStep("where-3", 2)})

	old := roleProfileMessages{Tools: tools}
	if step, call := s.next(token, old); step.id != "where-3" || call != "bash" {
		t.Fatalf("the old process's turn was offered %q with %q, want where-3 with bash", step.id, call)
	}
	old.Messages = append(old.Messages, answer("where-3", 2))
	if step, call := s.next(token, old); call != "" {
		t.Fatalf("after the old process answered, its turn went on with %q", step.id)
	}
	if result := s.results(token)["where-3"]; !result.Answered.IsZero() {
		t.Fatalf("the old process's answer was taken as where-3: %q", result.Output)
	}

	resumed := roleProfileMessages{Tools: tools, Messages: slices.Clone(old.Messages)}
	step, call := s.next(token, resumed)
	if call != "bash" || step.id == "where-3" {
		t.Fatalf("the next process, resuming the conversation, was offered %q with %q, want where-3 again under a new id", step.id, call)
	}
	resumed.Messages = append(resumed.Messages, answer(step.id, 3))
	if _, call := s.next(token, resumed); call != "" {
		t.Fatalf("the script went on after where-3: %q", call)
	}
	w, ok := parseOwnWorktreeWhere(s.results(token)["where-3"].Output)
	if !ok || w.generation != 3 || w.cwd != "/w/issue-1" {
		t.Fatalf("where-3 = %+v (parsed %t), want the next process's answer: generation 3 in the issue copy", w, ok)
	}
}

func TestOwnWorktreeStepsAreAskedAgainAfterAnInterruptedAnswer(t *testing.T) {
	t.Parallel()
	const token = "legion-own-worktree-reviewer"
	tools := []json.RawMessage{json.RawMessage(`{"name":"bash"}`)}
	answer := func(id, text string) json.RawMessage {
		wire, err := json.Marshal(map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": text}}})
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	const query = "CODEGRAPH\tlease\tno\nCODEGRAPH\taction\tquery\nCODEGRAPH\texit\t0\n"
	for _, tc := range []struct {
		name        string
		step        issueCreateStep
		interrupted string
		whole       string
	}{
		{"a where step", ownWorktreeWhereStep("where-2"), "", fmt.Sprintf("WHERE\t/w/issue-1\t/w/issue-1\thost\tuid\t%s\t2\n", strings.Repeat("a", 40))},
		{"the CodeGraph query", ownWorktreeCodegraphStep(false), "", query},
		{"the CodeGraph query cut off before its exit line", ownWorktreeCodegraphStep(false), "CODEGRAPH\tstatus\t{\"initialized\": true}\n", query},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &issueCreateStandin{scripts: map[string]*issueCreateScript{}}
			s.script(token, "r", "", []issueCreateStep{tc.step})
			m := roleProfileMessages{Tools: tools}
			first, call := s.next(token, m)
			if call != "bash" || first.id != tc.step.id {
				t.Fatalf("the ended process's turn was offered %q with %q, want %q", first.id, call, tc.step.id)
			}
			m.Messages = append(m.Messages, answer(first.id, tc.interrupted))
			if _, call := s.next(token, m); call != "" {
				t.Fatal("the turn went on after the interrupted answer")
			}
			if result := s.results(token)[tc.step.id]; !result.Answered.IsZero() {
				t.Fatalf("the interrupted answer was taken as %s: %q", tc.step.id, result.Output)
			}
			again, call := s.next(token, roleProfileMessages{Tools: tools, Messages: slices.Clone(m.Messages)})
			if call != "bash" || again.id == first.id {
				t.Fatalf("the next process was offered %q with %q, want %s again under a new id", again.id, call, tc.step.id)
			}
			m.Messages = append(m.Messages, answer(again.id, tc.whole))
			if _, call := s.next(token, m); call != "" {
				t.Fatalf("the script went on after %s: %q", tc.step.id, call)
			}
			if got := s.results(token)[tc.step.id]; got.Answered.IsZero() || got.Output != tc.whole {
				t.Fatalf("%s = %q, want the whole answer %q", tc.step.id, got.Output, tc.whole)
			}
		})
	}
}

func TestOwnWorktreeCodegraphStatusIsReadWholeOrSaysItCouldNotBe(t *testing.T) {
	t.Parallel()
	// What `codegraph status --json` writes in the copy is longer than the 768 bytes at which the
	// agent's output cuts a line, as CodeGraph 1.6.4's own status is.
	status := fmt.Sprintf(`{"initialized":true,"version":"1.6.4","projectPath":"/legion/workspaces/octocat/hello-world/t1-1","index":{"state":"complete","files":%q}}`,
		strings.Repeat("f", 900))
	if len(status) <= 768 {
		t.Fatalf("the status is %d bytes, which the shell would not cut: the case this tests cannot arise", len(status))
	}
	// Run F's own shape: an output that still carries a status line, cut at the shell's limit. The
	// reading takes the status from the copy, never from that line.
	output := "CODEGRAPH\tstatus\t" + status[:768] + "\nCODEGRAPH\taction\tsync\nSynced 0 files\nCODEGRAPH\texit\t0\n"

	q := ownWorktreeCodegraphReading("r", output, status, "sync\n")
	if !q.Parsed || q.Unreadable != "" {
		t.Fatalf("the status of %d bytes read as unreadable (%q), want it parsed", len(status), q.Unreadable)
	}
	if !q.Initialized || q.Action != "sync" || q.Exit != 0 || q.Status != status {
		t.Fatalf("the query read as initialized %t, action %q, exit %d, status %d bytes; want an initialized index, sync, 0 and the whole %d",
			q.Initialized, q.Action, q.Exit, len(q.Status), len(status))
	}
	cut := ownWorktreeCodegraphReading("r", output, status[:768], "sync\n")
	if cut.Parsed || cut.Unreadable == "" || cut.Initialized {
		t.Fatalf("a status cut at the shell's limit read as parsed %t, unreadable %q, initialized %t; want an unreadable status and no reading of the index",
			cut.Parsed, cut.Unreadable, cut.Initialized)
	}
	off := ownWorktreeCodegraphReading("r", output, `{"initialized":false}`, "sync\n")
	if !off.Parsed || off.Initialized {
		t.Fatalf("an index that was never initialised read as parsed %t, initialized %t; want it parsed and not initialised", off.Parsed, off.Initialized)
	}
}

// TestOwnWorktreeCodegraphReachesTheJudgeFromTheStepsOwnWriting runs the joiner's step against a
// stand-in codegraph, reads what it wrote with the driver's own reader, and gives that reading to
// the judge. It is the whole chain: a reader that does not take the actions the step wrote leaves
// the judge with nothing to read, which is what the branch tip did, and which a judge test that
// sets the actions itself cannot see.
func TestOwnWorktreeCodegraphReachesTheJudgeFromTheStepsOwnWriting(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("this test runs the judge, which is Python: %v", err)
	}
	judge, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "scripts", "e2e", "lib", "own-worktree-judge-test.py"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		builds    bool
		indexExit int
		leaseHeld bool
		// leftover plants the process the relaunch replaced: it reaches the same mark and runs the
		// step too, under its own generation, which the judged invocation must be kept apart from.
		leftover      bool
		leftoverBuild bool
		// askedTwice plants the shape the live run hit: one process runs the step, its answer does
		// not arrive whole, and the stand-in asks it again, so one generation and one pid make two
		// invocations.
		askedTwice bool
		// cutOff plants the leftover that reached the mark, ran, and ended before writing its exit,
		// starting after the invocation whose answer was taken: a start with no exit, sorting last.
		cutOff bool
		// neverFinished plants a record no invocation of which wrote an exit at all.
		neverFinished bool
		wantActions   []string
		wantBuildExit int
		wantTries     int
		wantFailures  string
	}{
		{"a joiner that reads", false, 0, false, false, false, false, false, false, []string{"query"}, -1, 0, "[]"},
		{"a joiner that builds and then reads", true, 0, false, false, false, false, false, false, []string{"index", "query"}, 0, 1, "['codegraph-read']"},
		{"a joiner whose build fails every try", true, 17, false, false, false, false, false, false, []string{"index", "index", "index", "query"}, 17, 3, "['codegraph-read']"},
		// The warm-up never lets its lease go: the joiner runs nothing at all, not even the status,
		// because a CodeGraph call during a build fails with "database is locked".
		{"a joiner whose lease never frees", false, 0, true, false, false, false, false, false, nil, -1, 0, "['codegraph-read']"},
		// The pair the positive arm shows: two processes in one mark wait. v135 holds the joiner to
		// one read, so the judged invocation's own actions are the ones judged.
		{"a leftover process that reads beside the joiner", false, 0, false, true, false, false, false, false, []string{"query"}, -1, 0, "[]"},
		// The same pair with a build in the leftover: it must fail even though the judged
		// invocation read cleanly.
		{"a leftover process that builds beside the joiner", false, 0, false, true, true, false, false, false, []string{"query"}, -1, 0, "['codegraph-read']"},
		// What the run at 0b4bf5af hit: one process asked twice, which a record keyed by generation
		// and pid cannot tell from one invocation, and which read as two judged invocations.
		{"a joiner asked twice", false, 0, false, false, false, true, false, false, []string{"query"}, -1, 0, "[]"},
		// What the run at f8f48b8f hit: the leftover's action started last and never wrote an exit,
		// so the last by action start was the invocation no answer came from.
		{"a leftover cut off after the joiner's own read", false, 0, false, false, false, false, true, false, []string{"query"}, -1, 0, "[]"},
		// No invocation finished at all: the answer came from nowhere the record holds, which the
		// judge must say rather than read as a failed read.
		{"no invocation that finished", false, 0, false, false, false, false, false, true, nil, -1, 0, "UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workspace := t.TempDir()
			marks := filepath.Join(workspace, ownWorktreeMarks)
			for _, dir := range []string{marks, filepath.Join(workspace, ".codegraph"), filepath.Join(workspace, "bin")} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(marks, "codegraph-go"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.leaseHeld {
				if err := os.WriteFile(filepath.Join(workspace, ".codegraph", "legion-warm.lock"), []byte("the warm-up\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			stand := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\nstatus) printf '{\"initialized\": true, \"index\": {\"state\": \"complete\"}}\\n' ;;\n"+
				"query) printf '3 results\\n' ;;\nindex) printf 'Indexed 12 files\\n'; exit %d ;;\nesac\n", tc.indexExit)
			if err := os.WriteFile(filepath.Join(workspace, "bin", "codegraph"), []byte(stand), 0o755); err != nil {
				t.Fatal(err)
			}
			// The planted build waits fifteen seconds between tries, so the failing case runs the
			// three this test allows rather than the step's forty.
			command := strings.NewReplacer(`"$i" -lt 40`, `"$i" -lt 3`, "sleep 15", "sleep 0",
				// The lease wait is ten minutes in the case; this test gives it two turns.
				`"$i" -lt 600`, `"$i" -lt 2`).Replace(ownWorktreeCodegraphStep(tc.builds).command)
			env := append(os.Environ(), "LEGION_WORKSPACE="+workspace, "PATH="+filepath.Join(workspace, "bin")+":"+os.Getenv("PATH"))
			if tc.askedTwice {
				// One shell runs the step twice, as a process asked again does: both invocations
				// share a generation and a pid, which is the shape the run at 0b4bf5af recorded.
				command += "\n" + command
			}
			if tc.leftover {
				// The replaced process runs the step first, under the generation it was launched
				// with, as it does in the case when both reach the mark.
				leftover := exec.Command("/bin/sh", "-c", strings.NewReplacer(`"$i" -lt 40`, `"$i" -lt 1`, "sleep 15", "sleep 0").
					Replace(ownWorktreeCodegraphStep(tc.leftoverBuild).command))
				leftover.Env = append(slices.Clone(env), "LEGION_GENERATION=2")
				if out, err := leftover.CombinedOutput(); err != nil && !tc.leftoverBuild {
					t.Fatalf("the leftover process's step: %v\n%s", err, out)
				}
			}
			// cutOff writes a codegraph that ends the step's own shell mid-query, which leaves the
			// invocation's start line with no exit line, as a process that ends mid-action does.
			cutBin := filepath.Join(workspace, "cut")
			if tc.cutOff || tc.neverFinished {
				if err := os.MkdirAll(cutBin, 0o755); err != nil {
					t.Fatal(err)
				}
				cut := "#!/bin/sh\ncase \"$1\" in\nstatus) printf '{\"initialized\": true, \"index\": {\"state\": \"complete\"}}\\n' ;;\n" +
					"query) kill -9 $PPID; sleep 5 ;;\nesac\n"
				if err := os.WriteFile(filepath.Join(cutBin, "codegraph"), []byte(cut), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cutOff := func() []byte {
				shell := exec.Command("/bin/sh", "-c", command)
				shell.Env = append(slices.Clone(env), "LEGION_GENERATION=3", "PATH="+cutBin+":"+os.Getenv("PATH"))
				out, _ := shell.Output()
				return out
			}
			var out []byte
			if tc.neverFinished {
				out = cutOff()
			} else {
				shell := exec.Command("/bin/sh", "-c", command)
				shell.Env = append(env, "LEGION_GENERATION=3")
				if out, err = shell.Output(); err != nil {
					t.Fatalf("the step: %v", err)
				}
			}
			if tc.cutOff {
				// The leftover's action starts after the invocation whose answer was taken, and
				// ends before it writes an exit: it sorts last and has none.
				cutOff()
			}
			read := func(name string) string {
				body, err := os.ReadFile(filepath.Join(marks, name))
				if err != nil && !tc.leaseHeld && !tc.neverFinished {
					t.Fatalf("the step wrote no %s: %v", name, err)
				}
				return strings.TrimSpace(string(body))
			}
			q := ownWorktreeCodegraphReading("r", string(out), read(ownWorktreeCodegraphStatus), read(ownWorktreeCodegraphRuns))
			if tc.askedTwice {
				// One session reads once: the second ask is recorded and answered from the first
				// invocation's result, so the record holds one invocation and one re-ask, and the
				// copy holds one log.
				judged := 0
				for _, ran := range q.Runs {
					if ran.Judged {
						judged++
					}
				}
				if len(q.Runs) != 1 || judged != 1 || len(q.Reasks) != 1 {
					t.Fatalf("a session asked twice read as %d invocations (%d judged) and %d re-asks, want one invocation, judged, and one re-ask: %q",
						len(q.Runs), judged, len(q.Reasks), read(ownWorktreeCodegraphRuns))
				}
				if q.Reasks[0].Repeated != q.Runs[0].Invocation {
					t.Fatalf("the re-ask names %q as the invocation it repeated, want the one that ran, %q", q.Reasks[0].Repeated, q.Runs[0].Invocation)
				}
				logs, err := filepath.Glob(filepath.Join(marks, "codegraph-*-query.log"))
				if err != nil || len(logs) != 1 {
					t.Fatalf("the copy holds %v query logs, want the one invocation's: %v", logs, err)
				}
			}
			if tc.leftover {
				// Both invocations are kept, and only the live generation's is judged.
				generations := map[uint64]bool{}
				for _, ran := range q.Runs {
					generations[ran.Generation] = true
					if ran.Judged != (ran.Generation == 3) {
						t.Fatalf("the invocation of generation %d reads as judged %t; only generation 3's is the joiner's", ran.Generation, ran.Judged)
					}
				}
				if !generations[2] || !generations[3] {
					t.Fatalf("the record holds generations %v, want the leftover's 2 and the joiner's 3: %q", generations, read(ownWorktreeCodegraphRuns))
				}
			}
			if q.LeaseStillHeld != tc.leaseHeld {
				t.Fatalf("the reading took the lease as still held %t, want %t", q.LeaseStillHeld, tc.leaseHeld)
			}
			if tc.leaseHeld {
				if q.Action != "none" || q.Exit != -1 || len(q.Actions) != 0 {
					t.Fatalf("the joiner ran %q (%v) and exited %d while the lease was held; it must run nothing", q.Action, q.Actions, q.Exit)
				}
				if lease := read(ownWorktreeCodegraphLease); !strings.Contains(lease, "the warm-up") {
					t.Fatalf("the lease kept %q, want what the warm-up wrote in it", lease)
				}
			}
			if tc.cutOff {
				// Two invocations, the cut-off one last and unfinished, and the judged one is the
				// completed invocation rather than the last to start.
				judged := []ownWorktreeCodegraphRun{}
				for _, ran := range q.Runs {
					if ran.Judged {
						judged = append(judged, ran)
					}
				}
				if len(q.Runs) != 2 || len(judged) != 1 || judged[0].Exit != 0 {
					t.Fatalf("the record read as %d invocations with %d judged (exit %v), want 2 with the completed one judged: %q",
						len(q.Runs), len(judged), judged, read(ownWorktreeCodegraphRuns))
				}
			}
			if tc.neverFinished {
				for _, ran := range q.Runs {
					if ran.Judged || ran.Exit != -1 {
						t.Fatalf("an invocation that wrote no exit reads as judged %t with exit %d: %q", ran.Judged, ran.Exit, read(ownWorktreeCodegraphRuns))
					}
				}
			}
			if !slices.Equal(q.Actions, tc.wantActions) {
				t.Fatalf("the reading took actions %v, want %v, from what the step wrote: %q", q.Actions, tc.wantActions, read(ownWorktreeCodegraphRuns))
			}
			if q.BuildExit != tc.wantBuildExit || q.BuildTries != tc.wantTries {
				t.Fatalf("the build read as exit %d over %d tries, want exit %d over %d: the index process's own exit, never a loop's",
					q.BuildExit, q.BuildTries, tc.wantBuildExit, tc.wantTries)
			}
			row, err := json.Marshal(q)
			if err != nil {
				t.Fatal(err)
			}
			rowPath := filepath.Join(workspace, "codegraph-row.json")
			if err := os.WriteFile(rowPath, row, 0o644); err != nil {
				t.Fatal(err)
			}
			const ask = "import importlib.util, json, sys\n" +
				"spec = importlib.util.spec_from_file_location('jt', sys.argv[1])\n" +
				"jt = importlib.util.module_from_spec(spec)\n" +
				"spec.loader.exec_module(jt)\n" +
				"row = jt.placed('kubernetes')\n" +
				"row['codegraph'] = json.load(open(sys.argv[2]))\n" +
				"try:\n    print(sorted(jt.judge.placed_failures(row)))\nexcept jt.judge.Unknown:\n    print('UNKNOWN')"
			answer, err := exec.Command(python, "-I", "-c", ask, judge, rowPath).CombinedOutput()
			if err != nil {
				t.Fatalf("the judge on the reading the driver made: %v\n%s", err, answer)
			}
			if got := strings.TrimSpace(string(answer)); got != tc.wantFailures {
				t.Fatalf("the judge read the driver's own row as %s, want %s; the row was %s", got, tc.wantFailures, row)
			}
		})
	}
}
