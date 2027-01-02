//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

const pendingNativeScript = "scripts/e2e/pending-native-start-kind.sh"
const pendingNativeTaskText = "Check the added work from the later plan."
const pendingNativeTester = "verify-added-work"
const pendingNativeSibling = "implementer"
const pendingNativeDrop = "planted loss after the authenticated process-start eligibility check"
const pendingNativeBadBinding = "00000000-0000-4000-8000-000000000009"
const pendingNativeWait = 3 * time.Minute

const pendingNativeResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 6Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
    repository_cache: {resources: {cpu_request: 250m}}
`

//nolint:paralleltest // The authenticated scratch rig sets the test process's environment.
func TestInstalledAddedAgentAcrossRestart(t *testing.T) {
	fixtureenv.Live(t)
	for _, name := range []string{"lost-pending-start", "no-restart", "restart", "no-room-restart", "lost-notification-restart", "already-issued-restart"} {
		t.Run(name, func(t *testing.T) {
			newPendingNativeProof(t, name).run()
		})
	}
	t.Run("ineligible-launch", func(t *testing.T) {
		newPendingNativeProof(t, "ineligible-launch").run()
	})
}

type pendingNativeProof struct {
	t                                    *testing.T
	name, issue, document                string
	r                                    *rig
	tasks                                *dispatch.HTTPClient
	pods                                 *kubernetes.Clientset
	kubeconfig, kubecontext              string
	boot                                 func()
	queue                                atomic.Pointer[taskIssueQueue]
	model                                *releaseModel
	sessions                             *ompsessions.Conn
	authority                            *pendingNativeDispatch
	acks                                 *eventlinetest.Lines
	releaseSibling                       func()
	siblingPrompt                        string
	original                             *runtime.Locator
	siblingPID                           pendingNativeProcess
	waitInRoom                           atomic.Bool
	armedIssuedCut                       atomic.Bool
	dropped                              chan pendingNativeCut
	issued                               chan runtime.Locator
	refused                              chan pendingNativeRefused
	admitted                             atomic.Pointer[pendingNativeCut]
	prepareCount, startReady, startCount atomic.Int32
}

func newPendingNativeProof(t *testing.T, name string) *pendingNativeProof {
	t.Helper()
	for _, key := range []string{"LEGION_E2E_STREAM_HOST", "LEGION_E2E_IMAGE", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT",
		"LEGION_E2E_BROKER_URL", "LEGION_E2E_BROKER_TOKEN_FILE", "LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE", "LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE",
		liveOmpPathEnv, "LEGION_E2E_ENVOY_LISTENER", rigGrantsEnv, rigNATSBinEnv} {
		if os.Getenv(key) == "" {
			t.Fatalf("%s is required by %s", key, pendingNativeScript)
		}
	}
	image, host := os.Getenv("LEGION_E2E_IMAGE"), os.Getenv("LEGION_E2E_STREAM_HOST")
	if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).MatchString(image) {
		t.Fatal("LEGION_E2E_IMAGE must name the candidate worker image by digest")
	}
	p := &pendingNativeProof{t: t, name: name, kubeconfig: os.Getenv("LEGION_E2E_KUBECONFIG"), kubecontext: os.Getenv("LEGION_E2E_KUBE_CONTEXT"),
		dropped: make(chan pendingNativeCut, 1), issued: make(chan runtime.Locator, 1), refused: make(chan pendingNativeRefused, 1)}
	broker := kindBrokerFromEnv(t)
	r := startFirstMessageRig(t, pendingNativeScript, "Pending native task start", func(o *rigOptions) {
		o.project = "KIND"
		o.dispatchEnv = []string{
			"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + os.Getenv("LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE"),
		}
	})
	if _, err := personGet(scratchDispatchClient, r.scratch.base, "kind-proof-operator@example.com", "/api/v1/whoami"); err != nil {
		t.Fatalf("register the Kind test operator in scratch Dispatch: %v", err)
	}
	p.r = r
	p.issue = firstMessageIssue(t, r, "Add a tester while the sibling works", false)
	p.authority = &pendingNativeDispatch{issue: p.issue}
	origin := p.authority.proxy(t, r.scratch.base)
	exchangeTokenFile := os.Getenv("LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE")
	identity := issueCreateDaemonIdentity(nil, broker.URL, exchangeTokenFile)
	p.tasks = firstMessageTaskClient(t, r, podURLForward(t, host, origin), identity...)

	path := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, p.kubeconfig, p.kubecontext,
		firstMessagePodBroker(t, broker)+pendingNativeResources)
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.Runtime = cfg.Runtime
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
	endpoint, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(endpoint.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	p.pods, err = kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	p.cleanupSandbox(dyn)
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, host, dsn))
	if _, err := p.pods.CoreV1().Secrets(secret.Namespace).Create(t.Context(), secret, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = p.pods.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	p.sessions, err = ompsessions.ConnectURL(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.sessions.Close(context.Background()) })
	p.model = serveReleaseModel(t, filepath.Join(r.evidence, name, "model-requests"))
	sibling := r.token(p.issue, claim.RoleImplementer)
	p.model.script(sibling)
	siblingReached := make(chan string, 1)
	siblingDone := make(chan struct{})
	p.releaseSibling = sync.OnceFunc(func() { close(siblingDone) })
	var seenSibling sync.Once
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var parsed roleProfileMessages
		if strings.HasSuffix(req.URL.Path, "/v1/messages") && json.Unmarshal(body, &parsed) == nil &&
			ownTopic(parsed.systemText(), func(candidate string) bool { return candidate == string(sibling) }) == string(sibling) {
			prompt := lastUserText(parsed)
			if strings.Contains(prompt, "Task report identity: ") || strings.Contains(prompt, "dispatch report --body ") {
				seenSibling.Do(func() { siblingReached <- prompt })
				select {
				case <-siblingDone:
				case <-req.Context().Done():
					return
				}
			}
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		p.model.ServeHTTP(w, req)
	}))
	t.Cleanup(model.Close)
	t.Cleanup(p.releaseSibling)
	configureKindPodModel(t, r, p.pods, podURLForward(t, host, model.URL), "pending-native")
	leakAPI := serveLiveLeakCheck(t)
	repository := firstMessagePodRepository
	repository.head = repository.base
	serveFirstMessageGitHub(t, r, p.issue, repository)

	streamSocket, port := heldSocket(t)
	r.cfg.WorkerStreamPort = port
	external := "tcp://" + podTCPForward(t, host, "127.0.0.1:"+strconv.Itoa(port))
	o := r.overrides()
	o.environ = issueCreateDaemonIdentity(o.environment(), broker.URL, exchangeTokenFile)
	o.streamListen = heldSocketListen(streamSocket, port)
	o.taskQueue = func(q *taskIssueQueue) { p.queue.Store(q) }
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.LaunchersClosed = listener.Closed()
				opts.StreamURL = external
				opts.FreePlaces = 1
				if name == "no-room-restart" {
					opts.FreePlaces = 0
				}
			})
		if err != nil {
			return nil, err
		}
		return &pendingNativeRuntime{Runtime: rt, proof: p}, nil
	}
	p.boot = func() { r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon)) }
	if name == "no-restart" || name == "lost-notification-restart" {
		p.acks = eventlinetest.Install(t, eventline.Daemon, r.cfg.Project+"-pending-native-start", time.Hour)
	}
	p.seed()
	p.boot()
	r.awaitReady(sibling)
	select {
	case p.siblingPrompt = <-siblingReached:
	case <-time.After(pendingNativeWait):
		t.Fatalf("installed sibling %s never entered its first model request", sibling)
	}
	p.original = firstMessagePodClaim(t, r, sibling).Locator
	p.siblingPID = p.onlyProcess(p.original.Sandbox, sibling)
	return p
}

func (p *pendingNativeProof) cleanupSandbox(client dynamic.Interface) {
	t := p.t
	t.Helper()
	name := sandbox.SandboxName(p.r.token(p.issue, claim.RoleImplementer))
	resources := client.Resource(releaseSandboxes).Namespace(p.r.cfg.Runtime.Kubernetes.Namespace)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		sb, err := resources.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return
		}
		if err != nil {
			t.Errorf("read the scratch Sandbox %s for cleanup: %v", name, err)
			return
		}
		uid, propagation := sb.GetUID(), metav1.DeletePropagationForeground
		if err := resources.Delete(ctx, name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid}, PropagationPolicy: &propagation,
		}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("delete the scratch Sandbox %s: %v", name, err)
			return
		}
		if !testwait.Holds(time.Minute, time.Second, func() bool {
			_, err = resources.Get(ctx, name, metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		}) {
			t.Errorf("the scratch Sandbox %s still exists after deletion: %v", name, err)
		}
	})
}

func (p *pendingNativeProof) seed() {
	t, r := p.t, p.r
	t.Helper()
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project,
		map[string]string{"default_repository": firstMessagePodRepository.name}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+p.issue,
		map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	var uploaded struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues/"+p.issue+"/artifacts",
		map[string]string{"name": "plan.md", "content": ":::plan_task{#implementer}\nContinue implementing while a sibling starts.\n:::\n"}, &uploaded)
	p.document = uploaded.Artifact.ID
	p.selectPlan(1)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutStanding(ctx, tx, record.Issue{
			Key: p.issue, Repo: firstMessagePodRepository.name, DefaultBranch: firstMessagePodRepository.branch, GitHubRepo: firstMessagePodRepository.name,
			Tree: p.issue, Project: r.cfg.Project, Title: "Pending native task start", Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", HandedOver: true,
		}, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		return r.admit(ctx, tx, p.issue)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
}

func (p *pendingNativeProof) selectPlan(version int) dispatch.WorkflowPlan {
	t := p.t
	t.Helper()
	const testText = pendingNativeTaskText
	if version == 2 {
		var edited struct {
			Version struct{ Number int } `json:"version"`
		}
		dispatchCall(t, p.r.scratch.base, http.MethodPost, "/api/v1/artifacts/"+p.document+"/edits", map[string]any{
			"ops": []map[string]string{insertAtEnd(":::plan_task{#" + pendingNativeTester + "}\n" + testText + "\n:::\n")},
		}, &edited)
		if edited.Version.Number != 2 {
			t.Fatalf("later plan edit returned version %d, want 2", edited.Version.Number)
		}
	}
	doc, err := p.tasks.PlanDocument(t.Context(), p.document, version)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]dispatch.WorkflowTask{
		pendingNativeSibling: {ID: pendingNativeSibling, Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false)},
		pendingNativeTester:  {ID: pendingNativeTester, Role: "tester", Type: "testing", Agent: "new-tester", Needs: []string{}, Merges: new(false), Text: testText},
	}
	var tasks []dispatch.WorkflowTask
	for _, block := range doc.Blocks {
		task, ok := roles[block.ID]
		if ok && block.BlockID != "" {
			task.BlockID = block.BlockID
			tasks = append(tasks, task)
		}
	}
	if len(tasks) != version {
		t.Fatalf("plan document version %d has %d task blocks, want %d: %+v", version, len(tasks), version, doc.Blocks)
	}
	plan, err := p.tasks.PutTaskPlan(t.Context(), p.issue, workflow.PlanID(p.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "owner", Group: "owner", Tasks: tasks,
		PlanDocument: &dispatch.PlanDocument{ArtifactID: p.document, Version: version},
	})
	if err != nil || plan.Version == nil || *plan.Version != version || len(plan.Tasks) != version {
		t.Fatalf("select the exact owner plan version %d: %+v, error %v", version, plan, err)
	}
	return plan
}

type pendingNativeRuntime struct {
	*sandbox.Runtime
	proof *pendingNativeProof
}

type pendingNativeCut struct {
	Location     runtime.Locator
	At           time.Time
	CurrentReads int32
}

func (r *pendingNativeRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.start(ctx, spec, r.Runtime.Spawn)
}

func (r *pendingNativeRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return r.start(ctx, spec, func(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
		return r.Runtime.Resume(ctx, previous, spec)
	})
}

func (r *pendingNativeRuntime) start(ctx context.Context, spec runtime.SpawnSpec, start func(context.Context, runtime.SpawnSpec) (runtime.Locator, error)) (runtime.Locator, error) {
	p := r.proof
	if spec.Issue != p.issue || spec.Role != claim.RoleTester {
		return start(ctx, spec)
	}
	p.model.script(spec.Claim)
	if p.waitInRoom.Load() {
		loc := *p.original
		pod := *loc.Sandbox
		pod.Generation = spec.Generation
		loc.Claim, loc.Incarnation, loc.Sandbox = spec.Claim, runtime.SandboxIncarnation(pod.PodUID, spec.Generation), &pod
		return runtime.Locator{}, runtime.NoProcessStarted(&runtime.AwaitingPodRound{Pod: loc, Reason: "the proof holds the pending start in the live issue pod", ForReports: true})
	}
	prepare, check := spec.PrepareTaskPodStart, spec.CheckProcessStart
	var refusing *runtime.Locator
	var checked *pendingNativeCut
	if prepare != nil && check != nil {
		var prepared runtime.Locator
		spec.PrepareTaskPodStart = func(ctx context.Context, loc runtime.Locator) error {
			if p.name == "ineligible-launch" {
				refusing = &loc
				p.authority.refuseTester.Store(true)
			}
			if err := prepare(ctx, loc); err != nil {
				return err
			}
			prepared = loc
			p.prepareCount.Add(1)
			return nil
		}
		spec.CheckProcessStart = func(ctx context.Context) error {
			if err := check(ctx); err != nil {
				return err
			}
			if prepared.Sandbox == nil {
				return errors.New("the eligibility check passed without a prepared pod")
			}
			live, err := p.processes(ctx, prepared.Sandbox, spec.Claim)
			if err != nil || len(live) != 0 {
				return fmt.Errorf("inspect the authorized pod before the launcher starts: tester processes=%v error=%v", live, err)
			}
			p.t.Logf("zero physical tester processes after authorization and before start: claim=%s pod=%s generation=%d",
				spec.Claim, prepared.Sandbox.PodUID, prepared.Sandbox.Generation)
			checked = &pendingNativeCut{Location: prepared, At: time.Now(), CurrentReads: p.authority.currentReads.Load()}
			if p.name == "lost-pending-start" {
				select {
				case p.dropped <- *checked:
				default:
				}
				return errors.New(pendingNativeDrop)
			}
			p.startReady.Add(1)
			return nil
		}
	}
	loc, err := start(ctx, spec)
	if refusing != nil {
		select {
		case p.refused <- pendingNativeRefused{location: *refusing, err: err}:
		default:
		}
	}
	if err == nil {
		p.startCount.Add(1)
		if checked != nil {
			p.admitted.CompareAndSwap(nil, checked)
		}
		if p.armedIssuedCut.CompareAndSwap(true, false) {
			p.issued <- loc
			<-ctx.Done()
			return runtime.Locator{}, ctx.Err()
		}
	}
	return loc, err
}

type pendingNativeProcess struct {
	PID        int
	Ticks      string
	Generation uint64
}

func (p *pendingNativeProof) processes(ctx context.Context, pod *runtime.SandboxLocator, token claim.Token) ([]pendingNativeProcess, error) {
	slot, ok := token.Slot()
	if !ok {
		return nil, fmt.Errorf("the claim %s has no slot", token)
	}
	out, err := exec.CommandContext(ctx, "kubectl", "--kubeconfig", p.kubeconfig, "--context", p.kubecontext, "-n", pod.Namespace,
		"exec", pod.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-c", `set -eu
for file in /proc/[0-9]*/cmdline; do
  line=$(tr '\000' ' ' 2>/dev/null < "$file") || continue
  case " $line " in
    *' --own-home '*) continue ;;
    *' launcher role-init'*" --role $1 "*)
      pid=${file%/cmdline}; pid=${pid##*/}
      stat=$(cat "/proc/$pid/stat" 2>/dev/null) || continue
      gen=${line#* --generation }; gen=${gen%% *}
      printf '%s %s %s\n' "$pid" "$gen" "${stat##*) }" ;;
  esac
done`, "pids", string(slot)).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("read pod %s processes: %w: %s", pod.Name, err, out)
	}
	var result []pendingNativeProcess
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 22 {
			return nil, fmt.Errorf("read PID, generation and start ticks from pod %s: %q", pod.Name, line)
		}
		pid, err := strconv.Atoi(fields[0])
		generation, genErr := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || genErr != nil || generation == 0 || fields[2] == "Z" || fields[21] == "0" {
			return nil, fmt.Errorf("unexpected worker process evidence: %q", line)
		}
		result = append(result, pendingNativeProcess{PID: pid, Ticks: fields[21], Generation: generation})
	}
	return result, nil
}

func (p *pendingNativeProof) onlyProcess(pod *runtime.SandboxLocator, token claim.Token) pendingNativeProcess {
	p.t.Helper()
	var got []pendingNativeProcess
	var err error
	if !testwait.Holds(pendingNativeWait, time.Second, func() bool {
		got, err = p.processes(p.t.Context(), pod, token)
		return err == nil && len(got) != 0
	}) || len(got) != 1 {
		p.t.Fatalf("role %s in pod %s has %v, want exactly one independent PID and start time: %v", token, pod.PodUID, got, err)
	}
	return got[0]
}

func (p *pendingNativeProof) podOwner(loc *runtime.SandboxLocator) string {
	p.t.Helper()
	pod, err := p.pods.CoreV1().Pods(loc.Namespace).Get(p.t.Context(), loc.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != loc.PodUID || pod.DeletionTimestamp != nil {
		p.t.Fatalf("read live pod %s with UID %s: %v", loc.Name, loc.PodUID, err)
	}
	for _, owner := range pod.OwnerReferences {
		if owner.Kind == "Sandbox" && owner.Controller != nil && *owner.Controller {
			return string(owner.UID)
		}
	}
	p.t.Fatalf("pod %s has no Sandbox owner: %+v", pod.Name, pod.OwnerReferences)
	return ""
}

type pendingNativeAuthority struct {
	Task, Plan, Request, Claim, Team, Attempt, Binding, Session string
	PlanVersion                                                 int
	Launch                                                      uint64
}

func (p *pendingNativeProof) readAssignment(plan dispatch.WorkflowPlan) (pendingNativeAuthority, store.SavedTaskLaunch, supervise.Claim, bool) {
	p.t.Helper()
	ctx := p.t.Context()
	view, err := p.tasks.WorkflowSnapshot(ctx, p.issue)
	if err != nil {
		p.t.Fatal(err)
	}
	if view.Plan == nil || view.Plan.ID != plan.ID || view.Plan.Version == nil || *view.Plan.Version != 2 {
		p.t.Fatalf("authenticated workflow does not name the selected later plan: %+v", view.Plan)
	}
	slot := typedPlanSlot(p.t, view, pendingNativeTester)
	if slot.TeamRun == "" || slot.Attempt == "" {
		return pendingNativeAuthority{}, store.SavedTaskLaunch{}, supervise.Claim{}, false
	}
	attempt, found := taskAttemptOf(view, slot.Attempt)
	if !found || len(attempt.Launches) == 0 {
		return pendingNativeAuthority{}, store.SavedTaskLaunch{}, supervise.Claim{}, false
	}
	if !slot.LaunchReady || !attempt.Current || attempt.TaskKey != slot.Key || attempt.TeamRun != slot.TeamRun ||
		attempt.PlanID != plan.ID || attempt.PlanVersion != 2 || attempt.Definition.Agent != "new-tester" || len(attempt.Launches) != 1 {
		p.t.Fatalf("Dispatch has no single eligible later-plan assignment: slot=%+v attempt=%+v", slot, attempt)
	}
	bound := attempt.Launches[0]
	launch, found, err := p.r.st.LatestTaskLaunch(ctx, p.issue, slot.Key, attempt.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	if !found {
		return pendingNativeAuthority{}, store.SavedTaskLaunch{}, supervise.Claim{}, false
	}
	if bound.Retired || bound.EndedAt != nil || bound.Agent != "new-tester" || launch.Launch != bound.Number ||
		launch.TeamRun != slot.TeamRun || launch.BindingID == "" || launch.Claim == "" {
		p.t.Fatalf("authenticated and daemon launch custody differ: dispatch=%+v local=%+v", bound, launch)
	}
	var request string
	if err := p.r.st.Pool().QueryRow(ctx, `select request_id::text from task_take_requests
		where issue=$1 and task_key=$2 and team_run=$3::uuid and attempt=$4::uuid and not refused`,
		p.issue, slot.Key, slot.TeamRun, attempt.ID).Scan(&request); err != nil || request == "" {
		p.t.Fatalf("read the original take request for %+v: %v", launch, err)
	}
	held, found, err := p.r.st.ReadClaim(ctx, launch.Claim)
	if err != nil {
		p.t.Fatal(err)
	}
	return pendingNativeAuthority{Task: slot.Key, Plan: plan.ID, PlanVersion: 2, Request: request, Claim: string(launch.Claim),
		Team: launch.TeamRun, Attempt: launch.Attempt, Launch: launch.Launch, Binding: launch.BindingID, Session: bound.Session}, launch, held, found
}

func (p *pendingNativeProof) run() {
	t := p.t
	t.Helper()
	p.waitInRoom.Store(p.name == "restart" || p.name == "lost-notification-restart")
	p.armedIssuedCut.Store(p.name == "already-issued-restart")
	oldPod := p.original.Sandbox
	oldOwner := p.podOwner(oldPod)
	if p.name == "lost-notification-restart" {
		defer p.pauseDispatchDelivery()()
	}
	plan := p.selectPlan(2)
	if p.name == "ineligible-launch" {
		p.requireIneligibleBinding()
		return
	}
	if p.name == "lost-notification-restart" {
		queue := p.queue.Load()
		if queue == nil {
			t.Fatal("the daemon did not start its native task queue")
		}
		queue.readSoon(intake.IssueHint{Issue: p.issue, Reload: true})
	}
	var before pendingNativeAuthority
	var reservation store.SavedTaskLaunch
	p.r.await("the later tester assignment to be authorized and recorded", pendingNativeWait, func() bool {
		var held supervise.Claim
		var found bool
		before, reservation, held, found = p.readAssignment(plan)
		if found && p.waitsForRestart() {
			return held.AwaitsPod != nil && held.Locator == nil
		}
		return found
	})
	t.Logf("pending authority %+v in original pod %s owner %s", before, oldPod.PodUID, oldOwner)
	var originalProcess pendingNativeProcess
	if p.waitsForRestart() {
		p.checkWaiting(plan, before)
	}
	switch p.name {
	case "lost-pending-start":
		cut := testwait.Receive(t, pendingNativeDrop, p.dropped)
		if cut.Location.Sandbox == nil || cut.Location.Sandbox.PodUID != oldPod.PodUID || p.prepareCount.Load() == 0 {
			t.Fatalf("the planted drop did not follow authorization in the original pod: %+v", cut)
		}
		p.requireAuthorized(before, cut.At, true)
		p.observed("pre-start-empty-" + p.name)
		p.requireZero(reservation.Claim, oldPod)
		p.observed("drop-authorized-start")
		return
	case "already-issued-restart":
		issued := testwait.Receive(t, "the installed launcher to acknowledge the original start before the daemon stores its locator", p.issued)
		if issued.Sandbox == nil || issued.Sandbox.PodUID != oldPod.PodUID {
			t.Fatalf("the original launcher started in the wrong pod: %+v", issued)
		}
		originalProcess = p.onlyProcess(oldPod, reservation.Claim)
		p.requireStartCut(before, issued.Sandbox)
		original, launch, held, found := p.readAssignment(plan)
		before.Session = original.Session
		if !found || launch.PreparedPod == nil || launch.PreparedPod.Sandbox == nil || launch.PreparedPod.Sandbox.PodUID != oldPod.PodUID ||
			launch.ProcessGeneration != held.Generation || launch.ProcessLocator != nil || held.Locator != nil {
			t.Fatalf("the restart must cut after launch and before either locator is saved: claim=%+v launch=%+v", held, launch)
		}
		p.r.d.stop()
		_, launch, held, found = p.readAssignment(plan)
		if !found || launch.ProcessLocator != nil || held.Locator != nil || held.Generation != issued.Sandbox.Generation {
			t.Fatalf("daemon stop crossed the locator cut: claim=%+v launch=%+v issued=%+v", held, launch, issued)
		}
		p.boot()
	case "restart", "no-room-restart", "lost-notification-restart":
		p.r.d.stop()
		if p.name == "lost-notification-restart" {
			p.loseWake(before)
			p.authority.forbidHistory.Store(true)
		}
		p.waitInRoom.Store(false)
		p.boot()
		if p.name == "no-room-restart" {
			p.checkWaiting(plan, before)
			p.finishSibling()
		}
	}
	after, process := p.checkStarted(plan, before)
	p.observed("pre-start-empty-" + p.name)
	livePod := after.Locator.Sandbox
	liveOwner := p.podOwner(livePod)
	if err := pendingNativePodCheck(oldPod.PodUID, oldOwner, livePod.PodUID, liveOwner, p.name == "no-room-restart"); err != nil {
		t.Fatal(err)
	}
	t.Logf("pod placement during %s: original UID=%s current UID=%s Sandbox owner=%s", p.name, oldPod.PodUID, livePod.PodUID, liveOwner)
	if p.name != "no-room-restart" && p.onlyProcess(oldPod, p.r.token(p.issue, claim.RoleImplementer)) != p.siblingPID {
		t.Fatal("the original working sibling changed process across the tester's start")
	}
	if originalProcess.PID != 0 && process != originalProcess {
		t.Fatalf("the issued restart replaced the original tester's PID and start time: before %+v", originalProcess)
	}
	if p.name == "no-restart" {
		p.repeatWake(before)
		waitFirstMessageStartSettled(t, p.r, p.issue, after.Token)
		before.Session = after.Session
		settled, current := p.checkStarted(plan, before)
		if settled.Locator.Sandbox.PodUID != livePod.PodUID || current != process {
			t.Fatalf("the duplicate wake changed the original process or pod: before=%+v in %s after=%+v in %s",
				process, livePod.PodUID, current, settled.Locator.Sandbox.PodUID)
		}
		t.Logf("after the repeat settled, the unchanged PID %d start-ticks %s generation %d has one start, one durable turn and one model request",
			current.PID, current.Ticks, current.Generation)
		p.observed("repeat-settled-totals")
		p.observed("repeat-dispatch-wake")
		changed := before
		changed.Binding += "-different"
		if err := pendingNativeSameAuthority(before, changed); err == nil {
			t.Fatal("the custody observer accepted a changed binding")
		}
		p.observed("changed-binding")
		if err := pendingNativePodCheck(oldPod.PodUID, oldOwner, oldPod.PodUID+"-different", oldOwner, false); err == nil {
			t.Fatal("the pod observer accepted a replacement while the sibling was working")
		}
		p.observed("premature-pod-replacement")
	}
}

func (p *pendingNativeProof) finishSibling() {
	t := p.t
	t.Helper()
	token := p.r.token(p.issue, claim.RoleImplementer)
	p.podOwner(p.original.Sandbox)
	if p.onlyProcess(p.original.Sandbox, token) != p.siblingPID {
		t.Fatal("the original installed sibling is absent before its completion report")
	}
	attempt, input := firstMessageImplementationReport(t, p.r, p.tasks, p.issue, firstMessagePodRepository.base)
	identity := stepModelsIdentityIn(p.siblingPrompt)
	var act releaseAct
	switch {
	case identity != "":
		var binding reportTaskIdentity
		if err := json.Unmarshal([]byte(identity), &binding); err != nil || binding.Run != attempt.ID ||
			binding.Launch != input.Launch || binding.BindingID != input.BindingID {
			t.Fatalf("the installed sibling's brief must identify its original launch: %s: %v", identity, err)
		}
		act = releaseAct{tool: "legion", input: func() map[string]any {
			return map[string]any{"i": "Report the sibling's completed work", "op": "handoff_complete", "summary": input.Facts.Summary,
				"report": input.Facts.Body, "task_report": json.RawMessage(identity)}
		}}
	case strings.Contains(p.siblingPrompt, "dispatch report --body "):
		body, err := json.Marshal(input.Facts)
		if err != nil {
			t.Fatal(err)
		}
		act = releaseBash("dispatch report --body '"+strings.ReplaceAll(string(body), "'", `'\''`)+"'", false)
	default:
		t.Fatal("the installed sibling received no native reporting instructions")
	}
	p.model.script(token, act)
	p.releaseSibling()
	var receipt *report.Receipt
	p.r.await("the original installed sibling to report through Dispatch", pendingNativeWait, func() bool {
		view, err := p.tasks.WorkflowSnapshot(t.Context(), p.issue)
		if err != nil {
			t.Fatal(err)
		}
		current, found := taskAttemptOf(view, attempt.ID)
		receipt = current.Report
		return found && receipt != nil
	})
	if !receipt.ForLaunch(p.issue, attempt.ID, input.Launch, input.Session) || receipt.Commit != input.Facts.Commit {
		t.Fatalf("Dispatch recorded the wrong report for the original sibling: %+v, original launch %+v", receipt, input)
	}
	t.Logf("original installed sibling pid=%d start-ticks=%s session=%s reported launch=%d receipt=%s commit=%s",
		p.siblingPID.PID, p.siblingPID.Ticks, input.Session, input.Launch, receipt.ID, receipt.Commit)
	p.observed("installed-sibling-report")
}

func (p *pendingNativeProof) waitsForRestart() bool {
	return p.name == "restart" || p.name == "no-room-restart" || p.name == "lost-notification-restart"
}

func (p *pendingNativeProof) checkWaiting(plan dispatch.WorkflowPlan, want pendingNativeAuthority) {
	p.t.Helper()
	got, launch, held, found := p.readAssignment(plan)
	if err := pendingNativeSameAuthority(want, got); err != nil {
		p.t.Fatal(err)
	}
	if !found || held.AwaitsPod == nil || held.AwaitsPod.Sandbox == nil || held.AwaitsPod.Claim != launch.Claim ||
		held.AwaitsPod.Sandbox.PodUID != p.original.Sandbox.PodUID || held.Locator != nil ||
		launch.ProcessLocator != nil || launch.ProcessGeneration != 0 {
		p.t.Fatalf("authorized wait changed or issued a process: claim=%+v launch=%+v", held, launch)
	}
	p.podOwner(p.original.Sandbox)
	p.requireAuthorized(want, time.Now(), false)
	p.requireZero(launch.Claim, p.original.Sandbox)
	if p.onlyProcess(p.original.Sandbox, p.r.token(p.issue, claim.RoleImplementer)) != p.siblingPID {
		p.t.Fatal("the sibling did not remain in the original process while the tester waited")
	}
}

func (p *pendingNativeProof) counts(token claim.Token, sessionFile string) (starts, turns, requests int) {
	p.t.Helper()
	ctx := p.t.Context()
	if err := p.r.st.Pool().QueryRow(ctx, `select count(*) from claim_launches where claim=$1`, string(token)).Scan(&starts); err != nil {
		p.t.Fatal(err)
	}
	if sessionFile != "" {
		body, found, err := ompsessions.Read(ctx, p.sessions, sessionFile)
		if err != nil {
			p.t.Fatal(err)
		}
		if found {
			turns = len(sessionsReadTranscript(body).inputs)
		}
	}
	requests = len(p.model.turnsOf(token, time.Time{}))
	return starts, turns, requests
}

func (p *pendingNativeProof) requireZero(token claim.Token, pod *runtime.SandboxLocator) {
	p.t.Helper()
	processes, err := p.processes(p.t.Context(), pod, token)
	starts, turns, requests := p.counts(token, "")
	if held, ok := firstMessageRecordedClaim(p.t, p.r, token); ok && held.SessionFile != "" {
		_, turns, _ = p.counts(token, held.SessionFile)
	}
	if err != nil || len(processes) != 0 || starts != 0 || turns != 0 || requests != 0 || p.startCount.Load() != 0 {
		p.t.Fatalf("missing process and first turn observer: processes=%v persisted starts=%d durable turns=%d model requests=%d launcher starts=%d error=%v",
			processes, starts, turns, requests, p.startCount.Load(), err)
	}
	p.t.Logf("zero tester processes, persisted starts, durable turns and model requests for %s in pod %s", token, pod.PodUID)
}

func (p *pendingNativeProof) checkStarted(plan dispatch.WorkflowPlan, want pendingNativeAuthority) (supervise.Claim, pendingNativeProcess) {
	p.t.Helper()
	token := claim.Token(want.Claim)
	var held supervise.Claim
	p.r.await("one recorded process, one durable first turn and one model request", pendingNativeWait, func() bool {
		var found bool
		held, found = firstMessageRecordedClaim(p.t, p.r, token)
		if !found || held.Locator == nil || held.Locator.Sandbox == nil || held.SessionFile == "" {
			return false
		}
		starts, turns, requests := p.counts(token, held.SessionFile)
		if turns == 1 {
			body, _, err := ompsessions.Read(p.t.Context(), p.sessions, held.SessionFile)
			if err != nil {
				p.t.Fatal(err)
			}
			if !bytes.Contains(body, []byte(pendingNativeTaskText)) {
				p.t.Fatal("the durable first turn does not contain the selected tester task")
			}
		}
		return starts > 0 && turns > 0 && requests > 0
	})
	got, launch, current, found := p.readAssignment(plan)
	if err := pendingNativeSameAuthority(want, got); err != nil {
		p.t.Fatal(err)
	}
	if !found || got.Session == "" || held.Session != got.Session || launch.Session != got.Session || current.Generation != held.Generation ||
		launch.ProcessGeneration != held.Generation || launch.ProcessLocator == nil || launch.ProcessLocator.Sandbox == nil ||
		*launch.ProcessLocator.Sandbox != *held.Locator.Sandbox || current.AwaitsPod != nil {
		p.t.Fatalf("the tester did not run the original assignment in its authorized session: claim=%+v launch=%+v", current, launch)
	}
	process := p.onlyProcess(held.Locator.Sandbox, token)
	if process.Generation != held.Generation {
		p.t.Fatalf("independent process %d has generation %d but the claim records %d", process.PID, process.Generation, held.Generation)
	}
	cut := p.requireStartCut(got, held.Locator.Sandbox)
	if p.name == "lost-notification-restart" {
		history := p.authority.historyCount.Load()
		if history != 0 || cut.CurrentReads == 0 {
			p.t.Fatalf("recovery after the lost wake read authenticated current workflow %d times before start and requested history %d times",
				cut.CurrentReads, history)
		}
		p.t.Logf("lost-notification recovery read authenticated current workflow %d times before the process start and requested history %d times",
			cut.CurrentReads, history)
	}
	if first := p.model.turnsOf(token, time.Time{})[0]; !first.at.After(cut.At) || !first.opens || !strings.Contains(first.prompt, pendingNativeTaskText) {
		p.t.Fatalf("the initial model request does not follow the original launch authorization: %+v", first)
	}
	starts, turns, requests := p.counts(token, held.SessionFile)
	if starts != 1 || turns != 1 || requests != 1 || p.startReady.Load() != 1 || p.startCount.Load() != 1 {
		p.t.Fatalf("want one recorded start, durable turn, model request, start authorization and launcher start: got %d, %d, %d, %d, %d",
			starts, turns, requests, p.startReady.Load(), p.startCount.Load())
	}
	p.t.Logf("tested assignment %+v pod=%s generation=%d pid=%d start-ticks=%s starts=%d turns=%d model-requests=%d", got,
		held.Locator.Sandbox.PodUID, held.Generation, process.PID, process.Ticks, starts, turns, requests)
	return held, process
}

func pendingNativeSameAuthority(want, got pendingNativeAuthority) error {
	if want.Session == "" {
		got.Session = ""
	}
	if want != got {
		return fmt.Errorf("the assignment changed: before=%+v after=%+v", want, got)
	}
	return nil
}

func pendingNativePodCheck(oldUID, oldOwner, newUID, newOwner string, replaced bool) error {
	if oldUID == "" || oldOwner == "" || oldOwner != newOwner || newUID == "" || (newUID != oldUID) != replaced {
		return fmt.Errorf("unexpected pod replacement: old pod=%s owner=%s new pod=%s owner=%s expected-replacement=%t", oldUID, oldOwner, newUID, newOwner, replaced)
	}
	return nil
}

func (p *pendingNativeProof) observed(name string) {
	p.t.Helper()
	p.t.Logf("PENDING-NATIVE-START-OBSERVED %s PASS", name)
}

type pendingNativeConfirmation struct {
	At               time.Time
	Path             string
	Binding          report.Binding
	PresentedBinding string
	Status           int
	Authenticated    bool
}

type pendingNativeDispatch struct {
	issue         string
	mu            sync.Mutex
	confirmations []pendingNativeConfirmation
	refuseTester  atomic.Bool
	forbidHistory atomic.Bool
	historyCount  atomic.Int32
	currentReads  atomic.Int32
}

type pendingNativeRequest struct{}

func (d *pendingNativeDispatch) proxy(t *testing.T, upstream string) string {
	t.Helper()
	origin, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.ModifyResponse = func(response *http.Response) error {
		if d.forbidHistory.Load() && response.StatusCode == http.StatusOK && response.Request.Method == http.MethodGet &&
			response.Request.URL.Path == "/api/v2/issues/"+d.issue+"/workflow" &&
			response.Request.Header.Get("Authorization") != "" && response.Request.Header.Get("DPoP") != "" {
			d.currentReads.Add(1)
		}
		confirmation, ok := response.Request.Context().Value(pendingNativeRequest{}).(pendingNativeConfirmation)
		if ok {
			confirmation.Status = response.StatusCode
			confirmation.At = time.Now()
			d.mu.Lock()
			d.confirmations = append(d.confirmations, confirmation)
			d.mu.Unlock()
		}
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.forbidHistory.Load() && (strings.Contains(r.URL.Path, "/events") || strings.Contains(r.URL.Path, "/history")) {
			d.historyCount.Add(1)
			http.Error(w, "Dispatch history is unavailable during this proof", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/issues/"+d.issue+"/runs/") &&
			strings.Contains(r.URL.Path, "/launches/") && r.URL.Query().Get("report_write_route") != "" {
			body, err := io.ReadAll(r.Body)
			var binding report.Binding
			if err != nil || json.Unmarshal(body, &binding) != nil {
				http.Error(w, "could not read the launch confirmation", http.StatusBadRequest)
				return
			}
			confirmation := pendingNativeConfirmation{
				Path: r.URL.Path, Binding: binding, Authenticated: r.Header.Get("Authorization") != "" && r.Header.Get("DPoP") != "",
			}
			if d.refuseTester.Load() && binding.AgentKey == "new-tester" {
				binding.BindingID = pendingNativeBadBinding
				confirmation.PresentedBinding = binding.BindingID
				body, err = json.Marshal(binding)
				if err != nil {
					http.Error(w, "could not encode the ineligible launch binding", http.StatusInternalServerError)
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r = r.WithContext(context.WithValue(r.Context(), pendingNativeRequest{}, confirmation))
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (p *pendingNativeProof) requireStartCut(want pendingNativeAuthority, loc *runtime.SandboxLocator) pendingNativeCut {
	p.t.Helper()
	cut := p.admitted.Load()
	if cut == nil || cut.Location.Sandbox == nil || cut.Location.Claim != claim.Token(want.Claim) ||
		cut.Location.Sandbox.PodUID != loc.PodUID || cut.Location.Sandbox.Generation != loc.Generation {
		p.t.Fatalf("the observer missed the exact pre-start eligibility cut: cut=%+v locator=%+v assignment=%+v", cut, loc, want)
	}
	p.requireAuthorized(want, cut.At, true)
	return *cut
}

func (p *pendingNativeProof) requireAuthorized(want pendingNativeAuthority, by time.Time, roleChecked bool) {
	p.t.Helper()
	p.authority.mu.Lock()
	defer p.authority.mu.Unlock()
	path := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", p.issue, want.Attempt, want.Launch)
	for _, row := range p.authority.confirmations {
		b := row.Binding
		if row.Status == http.StatusOK && row.PresentedBinding == "" && row.Path == path && row.Authenticated &&
			row.At.Before(by) && b.TeamRun == want.Team && b.BindingID == want.Binding &&
			(b.Session == "" || b.Session == want.Session) && b.AgentKey == "new-tester" && (!roleChecked || b.RoleType == "testing") {
			p.t.Logf("authenticated Dispatch accepted %s at %s before %s (binding %s, session %s, type %s)",
				path, row.At.UTC(), by.UTC(), b.BindingID, b.Session, b.RoleType)
			return
		}
	}
	p.t.Fatalf("no authenticated Dispatch eligibility decision before %s for %+v", by, want)
}

type pendingNativeRefused struct {
	location runtime.Locator
	err      error
}

func (p *pendingNativeProof) requireIneligibleBinding() {
	p.t.Helper()
	refused := testwait.Receive(p.t, "the native Sandbox launch to return a Dispatch custody conflict", p.refused)
	var conflict *dispatch.Error
	if refused.location.Sandbox == nil || !errors.As(refused.err, &conflict) || conflict.Status != http.StatusConflict ||
		conflict.Code != "RUN_REPORT_CONFLICT" || !strings.Contains(conflict.Message, "saved authority or readiness is no longer current") {
		p.t.Fatalf("the candidate did not refuse the ineligible native launch: location=%+v error=%v", refused.location, refused.err)
	}
	p.authority.mu.Lock()
	rows := slices.Clone(p.authority.confirmations)
	p.authority.mu.Unlock()
	var rejected pendingNativeConfirmation
	for _, row := range rows {
		if row.Authenticated && row.PresentedBinding == pendingNativeBadBinding && row.Status == http.StatusConflict {
			rejected = row
			break
		}
	}
	if rejected.Path == "" || rejected.Binding.BindingID == "" || rejected.Binding.BindingID == pendingNativeBadBinding {
		p.t.Fatalf("no authenticated conflict for a changed binding on the candidate's start path: %+v", rows)
	}
	if !slices.ContainsFunc(rows, func(row pendingNativeConfirmation) bool {
		return row.Authenticated && row.Status == http.StatusOK && row.PresentedBinding == "" && row.Path == rejected.Path &&
			row.At.Before(rejected.At) && row.Binding.BindingID == rejected.Binding.BindingID && row.Binding.TeamRun == rejected.Binding.TeamRun
	}) {
		p.t.Fatal("the candidate's planted refusal did not follow Dispatch's original authorization of the same assignment")
	}
	p.requireZero(refused.location.Claim, refused.location.Sandbox)
	if p.startReady.Load() != 0 {
		p.t.Fatal("the launcher was allowed to start after Dispatch refused the binding")
	}
	p.t.Logf("Dispatch refused native launch %s (original binding %s, presented binding %s) before the candidate started a process",
		rejected.Path, rejected.Binding.BindingID, rejected.PresentedBinding)
	p.observed("ineligible-launch")
}

func (p *pendingNativeProof) dispatchWake(want pendingNativeAuthority) (jetstream.Stream, *jetstream.RawStreamMsg) {
	p.t.Helper()
	ctx := p.t.Context()
	stream, err := p.r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, p.r.scratch.database)
	if err != nil {
		p.t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var event scratchEvent
	err = conn.QueryRow(ctx, `select id, seq, type, actor, payload from events where id = (
		select e.id from workflow_task_take_requests taken join events e
			on e.issue_key = taken.issue_key and e.xmin = taken.xmin
		where taken.issue_key=$1 and taken.request_id=$2::uuid and taken.attempt=$3::uuid
			and taken.task_key=$4 and taken.team_run=$5::uuid and e.type=$6 and e.payload->>'task'=$7
	)`, p.issue, want.Request, want.Attempt, want.Task, want.Team, report.TaskChangedEvent, pendingNativeTester).
		Scan(&event.ID, &event.Seq, &event.Type, &event.Actor, &event.Payload)
	if err != nil {
		p.t.Fatalf("read the wake Dispatch wrote with take request %s for attempt %s: %v", want.Request, want.Attempt, err)
	}
	subject := dispatchSubject(p.r.cfg.Project+"."+p.issue, event.Type)
	var message *jetstream.RawStreamMsg
	p.r.await("the exact Dispatch event on the scratch stream", pendingNativeWait, func() bool {
		raw, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil {
			return false
		}
		for seq := raw.Sequence; seq > 0; seq-- {
			row, err := stream.GetMsg(ctx, seq)
			if err != nil || row.Subject != subject {
				continue
			}
			var envelope struct {
				Source, Payload string
				EventID         string `json:"event_id"`
			}
			var got scratchEvent
			if json.Unmarshal(row.Data, &envelope) == nil && envelope.Source == "dispatch" && envelope.EventID == event.factID() &&
				json.Unmarshal([]byte(envelope.Payload), &got) == nil && got.ID == event.ID && got.Seq == event.Seq && got.Type == event.Type {
				message = row
				return true
			}
		}
		return false
	})
	p.t.Logf("Dispatch wake %s revision=%d stream-sequence=%d for assignment %+v", event.factID(), event.Seq, message.Sequence, want)
	return stream, message
}

func (p *pendingNativeProof) publishRepeat(message *jetstream.RawStreamMsg) uint64 {
	p.t.Helper()
	repeat := nats.NewMsg(message.Subject)
	repeat.Data = message.Data
	ack, err := p.r.js.PublishMsg(p.t.Context(), repeat)
	if err != nil || ack.Duplicate || ack.Sequence <= message.Sequence {
		p.t.Fatalf("publish the exact wake again: %+v, %v", ack, err)
	}
	return ack.Sequence
}

func (p *pendingNativeProof) consumerAck(stream jetstream.Stream) uint64 {
	p.t.Helper()
	ctx := p.t.Context()
	name := consumernames.DaemonConsumerName(p.r.cfg.Project, consumernames.DaemonDispatch)
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		p.t.Fatal(err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	return info.AckFloor.Stream
}

func (p *pendingNativeProof) daemonAck(message *jetstream.RawStreamMsg) map[string]any {
	name := consumernames.DaemonConsumerName(p.r.cfg.Project, consumernames.DaemonDispatch)
	return restartHandoffAck(p.acks.Entries(p.t), name, message.Subject, message)
}

func (p *pendingNativeProof) loseWake(want pendingNativeAuthority) {
	p.t.Helper()
	stream, message := p.dispatchWake(want)
	seq := message.Sequence
	if p.consumerAck(stream) >= seq || p.daemonAck(message) != nil {
		p.t.Fatal("the disconnected daemon already acknowledged the wake to be lost")
	}
	ctx := p.t.Context()
	if err := stream.DeleteMsg(ctx, seq); err != nil {
		p.t.Fatal(err)
	}
	if _, err := stream.GetMsg(ctx, seq); !errors.Is(err, jetstream.ErrMsgNotFound) {
		p.t.Fatalf("the deleted original wake at sequence %d is still observable: %v", seq, err)
	}
	p.t.Logf("deleted exact wake bytes at stream sequence %d while the daemon was stopped", seq)
}

func (p *pendingNativeProof) repeatWake(want pendingNativeAuthority) {
	p.t.Helper()
	stream, message := p.dispatchWake(want)
	p.r.await("the daemon to acknowledge the original Dispatch wake", pendingNativeWait, func() bool {
		return p.consumerAck(stream) >= message.Sequence && p.daemonAck(message) != nil
	})
	resume := p.pauseDispatchDelivery()
	defer resume()
	seq := p.publishRepeat(message)
	republished, err := stream.GetMsg(p.t.Context(), seq)
	if err != nil || republished.Subject != message.Subject || !bytes.Equal(republished.Data, message.Data) {
		p.t.Fatalf("read back the exact original wake at the repeat's stream sequence %d: %v", seq, err)
	}
	if p.consumerAck(stream) >= seq || p.daemonAck(republished) != nil {
		p.t.Fatal("the paused Dispatch consumer already acknowledged the publisher-only repeat")
	}
	p.observed("publisher-only-repeat")
	resume()
	p.r.await("the daemon to acknowledge the exact repeat", pendingNativeWait, func() bool {
		return p.consumerAck(stream) >= seq && p.daemonAck(republished) != nil
	})
	q := p.queue.Load()
	if q == nil {
		p.t.Fatal("the daemon did not start its native task queue")
	}
	p.r.await("the repeated reconciliation to leave no pending work for its issue", pendingNativeWait, func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.issues[p.issue] == nil
	})
	p.t.Logf("daemon acknowledgement for take request %s attempt %s binding %s: original %v repeat %v",
		want.Request, want.Attempt, want.Binding, p.daemonAck(message), p.daemonAck(republished))
}

func (p *pendingNativeProof) pauseDispatchDelivery() func() {
	p.t.Helper()
	ctx := p.t.Context()
	const stream = "ENVOY_NOTIFICATIONS"
	var paused []string
	resume := sync.OnceFunc(func() {
		for _, name := range paused {
			if _, err := p.r.js.ResumeConsumer(ctx, stream, name); err != nil {
				p.t.Errorf("resume Dispatch delivery on %s: %v", name, err)
			}
		}
	})
	for _, kind := range []consumernames.DaemonConsumerKind{consumernames.DaemonDispatch, consumernames.DaemonPrivateDispatch} {
		name := consumernames.DaemonConsumerName(p.r.cfg.Project, kind)
		if _, err := p.r.js.PauseConsumer(ctx, stream, name, time.Now().Add(2*pendingNativeWait)); err != nil {
			if kind == consumernames.DaemonPrivateDispatch && errors.Is(err, jetstream.ErrConsumerNotFound) {
				continue
			}
			resume()
			p.t.Fatalf("pause the daemon's Dispatch deliveries on %s: %v", name, err)
		}
		paused = append(paused, name)
	}
	return resume
}
