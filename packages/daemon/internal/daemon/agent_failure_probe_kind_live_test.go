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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	kindProbeFixture          = "probe-fixture"
	kindProbeFinalizer        = "fixture.legion.dev/retain-pod"
	kindProbeOldUID           = "legion.dev/frozen-pod"
	kindProbeBootTimeout      = 90 * time.Second
	kindProbeFailureThreshold = 30
)

//nolint:paralleltest // the live daemon rig changes the process environment.
func TestAgentFailurePodProbeInKind(t *testing.T) {
	which := os.Getenv("LEGION_E2E_AGENT_FAILURES_CASE")
	switch which {
	case "freeze", "ready-launcher", "node-unavailable", "suspended", "never-ready", "worker-error":
	default:
		t.Fatalf("fixture: unknown LEGION_E2E_AGENT_FAILURES_CASE %q", which)
	}
	w := newAgentFailureKindRun(t, which)
	defer w.writeEvidence()
	w.boot(nil)
	pod, loc := w.ready(w.issue)
	switch which {
	case "freeze":
		w.freeze(pod, loc)
	case "ready-launcher":
		w.readyLauncher(pod, loc)
	case "node-unavailable":
		w.nodeUnavailable(pod, loc)
	case "suspended":
		w.suspended(pod, loc)
	case "never-ready":
		w.neverReady()
	case "worker-error":
		w.workerError(pod)
	}
}

func newAgentFailureKindRun(t *testing.T, which string) *kindProbeRun {
	t.Helper()
	fixtureenv.Live(t)
	env := make(map[string]string)
	for _, name := range []string{"LEGION_E2E_STREAM_HOST", "LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE",
		"LEGION_E2E_BROKER_URL", "LEGION_E2E_BROKER_TOKEN_FILE", liveOmpPathEnv, "LEGION_E2E_ENVOY_LISTENER", rigGrantsEnv, rigNATSBinEnv,
		"FIRST_MESSAGE_POD_EVIDENCE_DIR"} {
		env[name] = os.Getenv(name)
		if env[name] == "" {
			t.Fatalf("fixture: %s is required", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") || !strings.Contains(env["LEGION_E2E_IMAGE"], "@sha256:") {
		t.Fatal("fixture: expected a kind context and an image named by digest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 26*time.Minute)
	t.Cleanup(cancel)
	return &kindProbeRun{t: t, ctx: ctx, which: which, env: env}
}

type kindProbeReading struct {
	Step  string    `json:"step"`
	At    time.Time `json:"at"`
	Value any       `json:"value"`
}

type kindProbeRun struct {
	t     *testing.T
	ctx   context.Context
	which string
	env   map[string]string

	r                    *rig
	issue, subject, name string
	namespace            string
	client               *kubernetes.Clientset
	dynamic              dynamic.Interface
	tasks                *dispatch.HTTPClient
	runtime              *sandbox.Runtime
	queue                *taskIssueQueue
	gate                 atomic.Bool
	refused              atomic.Int64
	retained             atomic.Pointer[types.UID]
	earlyReplacement     atomic.Bool
	mu                   sync.Mutex
	readings             []kindProbeReading
	failures             []runtime.PodFailure
}

func (w *kindProbeRun) boot(prepare func(*rest.Config), tasks ...dispatch.WorkflowTask) {
	t := w.t
	host, image := w.env["LEGION_E2E_STREAM_HOST"], w.env["LEGION_E2E_IMAGE"]
	r := startFirstMessageRig(t, "scripts/e2e/first-message-pod-kind.sh", "Pod readiness proof", func(o *rigOptions) {
		o.dispatchEnv = append(o.dispatchEnv, "DISPATCH_CREATE_HELD_PLAN_FIELDS=on")
	})
	w.r = r
	w.issue = firstMessageIssue(t, r, "Issue with a serving pod launcher", false)
	w.subject = w.issue
	if w.which == "never-ready" {
		w.subject = firstMessageIssue(t, r, "Issue with a launcher probe that never answers", false)
	}
	w.name = sandbox.SandboxName(r.token(w.subject, claim.RoleImplementer))
	path := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image,
		w.env["LEGION_E2E_KUBECONFIG"], w.env["LEGION_E2E_KUBE_CONTEXT"], firstMessagePodBroker(t, kindBrokerFromEnv(t)))
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("fixture: load kind configuration: %v", err)
	}
	if w.which == "never-ready" {
		issue := &cfg.Runtime.Kubernetes.Resources.Issue
		issue.CPURequest = "750m"
		issue.MemoryRequest = "2Gi"
	}
	if w.which == "freeze" {
		r.cfg.LaunchFailureLimit = 8
	}
	r.cfg.Runtime = cfg.Runtime
	r.cfg.WorkerBootTimeout = kindProbeBootTimeout
	w.namespace = cfg.Runtime.Kubernetes.Namespace
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
	w.tasks = firstMessageTaskClient(t, r, podURLForward(t, host, r.scratch.base))
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("fixture: parse the session store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		t.Fatalf("fixture: derive the session store URL: %v", err)
	}
	rc, err := kubeClient(*cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	if w.client, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	if w.dynamic, err = dynamic.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, host, sessionDSN))
	if _, err := w.client.CoreV1().Secrets(w.namespace).Create(w.ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("fixture: create session secret: %v", err)
	}
	configureFirstMessagePodModel(t, r, w.client, host, r.standin.url)
	if len(tasks) == 0 {
		seedFirstMessageTasks(t, r, w.tasks, w.issue, firstMessagePodRepository, false)
	} else {
		seedFirstMessageTaskPlan(t, r, w.tasks, w.issue, firstMessagePodRepository, tasks)
	}
	serveFirstMessageGitHub(t, r, w.issue, firstMessagePodRepository)
	leakAPI := serveLiveLeakCheck(t)
	transport := rest.CopyConfig(rc)
	if prepare == nil {
		transport.Wrap(func(next http.RoundTripper) http.RoundTripper { return kindProbeTransport{w, next} })
	} else {
		prepare(transport)
	}
	var failures podFailures
	o := r.overrides()
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.taskQueue = func(q *taskIssueQueue) {
		w.queue = q
		if q != nil {
			failures.workflow.Store(q.work)
		}
	}
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, transport, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.StreamURL = external
				opts.PodFailed = func(ctx context.Context, f runtime.PodFailure) error {
					err := failures.failed(ctx, f)
					if err == nil && f.Issue == w.subject {
						w.mu.Lock()
						w.failures = append(w.failures, f)
						w.readings = append(w.readings, kindProbeReading{Step: "daemon pod-failure report", At: time.Now().UTC(), Value: f})
						w.mu.Unlock()
					}
					return err
				}
			})
		if err != nil {
			return nil, err
		}
		w.runtime = rt
		resolve := rt.LauncherResolver()
		listener.SetLauncherResolver(func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
			if hello.Sandbox == w.name && (w.which == "never-ready" || w.gate.Load() && hello.Role == string(claim.RoleTester)) {
				if w.refused.Add(1) == 1 {
					w.note("refused real launcher connection", map[string]string{"role": hello.Role, "uid": hello.PodUID})
				}
				return nil, shimwire.LauncherHelloAck{}, "fixture refused this role launcher connection"
			}
			return resolve(hello)
		})
		r.built.mu.Lock()
		r.built.conns, r.built.address = listener, address
		r.built.mu.Unlock()
		return rt, nil
	}
	w.gate.Store(w.which == "worker-error")
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	if w.queue == nil || w.runtime == nil {
		t.Fatal("fixture: daemon did not expose its task queue and Sandbox runtime")
	}
}

func (w *kindProbeRun) ready(issue string) (*corev1.Pod, runtime.Locator) {
	w.t.Helper()
	token := w.r.token(issue, claim.RoleImplementer)
	w.r.awaitReady(token)
	c := firstMessagePodClaim(w.t, w.r, token)
	loc := *c.Locator
	pod := w.awaitPod(loc.Sandbox.Name, time.Minute, "kubelet to mark the issue pod ready", func(p *corev1.Pod) bool {
		return string(p.UID) == loc.Sandbox.PodUID && kindProbeRoles(p).Ready && liveCondition(p, corev1.PodReady) == corev1.ConditionTrue
	})
	w.checkProbe(pod)
	w.readHTTP(pod, "8170")
	w.note("ready baseline", kindProbePodFacts(pod))
	return pod, loc
}

func (w *kindProbeRun) checkProbe(pod *corev1.Pod) {
	w.t.Helper()
	p := liveContainer(w.t, pod, runtime.IssuePodContainer).ReadinessProbe
	if p == nil || p.HTTPGet == nil || p.HTTPGet.Port.IntVal != 8170 || p.HTTPGet.Path != "/readyz" ||
		p.PeriodSeconds != 10 || p.TimeoutSeconds != 10 || p.FailureThreshold != kindProbeFailureThreshold || p.SuccessThreshold != 1 {
		w.note("installed roles readiness probe", p)
		w.t.Fatalf("agent-failure %s: wrong installed roles readiness probe: %+v", w.which, p)
	}
	w.note("installed roles readiness probe", p)
}

func (w *kindProbeRun) freeze(old *corev1.Pod, loc runtime.Locator) {
	w.t.Helper()
	w.keepPod(old, true)
	w.retained.Store(&old.UID)
	baseline := w.failProbe(old)
	w.probeCount(old, baseline, kindProbeFailureThreshold-1)
	at29 := w.pod(old.Name)
	w.note("pod at probe failure 29", kindProbePodFacts(at29))
	if at29 == nil || at29.UID != old.UID || at29.DeletionTimestamp != nil || !kindProbeRoles(at29).Ready || w.frozen(old.UID) {
		w.t.Fatal("agent-failure freeze: original pod did not stay ready through 29 failed probes")
	}
	w.probeCount(old, baseline, kindProbeFailureThreshold)
	unready := w.awaitPod(old.Name, 8*time.Second, "kubelet to publish roles unready after probe 30", func(p *corev1.Pod) bool {
		return p.UID == old.UID && kindProbeRoles(p).State.Running != nil && !kindProbeRoles(p).Ready && liveCondition(p, corev1.ContainersReady) == corev1.ConditionFalse
	})
	w.note("pod after kubelet reached the failure threshold", kindProbePodFacts(unready))
	var becameUnready time.Time
	for _, condition := range unready.Status.Conditions {
		if condition.Type == corev1.ContainersReady {
			becameUnready = condition.LastTransitionTime.Time
		}
	}
	w.podObservation(loc)
	w.wait(55*time.Second, "daemon freeze report and original pod's deletion timestamp", func() bool {
		p := w.pod(old.Name)
		return w.frozen(old.UID) && p != nil && p.UID == old.UID && p.DeletionTimestamp != nil
	})
	for _, f := range w.podFailures() {
		if f.PodUID == string(old.UID) && f.Frozen && (becameUnready.IsZero() || f.At.Before(becameUnready.Add(20*time.Second))) {
			w.t.Fatalf("agent-failure freeze: freeze was recorded before a whole probe elapsed after kubelet marked roles unready: %+v", f)
		}
	}
	w.note("original pod retained in deletion", kindProbePodFacts(w.pod(old.Name)))
	prompt := filepath.Join(w.t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("You are the architect.\n"), 0o600); err != nil {
		w.t.Fatalf("fixture: write the architect prompt for replacement: %v", err)
	}
	spec := liveRootSpec(w.r.project, w.issue, w.r.token(w.issue, claim.RoleArchitect), "retained-pod-probe", prompt,
		burstableLiveRepository, firstMessagePodRepository.branch)
	w.note("replacement start called while pod retained", map[string]any{"uid": old.UID, "claim": spec.Claim})
	answer := make(chan error, 1)
	go func() {
		_, err := w.runtime.Spawn(w.ctx, spec)
		answer <- err
	}()
	var heldErr error
	w.wait(3*time.Minute, "a replacement waiting for deletion to answer, or a replacement request with the old pod still present", func() bool {
		if w.earlyReplacement.Load() {
			return true
		}
		select {
		case heldErr = <-answer:
			return true
		default:
			return false
		}
	})
	if w.earlyReplacement.Load() {
		w.t.Fatal("agent-failure freeze: replacement requested while old pod exists")
	}
	w.note("replacement start answer with pod retained", fmt.Sprint(heldErr))
	if !errors.Is(heldErr, runtime.ErrPodFailed) || !strings.Contains(fmt.Sprint(heldErr), "wait out its previous pod") {
		w.t.Fatalf("fixture: direct start did not reach the wait for the old pod: %v", heldErr)
	}
	if p := w.pod(old.Name); p == nil || p.UID != old.UID || p.DeletionTimestamp == nil || !slices.Contains(p.Finalizers, kindProbeFinalizer) {
		w.t.Fatalf("fixture: the finalizer did not retain the old UID %s through the replacement wait", old.UID)
	}
	w.note("release original pod finalizer", map[string]any{"uid": old.UID})
	w.keepPod(old, false)
	w.queue.work.readTaskIssueAgain(w.issue)
	next := w.awaitPod(old.Name, 5*time.Minute, "a new issue pod with a ready launcher", func(p *corev1.Pod) bool {
		return p.UID != old.UID && kindProbeRoles(p).Ready
	})
	if w.earlyReplacement.Load() {
		w.t.Fatal("agent-failure freeze: replacement requested while old pod exists")
	}
	w.readHTTP(next, "8170")
	w.note("distinct replacement pod ready", kindProbePodFacts(next))
}

func (w *kindProbeRun) readyLauncher(old *corev1.Pod, loc runtime.Locator) {
	w.exec(old, kindProbeFixture, "rm", "/tmp/sidecar-ready")
	pod := w.awaitPod(old.Name, time.Minute, "kubelet to mark only the fixture sidecar unready", func(p *corev1.Pod) bool {
		return p.UID == old.UID && kindProbeRoles(p).Ready && liveCondition(p, corev1.ContainersReady) == corev1.ConditionFalse &&
			liveCondition(p, corev1.PodReady) == corev1.ConditionFalse && !kindProbeContainer(p, kindProbeFixture).Ready
	})
	w.note("roles ready after kubelet marked the sidecar unready", kindProbePodFacts(pod))
	w.readHTTP(pod, "8170")
	w.noFreeze(old, loc, "roles readiness was ignored after sidecar readiness failed", 28*time.Second)
}

func (w *kindProbeRun) suspended(old *corev1.Pod, loc runtime.Locator) {
	w.stopSandboxController()
	state := w.patchSandbox(old.Name, []byte(`{"spec":{"operatingMode":"Suspended"}}`))
	w.note("fixture explicitly suspended the Sandbox", kindProbeSandboxFacts(state))
	baseline := w.failProbe(old)
	w.probeCount(old, baseline, kindProbeFailureThreshold)
	p := w.awaitPod(old.Name, 10*time.Second, "the retained pod to become unready without deletion", func(p *corev1.Pod) bool {
		return p.UID == old.UID && p.DeletionTimestamp == nil && !kindProbeRoles(p).Ready &&
			liveCondition(p, corev1.ContainersReady) == corev1.ConditionFalse && kindProbeRoles(p).State.Running != nil
	})
	w.note("unready pod remains under a suspended Sandbox", kindProbePodFacts(p))
	w.noFreeze(old, loc, "pod marked ended for a freeze under a suspended Sandbox", 28*time.Second)
	w.note("Sandbox after checking suspended pod", kindProbeSandboxFacts(w.sandbox(old.Name)))
}

func (w *kindProbeRun) workerError(old *corev1.Pod) {
	tester := w.r.token(w.issue, claim.RoleTester)
	implementer := w.r.token(w.issue, claim.RoleImplementer)
	reviewer := w.r.token(w.issue, claim.RoleReviewer)
	before := w.budgets(implementer, tester, reviewer)
	w.note("failed starts before the worker connection error", before)
	firstMessageMakeChecksReady(w.t, w.r, w.tasks, w.issue, firstMessagePodRepository.head)
	w.wait(time.Minute, "the real tester launcher to try its connection", func() bool { return w.refused.Load() > 0 })
	w.readHTTP(old, "8170")
	var failed supervise.Claim
	w.wait(kindProbeBootTimeout+2*time.Minute, "the daemon to record the tester's launcher connection failure", func() bool {
		if w.frozen(old.UID) {
			w.t.Fatal("agent-failure worker-error: ready pod ended after one role failed to connect")
		}
		failed, _ = firstMessageRecordedClaim(w.t, w.r, tester)
		return strings.Contains(failed.LastStartFailure, "wait for its role launcher") && strings.Contains(failed.LastStartFailure, "timed out") &&
			failed.Budgets.LaunchFailures > before[tester]
	})
	after := w.budgets(implementer, tester, reviewer)
	w.note("failed starts after the worker connection error", after)
	w.note("tester start failure", failed.LastStartFailure)
	p := w.pod(old.Name)
	w.note("pod after the worker connection error", kindProbePodFacts(p))
	if w.frozen(old.UID) || p == nil || p.UID != old.UID || p.DeletionTimestamp != nil {
		w.t.Fatal("agent-failure worker-error: ready pod ended after one role failed to connect")
	}
	if !kindProbeRoles(p).Ready || after[tester] != before[tester]+1 || after[implementer] != before[implementer] || after[reviewer] != before[reviewer] {
		w.t.Fatalf("agent-failure worker-error: only the tester should gain one failed start, got %v -> %v", before, after)
	}
	w.readHTTP(p, "8170")
	w.gate.Store(false)
}

func (w *kindProbeRun) neverReady() {
	seedFirstMessageTasks(w.t, w.r, w.tasks, w.subject, firstMessagePodRepository, false)
	w.queue.work.readTaskIssueAgain(w.subject)
	var lastVersion string
	p := w.awaitPod(w.name, 4*time.Minute, "a running roles container that did not become ready", func(p *corev1.Pod) bool {
		if p.ResourceVersion != lastVersion {
			lastVersion = p.ResourceVersion
			w.note("never-ready subject Pod during startup", kindProbePodFacts(p))
		}
		return kindProbeRoles(p).State.Running != nil && !kindProbeRoles(p).Ready && liveCondition(p, corev1.ContainersReady) == corev1.ConditionFalse
	})
	w.keepPod(p, true)
	defer w.keepPod(p, false)
	w.checkProbe(p)
	w.wait(30*time.Second, "the real launcher to serve privately on port 8171", func() bool {
		body, err := w.getHTTP(p, "8171")
		if err != nil {
			return false
		}
		w.note("HTTP GET /readyz", map[string]any{"uid": p.UID, "port": 8171, "body": string(body)})
		return string(body) == "ok\n"
	})
	w.wait(30*time.Second, "a kubelet readiness failure on the unbound port", func() bool {
		events := w.probeEvents(p)
		if len(events) == 0 {
			return false
		}
		w.note("kubelet probes failed before any readiness success", events)
		return true
	})
	failed, successful := w.probeTotals(p)
	w.note("never-ready subject kubelet probe totals", map[string]int{"failed": failed, "successful": successful})
	if failed == 0 || successful != 0 {
		w.t.Fatal("fixture: the subject Pod must have failed readiness probes and no successful readiness probe")
	}
	w.note("never-ready pod before the start deadline", kindProbePodFacts(w.pod(w.name)))
	if w.frozen(p.UID) {
		w.t.Fatal("agent-failure never-ready: never-ready launcher was recorded as frozen")
	}
	w.wait(kindProbeBootTimeout+2*time.Minute, "the real role-launcher start timeout", func() bool {
		if w.frozen(p.UID) {
			w.t.Fatal("agent-failure never-ready: never-ready launcher was recorded as frozen")
		}
		for _, f := range w.podFailures() {
			if f.PodUID == string(p.UID) && f.WaitedIn == string(p.UID) && strings.Contains(f.Cause, "timed out") && strings.Contains(f.Cause, "role launcher") {
				w.note("separate start timeout for never-ready pod", f)
				return true
			}
		}
		return false
	})
	containerStarted := kindProbeRoles(p).State.Running.StartedAt.Time
	token := w.r.token(w.subject, claim.RoleImplementer)
	w.wait(kindProbeBootTimeout+20*time.Second, "the never-ready container's full launcher bound", func() bool {
		return time.Since(containerStarted) >= kindProbeBootTimeout
	})
	_, _, err := w.runtime.FindTaskProcess(w.ctx, token, 1)
	w.note("daemon searched the never-ready pod after the start bound", fmt.Sprint(err))
	w.wait(12*time.Second, "the daemon's subsequent classification of the never-ready pod", func() bool {
		if w.frozen(p.UID) {
			w.t.Fatal("agent-failure never-ready: never-ready launcher was recorded as frozen")
		}
		return false
	}, true)
	w.note("never-ready pod after the start bound", kindProbePodFacts(w.pod(w.name)))
}

func (w *kindProbeRun) budgets(tokens ...claim.Token) map[claim.Token]int {
	got := make(map[claim.Token]int, len(tokens))
	for _, token := range tokens {
		c, _ := firstMessageRecordedClaim(w.t, w.r, token)
		got[token] = int(c.Budgets.LaunchFailures)
	}
	return got
}

func (w *kindProbeRun) noFreeze(old *corev1.Pod, loc runtime.Locator, failure string, span time.Duration) {
	w.t.Helper()
	var last runtime.Observation
	w.wait(span, "observation while the original pod stays", func() bool {
		p := w.pod(old.Name)
		if w.frozen(old.UID) || last.Cause.Kind == runtime.DeathPodFroze || w.sandbox(old.Name).GetAnnotations()[kindProbeOldUID] == string(old.UID) {
			w.note("pod after unexpected freeze", kindProbePodFacts(p))
			w.t.Fatalf("agent-failure %s: %s", w.which, failure)
		}
		if p == nil || p.UID != old.UID || p.DeletionTimestamp != nil {
			w.t.Fatalf("fixture: pod %s disappeared or entered deletion before classification could be read", old.UID)
		}
		var err error
		last, err = w.runtime.Probe(w.ctx, loc)
		if err != nil {
			w.t.Fatalf("fixture: observe original pod: %v", err)
		}
		return false
	}, true)
	w.note("daemon observation after the hold", last)
	w.note("original pod after the hold", kindProbePodFacts(w.pod(old.Name)))
}

func (w *kindProbeRun) podObservation(loc runtime.Locator) {
	w.t.Helper()
	o, err := w.runtime.Probe(w.ctx, loc)
	if err != nil {
		w.t.Fatalf("fixture: read daemon pod observation: %v", err)
	}
	w.note("daemon observation", o)
}

func (w *kindProbeRun) frozen(uid types.UID) bool {
	for _, f := range w.podFailures() {
		if f.Frozen && f.PodUID == string(uid) {
			return true
		}
	}
	return false
}

func (w *kindProbeRun) podFailures() []runtime.PodFailure {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.failures)
}

func (w *kindProbeRun) wait(span time.Duration, what string, cond func() bool, observeOnly ...bool) {
	w.t.Helper()
	if !testwait.Holds(span, 200*time.Millisecond, cond) && len(observeOnly) == 0 {
		w.t.Fatalf("fixture: did not observe %s within %s", what, span)
	}
}

func (w *kindProbeRun) pod(name string) *corev1.Pod {
	w.t.Helper()
	p, err := w.client.CoreV1().Pods(w.namespace).Get(w.ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		w.t.Fatalf("fixture: read pod %s: %v", name, err)
	}
	return p
}

func (w *kindProbeRun) awaitPod(name string, span time.Duration, what string, cond func(*corev1.Pod) bool) *corev1.Pod {
	w.t.Helper()
	var got *corev1.Pod
	w.wait(span, what, func() bool {
		got = w.pod(name)
		return got != nil && cond(got)
	})
	return got
}

func (w *kindProbeRun) sandbox(name string) *unstructured.Unstructured {
	w.t.Helper()
	got, err := w.dynamic.Resource(releaseSandboxes).Namespace(w.namespace).Get(w.ctx, name, metav1.GetOptions{})
	if err != nil {
		w.t.Fatalf("fixture: read Sandbox %s: %v", name, err)
	}
	return got
}

func (w *kindProbeRun) patchSandbox(name string, value []byte) *unstructured.Unstructured {
	w.t.Helper()
	got, err := w.dynamic.Resource(releaseSandboxes).Namespace(w.namespace).Patch(w.ctx, name, types.MergePatchType, value, metav1.PatchOptions{})
	if err != nil {
		w.t.Fatalf("fixture: patch Sandbox %s: %v", name, err)
	}
	return got
}

func (w *kindProbeRun) exec(p *corev1.Pod, container string, args ...string) string {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
	defer cancel()
	cmd := []string{"--kubeconfig", w.env["LEGION_E2E_KUBECONFIG"], "--context", w.env["LEGION_E2E_KUBE_CONTEXT"], "-n", p.Namespace, "exec", p.Name, "-c", container, "--"}
	out, err := exec.CommandContext(ctx, "kubectl", append(cmd, args...)...).CombinedOutput()
	if err != nil {
		w.t.Fatalf("fixture: exec %s/%s in %s: %v\n%s", p.Namespace, p.Name, container, err, out)
	}
	return string(out)
}

func (w *kindProbeRun) readHTTP(p *corev1.Pod, port string) {
	w.t.Helper()
	body, err := w.getHTTP(p, port)
	w.note("HTTP GET /readyz", map[string]any{"uid": p.UID, "port": port, "body": string(body), "error": fmt.Sprint(err)})
	if err != nil || string(body) != "ok\n" {
		w.t.Fatalf("fixture: real launcher GET /readyz on %s for pod %s returned %q: %v", port, p.UID, body, err)
	}
}

func (w *kindProbeRun) getHTTP(p *corev1.Pod, port string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(w.ctx, 8*time.Second)
	defer cancel()
	return w.client.CoreV1().Pods(p.Namespace).ProxyGet("http", p.Name, port, "/readyz", nil).DoRaw(ctx)
}

func (w *kindProbeRun) failProbe(p *corev1.Pod) int {
	w.t.Helper()
	baseline, successful := w.probeTotals(p)
	if successful == 0 {
		w.t.Fatal("fixture: the kubelet has no successful roles-container readiness sample for this Pod UID")
	}
	w.note("kubelet metrics before cutting the probe path", map[string]int{"failed": baseline, "successful": successful})
	w.exec(p, kindProbeFixture, "/bin/sh", "-ec", `pid=$(cat /tmp/probe-forwarder.pid); kill -TERM "$pid"`)
	w.readHTTP(p, "8171")
	w.note("fixture stopped forwarding TCP port 8170", map[string]any{"uid": p.UID})
	return baseline
}

func (w *kindProbeRun) probeCount(p *corev1.Pod, baseline, want int) {
	w.t.Helper()
	w.wait(6*time.Minute, fmt.Sprintf("the kubelet readiness failure count to reach %d on %s", want, p.UID), func() bool {
		failed, successful := w.probeTotals(p)
		delta := failed - baseline
		if want < kindProbeFailureThreshold && delta > want {
			w.t.Fatalf("fixture: kubelet reported %d failed probes before %d could be observed", delta, want)
		}
		if delta < want {
			return false
		}
		w.note(fmt.Sprintf("kubelet roles probe count reached %d", want), map[string]any{
			"podUID": p.UID, "node": p.Spec.NodeName, "required": want, "failuresAfterCut": delta, "successful": successful, "events": w.probeEvents(p),
		})
		return true
	})
}

func (w *kindProbeRun) probeTotals(p *corev1.Pod) (failed, successful int) {
	w.t.Helper()
	raw, err := w.client.CoreV1().RESTClient().Get().Resource("nodes").Name(p.Spec.NodeName).
		SubResource("proxy").Suffix("metrics", "probes").DoRaw(w.ctx)
	if err != nil {
		w.t.Fatalf("fixture: read kubelet probe metrics for %s: %v", p.Spec.NodeName, err)
	}
	for line := range strings.Lines(string(raw)) {
		if !strings.HasPrefix(line, "prober_probe_total{") ||
			!strings.Contains(line, fmt.Sprintf(`pod_uid=%q`, p.UID)) ||
			!strings.Contains(line, fmt.Sprintf(`namespace=%q`, p.Namespace)) ||
			!strings.Contains(line, `container="roles"`) || !strings.Contains(line, `probe_type="Readiness"`) {
			continue
		}
		_, value, ok := strings.Cut(line, "} ")
		if !ok {
			w.t.Fatalf("fixture: malformed kubelet sample for Pod %s: %q", p.UID, line)
		}
		count, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || count < 0 {
			w.t.Fatalf("fixture: malformed kubelet counter for Pod %s: %q", p.UID, line)
		}
		switch {
		case strings.Contains(line, `result="failed"`):
			failed += count
		case strings.Contains(line, `result="successful"`):
			successful += count
		}
	}
	return failed, successful
}

type kindProbeEvent struct {
	UID, Source, FieldPath, Message, ResourceVersion string
	First, Last                                      time.Time
	Count                                            int
}

func (w *kindProbeRun) probeEvents(p *corev1.Pod) []kindProbeEvent {
	w.t.Helper()
	list, err := w.client.CoreV1().Events(p.Namespace).List(w.ctx, metav1.ListOptions{FieldSelector: "involvedObject.uid=" + string(p.UID)})
	if err != nil {
		w.t.Fatalf("fixture: list kubelet events for pod %s: %v", p.UID, err)
	}
	var events []kindProbeEvent
	for _, e := range list.Items {
		if e.InvolvedObject.UID != p.UID || e.InvolvedObject.FieldPath != "spec.containers{roles}" ||
			e.Source.Component != "kubelet" && e.ReportingController != "kubelet" || e.Reason != "Unhealthy" ||
			!strings.Contains(e.Message, "Readiness probe failed") || !strings.Contains(e.Message, ":8170/readyz") {
			continue
		}
		count, last := max(1, int(e.Count)), e.LastTimestamp.Time
		if e.Series != nil {
			count, last = max(count, int(e.Series.Count)), e.Series.LastObservedTime.Time
		}
		events = append(events, kindProbeEvent{UID: string(e.UID), Source: e.Source.Component, FieldPath: e.InvolvedObject.FieldPath,
			Message: e.Message, ResourceVersion: e.ResourceVersion, First: e.FirstTimestamp.Time, Last: last, Count: count})
	}
	return events
}

func (w *kindProbeRun) keepPod(pod *corev1.Pod, keep bool) {
	w.t.Helper()
	p := w.pod(pod.Name)
	if p == nil || p.UID != pod.UID {
		w.t.Fatalf("fixture: pod %s is gone while changing its test finalizer", pod.UID)
	}
	finalizers := slices.DeleteFunc(slices.Clone(p.Finalizers), func(f string) bool { return f == kindProbeFinalizer })
	if keep {
		finalizers = append(finalizers, kindProbeFinalizer)
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"resourceVersion": p.ResourceVersion, "finalizers": finalizers}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.client.CoreV1().Pods(p.Namespace).Patch(w.ctx, p.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		w.t.Fatalf("fixture: change the old pod finalizer: %v", err)
	}
}

func (w *kindProbeRun) stopSandboxController() {
	w.t.Helper()
	const ns, name = "agent-sandbox-system", "agent-sandbox-controller"
	deps := w.client.AppsV1().Deployments(ns)
	scale, err := deps.GetScale(w.ctx, name, metav1.GetOptions{})
	if err != nil {
		w.t.Fatalf("fixture: read Sandbox controller scale: %v", err)
	}
	if scale.Spec.Replicas < 1 {
		w.t.Fatal("fixture: Sandbox controller is already stopped")
	}
	replicas := scale.Spec.Replicas
	scale.Spec.Replicas = 0
	if _, err := deps.UpdateScale(w.ctx, name, scale, metav1.UpdateOptions{}); err != nil {
		w.t.Fatalf("fixture: stop the Sandbox controller: %v", err)
	}
	w.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		s, err := deps.GetScale(ctx, name, metav1.GetOptions{})
		if err == nil {
			s.Spec.Replicas = replicas
			_, err = deps.UpdateScale(ctx, name, s, metav1.UpdateOptions{})
		}
		if err != nil {
			w.t.Errorf("fixture: restore Sandbox controller scale: %v", err)
		}
	})
	w.wait(90*time.Second, "the Sandbox controller to stop", func() bool {
		d, err := deps.Get(w.ctx, name, metav1.GetOptions{})
		if err != nil {
			w.t.Fatalf("fixture: read Sandbox controller deployment: %v", err)
		}
		return d.Status.ObservedGeneration >= d.Generation && d.Status.Replicas == 0
	})
	w.note("fixture stopped Sandbox controller", map[string]int32{"replicas": 0})
}

func (w *kindProbeRun) nodeUnavailable(old *corev1.Pod, loc runtime.Locator) {
	w.t.Helper()
	const name = "probe-node-control"
	helper, err := w.client.CoreV1().Pods(w.namespace).Create(w.ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.namespace, Name: name},
		Spec: corev1.PodSpec{NodeName: old.Spec.NodeName, HostPID: true, RestartPolicy: corev1.RestartPolicyNever,
			AutomountServiceAccountToken: new(false), Containers: []corev1.Container{{Name: name, Image: w.env["LEGION_E2E_IMAGE"],
				ImagePullPolicy: corev1.PullIfNotPresent, Command: []string{"/bin/sleep", "infinity"},
				SecurityContext: &corev1.SecurityContext{Privileged: new(true), RunAsUser: new(int64(0))}}}},
	}, metav1.CreateOptions{})
	if err != nil {
		w.t.Fatalf("fixture: create kind-node control pod: %v", err)
	}
	helper = w.awaitPod(helper.Name, time.Minute, "node control pod ready", func(p *corev1.Pod) bool {
		return liveCondition(p, corev1.PodReady) == corev1.ConditionTrue
	})
	nodeReady := func() corev1.NodeCondition {
		n, err := w.client.CoreV1().Nodes().Get(w.ctx, old.Spec.NodeName, metav1.GetOptions{})
		if err != nil {
			w.t.Fatalf("fixture: read the kind node: %v", err)
		}
		for _, condition := range n.Status.Conditions {
			if condition.Type == corev1.NodeReady {
				return condition
			}
		}
		return corev1.NodeCondition{}
	}
	w.note("kind node before stopping kubelet", nodeReady())
	w.exec(helper, name, "/usr/bin/nsenter", "-t", "1", "-m", "-p", "-r", "--", "/usr/bin/systemd-run",
		"--unit=probe-restart-kubelet", "--on-active=145s", "/usr/bin/systemctl", "start", "kubelet")
	w.exec(helper, name, "/usr/bin/nsenter", "-t", "1", "-m", "-p", "-r", "--", "/usr/bin/systemd-run",
		"--unit=probe-stop-kubelet", "--on-active=2s", "/usr/bin/systemctl", "stop", "kubelet")
	w.wait(110*time.Second, "the node lifecycle controller to mark the kind node unreachable", func() bool {
		c := nodeReady()
		if c.Status != corev1.ConditionUnknown {
			return false
		}
		w.note("kind node after stopping kubelet", c)
		return true
	})
	p := w.awaitPod(old.Name, 20*time.Second, "aggregate Pod readiness lost with roles ready", func(p *corev1.Pod) bool {
		ready := liveCondition(p, corev1.PodReady)
		return p.UID == old.UID && p.DeletionTimestamp == nil && kindProbeRoles(p).Ready && liveCondition(p, corev1.ContainersReady) == corev1.ConditionTrue &&
			(ready == corev1.ConditionFalse || ready == corev1.ConditionUnknown)
	})
	w.note("aggregate readiness after a real kubelet outage", kindProbePodFacts(p))
	w.noFreeze(old, loc, "pod marked frozen during node unavailability", 5*time.Second)
	if liveCondition(p, corev1.PodReady) != corev1.ConditionUnknown {
		w.aggregateUnknown(old)
	}
	w.noFreeze(old, loc, "pod marked frozen during node unavailability", 12*time.Second)
	w.wait(120*time.Second, "the watchdog to restart kubelet and node readiness to return", func() bool {
		return nodeReady().Status == corev1.ConditionTrue
	})
	w.note("kind node after kubelet resumed", nodeReady())
}

func (w *kindProbeRun) aggregateUnknown(old *corev1.Pod) {
	w.t.Helper()
	p := w.pod(old.Name)
	if p == nil || p.UID != old.UID || !kindProbeRoles(p).Ready {
		w.t.Fatal("fixture: pod or roles changed before testing aggregate readiness Unknown")
	}
	body := []byte(`{"status":{"conditions":[{"type":"Ready","status":"Unknown","reason":"NodeStatusUnknown"}]}}`)
	patched, err := w.client.CoreV1().Pods(p.Namespace).Patch(w.ctx, p.Name, types.StrategicMergePatchType, body, metav1.PatchOptions{}, "status")
	if err != nil || patched.UID != p.UID || !kindProbeRoles(patched).Ready || liveCondition(patched, corev1.PodReady) != corev1.ConditionUnknown ||
		liveCondition(patched, corev1.ContainersReady) != liveCondition(p, corev1.ContainersReady) {
		w.t.Fatalf("fixture: set only aggregate Pod Ready to Unknown: %v", err)
	}
	w.note("fixture API write set aggregate Pod Ready Unknown during the outage", kindProbePodFacts(patched))
}

func kindProbeContainer(p *corev1.Pod, name string) corev1.ContainerStatus {
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == name {
			return c
		}
	}
	return corev1.ContainerStatus{}
}

func kindProbeRoles(p *corev1.Pod) corev1.ContainerStatus {
	return kindProbeContainer(p, runtime.IssuePodContainer)
}

func kindProbePodFacts(p *corev1.Pod) any {
	if p == nil {
		return nil
	}
	return map[string]any{"namespace": p.Namespace, "name": p.Name, "uid": p.UID, "node": p.Spec.NodeName,
		"resourceVersion": p.ResourceVersion, "created": p.CreationTimestamp, "deletion": p.DeletionTimestamp, "finalizers": p.Finalizers,
		"phase": p.Status.Phase, "conditions": p.Status.Conditions, "containers": p.Status.ContainerStatuses,
		"initContainers": p.Status.InitContainerStatuses}
}

func kindProbeSandboxFacts(s *unstructured.Unstructured) any {
	mode, _, _ := unstructured.NestedString(s.Object, "spec", "operatingMode")
	return map[string]any{"name": s.GetName(), "uid": s.GetUID(), "mode": mode, "frozenUID": s.GetAnnotations()[kindProbeOldUID]}
}

func (w *kindProbeRun) note(step string, value any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.readings = append(w.readings, kindProbeReading{Step: step, At: time.Now().UTC(), Value: value})
}

func (w *kindProbeRun) writeEvidence() {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, err := json.MarshalIndent(map[string]any{"case": w.which, "observations": w.readings}, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(w.env["FIRST_MESSAGE_POD_EVIDENCE_DIR"], "observations.json"), append(data, '\n'), 0o600)
	}
	if err != nil {
		w.t.Errorf("fixture: write the observed probe evidence: %v", err)
	}
}

type kindProbeTransport struct {
	w    *kindProbeRun
	next http.RoundTripper
}

func (k kindProbeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	parts := layoutSandboxPath(req)
	if req.Method != http.MethodPatch || len(parts) != 5 || parts[4] != k.w.name ||
		!strings.HasPrefix(req.Header.Get("Content-Type"), string(types.JSONPatchType)) || req.Body == nil {
		return k.next.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	var ops []map[string]json.RawMessage
	if err := json.Unmarshal(body, &ops); err != nil {
		return nil, err
	}
	for _, op := range ops {
		var path, verb string
		if err := errors.Join(json.Unmarshal(op["op"], &verb), json.Unmarshal(op["path"], &path)); err != nil {
			return nil, err
		}
		if verb != "add" && verb != "replace" || path != "/spec/podTemplate" && (path != "/spec/operatingMode" || string(op["value"]) != `"Running"`) {
			continue
		}
		if uid := k.w.retained.Load(); uid != nil {
			p, err := k.w.client.CoreV1().Pods(k.w.namespace).Get(req.Context(), k.w.name, metav1.GetOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("fixture: read old pod while recording actual replacement request: %w", err)
			}
			if p != nil && p.UID == *uid && p.DeletionTimestamp != nil && slices.Contains(p.Finalizers, kindProbeFinalizer) {
				k.w.note("daemon attempted replacement with old pod present", map[string]any{"path": path, "pod": kindProbePodFacts(p)})
				k.w.earlyReplacement.Store(true)
			}
		}
		if path == "/spec/podTemplate" {
			value, err := k.w.fixtureTemplate(op["value"])
			if err != nil {
				return nil, err
			}
			op["value"] = value
		}
	}
	body, err = json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Header.Del("Content-Length")
	out.ContentLength = int64(len(body))
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return k.next.RoundTrip(out)
}

func (w *kindProbeRun) fixtureTemplate(raw json.RawMessage) (json.RawMessage, error) {
	if w.which == "node-unavailable" || w.which == "worker-error" {
		return raw, nil
	}
	var template map[string]json.RawMessage
	var spec corev1.PodSpec
	if err := json.Unmarshal(raw, &template); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(template["spec"], &spec); err != nil {
		return nil, err
	}
	idx := slices.IndexFunc(spec.Containers, func(c corev1.Container) bool { return c.Name == runtime.IssuePodContainer })
	if idx == -1 {
		return nil, errors.New("fixture: absent roles container in the issue template")
	}
	if w.which != "ready-launcher" {
		c := &spec.Containers[idx]
		for i := range c.Env {
			if c.Env[i].Name == "LEGION_LAUNCHER_PROBE_ADDRESS" {
				c.Env[i].Value = ":8171"
			}
		}
	}
	if w.which != "never-ready" {
		sidecar := corev1.Container{Name: kindProbeFixture, Image: w.env["LEGION_E2E_IMAGE"],
			ImagePullPolicy: corev1.PullIfNotPresent, SecurityContext: spec.Containers[idx].SecurityContext.DeepCopy()}
		if w.which == "ready-launcher" {
			sidecar.Command = []string{"/bin/sh", "-ec", "touch /tmp/sidecar-ready; exec sleep infinity"}
			sidecar.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"/usr/bin/test", "-f", "/tmp/sidecar-ready"}}},
				PeriodSeconds: 1, TimeoutSeconds: 1, FailureThreshold: 1, SuccessThreshold: 1}
		} else {
			sidecar.Command = []string{"/bin/sh", "-ec", `socat TCP-LISTEN:8170,reuseaddr,fork TCP:127.0.0.1:8171 &
			pid=$!; printf '%s\n' "$pid" > /tmp/probe-forwarder.pid; wait "$pid" || :; exec sleep infinity`}
		}
		spec.Containers = append(spec.Containers, sidecar)
	}
	body, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	template["spec"] = body
	return json.Marshal(template)
}
