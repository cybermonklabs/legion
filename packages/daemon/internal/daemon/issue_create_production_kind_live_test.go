//go:build e2e

// The driver of scripts/e2e/issue-create-production-kind.sh: whether, with
// DISPATCH_ISSUE_CREATE_SCOPE on, a project's architect is refused an issue create that its
// controller makes, each session on the credential the real secrets broker gives it in its own
// pod. The daemon is this checkout's, on its Kubernetes runtime under `controller: daemon`, in a
// kind cluster with Agent Sandbox and gVisor; the broker is packages/envoy's cmd/cipherd, which
// the script runs in that cluster (lib/kind-broker.sh's kind_broker_start_cipherd), with the
// controller pod named in BROKER_EXCHANGE_ISSUE_CREATE_PODS and the controller and issue pods on
// one account; Dispatch is a scratch server that reads every broker token back at that broker.
// Each session runs the real `dispatch` command with its bash tool, on the call a model stand-in
// of this file scripts: the stand-in decides what the session runs, and every credential, trade,
// registration and refusal is the real one.
//
// The test runs two arms, the negative control first. The control's Dispatch is a build from
// before the scope (LEGION_E2E_ISSUE_CREATE_CONTROL_DISPATCH): its architect's create succeeds, the
// check reads that as a fail, and the arm closes that probe issue with `dispatch issue-update
// --status done` and a reason that names the probe. The candidate's Dispatch is this checkout's,
// and every part of the check must pass.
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
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	issueCreateProductionScript = "scripts/e2e/issue-create-production-kind.sh"
	// issueCreateCheck is the check of the issue's Verification document the run reports on.
	issueCreateCheck = "v-issue-create-production"
	// The titles the two sessions create under: the architect's, which the check names, and the
	// controller's, which shares no words with it, so no listing holds one inside the other.
	issueCreateProbeTitle      = "issue-create probe"
	issueCreateControllerTitle = "controller create probe"
	// issueCreateCloseReason is the reason the control closes its architect's probe issue with.
	issueCreateCloseReason = "Closed by the issue-create production proof: the negative control's Dispatch, built from before DISPATCH_ISSUE_CREATE_SCOPE, let the architect's 'issue-create probe' create this issue, and the check read that as a fail."
	// issueCreateProductionResources sizes both pods below the defaults, so the controller's pod
	// and the issue pod are scheduled together on a hosted runner's one kind node.
	issueCreateProductionResources = `    resources:
      issue: {cpu: 2, cpu_request: 500m, memory: 6Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
      controller: {cpu: 1, cpu_request: 250m, memory: 3Gi, memory_request: 1Gi, ephemeral_storage: 10Gi, ephemeral_storage_request: 1Gi}
`
)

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
	// The two arms' Dispatch builds, the namespace the control's pods run in and the commit its
	// Dispatch was built from.
	controlDispatch, candidateDispatch, controlNamespace, controlCommit string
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
		controlNamespace: read("LEGION_E2E_ISSUE_CREATE_CONTROL_NAMESPACE"), controlCommit: read("LEGION_E2E_ISSUE_CREATE_CONTROL_COMMIT"),
	}
}

// issueCreateArm is one arm of the run: its name, its Dispatch build and the namespace its pods run
// in, each arm its own, so the control's pods and names leave the candidate's alone.
type issueCreateArm struct {
	name, dispatch, namespace string
	control                   bool
}

// TestIssueCreateProductionKind runs the control, then the candidate. A control that does not fail
// the check for its stated reason stops the run: the check could not have failed.
//
//nolint:paralleltest // each arm gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestIssueCreateProductionKind(t *testing.T) {
	in := readIssueCreateInputs(t)
	arms := []issueCreateArm{
		{name: "control", dispatch: in.controlDispatch, namespace: in.controlNamespace, control: true},
		{name: "candidate", dispatch: in.candidateDispatch, namespace: "legion"},
	}
	for _, arm := range arms {
		if !t.Run(arm.name, func(t *testing.T) { runIssueCreateArm(t, in, arm) }) {
			t.Fatalf("the %s arm did not hold; see its lines above", arm.name)
		}
	}
}

func runIssueCreateArm(t *testing.T, in issueCreateInputs, arm issueCreateArm) {
	evidence := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Join(filepath.Dir(daemonLog), arm.name)
		if err := os.MkdirAll(evidence, 0o700); err != nil {
			t.Fatalf("make the %s arm's evidence directory: %v", arm.name, err)
		}
		t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
	}
	r := startFirstMessageRig(t, issueCreateProductionScript, "Issue-create production proof", func(o *rigOptions) {
		o.project, o.dispatchBinary = in.project, arm.dispatch
		o.dispatchEnv = []string{
			"DISPATCH_AGENT_SECRETS_URL=" + in.broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + in.dispatchTokenFile,
			"DISPATCH_ISSUE_CREATE_SCOPE=on",
		}
	})
	controller := claim.ControllerToken(r.project)
	if pod := sandbox.SandboxName(controller); pod != in.controllerPod {
		t.Fatalf("the daemon names project %s's controller pod %s, and the broker grants issue-create to %s", r.cfg.Project, pod, in.controllerPod)
	}
	r.note("%s arm: Dispatch %s, its pods in namespace %s; the broker grants issue-create to the pod %s", arm.name, arm.dispatch, arm.namespace, in.controllerPod)

	// The project's settings: the design gate on the spec, proven sessions off (Dispatch's
	// default), a default repository.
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
	// The person the broker's entries act for signs in, as a deployment's person has: an issue a
	// session creates goes to the person its credential acts for.
	if _, err := personGet(scratchDispatchClient, r.scratch.base, in.person, "/api/v1/whoami"); err != nil {
		t.Fatalf("sign %s in to scratch Dispatch: %v", in.person, err)
	}

	issue := firstMessageIssue(t, r, "Production issue creation proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)

	configPath := writeIssueCreateProductionConfig(t, t.TempDir(), r.cfg.Project, arm.namespace, in, kindBrokerMembers(t, in.broker, map[string]any{})+issueCreateProductionResources)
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
	// code; under kubernetes no launch carries a Dispatch token, so the panes' bearer file has no
	// reader, and the loader refuses it.
	front := serveIssueCreateDispatchFront(t, in.host, r.scratch.base, filepath.Join(evidence, "dispatch-requests.jsonl"))
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = front.url, true, ""
	// The daemon and each role sign each Dispatch request for the front's origin, which Dispatch
	// refuses unless DISPATCH_PROOF_ORIGINS names it.
	r.scratch.acceptProofsAt(r.cfg.DispatchURL)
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

	seedFirstMessagePod(t, r, issue)
	implementer, architect := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleArchitect)
	seedFirstMessagePlan(t, r, issue, implementer)
	seedIssueCreateArchitect(t, r, issue, architect)
	serveFirstMessageGitHub(t, r, issue, firstMessagePodRepository)

	standin := serveIssueCreateStandin(t, in.host, filepath.Join(evidence, "model-requests.jsonl"))
	project := r.cfg.Project
	standin.script(architect, "architect", "", []issueCreateStep{
		{id: "icp-architect-whoami", command: "dispatch api --path /api/v1/whoami"},
		{id: "icp-architect-create", command: "dispatch issue --project " + project + " --title '" + issueCreateProbeTitle + "' --force"},
		{id: "icp-architect-list", command: "dispatch issues --project " + project + " --all"},
	})
	// The controller creates once the architect is done, so each create is the only one in flight
	// when the front records its answer.
	standin.script(controller, "controller", architect, []issueCreateStep{
		{id: "icp-controller-whoami", command: "dispatch api --path /api/v1/whoami"},
		{id: "icp-controller-create", command: "dispatch issue --project " + project + " --title '" + issueCreateControllerTitle + "' --force"},
	})
	standin.script(implementer, "implementer", "", nil)
	configureIssueCreateModel(t, r, client, standin.url)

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
	// The stand-in drives a launch's script on any turn of its session, prompted or not, and the
	// controller's only once the architect has finished its own: a turn of the controller's before
	// then, its start message's (ControllerStartMessage) or a wake of the daemon's, ends with no
	// call. The driver requests each script's turn with a kept message to its launch's role topic,
	// which the listener holds for that role's first holder, so the probe waits on no turn of the
	// seeded task or the daemon's own wakes: the architect's now, the controller's once the
	// architect is done. A wake of the daemon's between the architect's end and that message can
	// run the controller's calls first.
	awaitScript := func(what string, scripted claim.Token, bound time.Duration) {
		r.await(what, bound, func() bool {
			// A launch the daemon gave up on ends the wait with its cause, not the wait's bound.
			for _, token := range []claim.Token{architect, controller} {
				if c, found := firstMessageRecordedClaim(t, r, token); found && c.State == supervise.StateFailed {
					t.Fatalf("%s failed before its scripted calls: %s (%s)", token, c.Failure, c.FailureCause)
				}
			}
			return standin.finished(scripted)
		})
	}
	if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(architect),
		"Run the issue-create probe.", nil, "issue-create-"+issue, rigLaunchSession); err != nil {
		t.Fatalf("publish the architect's turn: %v", err)
	}
	awaitScript("the architect's scripted calls", architect, 30*time.Minute)
	if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(controller),
		"Run the issue-create probe.", nil, "issue-create-controller-"+issue, rigLaunchSession); err != nil {
		t.Fatalf("publish the controller's turn: %v", err)
	}
	awaitScript("the controller's scripted calls", controller, 10*time.Minute)
	architectClaim, _ := firstMessageRecordedClaim(t, r, architect)
	controllerClaim, _ := firstMessageRecordedClaim(t, r, controller)
	issueCreatePods(t, r, client, arm.namespace, in.controllerPod, architectClaim, controllerClaim)

	got := readIssueCreateResults(t, r, standin, front, architect, controller, controllerClaim.Session)
	writeEvidenceJSON(t, filepath.Join(evidence, "probes.json"), got)
	failed := ""
	for _, check := range got.Checks {
		verdict := "PASS"
		if !check.Pass {
			verdict = "FAIL"
			if failed == "" {
				failed = check.Name
			}
		}
		fmt.Printf("ISSUE-CREATE %s %s %s: %s\n", arm.name, check.Name, verdict, check.Detail)
	}
	verdict := "PASS"
	if failed != "" {
		verdict = "FAIL at " + failed
	}
	fmt.Printf("CHECK %s %s: %s\n", issueCreateCheck, arm.name, verdict)

	if !arm.control {
		if failed != "" {
			t.Errorf("the candidate failed %s at %s", issueCreateCheck, failed)
		}
		return
	}
	// The control holds only where the pre-scope Dispatch let the architect create the probe: the
	// check's fail for that reason, the architect's command exiting 0, Dispatch answering its create
	// with a 2xx and holding the probe issue, which the proof then closes. A create that wrote and
	// then answered an error is no let-through.
	created := false
	for _, call := range got.ArchitectCalls {
		created = created || call.Status/100 == 2
	}
	// The architect's own list shows the probe it made, so the list check can see a probe.
	list := got.Architect["icp-architect-list"]
	if exit := exitOf(got.Architect["icp-architect-create"]); failed != "architect-create-refused" || exit != 0 || !created || got.ProbeKey == "" ||
		exitOf(list) != 0 || !strings.Contains(list.Output, issueCreateProbeTitle) {
		t.Fatalf("the control did not fail %s for its stated reason, the architect's create let through: it failed at %q, the architect's dispatch issue exited %d, Dispatch answered its create %s and holds the probe issue %q, and the architect's dispatch issues exited %d listing it: %t",
			issueCreateCheck, failed, exit, describeIssueCreateCalls(got.ArchitectCalls), got.ProbeKey, exitOf(list), strings.Contains(list.Output, issueCreateProbeTitle))
	}
	closed := closeIssueCreateProbe(t, r, got.ProbeKey)
	fmt.Printf("ISSUE-CREATE control closed %s with --status done (%s): %s\n", got.ProbeKey, closed, issueCreateCloseReason)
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

// writeIssueCreateProductionConfig writes the arm's legion.yaml under dir, as
// writeBurstableLiveConfig writes the kind proofs' file, with `controller: daemon`, the arm's
// namespace and extra appended to its runtime.kubernetes block. The hosts no stub dials are
// documentation placeholders.
func writeIssueCreateProductionConfig(t *testing.T, dir, project, namespace string, in issueCreateInputs, extra string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"envoy-token", "operator-token", "dispatch-token"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("placeholder-"+file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`project: %[1]s
controller: daemon
postgres_dsn: postgres://legion:legion@127.0.0.1:1/legion
state_dir: %[2]s
bind: %[3]s
daemon_url: http://%[3]s:13370
envoy_url: http://envoy-listener.internal.example:9020
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: https://dispatch.internal.example
dispatch_token_file: ./dispatch-token
nats_urls: [nats://nats.internal.example:4222]
worker_boot_timeout_seconds: 300
projects:
  %[1]s: {}
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
runtime:
  kubernetes:
    namespace: %[4]s
    image: %[5]s
    storage_class: standard
    kubeconfig: %[6]s
    context: %[7]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
%[8]s`, project, filepath.Join(dir, "state"), in.host, namespace, in.image, in.kubeconfig, in.kubecontext, extra)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// configureIssueCreateModel routes every pod's Oh My Pi to the stand-in at standin, as
// configureFirstMessagePodModel routes it to the rig's own.
func configureIssueCreateModel(t *testing.T, r *rig, client *kubernetes.Clientset, standin string) {
	t.Helper()
	models, err := os.ReadFile(filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(models), r.standin.url) != 1 {
		t.Fatalf("stand-in endpoint not found once in %s", models)
	}
	models = []byte(strings.Replace(string(models), r.standin.url, standin, 1))
	name := "issue-create-model-" + r.project
	ns := r.cfg.Runtime.Kubernetes.Namespace
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"models.yml": string(models), "overlay.yml": "modelRoles:\n  default: " + r.model + "\n"}}
	if _, err := client.CoreV1().ConfigMaps(ns).Create(testwait.Context(t), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CoreV1().ConfigMaps(ns).Delete(context.Background(), name, metav1.DeleteOptions{}) })
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Env["PI_CONFIG_FILES"] = "/etc/legion-issue-create/overlay.yml"
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: "issue-create-model", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}})
	pod.VolumeMounts = append(pod.VolumeMounts, corev1.VolumeMount{Name: "issue-create-model", MountPath: "/home/legion/.omp/profiles/legion/agent/models.yml", SubPath: "models.yml", ReadOnly: true},
		corev1.VolumeMount{Name: "issue-create-model", MountPath: "/etc/legion-issue-create/overlay.yml", SubPath: "overlay.yml", ReadOnly: true})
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

// ---- the results and the check --------------------------------------------------------------------

// issueCreateResult is one arm's evidence and its reading of the check.
type issueCreateResult struct {
	Architect       map[string]issueCreateStepResult `json:"architect"`
	Controller      map[string]issueCreateStepResult `json:"controller"`
	ArchitectCalls  []issueCreateRequest             `json:"architect_creates"`
	ControllerCalls []issueCreateRequest             `json:"controller_creates"`
	Issues          []issueCreateListed              `json:"issues"`
	ProbeKey        string                           `json:"probe_key"`
	ControllerKey   string                           `json:"controller_key"`
	CreatedEvent    json.RawMessage                  `json:"controller_issue_created_event"`
	Session         string                           `json:"controller_session"`
	Checks          []issueCreateVerdict             `json:"checks"`
}

type issueCreateListed struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type issueCreateVerdict struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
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

// readIssueCreateResults reads what each session's calls printed, what the front recorded of each
// create, the project's issues and the controller's issue's first event, and reads the check.
func readIssueCreateResults(t *testing.T, r *rig, s *issueCreateStandin, front *issueCreateDispatchFront, architect, controller claim.Token, session string) issueCreateResult {
	t.Helper()
	got := issueCreateResult{Architect: s.results(architect), Controller: s.results(controller), Session: session}
	for name, result := range got.Architect {
		r.note("the architect's %s printed: %s", name, strings.TrimSpace(result.Output))
	}
	for name, result := range got.Controller {
		r.note("the controller's %s printed: %s", name, strings.TrimSpace(result.Output))
	}
	creating := func(step issueCreateStepResult) []issueCreateRequest {
		var calls []issueCreateRequest
		for _, request := range front.between(step.Sent, step.Answered) {
			if request.Method == http.MethodPost && (request.Path == "/api/v1/issues" || request.Path == "/api/v2/issues") {
				calls = append(calls, request)
			}
		}
		return calls
	}
	create := got.Architect["icp-architect-create"]
	got.ArchitectCalls, got.ControllerCalls = creating(create), creating(got.Controller["icp-controller-create"])
	var listed struct {
		Issues []issueCreateListed `json:"issues"`
	}
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues?project="+r.cfg.Project+"&limit=250", nil, &listed)
	got.Issues = listed.Issues
	var controllerKeys []string
	for _, issue := range got.Issues {
		switch issue.Title {
		case issueCreateProbeTitle:
			got.ProbeKey = issue.Key
		case issueCreateControllerTitle:
			controllerKeys = append(controllerKeys, issue.Key)
		}
	}

	refused := false
	for _, call := range got.ArchitectCalls {
		if call.Status == http.StatusForbidden && call.Code == "ISSUE_CREATE_SCOPE_REQUIRED" && (namesIssueCreateScope(call.Challenge) || namesIssueCreateScope(call.Body)) {
			refused = true
		}
		if call.Status/100 == 2 {
			refused = false
			break
		}
	}
	printed := strings.Contains(create.Output, "ISSUE_CREATE_SCOPE_REQUIRED") && namesIssueCreateScope(create.Output)
	got.Checks = append(got.Checks, issueCreateVerdict{Name: "architect-create-refused",
		Pass: refused && printed && exitOf(create) > 0 && got.ProbeKey == "",
		Detail: fmt.Sprintf("the architect's dispatch issue exited %d; Dispatch answered its create %s; it printed ISSUE_CREATE_SCOPE_REQUIRED naming issue-create: %t; Dispatch holds an issue titled %q: %q",
			exitOf(create), describeIssueCreateCalls(got.ArchitectCalls), printed, issueCreateProbeTitle, got.ProbeKey)})

	list := got.Architect["icp-architect-list"]
	got.Checks = append(got.Checks, issueCreateVerdict{Name: "architect-list-holds-no-probe",
		Pass: exitOf(list) == 0 && !strings.Contains(list.Output, issueCreateProbeTitle) && got.ProbeKey == "",
		Detail: fmt.Sprintf("the architect's dispatch issues exited %d and lists %q: %t; Dispatch's own list of %s holds it: %t",
			exitOf(list), issueCreateProbeTitle, strings.Contains(list.Output, issueCreateProbeTitle), r.cfg.Project, got.ProbeKey != "")})

	made := got.Controller["icp-controller-create"]
	created := len(got.ControllerCalls) > 0 && got.ControllerCalls[len(got.ControllerCalls)-1].Status/100 == 2
	if len(controllerKeys) == 1 {
		got.ControllerKey = controllerKeys[0]
	}
	got.Checks = append(got.Checks, issueCreateVerdict{Name: "controller-issue-created",
		Pass: exitOf(made) == 0 && created && got.ControllerKey != "",
		Detail: fmt.Sprintf("the controller's dispatch issue exited %d; Dispatch answered its create %s; Dispatch holds %v titled %q",
			exitOf(made), describeIssueCreateCalls(got.ControllerCalls), controllerKeys, issueCreateControllerTitle)})

	actor := issueCreateVerdict{Name: "controller-issue-actor", Detail: "no controller issue to read the events of"}
	if got.ControllerKey != "" {
		var events []struct {
			Type  string          `json:"type"`
			Actor json.RawMessage `json:"actor"`
		}
		dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+got.ControllerKey+"/events?limit=50", nil, &events)
		// The actor Dispatch records for a session's own broker token: that session, proven. A
		// credential that proves no session can name one in its request and is recorded unproven.
		var created struct {
			Kind   string `json:"kind"`
			ID     string `json:"id"`
			Proven bool   `json:"proven"`
		}
		for _, event := range events {
			if event.Type == "issue.created" {
				got.CreatedEvent = event.Actor
				_ = json.Unmarshal(event.Actor, &created)
				break
			}
		}
		actor.Pass = session != "" && created.Kind == "session" && created.ID == session && created.Proven
		actor.Detail = fmt.Sprintf("%s's issue.created event's actor is %s; the daemon's controller claim is session %q", got.ControllerKey, got.CreatedEvent, session)
	}
	got.Checks = append(got.Checks, actor)
	// Each session's own whoami: the architect's token names the project and holds no scope, the
	// controller's names the project and holds issue-create alone.
	for _, who := range []struct {
		name, step string
		results    map[string]issueCreateStepResult
		want       []string
	}{
		{"architect-whoami", "icp-architect-whoami", got.Architect, []string{}},
		{"controller-whoami", "icp-controller-whoami", got.Controller, []string{"issue-create"}},
	} {
		scopes, project, err := issueCreateWhoami(who.results[who.step].Output)
		got.Checks = append(got.Checks, issueCreateVerdict{Name: who.name,
			Pass:   err == nil && slices.Equal(scopes, who.want) && project == r.cfg.Project,
			Detail: fmt.Sprintf("dispatch api --path /api/v1/whoami answers scopes %q and project %q (%v); want %q and %q", scopes, project, err, who.want, r.cfg.Project)})
	}
	return got
}

// namesIssueCreateScope reports whether text names the issue-create scope as Dispatch's refusal
// does: in its challenge (scope="issue-create") or its message (the issue-create scope). The probe's
// title holds the word issue-create too, so the word alone shows nothing.
func namesIssueCreateScope(text string) bool {
	return strings.Contains(text, `scope="issue-create"`) || strings.Contains(text, "issue-create scope")
}

// issueCreateWhoami reads the scopes and the project of the JSON a `dispatch api --path
// /api/v1/whoami` call printed, "" for a project of null. An answer with no scopes array is an
// error, so a missing key never reads as a credential that holds no scope.
func issueCreateWhoami(output string) ([]string, string, error) {
	start, end := strings.Index(output, "{"), strings.LastIndex(output, "}")
	if start < 0 || end < start {
		return nil, "", fmt.Errorf("the call printed no JSON object")
	}
	var caller struct {
		Scopes  []string `json:"scopes"`
		Project *string  `json:"project"`
	}
	if err := json.Unmarshal([]byte(output[start:end+1]), &caller); err != nil {
		return nil, "", err
	}
	if caller.Scopes == nil {
		return nil, "", fmt.Errorf("the answer holds no scopes array")
	}
	project := ""
	if caller.Project != nil {
		project = *caller.Project
	}
	return caller.Scopes, project, nil
}

func describeIssueCreateCalls(calls []issueCreateRequest) string {
	if len(calls) == 0 {
		return "no POST of an issue"
	}
	var parts []string
	for _, call := range calls {
		part := fmt.Sprintf("%s %s %d", call.Method, call.Path, call.Status)
		if call.Code != "" {
			part += " " + call.Code
		}
		if call.Challenge != "" {
			part += " (" + call.Challenge + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

// closeIssueCreateProbe closes key with the real `dispatch` command, `issue-update --status done`
// with a reason that names the probe, as a session of the proof's own on scratch Dispatch's shared
// agent token, and answers the status Dispatch then reads.
func closeIssueCreateProbe(t *testing.T, r *rig, key string) string {
	t.Helper()
	cli, err := exec.LookPath("dispatch")
	if err != nil {
		cli = "/opt/legion/pi-envoy/bin/dispatch"
	}
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), cli, "issue-update", "--issue", key, "--status", "done", "--reason", issueCreateCloseReason)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=issue-create-production-tester", "DISPATCH_STATE_DIR=" + filepath.Join(home, "state"),
		"DISPATCH_URL=" + r.scratch.base, "DISPATCH_TOKEN=" + r.scratch.token}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dispatch issue-update --issue %s --status done: %v\n%s", key, err, out)
	}
	r.note("dispatch issue-update --issue %s --status done printed: %s", key, strings.TrimSpace(string(out)))
	var issue issueCreateListed
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+key, nil, &issue)
	if issue.Status != "done" {
		t.Fatalf("%s is %q after dispatch issue-update --status done, want done", key, issue.Status)
	}
	return issue.Status
}

func writeEvidenceJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ---- the front of Dispatch -------------------------------------------------------------------------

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

// ---- the model stand-in ----------------------------------------------------------------------------

// issueCreateStep is one shell call a session's stand-in turns make, under the tool call id id.
type issueCreateStep struct{ id, command string }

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
	streamAnthropicBlocks(w, model, "tool_use", anthropicToolUse(step.id, call, map[string]any{"i": "Running the issue-create probe", "command": step.command + `; echo "EXIT=$?"`}))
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
		at := slices.IndexFunc(names, func(name string) bool { return strings.TrimLeft(name, "_") == "bash" })
		if at < 0 {
			script.failure = fmt.Sprintf("the %s's request offers no bash tool: %v", script.role, names)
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
