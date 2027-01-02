//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const issueCreateProductionScript = "scripts/e2e/issue-create-production-kind.sh"

const issueCreateResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 6Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
      controller: {cpu: 1, cpu_request: 250m, memory: 3Gi, memory_request: 1Gi, ephemeral_storage: 10Gi, ephemeral_storage_request: 1Gi}
    repository_cache: {resources: {cpu_request: 250m}}
`

type issueCreateInputs struct {
	host, image, kubeconfig, kubecontext                 string
	broker                                               kindBroker
	exchangeTokenFile, dispatchTokenFile                 string
	project, person, controllerPod                       string
	controlDispatch, candidateDispatch, controlNamespace string
}

func readIssueCreateInputs(t *testing.T) issueCreateInputs {
	t.Helper()
	read := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s is required by %s", name, issueCreateProductionScript)
		}
		return value
	}
	return issueCreateInputs{
		host: read("LEGION_E2E_STREAM_HOST"), image: read("LEGION_E2E_IMAGE"),
		kubeconfig: read("LEGION_E2E_KUBECONFIG"), kubecontext: read("LEGION_E2E_KUBE_CONTEXT"),
		broker:            kindBroker{URL: read("LEGION_E2E_BROKER_URL"), TokenFile: read("LEGION_E2E_BROKER_TOKEN_FILE")},
		exchangeTokenFile: read("LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE"), dispatchTokenFile: read("LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE"),
		project: read("LEGION_E2E_ISSUE_CREATE_PROJECT"), person: read("LEGION_E2E_ISSUE_CREATE_PERSON"),
		controllerPod:   read("LEGION_E2E_ISSUE_CREATE_CONTROLLER_POD"),
		controlDispatch: read("LEGION_E2E_ISSUE_CREATE_CONTROL_DISPATCH"), candidateDispatch: read("LEGION_E2E_ISSUE_CREATE_CANDIDATE_DISPATCH"),
		controlNamespace: read("LEGION_E2E_ISSUE_CREATE_CONTROL_NAMESPACE"),
	}
}

type issueCreateArm struct {
	name, dispatch, namespace string
	setting                   string
	modelFiles                []kindPodModelFile
	board                     *scratchDispatch
	front                     *issueCreateDispatchFront
	controllerOnly            bool
	selectionOnly             bool
	controllerSessionMaxAge   time.Duration
}

type issueCreateLive struct {
	r                                  *rig
	issue, evidence                    string
	architect, implementer, controller claim.Token
	front                              *issueCreateDispatchFront
	standin                            *issueCreateStandin
	client                             *kubernetes.Clientset
}

func runIssueCreate(t *testing.T, in issueCreateInputs, arm issueCreateArm, use func(*issueCreateLive)) {
	evidence := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Join(filepath.Dir(daemonLog), arm.name)
		if err := os.MkdirAll(evidence, 0o700); err != nil {
			t.Fatalf("make the %s arm's evidence directory: %v", arm.name, err)
		}
		t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
	}
	if arm.setting == "" {
		arm.setting = "on"
	}
	options := func(o *rigOptions) {
		o.project, o.dispatchBinary = in.project, arm.dispatch
		o.dispatchEnv = []string{
			"DISPATCH_AGENT_SECRETS_URL=" + in.broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + in.dispatchTokenFile,
			"DISPATCH_ISSUE_CREATE_SCOPE=" + arm.setting,
		}
	}
	var r *rig
	if arm.board == nil {
		r = startFirstMessageRig(t, issueCreateProductionScript, "Issue creation proof", options)
	} else {
		r = startRig(t, rigOptions{script: issueCreateProductionScript, model: rigModelStandin, project: in.project,
			listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener")})
		r.scratch = arm.board
	}
	controller := claim.ControllerToken(r.project)
	if pod := sandbox.SandboxName(controller); pod != in.controllerPod {
		t.Fatalf("the daemon names project %s's controller pod %s, and the broker grants issue-create to %s", r.cfg.Project, pod, in.controllerPod)
	}

	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"default_repository": burstableLiveRepository.String()}, nil)
	database, err := pgx.Connect(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch's database: %v", err)
	}
	defer database.Close(context.Background())
	if _, err := database.Exec(t.Context(), `update projects set gated_steps = array['spec'] where key = $1`, r.cfg.Project); err != nil {
		t.Fatalf("store the gated steps of %s: %v", r.cfg.Project, err)
	}
	var projects wholeList[json.RawMessage]
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v2/projects?limit=200", nil, &projects)
	row := issueCreateProject(t, projects, r.cfg.Project)
	var settings struct {
		GatedSteps     []string `json:"gated_steps"`
		ProvenSessions *bool    `json:"proven_sessions"`
	}
	if err := json.Unmarshal([]byte(row), &settings); err != nil || !slices.Equal(settings.GatedSteps, []string{"spec"}) || settings.ProvenSessions == nil || *settings.ProvenSessions {
		t.Fatalf("project %s reads %s, want gated_steps [spec] and proven_sessions false (%v)", r.cfg.Project, row, err)
	}
	r.note("the project as Dispatch reads it: %s", row)
	if _, err := personGet(scratchDispatchClient, r.scratch.base, in.person, "/api/v2/me"); err != nil {
		t.Fatalf("sign %s in to scratch Dispatch: %v", in.person, err)
	}

	var issue string
	if !arm.controllerOnly {
		issue = firstMessageIssue(t, r, "Production issue creation proof", false)
		dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	}

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, in.host, in.image, in.kubeconfig, in.kubecontext,
		firstMessagePodBroker(t, in.broker)+issueCreateResources,
		kindLivePlacement{controller: config.ControllerLaunchDaemon, namespace: arm.namespace})
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	if podConfig.ControllerLaunch != config.ControllerLaunchDaemon {
		t.Fatalf("the proof's legion.yaml loads controller %q, want %q", podConfig.ControllerLaunch, config.ControllerLaunchDaemon)
	}
	r.cfg.Runtime, r.cfg.ControllerLaunch = podConfig.Runtime, podConfig.ControllerLaunch
	r.cfg.DaemonURL = podURLForward(t, in.host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, in.host, r.front.url)
	front := arm.front
	if front == nil {
		front = serveIssueCreateDispatchFront(t, in.host, r.scratch.base, filepath.Join(evidence, "dispatch-requests.jsonl"))
		r.scratch.acceptProofsAt(front.url)
	}
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = front.url, true, ""
	r.cfg.NatsURLs = []string{podURLForward(t, in.host, r.nats.url)}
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
	ctx := testwait.Context(t)
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, in.host, sessionDSN))
	if _, err := client.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create session secret: %v", err)
	}
	t.Cleanup(func() {
		_ = client.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	leakAPI := serveLiveLeakCheck(t)

	var architect, implementer claim.Token
	switch {
	case arm.selectionOnly:
		r.seed(rigSeed{issue: issue, phase: phase.Admitted, role: claim.RoleArchitect, task: "Select the proof's plan.",
			repository: burstableLiveRepository.String(), branch: firstMessagePodRepository.branch})
		architect = r.token(issue, claim.RoleArchitect)
	case issue != "":
		r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue.",
			repository: burstableLiveRepository.String(), branch: firstMessagePodRepository.branch})
		implementer, architect = r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleArchitect)
		seedFirstMessagePlan(t, r, issue, implementer)
		seedIssueCreateArchitect(t, r, issue, architect)
	}
	serveFirstMessageGitHub(t, r, issue, firstMessagePodRepository)
	standin := serveIssueCreateStandin(t, in.host, filepath.Join(evidence, "model-requests.jsonl"))
	standin.script(controller, "controller", "", nil)
	if architect != "" {
		standin.script(architect, "architect", "", nil)
	}
	if implementer != "" {
		standin.script(implementer, "implementer", "", nil)
	}
	configureKindPodModel(t, r, client, standin.url, "issue-create", arm.modelFiles...)

	if arm.controllerSessionMaxAge > 0 {
		r.cfg.ControllerSessionMaxAge = arm.controllerSessionMaxAge
	}
	o := r.overrides()
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.environ = issueCreateDaemonIdentity(o.environment(), in.broker.URL, in.exchangeTokenFile)
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, in.host, strings.TrimPrefix(address, "tcp://"))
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
	t.Cleanup(func() { sweepIssueCreateArm(t, in, arm.namespace, evidence) })
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	use(&issueCreateLive{
		r: r, issue: issue, evidence: evidence, architect: architect, implementer: implementer,
		controller: controller, front: front, standin: standin, client: client,
	})
}

func issueCreatePods(t *testing.T, r *rig, client *kubernetes.Clientset, namespace, controllerPod string, architect, controller supervise.Claim) {
	t.Helper()
	read := func(c supervise.Claim) *corev1.Pod {
		if c.Locator == nil || c.Locator.Sandbox == nil {
			t.Errorf("%s records no pod: %+v", c.Token, c.Locator)
			return nil
		}
		at := c.Locator.Sandbox
		pod, err := client.CoreV1().Pods(at.Namespace).Get(testwait.Context(t), at.Name, metav1.GetOptions{})
		switch {
		case err != nil:
			t.Errorf("read %s's pod %s/%s: %v", c.Token, at.Namespace, at.Name, err)
			return nil
		case string(pod.UID) != at.PodUID || pod.Namespace != namespace || pod.Status.Phase != corev1.PodRunning:
			t.Errorf("%s's pod %s/%s is uid %s in phase %s, want the recorded uid %s running in %s", c.Token, pod.Namespace, pod.Name, pod.UID, pod.Status.Phase, at.PodUID, namespace)
		case pod.Spec.ServiceAccountName != kindBrokerPodAccount:
			t.Errorf("%s's pod %s runs as %q, want %q", c.Token, pod.Name, pod.Spec.ServiceAccountName, kindBrokerPodAccount)
		}
		r.note("%s is session %s in pod %s/%s (uid %s), running as %s", c.Token, c.Session, pod.Namespace, pod.Name, pod.UID, pod.Spec.ServiceAccountName)
		return pod
	}
	architectPod, controllerPodRead := read(architect), read(controller)
	if architectPod == nil || controllerPodRead == nil {
		return
	}
	if controllerPodRead.Name != controllerPod {
		t.Errorf("the controller runs in the pod %s, want %s", controllerPodRead.Name, controllerPod)
	}
	if architectPod.UID == controllerPodRead.UID || architectPod.Name == controllerPodRead.Name {
		t.Errorf("the architect and the controller share the pod %s, want two pods", architectPod.Name)
	}
}

func seedIssueCreateArchitect(t *testing.T, r *rig, issue string, token claim.Token) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("issue-create-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
		t.Fatalf("admit %s: %v", token, err)
	}
	if err := r.st.PutDelivery(ctx, token, supervise.Delivery{ID: "issue-create-" + randomSuffix(t), Task: "Run the issue-create probe.", Generation: 1,
		Phase: phase.Implementing, QueuedAt: time.Now()}); err != nil {
		t.Fatalf("queue %s's task: %v", token, err)
	}
	writePrompt(t, r.cfg, token)
}

func issueCreateDaemonIdentity(environ []string, broker, tokenFile string) []string {
	kept := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return strings.HasPrefix(entry, "AGENT_SECRETS_") })
	return append(kept, "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE="+tokenFile)
}

func issueCreateProject(t *testing.T, rows []json.RawMessage, key string) string {
	t.Helper()
	for _, row := range rows {
		var project struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(row, &project) == nil && project.Key == key {
			return string(row)
		}
	}
	t.Fatalf("GET /api/v2/projects holds no project %s", key)
	return ""
}

func sweepIssueCreateArm(t *testing.T, in issueCreateInputs, namespace, evidence string) {
	kubectl := func(args ...string) ([]byte, error) {
		return exec.CommandContext(testwait.Context(t), "kubectl", append([]string{"--kubeconfig", in.kubeconfig, "--context", in.kubecontext, "-n", namespace}, args...)...).CombinedOutput()
	}
	reads := [][]string{{"get", "sandboxes.agents.x-k8s.io,pods,pvc", "-o", "wide"}, {"get", "events", "--sort-by=.lastTimestamp"}}
	if t.Failed() {
		reads = append(reads, []string{"logs", "--all-containers", "--prefix", "--tail=-1", "-l", "legion.dev/project"})
	}
	var held bytes.Buffer
	for _, args := range reads {
		out, err := kubectl(args...)
		fmt.Fprintf(&held, "$ kubectl -n %s %s (%v)\n%s\n", namespace, strings.Join(args, " "), err, out)
	}
	if err := os.WriteFile(filepath.Join(evidence, "cluster.txt"), held.Bytes(), 0o644); err != nil {
		t.Errorf("write the arm's cluster state: %v", err)
	}
	for _, args := range [][]string{
		{"delete", "sandboxes.agents.x-k8s.io", "--all", "--wait=true", "--timeout=300s"},
		{"delete", "pods", "-l", "legion.dev/project", "--wait=true", "--timeout=300s"},
		{"delete", "pvc", "--all", "--wait=true", "--timeout=300s"},
	} {
		if out, err := kubectl(args...); err != nil {
			t.Errorf("kubectl %s in %s: %v\n%s", strings.Join(args, " "), namespace, err, out)
		}
	}
}

var issueCreateExit = regexp.MustCompile(`EXIT=(\d+)`)

func exitOf(result issueCreateStepResult) int {
	found := issueCreateExit.FindAllStringSubmatch(result.Output, -1)
	if len(found) == 0 {
		return -1
	}
	code, _ := strconv.Atoi(found[len(found)-1][1])
	return code
}

func namesIssueCreateScope(text string) bool {
	return strings.Contains(text, `scope="issue-create"`) || strings.Contains(text, "issue-create scope")
}

type issueCreateIdentity struct {
	Scopes  []string `json:"scopes"`
	Project string   `json:"project"`
	Session string   `json:"session"`
}

func issueCreateWhoami(output, session string) (issueCreateIdentity, error) {
	var caller issueCreateIdentity
	start, end := strings.Index(output, "{"), strings.LastIndex(output, "}")
	if start < 0 || end < start {
		return caller, fmt.Errorf("the call printed no JSON object")
	}
	if err := json.Unmarshal([]byte(output[start:end+1]), &caller); err != nil {
		return caller, err
	}
	if caller.Scopes == nil {
		return caller, fmt.Errorf("the answer holds no scopes array")
	}
	if session == "" || caller.Session != session {
		return caller, fmt.Errorf("whoami named session %q, want the daemon's recorded session %q", caller.Session, session)
	}
	return caller, nil
}

type issueCreateRequest struct {
	At        time.Time `json:"at"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Status    int       `json:"status"`
	Code      string    `json:"code,omitempty"`
	Challenge string    `json:"challenge,omitempty"`
	Body      string    `json:"body,omitempty"`
}

type issueCreateDispatchFront struct {
	url string

	mu      sync.Mutex
	records []issueCreateRequest
	file    *os.File
}

func serveIssueCreateDispatchFront(t *testing.T, host, target, file string) *issueCreateDispatchFront {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	f := &issueCreateDispatchFront{}
	if f.file, err = os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
		t.Fatalf("open %s: %v", file, err)
	}
	t.Cleanup(func() { _ = f.file.Close() })
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(upstream)
			request.Out.Header.Del("Accept-Encoding")
		},
		FlushInterval: -1,
		ModifyResponse: func(response *http.Response) error {
			if !strings.HasPrefix(response.Request.URL.Path, "/api/") {
				return nil
			}
			record := issueCreateRequest{At: time.Now(), Method: response.Request.Method, Path: response.Request.URL.Path, Status: response.StatusCode,
				Challenge: response.Header.Get("WWW-Authenticate")}
			if response.StatusCode >= 400 {
				body, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
				_ = response.Body.Close()
				if err != nil {
					return err
				}
				response.Body = io.NopCloser(bytes.NewReader(body))
				var refusal struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(body, &refusal)
				record.Code, record.Body = refusal.Code, string(body)
			}
			f.record(record)
			return nil
		},
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatalf("listen for the Dispatch front: %v", err)
	}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	f.url = "http://" + listener.Addr().String()
	return f
}

func (f *issueCreateDispatchFront) record(record issueCreateRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, record)
	if line, err := json.Marshal(record); err == nil {
		_, _ = f.file.Write(append(line, '\n'))
	}
}

func (f *issueCreateDispatchFront) between(from, until time.Time) []issueCreateRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []issueCreateRequest
	for _, record := range f.records {
		if !record.At.Before(from) && !record.At.After(until) {
			calls = append(calls, record)
		}
	}
	return calls
}

type issueCreateStep struct {
	id, command string
	legion      map[string]any
}

type issueCreateStepResult struct {
	Command  string    `json:"command"`
	Output   string    `json:"output"`
	IsError  bool      `json:"is_error"`
	Sent     time.Time `json:"sent"`
	Answered time.Time `json:"answered"`
}

type issueCreateScript struct {
	role  string
	after claim.Token
	steps []issueCreateStep

	results  map[string]issueCreateStepResult
	finished bool
	failure  string
}

type issueCreateStandin struct {
	url string

	mu      sync.Mutex
	seq     int
	scripts map[string]*issueCreateScript
	log     *os.File
}

func serveIssueCreateStandin(t *testing.T, host, file string) *issueCreateStandin {
	t.Helper()
	s := &issueCreateStandin{scripts: map[string]*issueCreateScript{}}
	var err error
	if s.log, err = os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
		t.Fatalf("open %s: %v", file, err)
	}
	t.Cleanup(func() { _ = s.log.Close() })
	s.url = serveRoleProfileHTTP(t, host, host, s)
	return s
}

func (s *issueCreateStandin) script(token claim.Token, role string, after claim.Token, steps []issueCreateStep) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scripts[string(token)] = &issueCreateScript{role: role, after: after, steps: steps, results: map[string]issueCreateStepResult{}}
}

func (s *issueCreateStandin) finished(token claim.Token) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	script := s.scripts[string(token)]
	return script != nil && script.finished
}

func (s *issueCreateStandin) results(token claim.Token) map[string]issueCreateStepResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	script := s.scripts[string(token)]
	if script == nil {
		return nil
	}
	if script.failure != "" {
		script.results["failure"] = issueCreateStepResult{Output: script.failure}
	}
	results := make(map[string]issueCreateStepResult, len(script.results))
	for id, result := range script.results {
		results[id] = result
	}
	return results
}

func TestIssueCreateStandinRoutesOwnRole(t *testing.T) {
	t.Parallel()

	const architect = "legion-icprobe-icprobe-1-architect"
	const controller = "legion-icprobe-controller"
	s := &issueCreateStandin{scripts: map[string]*issueCreateScript{}}
	s.script(architect, "architect", "", []issueCreateStep{{id: "icp-architect-whoami"}})
	s.script(controller, "controller", "", nil)

	for _, test := range []struct {
		name string
		msg  roleProfileMessages
		want string
	}{
		{
			name: "unregistered placement",
			msg: roleProfileMessages{System: json.RawMessage(
				"\"Legion addressing: your role topic is `notifications.role.legion-icprobe-icprobe-1-place-1`; " +
					"the architect that owns your issue is `notifications.role." + architect + "`.\"",
			)},
		},
		{
			name: "architect",
			msg: roleProfileMessages{System: json.RawMessage(
				"\"Legion addressing: your role topic is `notifications.role." + architect + "`.\"",
			)},
			want: architect,
		},
		{
			name: "controller start",
			msg: roleProfileMessages{Messages: []json.RawMessage{
				json.RawMessage(fmt.Sprintf(`{"role":"user","content":%q}`, ControllerStartMessage)),
			}},
			want: controller,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := s.launch(test.msg); got != test.want {
				t.Errorf("routed to script %q, want %q", got, test.want)
			}
		})
	}
}

func (s *issueCreateStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var m roleProfileMessages
	kind := "turn"
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		kind = "count"
	case json.Unmarshal(body, &m) != nil:
		kind = "unreadable"
	case strings.Contains(string(body), compactHandoffMarker) || strings.Contains(string(body), compactSummaryMarker):
		kind = "summary"
	case strings.Contains(string(body), roleProfileSkillHintMarker):
		kind = "hint"
	case isSideQuestion(string(body)):
		kind = "side"
	}
	model := m.Model
	if model == "" {
		model = "issue-create-model"
	}
	switch kind {
	case "count":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		s.note(kind, "", "")
		return
	case "summary":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("The session so far: the task, what was done and what is still open."))
		s.note(kind, "", "")
		return
	case "hint":
		streamAnthropicBlocks(w, model, "max_tokens", anthropicText(""))
		s.note(kind, "", "")
		return
	case "side":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("PROCEEDING"))
		s.note(kind, "", "")
		return
	}
	token := s.launch(m)
	step, call := s.next(token, m)
	if call == "" {
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("The issue-create probe's turn is done."))
		s.note(kind, token, "")
		return
	}
	args := step.legion
	if args == nil {
		args = map[string]any{"i": "Running the issue-create probe", "command": step.command + `; echo "EXIT=$?"`}
	}
	streamAnthropicBlocks(w, model, "tool_use", anthropicToolUse(step.id, call, args))
	s.note(kind, token, step.id)
}

func (s *issueCreateStandin) launch(m roleProfileMessages) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	const ownRoleTopic = "Legion addressing: your role topic is `" + notify.RoleTopicPrefix
	if _, rest, found := strings.Cut(m.systemText(), ownRoleTopic); found {
		token, _, quoted := strings.Cut(rest, "`")
		if _, scripted := s.scripts[token]; quoted && scripted {
			return token
		}
		return ""
	}
	if !strings.Contains(m.userText(), ControllerStartMessage) {
		return ""
	}
	for token := range s.scripts {
		if claim.Token(token).IsController() {
			return token
		}
	}
	return ""
}

func (s *issueCreateStandin) next(token string, m roleProfileMessages) (issueCreateStep, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	script := s.scripts[token]
	if script == nil || script.finished || len(m.Tools) == 0 {
		return issueCreateStep{}, ""
	}
	for _, step := range script.steps {
		text, isError, has := m.toolResult(step.id)
		if has {
			result := script.results[step.id]
			if result.Answered.IsZero() {
				result.Output, result.IsError, result.Answered = text, isError, time.Now()
				script.results[step.id] = result
			}
			continue
		}
		if waiting := s.scripts[string(script.after)]; waiting != nil && !waiting.finished {
			return issueCreateStep{}, ""
		}
		names := m.toolNames()
		want := "bash"
		if step.legion != nil {
			want = "legion"
		}
		at := slices.IndexFunc(names, func(name string) bool { return strings.TrimLeft(name, "_") == want })
		if at < 0 {
			script.failure = fmt.Sprintf("the %s's request offers no %s tool: %v", script.role, want, names)
			script.finished = true
			return issueCreateStep{}, ""
		}
		result := script.results[step.id]
		if result.Sent.IsZero() {
			result.Command, result.Sent = step.command, time.Now()
			script.results[step.id] = result
		}
		return step, names[at]
	}
	script.finished = true
	return issueCreateStep{}, ""
}

func (s *issueCreateStandin) note(kind, token, step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	line, _ := json.Marshal(map[string]any{"seq": s.seq, "at": time.Now(), "kind": kind, "launch": token, "call": step})
	_, _ = s.log.Write(append(line, '\n'))
}
