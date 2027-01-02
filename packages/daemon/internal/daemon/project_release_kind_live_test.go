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
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	proofReleaseBound      = "1s"
	proofReleaseWait       = "45s"
	proofReleaseHeldMargin = 30 * time.Second
	proofReleasePoll       = 2 * time.Second
)

var releaseSandboxes = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}

type releaseCase struct {
	name      string
	issue     string
	token     claim.Token
	script    []releaseAct
	podName   string
	podUID    string
	writePlan func(*releaseWorld, *releaseCase) dispatch.TaskPlanWrite
	document  string
	blockID   string
	before    releaseIdentity
	held      releaseIdentity
	work      string
}

type releaseIdentity struct {
	Issue      string            `json:"issue"`
	Pod        string            `json:"pod"`
	PodUID     string            `json:"podUID"`
	PodPhase   string            `json:"podPhase"`
	Sandbox    string            `json:"sandbox"`
	SandboxUID string            `json:"sandboxUID"`
	Owner      string            `json:"owner"`
	Process    releasePodProcess `json:"process"`
	Running    bool              `json:"running"`
	Claim      claim.Token       `json:"claim"`
	Session    string            `json:"session"`
	Generation uint64            `json:"generation"`
	Attempt    string            `json:"attempt"`
	Launch     uint64            `json:"launch"`
	Binding    string            `json:"binding"`
	ReadAt     time.Time         `json:"readAt"`
}

func (a releaseIdentity) differs(b releaseIdentity) []string {
	var changed []string
	add := func(name string, x, y any) {
		if x != y {
			changed = append(changed, fmt.Sprintf("%s %v -> %v", name, x, y))
		}
	}
	add("pod", a.Pod, b.Pod)
	add("pod uid", a.PodUID, b.PodUID)
	add("sandbox", a.Sandbox, b.Sandbox)
	add("sandbox uid", a.SandboxUID, b.SandboxUID)
	add("owner", a.Owner, b.Owner)
	add("process", a.Process.PID, b.Process.PID)
	add("process start", a.Process.Started, b.Process.Started)
	add("running", a.Running, b.Running)
	add("claim", a.Claim, b.Claim)
	add("session", a.Session, b.Session)
	add("generation", a.Generation, b.Generation)
	add("attempt", a.Attempt, b.Attempt)
	add("launch", a.Launch, b.Launch)
	add("binding", a.Binding, b.Binding)
	return changed
}

type releaseWorld struct {
	t               *testing.T
	r               *rig
	tasks           *dispatch.HTTPClient
	pods            *kubernetes.Clientset
	dyn             dynamic.Interface
	namespace       string
	kubeconfig      string
	kubecontext     string
	host            string
	image           string
	model           *releaseModel
	wire            *releaseWire
	sandboxRuntime  *sandbox.Runtime
	observedRuntime *releaseObservedRuntime
	control         string
	cases           map[string]*releaseCase
	order           []string
	other           releaseIdentity
	otherIssue      string

	dryStart, dryEnd time.Time
	dry              api.ProjectReleaseResponse
	releaseStart     time.Time
	cli              idleRigCommand
	started          api.ProjectReleaseResponse

	mu       sync.Mutex
	evidence map[string]any
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestInstalledProjectReleaseAuthority(t *testing.T) {
	w := newProjectReleaseWorld(t, func(w *releaseWorld) {
		w.addCase("E1", "Amber lighthouse keeps a finished task and unpublished commits", releaseCommitWork)
		w.addCase("E2", "Basalt quarry pod whose agent stopped", releaseCommitWork)
		w.addCase("E3", "Cobalt kiln runs a background job", func(issue string) releaseAct { return releaseCommitWork(issue) },
			func(string) releaseAct { return releaseBash("sleep 600", true) })
		w.addCase("W", "Dune caravan declares a wait", func(issue string) releaseAct {
			return releaseDeclareWait("Project release proof: an outside answer for " + issue)
		})
		w.addCase("L", "Glacier observatory waits on a task its plan drops", func(issue string) releaseAct {
			return releaseDeclareWait("Project release proof: an outside answer for " + issue)
		})
		w.addCase("B", "Emerald orchard idles between turns")
		w.addCase("R", "Fjord ferry moves to Backlog")
	})
	w.armControl()
	w.otherProject(testwait.Context(t, testwait.Span(12*time.Minute)), w.host, w.image)
	w.settleAll()
	w.prepareEligible()
	w.readBefore()
	w.dryRunRelease()
	w.startRelease()

	w.step("eligible", w.eligible)
	w.step("waiting", func() {
		w.heldThenCleared(w.cases["W"], w.holderExit)
		w.heldThenCleared(w.cases["L"], w.removeTask)
	})
	w.step("between-turn", func() { w.heldThenCleared(w.cases["B"], w.complete) })
	w.step("r36", w.backlogStop)
}

//nolint:paralleltest // The live fixture owns the operator environment for this run.
func TestProjectReleaseCaseLSetupLive(t *testing.T) {
	fixtureenv.Live(t)
	requireProjectReleaseRevision(t)
	r := startProjectReleaseRig(t, "scripts/e2e/project-release-preflight.sh")
	repo := firstMessageLiveRepository
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": repo.name}, nil)
	issue := firstMessageIssue(t, r, "Start the task that the release proof drops from its plan", false)
	token := r.token(issue, claim.RoleImplementer)
	c := &releaseCase{name: "L", issue: issue, token: token}
	dispatchTokenFile := r.rt.dispatchTokenFile
	w := &releaseWorld{t: t, r: r, tasks: firstMessageTaskClient(t, r, r.scratch.base)}
	r.cfg.DispatchTokenFile = dispatchTokenFile
	w.seed(c, repo)
	serveFirstMessageGitHub(t, r, issue, repo)
	r.boot()
	r.awaitReady(token)
	attempt, launch := firstMessageTaskAttempt(t, r, w.tasks, issue, claim.RoleImplementer)
	if attempt.Definition.ID != "implementer" || r.claim(token).Session != launch.Session {
		t.Fatalf("case L: Dispatch confirmed task %s and session %s, want the implementer task in the registered session", attempt.Definition.ID, launch.Session)
	}
	assertOneFirstMessageProcess(t, r, token)
	w.removeTask(c)
}

func startProjectReleaseRig(t *testing.T, script string) *rig {
	t.Helper()
	return startFirstMessageRig(t, script, "Project release proof", func(opts *rigOptions) {
		opts.dispatchEnv = append(opts.dispatchEnv, "DISPATCH_CREATE_HELD_PLAN_FIELDS=on")
	})
}

func (w *releaseWorld) step(name string, body func()) {
	w.r.step(name, func() {
		outer := w.t
		w.t = w.r.t
		defer func() { w.t = outer }()
		body()
	})
}

func requireProjectReleaseRevision(t *testing.T) {
	t.Helper()
	if want := os.Getenv("LEGION_E2E_TESTED_SHA"); want != "" {
		var revision string
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, setting := range info.Settings {
				if setting.Key == "vcs.revision" {
					revision = setting.Value
				}
			}
		}
		if revision != want {
			t.Fatalf("the running project release daemon records commit %q, want %s", revision, want)
		}
		fmt.Printf("project release daemon commit %s\n", revision)
	}
}

func newProjectReleaseWorld(t *testing.T, setup func(*releaseWorld)) *releaseWorld {
	t.Helper()
	fixtureenv.Live(t)
	requireProjectReleaseRevision(t)
	needed := []string{"LEGION_E2E_STREAM_HOST", "LEGION_E2E_IMAGE", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT",
		"LEGION_E2E_BROKER_URL", "LEGION_E2E_BROKER_TOKEN_FILE", liveOmpPathEnv, "LEGION_E2E_ENVOY_LISTENER", rigGrantsEnv, rigNATSBinEnv}
	for _, name := range needed {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is unset; scripts/e2e/project-release-kind.sh sets it, and the proof fails rather than skips without it", name)
		}
	}
	host, image := os.Getenv("LEGION_E2E_STREAM_HOST"), os.Getenv("LEGION_E2E_IMAGE")
	kubeconfig, kubecontext := os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBE_CONTEXT")
	if !strings.Contains(image, "@sha256:") {
		t.Fatalf("LEGION_E2E_IMAGE is %q; the proof runs the head worker image named by digest", image)
	}
	r := startProjectReleaseRig(t, "scripts/e2e/project-release-kind.sh")
	w := &releaseWorld{t: t, r: r, kubeconfig: kubeconfig, kubecontext: kubecontext, host: host, image: image, cases: map[string]*releaseCase{},
		wire: &releaseWire{t: t}, evidence: map[string]any{}}
	t.Cleanup(w.writeEvidence)
	w.model = serveReleaseModel(t, filepath.Join(r.evidence, "model-requests"))
	r.cfg.AdmissionCap = 12
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": firstMessagePodRepository.name}, nil)

	if setup != nil {
		setup(w)
	}

	configPath := w.kindConfig(r.cfg.Project, host, image)
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	w.namespace = r.cfg.Runtime.Kubernetes.Namespace
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	w.tasks = firstMessageTaskClient(t, r, podURLForward(t, host, r.scratch.base))
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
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
	if w.pods, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	if w.dyn, err = dynamic.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t, testwait.Span(12*time.Minute))
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, host, sessionDSN))
	if _, err := w.pods.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create session secret: %v", err)
	}
	t.Cleanup(func() {
		_ = w.pods.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	configureKindPodModel(t, r, w.pods, podURLForward(t, host, w.model.url), "project-release")
	leakAPI := serveLiveLeakCheck(t)
	for _, name := range w.order {
		w.seed(w.cases[name], firstMessagePodRepository)
	}
	if len(w.order) > 0 {
		serveFirstMessageGitHub(t, r, w.cases[w.order[0]].issue, firstMessagePodRepository)
	}

	o := r.overrides()
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		external := "tcp://" + w.wire.forward(host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.StreamURL = external
			})
		if err != nil {
			return nil, err
		}
		w.sandboxRuntime = rt
		w.observedRuntime = &releaseObservedRuntime{Runtime: rt}
		r.built.mu.Lock()
		r.built.conns, r.built.address = listener, address
		r.built.mu.Unlock()
		return w.observedRuntime, nil
	}
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))

	return w
}

func (w *releaseWorld) addCase(name, title string, acts ...func(issue string) releaseAct) {
	w.t.Helper()
	issue := firstMessageIssue(w.t, w.r, title, false)
	var child struct {
		Key string `json:"key"`
	}
	dispatchCall(w.t, w.r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": w.r.cfg.Project,
		"title": name + " sub-item " + strings.ToLower(randomSuffix(w.t)), "parent": issue}, &child)
	if child.Key == "" {
		w.t.Fatalf("Dispatch created no child under %s", issue)
	}
	dispatchCall(w.t, w.r.scratch.base, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "backlog"}, nil)
	c := &releaseCase{name: name, issue: issue, token: w.r.token(issue, claim.RoleImplementer)}
	for _, act := range acts {
		c.script = append(c.script, act(issue))
	}
	w.cases[name] = c
	w.order = append(w.order, name)
	w.model.script(c.token, c.script...)
	w.r.note("case %s: issue %s, claim %s, child %s parked so the finished task does not close the issue", name, issue, c.token, child.Key)
}

func (w *releaseWorld) seed(c *releaseCase, repo firstMessageRepository) {
	t, r := w.t, w.r
	t.Helper()
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	task := dispatch.WorkflowTask{ID: "implementer", Role: "implementer", Type: string(stepplan.BuiltinRoles()["implementer"].Type),
		Agent: "implementer", Needs: []string{}, Merges: new(false)}
	write := dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{task}}
	if c.name == "L" {
		write.Source, write.PlanDocument = "owner", w.planDocument(c)
		write.Tasks[0].BlockID = c.blockID
	}
	if c.writePlan != nil {
		write = c.writePlan(w, c)
	}
	if selected, err := w.tasks.PutTaskPlan(t.Context(), c.issue, workflow.PlanID(c.issue, 1), write); err != nil || len(selected.Tasks) != len(write.Tasks) {
		t.Fatalf("select the task plan of %s: plan %+v, error %v", c.issue, selected, err)
	}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutStanding(ctx, tx, record.Issue{
			Key: c.issue, Repo: repo.name, DefaultBranch: repo.branch, GitHubRepo: repo.name,
			Tree: c.issue, Project: r.cfg.Project, Title: "Project release proof", Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", HandedOver: true,
		}, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		return r.admit(ctx, tx, c.issue)
	}); err != nil {
		t.Fatalf("seed the daemon's admitted issue %s: %v", c.issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, c.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open %s's runtime lifetime: %v", c.issue, err)
	}
}

func (w *releaseWorld) kindConfig(project, host, image string) string {
	t := w.t
	t.Helper()
	extra := firstMessagePodBroker(t, kindBrokerFromEnv(t)) + `    resources:
      issue: {cpu_request: 250m, memory_request: 1Gi}
    repository_cache:
      resources: {cpu_request: 100m, memory_request: 512Mi}
`
	return writeBurstableLiveConfig(t, t.TempDir(), project, host, image, w.kubeconfig, w.kubecontext, extra)
}

func (w *releaseWorld) otherProject(ctx context.Context, host, image string) {
	t := w.t
	t.Helper()
	project := "Q" + randomSuffix(t)[:9]
	path := w.kindConfig(project, host, image)
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load the other project's kind configuration: %v", err)
	}
	cfg.DispatchTokenBroker = true
	roots := startLiveRoots(ctx, t, cfg, quietLogger(), burstableLiveRepository, firstMessagePodRepository.branch)
	w.otherIssue = project + "-1"
	pod := roots.launch(w.otherIssue)
	id := releaseIdentity{Issue: w.otherIssue, Pod: pod.Name, PodUID: string(pod.UID), PodPhase: string(pod.Status.Phase)}
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Sandbox" {
			id.Sandbox, id.Owner = owner.Name, string(owner.UID)
		}
	}
	if id.Sandbox == "" {
		t.Fatalf("the other project's pod %s names no Sandbox owner: %+v", pod.Name, pod.OwnerReferences)
	}
	sb, err := w.dyn.Resource(releaseSandboxes).Namespace(w.namespace).Get(ctx, id.Sandbox, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the other project's Sandbox %s: %v", id.Sandbox, err)
	}
	id.SandboxUID, id.ReadAt = string(sb.GetUID()), time.Now()
	w.other = id
	w.r.note("another project %s: pod %s (%s), Sandbox %s (%s)", project, id.Pod, id.PodUID, id.Sandbox, id.SandboxUID)
}

func (w *releaseWorld) settleAll() {
	t, r := w.t, w.r
	t.Helper()
	deadline := time.Now().Add(7 * time.Minute)
	for _, name := range w.order {
		c := w.cases[name]
		var why string
		if !testwait.Holds(time.Until(deadline), proofReleasePoll, func() bool {
			why = w.unsettled(c)
			return why == ""
		}) {
			t.Fatalf("case %s (%s) did not settle: %s", name, c.issue, why)
		}
		if len(c.script) > 0 && c.script[0].tool == "bash" {
			out, _ := w.model.output(c.token, "bash")
			match := releaseWorkLine.FindStringSubmatch(out)
			if match == nil {
				t.Fatalf("case %s: the agent's commit printed no RELEASE-WORK line: %q", name, out)
			}
			c.work = match[1]
		}
		r.note("case %s settled: claim %s idle after %d model turns; unpublished commit %q", name, c.token, len(w.model.turnsOf(c.token, time.Time{})), c.work)
	}
}

func (w *releaseWorld) unsettled(c *releaseCase) string {
	held, found := firstMessageRecordedClaim(w.t, w.r, c.token)
	switch {
	case !found:
		return "the daemon has not recorded the claim"
	case held.Locator == nil || held.Locator.Sandbox == nil:
		return "the claim records no pod"
	case c.podName != "" && c.podName != held.Locator.Sandbox.Name:
		return "the claim moved from pod " + c.podName + " to " + held.Locator.Sandbox.Name
	case len(w.model.turnsOf(c.token, time.Time{})) == 0:
		return "the agent opened no turn"
	case w.model.left(c.token) > 0:
		return fmt.Sprintf("%d scripted acts are still due", w.model.left(c.token))
	case time.Since(w.model.lastTurn(c.token)) < 10*time.Second:
		return "the agent's last turn was under 10s ago"
	case !claimHeldIn(w.r.claim(c.token), supervise.StateIdle, nil):
		return "the claim is " + string(w.r.claim(c.token).State)
	}
	c.podName, c.podUID = held.Locator.Sandbox.Name, held.Locator.Sandbox.PodUID
	if c.name == "W" || c.name == "L" {
		snapshot, err := w.tasks.WorkflowSnapshot(testwait.Context(w.t), c.issue)
		if err != nil || len(snapshot.TaskWaits()) == 0 {
			return fmt.Sprintf("Dispatch holds no declared wait yet (error %v)", err)
		}
	}
	if c.name == "E3" {
		report, _, err := w.r.st.ClaimActivity(testwait.Context(w.t), c.token, held.Generation)
		if err != nil || !report.Background {
			return fmt.Sprintf("the activity report names no background work yet (%+v, error %v)", report, err)
		}
	}
	return ""
}

func (w *releaseWorld) prepareEligible() {
	t, r := w.t, w.r
	t.Helper()
	for _, name := range []string{"E1", "E2", "E3"} {
		w.complete(w.cases[name])
	}
	e2 := w.cases["E2"]
	if id, err := w.identity(e2); err != nil || !id.Running {
		t.Fatalf("case E2: the process reader sees no implementer process before the stop: %+v, error %v", id, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(e2.token)+"/stop", nil, true); status/100 != 2 {
		t.Fatalf("stop %s through the operator API: %d %s", e2.token, status, body)
	}
	var id releaseIdentity
	if !testwait.Holds(3*time.Minute, proofReleasePoll, func() bool {
		var err error
		id, err = w.identity(e2)
		return err == nil && !id.Running && id.PodUID != ""
	}) {
		t.Fatalf("case E2: the stopped claim's pod %+v does not stand with no role process", id)
	}
	r.note("case E2: pod %s stands with no role process after the stop", id.Pod)
}

func (w *releaseWorld) complete(c *releaseCase) {
	t := w.t
	t.Helper()
	attempt, input := firstMessageImplementationReport(t, w.r, w.tasks, c.issue, firstMessagePodRepository.head)
	receipt, err := w.tasks.SubmitRunReport(t.Context(), c.issue, attempt.ID, input)
	if err != nil || !receipt.ForLaunch(c.issue, attempt.ID, input.Launch, input.Session) {
		t.Fatalf("case %s: Dispatch did not take the task report: %+v, error %v", c.name, receipt, err)
	}
	w.r.note("case %s: Dispatch took the report of attempt %s launch %d", c.name, attempt.ID, input.Launch)
}

func (w *releaseWorld) planDocument(c *releaseCase) *dispatch.PlanDocument {
	t := w.t
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCall(t, w.r.scratch.base, http.MethodPost, "/api/v1/issues/"+c.issue+"/artifacts", map[string]any{"name": "plan.md",
		"content": ":::plan_task{#implementer role=\"implementer\"}\nImplement the issue.\n:::\n"}, &uploaded)
	c.document = uploaded.Artifact.ID
	document, err := w.tasks.PlanDocument(t.Context(), c.document, 1)
	if err != nil {
		t.Fatalf("case %s: read the plan document %s: %v", c.name, c.document, err)
	}
	for _, block := range document.Blocks {
		if block.Type == stepplan.TaskBlockType && block.ID == "implementer" {
			c.blockID = block.BlockID
		}
	}
	if c.blockID == "" {
		t.Fatalf("case %s: the plan document %s holds no implementer task block: %+v", c.name, c.document, document.Blocks)
	}
	return &dispatch.PlanDocument{ArtifactID: c.document, Version: 1}
}

func (w *releaseWorld) removeTask(c *releaseCase) {
	t := w.t
	t.Helper()
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	dispatchCall(t, w.r.scratch.base, http.MethodPost, "/api/v1/artifacts/"+c.document+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "delete", "block": "implementer"}}}, &edited)
	if edited.Version == nil {
		t.Fatalf("case %s: the edit of the plan document %s wrote no version", c.name, c.document)
	}
	selected, err := w.tasks.PutTaskPlan(t.Context(), c.issue, workflow.PlanID(c.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "owner", Group: "owner", Tasks: []dispatch.WorkflowTask{},
		PlanDocument:  &dispatch.PlanDocument{ArtifactID: c.document, Version: edited.Version.Number},
		Cancellations: []report.PlanTaskCancellation{{Task: "implementer", Reason: "Project release proof: the plan drops the task."}},
	})
	if err != nil {
		t.Fatalf("case %s: remove the task from the plan: %+v, error %v", c.name, selected, err)
	}
	snapshot, err := w.tasks.WorkflowSnapshot(t.Context(), c.issue)
	cancelled := false
	for _, slot := range snapshot.Tasks {
		cancelled = cancelled || slot.ID == "implementer" && slot.Cancelled
	}
	if err != nil || !cancelled {
		t.Fatalf("case %s: Dispatch shows the task still in the plan: %+v, error %v", c.name, snapshot.Tasks, err)
	}
	w.r.note("case %s: the plan's version %d dropped the task", c.name, edited.Version.Number)
}

func (w *releaseWorld) holderExit(c *releaseCase) {
	t := w.t
	t.Helper()
	out, err := exec.Command("kubectl", "--kubeconfig", w.kubeconfig, "--context", w.kubecontext, "-n", w.namespace, "exec", c.held.Pod,
		"-c", runtime.IssuePodContainer, "--", "kill", "-TERM", strconv.Itoa(c.held.Process.PID)).CombinedOutput()
	if err != nil {
		t.Fatalf("case %s: end the agent's process %d in pod %s: %v: %s", c.name, c.held.Process.PID, c.held.Pod, err, out)
	}
	w.r.note("case %s: the agent's process %d, the pod's last holder, exited", c.name, c.held.Process.PID)
}

func (w *releaseWorld) identity(c *releaseCase) (releaseIdentity, error) {
	ctx := testwait.Context(w.t)
	id := releaseIdentity{Issue: c.issue, Claim: c.token, ReadAt: time.Now()}
	held, found := firstMessageRecordedClaim(w.t, w.r, c.token)
	if !found {
		return id, fmt.Errorf("the daemon holds no claim %s", c.token)
	}
	id.Session, id.Generation, id.Pod = held.Session, held.Generation, c.podName
	uid := c.podUID
	if held.Locator != nil && held.Locator.Sandbox != nil {
		id.Pod, uid = held.Locator.Sandbox.Name, held.Locator.Sandbox.PodUID
	}
	if id.Pod == "" || uid == "" {
		return id, fmt.Errorf("claim %s records no pod name or UID", c.token)
	}
	pod, err := w.podByUID(ctx, id.Pod, uid)
	if pod == nil && err == nil {
		return id, nil
	}
	if err != nil {
		return id, err
	}
	id.PodUID, id.PodPhase = string(pod.UID), string(pod.Status.Phase)
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Sandbox" {
			id.Sandbox, id.Owner = owner.Name, string(owner.UID)
		}
	}
	if id.Sandbox != "" {
		if sb, err := w.dyn.Resource(releaseSandboxes).Namespace(w.namespace).Get(ctx, id.Sandbox, metav1.GetOptions{}); err == nil {
			id.SandboxUID = string(sb.GetUID())
		} else if !apierrors.IsNotFound(err) {
			return id, err
		}
	}
	if pod.DeletionTimestamp == nil {
		process, running, err := readPodRoleProcess(w.kubeconfig, w.kubecontext, w.namespace, id.Pod, claim.RoleImplementer)
		if err != nil && pod.Status.Phase == "Running" {
			return id, err
		}
		id.Process, id.Running = process, running
	}
	snapshot, err := w.tasks.WorkflowSnapshot(ctx, c.issue)
	if err != nil {
		return id, err
	}
	for _, a := range snapshot.Attempts {
		if a.Current && a.Definition.Role == string(claim.RoleImplementer) && len(a.Launches) > 0 {
			id.Attempt, id.Launch = a.ID, a.Launches[len(a.Launches)-1].Number
			if saved, found, err := w.r.st.LatestTaskLaunch(ctx, c.issue, a.TaskKey, a.ID); err == nil && found {
				id.Binding = saved.BindingID
			}
		}
	}
	return id, nil
}

func (w *releaseWorld) podByUID(ctx context.Context, name, uid string) (*corev1.Pod, error) {
	pod, err := w.pods.CoreV1().Pods(w.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || err == nil && string(pod.UID) != uid {
		return nil, nil
	}
	return pod, err
}

func (w *releaseWorld) readBefore() {
	t := w.t
	t.Helper()
	for _, name := range w.order {
		c := w.cases[name]
		id, err := w.identity(c)
		if err != nil || id.PodUID == "" || id.SandboxUID == "" || id.Owner != id.SandboxUID {
			t.Fatalf("case %s: read the pod before the release: %+v, error %v", name, id, err)
		}
		if name != "E2" && !id.Running {
			t.Fatalf("case %s: the process reader found no implementer process in pod %s before the release", name, id.Pod)
		}
		c.before = id
		w.record("before/"+name, id)
		w.r.note("before release: case %s pod %s phase %s", name, id.Pod, id.PodPhase)
	}
	w.record("before/other", w.other)
	w.r.note("before release: other project pod %s phase %s", w.other.Pod, w.other.PodPhase)
}

func (w *releaseWorld) legionRelease(flags ...string) idleRigCommand {
	args := slices.Concat([]string{"project", "release", "--operator-token-file", w.r.cfg.OperatorTokenFile, "--port", strconv.Itoa(w.r.cfg.Port),
		"--bound", proofReleaseBound, "--wait", proofReleaseWait, "--json"}, flags)
	return legionRun(w.r.legion, args...)
}

func (w *releaseWorld) dryRunRelease() {
	t, r := w.t, w.r
	t.Helper()
	w.dryStart = time.Now()
	ran := w.legionRelease("--dry-run")
	w.dryEnd = time.Now()
	w.record("dry-run/command", map[string]any{"code": ran.code, "stdout": ran.stdout, "stderr": ran.stderr})
	if ran.err != nil || ran.code != 0 || json.Unmarshal([]byte(ran.stdout), &w.dry) != nil || !w.dry.DryRun {
		t.Fatalf("the dry run: exit %d error %v\nstdout %s\nstderr %s", ran.code, ran.err, ran.stdout, ran.stderr)
	}
	r.note("dry run %s..%s listed %d Sandboxes and %d claims", clockAt(w.dryStart), clockAt(w.dryEnd), len(w.dry.Result.Sandboxes), len(w.dry.Result.Claims))
}

func (w *releaseWorld) startRelease() {
	t, r := w.t, w.r
	t.Helper()
	w.releaseStart = time.Now()
	w.cli = w.legionRelease()
	w.record("release/command", map[string]any{"code": w.cli.code, "stdout": w.cli.stdout, "stderr": w.cli.stderr})
	if w.cli.err != nil || json.Unmarshal([]byte(w.cli.stdout), &w.started) != nil || w.started.DryRun || w.started.ID == 0 {
		t.Fatalf("the release command: exit %d error %v\nstdout %s\nstderr %s", w.cli.code, w.cli.err, w.cli.stdout, w.cli.stderr)
	}
	if w.cli.code != 0 && !strings.Contains(w.cli.stderr, "the release goes on") {
		t.Fatalf("the release command exited %d without saying the release goes on: %s", w.cli.code, w.cli.stderr)
	}
	r.note("release %d started %s, bound %s at %s; the command exited %d after %s", w.started.ID, clockAt(w.started.StartedAt),
		w.started.Bound, clockAt(w.started.BoundAt), w.cli.code, time.Since(w.releaseStart).Round(time.Second))
	if wait := time.Until(w.started.BoundAt.Add(proofReleaseHeldMargin)); wait > 0 {
		time.Sleep(wait)
	}
}

func (w *releaseWorld) releaseNow() api.ProjectReleaseResponse {
	t := w.t
	t.Helper()
	status, body := w.r.d.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
	var release api.ProjectReleaseResponse
	if status != http.StatusOK || json.Unmarshal(body, &release) != nil {
		t.Fatalf("read the project release: %d %s", status, body)
	}
	return release
}

func outcomeOf(release api.ProjectReleaseResponse, issue string) (api.ReleasedSandbox, bool) {
	for _, line := range release.Result.Sandboxes {
		if line.Issue == issue {
			return line, true
		}
	}
	return api.ReleasedSandbox{}, false
}

func (w *releaseWorld) noReadsNoConsent() {
	t := w.t
	t.Helper()
	if w.wire.seen() == 0 {
		t.Fatal("the worker stream relay saw no frame at all, so it could not have seen a workspace read")
	}
	var dry, release []releaseWireFrame
	for _, read := range w.wire.readsSince(w.dryStart) {
		if w.releaseStart.IsZero() || read.At.Before(w.releaseStart) {
			dry = append(dry, read)
		} else {
			release = append(release, read)
		}
	}
	w.record("wire/reads", map[string]any{"dryRun": dry, "release": release, "frames": w.wire.seen()})
	calls := w.observedRuntime.callsSince(w.dryStart)
	w.record("runtime/reads", calls)
	w.readerControl(calls)
	if len(calls) > 0 {
		t.Fatalf("the daemon asked the runtime to inspect a workspace: %v", calls)
	}
	if len(dry) > 0 || len(release) > 0 {
		t.Fatalf("the daemon sent pods workspace reads: %d during the dry run %v, %d during the release %v", len(dry), dry, len(release), release)
	}
	asks := w.model.consentAsks(w.dryStart)
	w.record("model/consent", asks)
	if len(asks) > 0 {
		t.Fatalf("an agent was asked for consent: %v", asks)
	}
}

func (w *releaseWorld) awaitGone(c *releaseCase, within time.Duration) time.Time {
	t := w.t
	t.Helper()
	var gone time.Time
	if !testwait.Holds(within, proofReleasePoll, func() bool {
		pod, err := w.podByUID(testwait.Context(t), c.before.Pod, c.before.PodUID)
		if pod != nil && pod.DeletionTimestamp != nil && gone.IsZero() {
			gone = pod.DeletionTimestamp.Time
		}
		if err == nil && pod == nil {
			if gone.IsZero() {
				gone = time.Now()
			}
			return true
		}
		return false
	}) {
		t.Fatalf("case %s: pod %s (%s) still stands %s later", c.name, c.before.Pod, c.before.PodUID, within)
	}
	return gone
}

func (w *releaseWorld) deletedLine(sandbox string) (loggedRecord, bool) {
	var line loggedRecord
	found := testwait.Holds(30*time.Second, 500*time.Millisecond, func() bool {
		var ok bool
		line, ok = w.loggedDeletion(sandbox)
		return ok
	})
	return line, found
}

func (w *releaseWorld) loggedDeletion(sandbox string) (loggedRecord, bool) {
	lines := w.r.daemon.matching(func(rec loggedRecord) bool {
		return rec.Message == "project release: deleted an issue pod" && rec.Attrs["sandbox"] == sandbox
	})
	if len(lines) == 0 {
		return loggedRecord{}, false
	}
	return lines[0], true
}

func (w *releaseWorld) eligible() {
	t := w.t
	w.noReadsNoConsent()
	listed := map[string]api.ReleasedSandbox{}
	for _, line := range w.dry.Result.Sandboxes {
		if line.Issue == w.otherIssue {
			t.Fatalf("the dry run lists the other project's Sandbox: %+v", w.dry.Result.Sandboxes)
		}
		if _, found := listed[line.Name]; found {
			t.Fatalf("the dry run lists Sandbox %s more than once", line.Name)
		}
		listed[line.Name] = line
	}
	for _, name := range w.order {
		c := w.cases[name]
		line, found := listed[c.before.Sandbox]
		if !found || line.Issue != c.issue || line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the dry run line of %s = %+v (found %t), want %s deleted", c.issue, line, found, c.before.Sandbox)
		}
		if line.Commits != nil || line.WorkingCopyChanged != nil || len(line.Asked) > 0 {
			t.Fatalf("the dry run line of %s reports a workspace read or an ask: %+v", c.issue, line)
		}
		delete(listed, line.Name)
	}
	for _, line := range w.dry.Result.Sandboxes {
		if !strings.HasPrefix(line.Name, "legion-"+w.r.project+"-") {
			t.Fatalf("the dry run lists Sandbox %s, which is not of project %s: %+v", line.Name, w.r.cfg.Project, line)
		}
		if _, unexpected := listed[line.Name]; unexpected && line.Kind == runtime.ProjectSandboxIssue {
			t.Fatalf("the dry run lists an issue Sandbox with no matching fixture pod: %+v", line)
		}
	}
	for _, name := range []string{"E1", "E2", "E3"} {
		c := w.cases[name]
		if c.work == "" {
			t.Fatalf("case %s holds no unpublished commit", name)
		}
		if c.before.PodUID == "" || c.before.ReadAt.After(w.dryStart) {
			t.Fatalf("case %s: no pod read before the dry run", name)
		}
	}
	for _, name := range w.order {
		if line, ok := w.loggedDeletion(w.cases[name].before.Sandbox); ok && line.at.Before(w.releaseStart) {
			t.Fatalf("case %s: a deletion came before the release, at %s", name, clockAt(line.at))
		}
	}
	for _, name := range []string{"E1", "E2", "E3"} {
		c := w.cases[name]
		w.checkDeletionControl(c)
		gone := w.awaitGone(c, 2*time.Minute)
		line, ok := w.deletedLine(c.before.Sandbox)
		if !ok {
			t.Fatalf("case %s: the release logged no deletion of %s", name, c.before.Sandbox)
		}
		w.record("deleted/"+name, map[string]any{"pod": c.before.Pod, "podUID": c.before.PodUID, "goneAt": gone, "loggedAt": line.at})
		w.r.note("case %s: the release deleted pod %s (%s), logged %s", name, c.before.Pod, c.before.PodUID, clockAt(line.at))
	}
	e3 := w.cases["E3"]
	holds := w.r.daemon.matching(func(rec loggedRecord) bool {
		return rec.Message == releaseHoldLine && rec.Attrs["sandbox"] == e3.before.Sandbox
	})
	if line, _ := w.deletedLine(e3.before.Sandbox); len(holds) == 0 || line.at.Before(w.started.BoundAt) {
		t.Fatalf("case E3: the background work did not hold the pod to the bound %s: hold lines %d, deleted at %s",
			clockAt(w.started.BoundAt), len(holds), clockAt(line.at))
	}
	release := w.releaseNow()
	for _, name := range []string{"E1", "E2", "E3"} {
		if line, _ := outcomeOf(release, w.cases[name].issue); line.Outcome != api.ReleaseDeleted {
			t.Fatalf("case %s: the release records %+v, want deleted", name, line)
		}
	}
	if _, found := outcomeOf(release, w.otherIssue); found {
		t.Fatalf("the release took the other project's Sandbox: %+v", release.Result.Sandboxes)
	}
	pod, err := w.podByUID(testwait.Context(t), w.other.Pod, w.other.PodUID)
	if err != nil || pod == nil {
		t.Fatalf("the other project's pod %s (%s) did not survive: %v", w.other.Pod, w.other.PodUID, err)
	}
	sb, err := w.dyn.Resource(releaseSandboxes).Namespace(w.namespace).Get(testwait.Context(t), w.other.Sandbox, metav1.GetOptions{})
	if err != nil || string(sb.GetUID()) != w.other.SandboxUID {
		t.Fatalf("the other project's Sandbox %s (%s) did not survive: %v", w.other.Sandbox, w.other.SandboxUID, err)
	}
	w.record("retained/other", w.other)
}

func (w *releaseWorld) assertHeld(c *releaseCase) {
	t := w.t
	t.Helper()
	if time.Now().Before(w.started.BoundAt.Add(proofReleaseHeldMargin)) {
		t.Fatalf("case %s: read before the bound %s and its margin", c.name, clockAt(w.started.BoundAt))
	}
	id, err := w.identity(c)
	if err != nil {
		t.Fatalf("case %s: read the held pod: %v", c.name, err)
	}
	c.held = id
	w.record("held/"+c.name, id)
	if changed := c.before.differs(id); len(changed) > 0 || !id.Running {
		t.Fatalf("case %s: the agent, task or pod did not survive the bound %s: %v (running %t)", c.name, clockAt(w.started.BoundAt), changed, id.Running)
	}
	release := w.releaseNow()
	if line, _ := outcomeOf(release, c.issue); line.Outcome != api.ReleaseWaiting || release.FinishedAt != nil {
		t.Fatalf("case %s: the release records %+v at %s, want it waiting", c.name, line, clockAt(time.Now()))
	}
	told := w.r.daemon.matching(func(rec loggedRecord) bool {
		return rec.Message == releaseTaskLine && rec.Attrs["sandbox"] == c.before.Sandbox
	})
	bound := w.r.daemon.matching(func(rec loggedRecord) bool {
		return strings.HasPrefix(rec.Message, "project release: the bound came while a started agent of the pod has an unfinished task") &&
			rec.Attrs["sandbox"] == c.before.Sandbox
	})
	if len(told) == 0 || len(bound) == 0 {
		t.Fatalf("case %s: the release logged %d unfinished-task holds and %d bound lines for %s", c.name, len(told), len(bound), c.before.Sandbox)
	}
	activity, _, err := w.r.st.ClaimActivity(testwait.Context(t), c.token, id.Generation)
	if err != nil || activity.Background {
		t.Fatalf("case %s: the activity report is not quiet: %+v, error %v", c.name, activity, err)
	}
	if !claimHeldIn(w.r.claim(c.token), supervise.StateIdle, nil) {
		t.Fatalf("case %s: the claim is %s, want idle", c.name, w.r.claim(c.token).State)
	}
	if line, ok := w.loggedDeletion(c.before.Sandbox); ok {
		t.Fatalf("case %s: the release deleted the held pod at %s", c.name, clockAt(line.at))
	}
	w.r.note("case %s: pod %s, Sandbox %s, process %d started %s, session %s, attempt %s launch %d binding %s held %s past the bound",
		c.name, id.PodUID, id.SandboxUID, id.Process.PID, id.Process.Started, id.Session, id.Attempt, id.Launch, id.Binding,
		time.Since(w.started.BoundAt).Round(time.Second))
}

func (w *releaseWorld) heldThenCleared(c *releaseCase, clear func(*releaseCase)) {
	t := w.t
	w.noReadsNoConsent()
	w.checkHeldControl(c)
	if c.name == "W" || c.name == "L" {
		snapshot, err := w.tasks.WorkflowSnapshot(testwait.Context(t), c.issue)
		if err != nil || len(snapshot.TaskWaits()) == 0 {
			t.Fatalf("case %s: Dispatch holds no declared wait at the bound: error %v", c.name, err)
		}
	}
	w.assertHeld(c)
	cleared := time.Now()
	clear(c)
	gone := w.awaitGone(c, 3*time.Minute)
	line, ok := w.deletedLine(c.before.Sandbox)
	if !ok || line.at.Before(cleared) {
		t.Fatalf("case %s: the release did not delete pod %s after the hold cleared at %s (logged %t at %s)",
			c.name, c.before.Pod, clockAt(cleared), ok, clockAt(line.at))
	}
	if out, _ := outcomeOf(w.releaseNow(), c.issue); out.Outcome != api.ReleaseDeleted {
		t.Fatalf("case %s: the release records %+v, want deleted", c.name, out)
	}
	w.record("deleted/"+c.name, map[string]any{"clearedAt": cleared, "goneAt": gone, "loggedAt": line.at})
	w.r.note("case %s: cleared %s, the release deleted pod %s at %s", c.name, clockAt(cleared), c.before.Pod, clockAt(line.at))
}

func (w *releaseWorld) backlogStop() {
	t := w.t
	c := w.cases["R"]
	w.noReadsNoConsent()
	w.assertHeld(c)
	stopped := time.Now()
	dispatchCall(t, w.r.scratch.base, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]any{"status": "backlog"}, nil)
	var ended time.Time
	var podGone bool
	if !testwait.Holds(3*time.Minute, proofReleasePoll, func() bool {
		id, err := w.identity(c)
		if err != nil {
			return false
		}
		if id.PodUID != c.before.PodUID || !id.Running || id.Process != c.before.Process {
			ended, podGone = time.Now(), id.PodUID != c.before.PodUID
			return true
		}
		return false
	}) {
		t.Fatalf("case R: the Backlog stop at %s did not end the original process %+v", clockAt(stopped), c.before.Process)
	}
	snapshot, err := w.tasks.WorkflowSnapshot(testwait.Context(t), c.issue)
	if err != nil {
		t.Fatalf("case R: read the task after the stop: %v", err)
	}
	var unfinished bool
	for _, a := range snapshot.Attempts {
		if a.ID == c.before.Attempt {
			unfinished = a.Report == nil
		}
	}
	for _, slot := range snapshot.Tasks {
		if slot.ID == "implementer" && slot.Cancelled {
			unfinished = false
		}
	}
	if !unfinished {
		t.Fatalf("case R: the task did not stay unfinished when the stop ended the process: %+v", snapshot.Attempts)
	}
	gone := w.awaitGone(c, 3*time.Minute)
	line, byRelease := w.deletedLine(c.before.Sandbox)
	out, _ := outcomeOf(w.releaseNow(), c.issue)
	w.record("deleted/R", map[string]any{"stoppedAt": stopped, "processEndedAt": ended, "podGoneWithProcess": podGone,
		"goneAt": gone, "deletedByRelease": byRelease, "releaseLoggedAt": line.at, "outcome": out})
	if !byRelease || out.Outcome != api.ReleaseDeleted {
		t.Fatalf("case R: after the stop the release did not delete the pod: logged %t, outcome %+v", byRelease, out)
	}
	w.r.note("case R: the Backlog stop at %s ended process %d at %s with the task unfinished; the pod went at %s, the release deleted it (logged %s)",
		clockAt(stopped), c.before.Process.PID, clockAt(ended), clockAt(gone), clockAt(line.at))
}

func (w *releaseWorld) record(key string, value any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evidence[key] = value
}

func (w *releaseWorld) writeEvidence() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evidence["dryRun"] = w.dry
	w.evidence["release"] = w.started
	body, err := json.MarshalIndent(w.evidence, "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(w.r.evidence, "project-release.json"), body, 0o644)
	}
}
