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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

// issueCreateResources lets the issue pod, both controllers and their repository caches fit on
// the same hosted kind node. Each cache serves only the small proof repository.
const issueCreateResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 6Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
      controller: {cpu: 1, cpu_request: 250m, memory: 3Gi, memory_request: 1Gi, ephemeral_storage: 10Gi, ephemeral_storage_request: 1Gi}
    repository_cache: {resources: {cpu_request: 250m}}
`

// issueCreateInputs is what the script hands the driver.
type issueCreateInputs struct {
	host, image, kubeconfig, kubecontext string
	broker                               kindBroker
	// exchangeTokenFile is the daemon's own exchange identity, a token of its account for the
	// exchange audience bound to a pod of that account; dispatchTokenFile is Dispatch's own token
	// for the broker's introspection.
	exchangeTokenFile, dispatchTokenFile string
	// project is the project the broker's exchange entries name, person the person they act for,
	// and controllerPod the pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names.
	project, person, controllerPod string
	// The two arms' Dispatch builds and the namespace the control's pods run in.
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

// issueCreateArm is one arm of the run: its name, its Dispatch build and the namespace its pods run
// in, each arm its own, so the control's pods and names leave the candidate's alone.
type issueCreateArm struct {
	name, dispatch, namespace string
	setting                   string
	modelFiles                []kindPodModelFile
	board                     *scratchDispatch
	front                     *issueCreateDispatchFront
	controllerOnly            bool
	selectionOnly             bool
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
		// Reuse A's listener build rather than compiling after the proof has written evidence.
		r = startRig(t, rigOptions{script: issueCreateProductionScript, model: rigModelStandin, project: in.project,
			listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener")})
		r.scratch = arm.board
	}
	controller := claim.ControllerToken(r.project)
	if pod := sandbox.SandboxName(controller); pod != in.controllerPod {
		t.Fatalf("the daemon names project %s's controller pod %s, and the broker grants issue-create to %s", r.cfg.Project, pod, in.controllerPod)
	}

	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": burstableLiveRepository.String()}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/gated-steps", map[string]any{"steps": []string{"spec"}}, nil)
	var projects json.RawMessage
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/projects", nil, &projects)
	row := issueCreateProject(t, projects, r.cfg.Project)
	var settings struct {
		GatedSteps     []string `json:"gated_steps"`
		ProvenSessions *bool    `json:"proven_sessions"`
	}
	if err := json.Unmarshal([]byte(row), &settings); err != nil || !slices.Equal(settings.GatedSteps, []string{"spec"}) || settings.ProvenSessions == nil || *settings.ProvenSessions {
		t.Fatalf("project %s reads %s, want gated_steps [spec] and proven_sessions false (%v)", r.cfg.Project, row, err)
	}
	r.note("the project as Dispatch reads it: %s", row)
	// Dispatch must recognize the person the broker's pod credentials act for.
	if _, err := personGet(scratchDispatchClient, r.scratch.base, in.person, "/api/v1/whoami"); err != nil {
		t.Fatalf("sign %s in to scratch Dispatch: %v", in.person, err)
	}

	var issue string
	if !arm.controllerOnly {
		issue = firstMessageIssue(t, r, "Production issue creation proof", false)
		dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	}

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, in.host, in.image, in.kubeconfig, in.kubecontext,
		kindBrokerMembers(t, in.broker, map[string]any{})+issueCreateResources,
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
	// The daemon and every pod call Dispatch through a front that records each answer's status and
	// code; under Kubernetes no launch carries a Dispatch token, so the panes' bearer file has no
	// reader, and the loader refuses it.
	front := arm.front
	if front == nil {
		front = serveIssueCreateDispatchFront(t, in.host, r.scratch.base, filepath.Join(evidence, "dispatch-requests.jsonl"))
		// The daemon and each role sign each Dispatch request for the front's origin, which Dispatch
		// refuses unless DISPATCH_PROOF_ORIGINS names it.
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
		seedFirstMessagePod(t, r, issue)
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
	// Register even launches with no probe steps so ownTopic does not attribute their turns to their owner.
	if implementer != "" {
		standin.script(implementer, "implementer", "", nil)
	}
	configureKindPodModel(t, r, client, standin.url, "issue-create", arm.modelFiles...)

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
	// Registered before the daemon starts, so it runs once the daemon has stopped.
	t.Cleanup(func() { sweepIssueCreateArm(t, in, arm.namespace, evidence) })
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	use(&issueCreateLive{
		r: r, issue: issue, evidence: evidence, architect: architect, implementer: implementer,
		controller: controller, front: front, standin: standin, client: client,
	})
}

// issueCreatePods reads the architect's and the controller's pods by the locators their claims
// record, while both run, and fails t unless they are two pods of namespace, each the one its
// locator names, the controller's named controllerPod, and both running as the worker account
// (kindBrokerPodAccount): the one account BROKER_EXCHANGE_ISSUE_CREATE_PODS narrows to one pod.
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

// seedIssueCreateArchitect records the architect of issue's tree mid-launch, with its task queued,
// so the daemon's boot launches it in the issue's pod as it launches the seeded implementer.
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

// issueCreateDaemonIdentity is environ with the daemon's own identity at the real broker: its
// account's exchange token, bound to a pod of that account, which it trades for its own Dispatch
// token as a daemon pod does (daemonBrokerClient), each name replacing one environ already sets.
func issueCreateDaemonIdentity(environ []string, broker, tokenFile string) []string {
	kept := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool { return strings.HasPrefix(entry, "AGENT_SECRETS_") })
	return append(kept, "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE="+tokenFile)
}

// issueCreateProject is project key's row of GET /api/v1/projects, as Dispatch wrote it.
func issueCreateProject(t *testing.T, answer json.RawMessage, key string) string {
	t.Helper()
	var rows []json.RawMessage
	if json.Unmarshal(answer, &rows) != nil {
		var wrapped struct {
			Projects []json.RawMessage `json:"projects"`
		}
		if err := json.Unmarshal(answer, &wrapped); err != nil {
			t.Fatalf("read GET /api/v1/projects: %v", err)
		}
		rows = wrapped.Projects
	}
	for _, row := range rows {
		var project struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(row, &project) == nil && project.Key == key {
			return string(row)
		}
	}
	t.Fatalf("GET /api/v1/projects holds no project %s", key)
	return ""
}

// sweepIssueCreateArm writes what the arm's namespace holds to its evidence, with every pod's log
// where the arm failed, then removes the arm's Sandboxes, its pods and its volume claims, so the
// next arm starts on a node that holds none of them, and says what it could not remove.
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

// exitOf is the exit status the step's command printed last, -1 where it printed none.
func exitOf(result issueCreateStepResult) int {
	found := issueCreateExit.FindAllStringSubmatch(result.Output, -1)
	if len(found) == 0 {
		return -1
	}
	code, _ := strconv.Atoi(found[len(found)-1][1])
	return code
}

// namesIssueCreateScope reports whether text names the issue-create scope as Dispatch's refusal
// does: in its challenge (scope="issue-create") or its message (the issue-create scope). The probe's
// title holds the word issue-create too, so the word alone shows nothing.
func namesIssueCreateScope(text string) bool {
	return strings.Contains(text, `scope="issue-create"`) || strings.Contains(text, "issue-create scope")
}

type issueCreateIdentity struct {
	Scopes  []string `json:"scopes"`
	Project string   `json:"project"`
	Session string   `json:"session"`
}

// issueCreateWhoami checks the identity printed by `dispatch api --path /api/v1/whoami` against
// the launch the daemon recorded. A missing scopes array is not evidence of an unscoped session.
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

// issueCreateRequest is what the front recorded of one call: when it answered, the method and path,
// the status, and for a refusal the code, the challenge and the body Dispatch sent. It records no
// request header or body, so no credential.
type issueCreateRequest struct {
	At        time.Time `json:"at"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Status    int       `json:"status"`
	Code      string    `json:"code,omitempty"`
	Challenge string    `json:"challenge,omitempty"`
	Body      string    `json:"body,omitempty"`
}

// issueCreateDispatchFront is a reverse proxy in front of scratch Dispatch, served at host, which
// records every /api/ call it answers to its file as one JSON line each.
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
		Rewrite:       func(request *httputil.ProxyRequest) { request.SetURL(upstream) },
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

// between is every call the front answered from from to until.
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

// issueCreateStepResult is what the call printed, whether the host marked it an error, when the
// stand-in sent the call and when the request carrying its result arrived.
type issueCreateStepResult struct {
	Command  string    `json:"command"`
	Output   string    `json:"output"`
	IsError  bool      `json:"is_error"`
	Sent     time.Time `json:"sent"`
	Answered time.Time `json:"answered"`
}

// issueCreateScript is the calls one launch's turns make, one per turn, in order, each command
// followed by its exit status, then a turn that ends.
type issueCreateScript struct {
	role  string
	after claim.Token
	steps []issueCreateStep

	results  map[string]issueCreateStepResult
	finished bool
	failure  string
}

// issueCreateStandin is the one model endpoint every pod of an arm reaches. It attributes each
// Messages request to its launch (launch), answers that launch's turns with its script's next
// call, and every other request with a turn that ends.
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

// script gives token's launch its calls, the first after the launch after has finished its own
// where after is set: a turn of token's before then ends with no call.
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

func (s *issueCreateStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		// Oh My Pi lists a provider's models with a GET.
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

// launch is the launch m is from: the one whose own role topic its system prompt names first
// (ownTopic), and otherwise the project's controller where m's conversation holds the start
// message the daemon gives each controller it launches as its session's first turn
// (ControllerStartMessage). The controller's addressing names no role topic of its own
// (controllerSpawnSpec), and no other launch is sent that message.
func (s *issueCreateStandin) launch(m roleProfileMessages) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token := ownTopic(m.systemText(), func(token string) bool { _, ok := s.scripts[token]; return ok }); token != "" {
		return token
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

// next reads the results of token's script that m carries and answers its next call: the step and
// the tool it calls, "" where the script has no call left, the request offers no shell tool, or
// the script waits on another launch that has not finished its own.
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

// note writes one line of what the stand-in answered: no body, so no prompt or credential.
func (s *issueCreateStandin) note(kind, token, step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	line, _ := json.Marshal(map[string]any{"seq": s.seq, "at": time.Now(), "kind": kind, "launch": token, "call": step})
	_, _ = s.log.Write(append(line, '\n'))
}
