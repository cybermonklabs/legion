//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

const (
	convertedKindTask          = "build"
	convertedKindReportSummary = "Converted image update fixture finished"
	convertedKindPending       = 1
	convertedKindNotYet        = 2
	convertedKindForward       = 0
)

//nolint:paralleltest // The installed harness sets its own environment and applies a shared model ConfigMap.
func TestImageDriftConvertedKind(t *testing.T) {
	fixtureenv.Live(t)
	log := roleProfileEnv(t, liveDaemonLogEnv)
	for _, name := range []string{
		"active-turn", "unfinished-between-turns", "waiting-for-checks", "waiting-for-own-job",
		"launcher-state-unknown-after-restart", "unanswered-saved-report", "accepted-work",
		"replaced-attempt", "removed-task", "process-exit", "process-exit-with-pending-report",
		"backlog-stops-with-report-pending", "revoked-report-authority", "another-run-after-not-yet",
		"unreadable-report", "report-clears-first", "writer-clears-first", "undeclared-job",
	} {
		t.Run(name, func(t *testing.T) {
			f := startConvertedKind(t, log, name)
			defer f.r.writeReport()
			f.run(name)
			fmt.Printf("CONVERTED-IMAGE-DRIFT %s PASS\n", name)
		})
	}
}

type convertedKind struct {
	r                *upgradeRun
	kube             *imageDriftKubernetes
	board            *scratchDispatch
	client           *dispatch.HTTPClient
	front            string
	daemonURL        string
	activityMu       sync.Mutex
	writerActivity   []convertedWriterActivity
	writerDone       convertedWriterDone
	writerSession    string
	writerGeneration uint64
	receipt          convertedKindReceipt
	stream           convertedKindStream
	reports          convertedKindReportGate
	pluginModel      *upgradeModel
	plugin           claim.Token
	generation       uint64
	waitID           string
	expectSuccessor  bool
	started          launcherwire.TaskStarted
	pid              int
	processStamp     string
	dispatchAudit    *pgx.Conn
	planArtifact     string
	watch            watch.Interface
	due              time.Time
	dueConfirmed     time.Time
	grace            time.Duration
}

type convertedKindReceipt struct {
	OriginalUID      string                    `json:"originalUid"`
	AuditStart       time.Time                 `json:"auditStart"`
	Due              time.Time                 `json:"due"`
	Release          *time.Time                `json:"release,omitempty"`
	FirstEviction    *imageDriftKubernetesCall `json:"firstEviction,omitempty"`
	LauncherFrames   []string                  `json:"launcherFrames"`
	LauncherAfterDue int                       `json:"launcherAfterDue"`
	JobsControl      *imageDriftKubernetesCall `json:"jobsControl,omitempty"`
	AcceptedReport   *report.Receipt           `json:"acceptedReport,omitempty"`
	Writer           *convertedWriterReceipt   `json:"writer,omitempty"`
}

type convertedWriterReceipt struct {
	PodUID     string    `json:"podUid"`
	Session    string    `json:"session"`
	Generation uint64    `json:"generation"`
	Completed  time.Time `json:"completed"`
	WriterTime time.Time `json:"writerTime"`
	Idle       time.Time `json:"idle"`
	Sampled    time.Time `json:"sampled"`
}

func startConvertedKind(t *testing.T, log, name string) *convertedKind {
	t.Helper()
	dir := filepath.Join(filepath.Dir(log), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
	r := newUpgradeRun(t)
	rebindConvertedKindProject(t, r)
	f := &convertedKind{r: r}
	r.model.mu.Lock()
	r.model.queue = []upgradeAction{{kind: "start", holdEnd: true, command: `set -eu
	for attempt in $(seq 1 12); do
	  if dispatch task start && test -s "${XDG_STATE_HOME:?}/agent/saved/task.json"; then break; fi
	  sleep 2
	done
printf '\nTASK-STARTED\n'
cat "${XDG_STATE_HOME:?}/agent/saved/task.json"`}}
	r.model.mu.Unlock()
	f.kube = observeImageDriftKubernetes(t, r)
	t.Cleanup(func() { cleanImageDriftSandbox(t, r) })
	t.Cleanup(func() {
		f.receipt.OriginalUID, f.receipt.Due = r.pod1.UID, f.due.UTC()
		body, err := json.MarshalIndent(f.receipt, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "converted-image-drift.json"), body, 0o600)
		}
		if err != nil {
			t.Errorf("write converted image drift evidence: %v", err)
		}
	})
	f.startDispatch(t)
	f.seed(t, name)
	if name == "revoked-report-authority" || name == "replaced-attempt" || name == "removed-task" {
		f.observeDispatchTransitions(t)
	}
	f.daemonURL = "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort))
	if f.plugin != "" {
		f.observeWriterActivity(t)
	}
	if name == "undeclared-job" {
		r.step("cluster-wide-job-request-is-visible-to-the-recorder", f.controlClusterJobRequest)
	}
	f.receipt.AuditStart = time.Now().UTC()
	f.r.step("installed-converted-worker-starts", func(s *upgradeStep) {
		f.boot(s, r.images[0])
		f.observeOriginal(s)
	})
	return f
}

func (f *convertedKind) startDispatch(t *testing.T) {
	t.Helper()
	r := f.r
	f.front = serveRoleProfileHTTP(t, r.bind, r.host, &f.reports)
	f.board = startScratchDispatchOn(t, scratchDispatchOptions{
		root: roleProfileEnv(t, "LEGION_E2E_REPO_ROOT"), binary: roleProfileEnv(t, "LEGION_E2E_DISPATCH_BIN"),
		natsURL: r.tools.localNATSURL, github: r.github, log: evidenceFile(t, filepath.Join(r.evidence, "dispatch.log")),
		env: append(slices.Clone(createsStaged),
			"DISPATCH_AGENT_SECRETS_URL="+r.broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+roleProfileEnv(t, "LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE"),
			"DISPATCH_PROOF_ORIGINS="+f.front,
		),
	})
	upstream, err := url.Parse(f.board.base)
	if err != nil {
		t.Fatal(err)
	}
	f.reports.upstream.Store(httputil.NewSingleHostReverseProxy(upstream))
	auth := config.Config{Project: r.project, DispatchURL: f.front, DispatchTokenBroker: true}
	lookup := environLookup(f.daemonEnv())
	transport, err := settledDispatch(t.Context(), auth, func(name string) string {
		value, _ := lookup(name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the fixture daemon through the kind broker: %v", err)
	}
	f.client = daemonDispatchClient(auth, transport, "")
}

func (f *convertedKind) daemonEnv() []string {
	t := f.r.t
	return issueCreateDaemonIdentity(os.Environ(), f.r.broker.URL, roleProfileEnv(t, "LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE"))
}

func rebindConvertedKindProject(t *testing.T, r *upgradeRun) {
	t.Helper()
	var err error
	r.project, r.issue = "KIND", "KIND-1"
	if r.ptoken, err = claim.ProjectToken(r.project); err != nil {
		t.Fatal(err)
	}
	r.implementer = mustClaimTokenForConvertedKind(t, r, claim.RoleImplementer)
	r.controller = claim.ControllerToken(r.ptoken)
	r.model.mu.Lock()
	r.model.issue, r.model.implementer, r.model.controller = r.issue, string(r.implementer), string(r.controller)
	r.model.mu.Unlock()
	r.report.Issue, r.report.Project, r.report.Implementer, r.report.Controller = r.issue, r.project, string(r.implementer), string(r.controller)
	r.origin.setBranch(claim.IssueBranch(r.issue), r.origin.head(r.origin.branch))
	r.tools.apply(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(r.ptoken), Namespace: roleProfileNamespace},
		Data: map[string][]byte{"SESSION_DSN": []byte(r.sessionDSN)}})
	secret, err := r.kube.CoreV1().Secrets(roleProfileNamespace).Get(t.Context(), sandbox.ProvidersSecretName(r.ptoken), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the kind session database Secret in %s: %v", roleProfileNamespace, err)
	}
	if string(secret.Data["SESSION_DSN"]) != r.sessionDSN {
		t.Fatalf("the kind session database Secret %s in %s does not hold this run's connection settings", secret.Name, secret.Namespace)
	}
}

func (f *convertedKind) seed(t *testing.T, name string) {
	t.Helper()
	r := f.r
	dispatchCall(t, f.board.base, http.MethodPost, "/api/v2/projects", map[string]any{"key": r.project, "name": "Converted image update"}, nil)
	dispatchCall(t, f.board.base, http.MethodPatch, "/api/v2/projects/"+r.project,
		map[string]any{"default_repository": upgradeRepository.String(), "proven_sessions": false}, nil)
	dispatchCall(t, f.board.base, http.MethodPut, "/api/v1/projects/"+r.project+"/gated-steps", map[string]any{"steps": []string{}}, nil)
	created := createBlockersIssue(t, f.board.base, r.project, "Converted image update", "", nil)
	if created != r.issue {
		t.Fatalf("created issue %s, want %s", created, r.issue)
	}
	setDispatchStatus(t, f.board.base, r.issue, "in_progress")
	tasks := []dispatch.WorkflowTask{{ID: convertedKindTask, Type: "implementation", Role: "implementer", Agent: "implementer", Merges: new(false), Needs: []string{}, Text: "Build the fixture."}}
	f.expectSuccessor = name == "process-exit-with-pending-report"
	if f.expectSuccessor {
		tasks = append(tasks, dispatch.WorkflowTask{ID: "successor", Type: "testing", Role: "tester", Agent: "tester",
			Merges: new(false), Needs: []string{convertedKindTask}, Text: "Observe the replacement after the first worker's report."})
	}
	if name == "writer-clears-first" || name == "report-clears-first" {
		f.plugin = mustClaimTokenForConvertedKind(t, r, claim.RoleTester)
		f.installPluginModel(t)
	}
	ctx := t.Context()
	plan := dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: tasks}
	if name == "removed-task" {
		doc := &personHandoverRig{t: t, baseURL: f.board.base}
		f.planArtifact = doc.uploadDocument(r.issue, "image-update-plan.md", `:::plan_task{#build role="implementer" merges="false"}
Build the fixture.
:::
`)
		plan.Source, plan.PlanDocument = "owner", &dispatch.PlanDocument{ArtifactID: f.planArtifact, Version: 1}
	}
	if _, err := f.client.PutTaskPlan(ctx, r.issue, workflow.PlanID(r.issue, 1), plan); err != nil {
		t.Fatalf("select the disposable Dispatch plan: %v", err)
	}
	row, err := f.client.IssueRow(ctx, r.issue)
	if err != nil {
		t.Fatal(err)
	}
	issue := runningRoot(r.issue, phase.Implementing)
	issue.Project, issue.Repo, issue.GitHubRepo, issue.DefaultBranch = r.project, upgradeRepository.String(), upgradeRepository.String(), r.origin.branch
	issue.Title, issue.Rank, issue.LastDispatchSeq, issue.Status, issue.DispatchStatus = row.Title, row.Rank, row.LastSeq, row.Status, row.Status
	r.generation = issue.Generation
	architect := previousClaim(t, config.Config{Project: r.project}, r.issue, r.issue, claim.RoleArchitect, supervise.StateQueued)
	architect.ServingGeneration = issue.Generation
	putPreviousRun(t, config.Config{Project: r.project, PostgresDSN: r.dsn}, previousRun{issues: []record.Issue{issue}, slots: []string{r.issue}, claims: []supervise.Claim{architect}})
}

func mustClaimTokenForConvertedKind(t *testing.T, r *upgradeRun, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(r.ptoken, r.issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (f *convertedKind) installPluginModel(t *testing.T) {
	t.Helper()
	r := f.r
	dir := filepath.Join(r.evidence, "writer-requests")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.pluginModel = &upgradeModel{t: t, dir: dir, issue: r.issue, implementer: string(f.plugin), controller: string(r.controller), issued: map[string]upgradeAction{}, outputs: map[string]string{}}
	front := serveRoleProfileHTTP(t, r.bind, r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, "read model request", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var modelReq roleProfileMessages
		if json.Unmarshal(body, &modelReq) == nil && ownTopic(modelReq.systemText(), func(token string) bool { return token == string(f.plugin) }) == string(f.plugin) {
			f.pluginModel.ServeHTTP(w, req)
			return
		}
		r.model.ServeHTTP(w, req)
	}))
	maps := r.kube.CoreV1().ConfigMaps(roleProfileNamespace)
	cm, err := maps.Get(t.Context(), upgradeRouteConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Data["models.yml"] = roleProfileModels(front)
	if _, err := maps.Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func (f *convertedKind) boot(s *upgradeStep, image string) {
	r, t := f.r, f.r.t
	r.boots++
	dir := filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := writeUpgradeConfig(t, upgradeFile{Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: f.daemonURL, EnvoyURL: r.listener,
		DispatchURL: f.front, NatsURLs: []string{r.natsURL}, EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext, RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile})
	r.cfg = loadRoleProfileConfig(t, file)
	r.cfg.Linger, r.cfg.ACPRoles, r.cfg.Gates.Design = 0, []claim.Role{claim.RoleImplementer}, config.DesignGateOff.Steps()
	r.cfg.Runtime.Kubernetes.Kubeconfig, r.cfg.Runtime.Kubernetes.Context = f.kube.config, "kind-proof"
	f.grace = r.cfg.PodUpdateGrace
	if f.grace != time.Minute {
		s.fail("old grace configuration = %s, want one minute", f.grace)
	}
	listen := upgradeSocketListen(r.streamSocket, r.streamPort)
	opts := overrides{listen: upgradeSocketListen(r.apiSocket, r.apiPort), githubAPI: r.github, idleTick: upgradeTick, orphanSweep: upgradeTick,
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}},
		streamListen: func(network, address string) (net.Listener, error) {
			l, err := listen(network, address)
			if err != nil {
				return nil, err
			}
			return &convertedKindListener{Listener: l, stream: &f.stream}, nil
		},
	}
	opts.environ = f.daemonEnv()
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLoggingFor(t, t, r.cfg, opts, log)
	s.note("daemon boot %d, project %s, configured image %s, former grace %s", r.boots, r.project, image, f.grace)
}

func (f *convertedKind) observeOriginal(s *upgradeStep) {
	r := f.r
	s.await(8*time.Minute, "installed launcher state with a real child and conversation", func() (bool, string) {
		pods := r.livePods(s)
		if len(pods) != 1 || pods[0].WorkerImage != r.images[0] {
			return false, fmt.Sprint(pods)
		}
		state, ok := f.stream.latest(pods[0].UID, string(claim.RoleImplementer), false)
		if !ok || state.Child == nil || state.Child.Agent == nil || state.Child.Agent.Session == "" || state.Child.PID <= 0 {
			return false, fmt.Sprintf("launcher state %+v", state)
		}
		r.pod1, r.session, f.generation, f.pid = pods[0], state.Child.Agent.Session, state.Child.Generation, state.Child.PID
		return true, r.session
	})
	f.processStamp = strings.TrimSpace(f.exec(s, `test -d "/proc/$1"; ps -p "$1" -o lstart=`, strconv.Itoa(f.pid)))
	if f.processStamp == "" {
		s.fail("launcher PID %d has no live process start", f.pid)
	}
	f.readStarted(s)
	r.report.OriginalProcess = releasePodProcess{PID: f.pid, Started: f.processStamp, Args: "converted agent: " + r.session}
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID {
		s.fail("read original pod before watching its eviction: %v", err)
	}
	if pod.Labels["legion.dev/project"] != strings.ToLower(r.project) || pod.Labels["legion.dev/issue"] != r.issue || len(pod.OwnerReferences) == 0 {
		s.fail("original pod labels or owning sandbox missing: %+v %+v", pod.Labels, pod.OwnerReferences)
	}
	secret := sandbox.ProvidersSecretName(r.ptoken)
	if pod.Namespace != r.cfg.Runtime.Kubernetes.Namespace || pod.Spec.ServiceAccountName != r.cfg.Runtime.Kubernetes.Pod.ServiceAccount ||
		r.cfg.EnvoyURL != r.listener || r.tools.natsURL != r.natsURL ||
		!slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool {
			return v.Secret != nil && v.Secret.SecretName == secret &&
				slices.ContainsFunc(v.Secret.Items, func(item corev1.KeyToPath) bool { return item.Key == "SESSION_DSN" })
		}) {
		s.fail("original worker %s/%s does not use this daemon's account, listener and session database Secret %s", pod.Namespace, pod.Name, secret)
	}
	s.note("worker service account %s/%s mounts database Secret %s and the daemon uses fixture listener %s",
		pod.Namespace, pod.Spec.ServiceAccountName, secret, r.listener)
	f.watch, err = r.kube.CoreV1().Pods(roleProfileNamespace).Watch(r.t.Context(), metav1.ListOptions{FieldSelector: "metadata.name=" + pod.Name, ResourceVersion: pod.ResourceVersion})
	if err != nil {
		s.fail("watch original pod: %v", err)
	}
	r.t.Cleanup(f.watch.Stop)
	s.note("original pod %s UID %s owner %+v image %s, child PID %d start %s generation %d session %s", pod.Name, pod.UID, pod.OwnerReferences, r.images[0], f.pid, f.processStamp, f.generation, r.session)
}

func (f *convertedKind) readStarted(s *upgradeStep) {
	r := f.r
	s.await(4*time.Minute, "dispatch task start writes the exact native task and bound session", func() (bool, string) {
		got := r.model.holding()
		if got == 0 {
			return false, r.claimLine()
		}
		for _, req := range r.model.since(0, "implementer") {
			_, out, ok := r.model.output(req.seq)
			_, raw, split := strings.Cut(out, "TASK-STARTED\n")
			if !ok || !split || json.NewDecoder(strings.NewReader(raw)).Decode(&f.started) != nil {
				continue
			}
			if f.started.Issue != r.issue || f.started.Session != r.session || f.started.Attempt == "" || f.started.BindingID == "" || f.started.Launch == 0 {
				return false, fmt.Sprintf("task file %+v", f.started)
			}
			r.heldRequest = got
			return true, fmt.Sprint(f.started)
		}
		return false, "the model has yet to see the task start file"
	})
	a, ok := taskAttemptOf(f.workflow(s), f.started.Attempt)
	if !ok || !a.Current || a.Task != convertedKindTask || !slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Number == f.started.Launch && l.Session == r.session && l.BindingID == f.started.BindingID && !l.Retired
	}) {
		s.fail("Dispatch did not confirm the exact attempt and binding from the worker's task file: %+v", a)
	}
	s.note("Dispatch's current task %s, attempt %s, launch %d, binding %s, team %s, session %s", f.started.TaskKey, f.started.Attempt, f.started.Launch, f.started.BindingID, f.started.TeamRun, r.session)
}

func (f *convertedKind) workflow(s *upgradeStep) dispatch.WorkflowSnapshot {
	var view dispatch.WorkflowSnapshot
	dispatchCall(s.r.t, f.board.base, http.MethodGet, "/api/v2/issues/"+s.r.issue+"/workflow", nil, &view)
	if view.Issue != s.r.issue {
		s.fail("read Dispatch workflow for %s: %+v", s.r.issue, view)
	}
	return view
}

func (f *convertedKind) exec(s *upgradeStep, script string, args ...string) string {
	r := f.r
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	base := []string{"--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace, "exec", r.pod1.Name, "-c", runtime.IssuePodContainer, "--", "sh", "-ec", script, "converted-image-drift"}
	out, err := exec.CommandContext(ctx, "kubectl", append(base, args...)...).CombinedOutput()
	if err != nil {
		s.fail("inspect original pod %s: %v: %s", r.pod1.UID, err, out)
	}
	return string(out)
}

func (f *convertedKind) run(name string) {
	r := f.r
	r.step("establish-"+name, func(s *upgradeStep) {
		switch name {
		case "active-turn":
			f.reportDuringTurn(s, true)
			f.active(s)
		case "launcher-state-unknown-after-restart":
			f.reportDuringTurn(s, false)
		case "waiting-for-checks", "waiting-for-own-job":
			f.declareWait(s, name == "waiting-for-own-job")
		case "unanswered-saved-report", "process-exit-with-pending-report", "backlog-stops-with-report-pending",
			"revoked-report-authority", "report-clears-first", "writer-clears-first":
			if f.pluginModel != nil {
				f.startWriter(s)
			}
			f.saveReport(s, convertedKindPending)
		case "another-run-after-not-yet":
			f.saveReport(s, convertedKindNotYet)
		case "unreadable-report":
			f.endTurn(s, nil, "")
			f.plantUnreadable(s)
		default:
			f.endTurn(s, nil, "")
		}
	})
	r.step("planned-update-of-original-image", func(s *upgradeStep) {
		if name == "another-run-after-not-yet" {
			f.stopRunner(s)
			status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/retry", nil, true)
			if status != http.StatusAccepted {
				s.fail("retry original claim for the new run: HTTP %d %s", status, body)
			}
			f.awaitNextRun(s)
		}
		r.d.stop()
		if name == "launcher-state-unknown-after-restart" {
			f.stream.withhold()
			r.t.Cleanup(f.stream.release)
		}
		f.boot(s, r.images[1])
		f.openDue(s)
	})
	var released time.Time
	r.step("release-"+name, func(s *upgradeStep) {
		switch name {
		case "active-turn":
			f.crossGrace(s, "working", "unfinishedTask")
			turn := f.active(s)
			ended := f.endTurn(s, nil, turn)
			released = ended.at
		case "unfinished-between-turns", "accepted-work":
			f.crossGrace(s, "unfinishedTask", "working")
			f.activeAttempt(s)
			released = f.reportFromIdle(s)
		case "process-exit":
			f.crossGrace(s, "unfinishedTask", "working")
			released = f.exit(s)
		case "waiting-for-checks", "waiting-for-own-job":
			f.crossGrace(s, "unfinishedTask", "working")
			f.observeWait(s, name == "waiting-for-own-job")
			if name == "waiting-for-own-job" {
				marker := convertedKindMarker(claim.RoleImplementer, "own-job")
				f.exec(s, `test -f "$1-pid"; touch "$1-stop"`, marker)
				imageDriftExec(s, "the declared job completed", `test -f `+strconv.Quote(marker+"-done"), true)
			}
			released = f.reportFromIdle(s)
			f.waitEnded(s)
		case "launcher-state-unknown-after-restart":
			f.crossGrace(s, "turnUnread", "unfinishedTask")
			state, ok := f.stream.latest(r.pod1.UID, string(claim.RoleImplementer), true)
			if !ok || state.Child == nil || state.Child.Generation != f.generation || state.Child.PID != f.pid || state.Child.Agent == nil || state.Child.Agent.Session != r.session {
				s.fail("missing the withheld original launcher's state: %+v", state)
			}
			f.still(s)
			released = time.Now()
			f.stream.release()
		case "unanswered-saved-report":
			f.crossGrace(s, "reportOwed", "working")
			released = f.acceptReport(s)
		case "process-exit-with-pending-report":
			f.crossGrace(s, "reportOwed", "working")
			at := f.signalExit(s)
			f.hold(s, at, "reportOwed", "working")
			stopped := f.stopRunner(s)
			f.hold(s, stopped, "unsent", "")
			f.pending(s)
			released = f.acceptReport(s)
		case "backlog-stops-with-report-pending":
			f.crossGrace(s, "reportOwed", "working")
			f.backlog(s)
			return
		case "revoked-report-authority":
			f.crossGrace(s, "reportOwed", "working")
			stopped := f.stopRunner(s)
			f.hold(s, stopped, "unsent", "")
			released = f.retireAuthority(s)
		case "another-run-after-not-yet", "unreadable-report":
			released = f.due
		case "report-clears-first", "writer-clears-first":
			released = f.releaseMixed(s, name == "report-clears-first")
		case "undeclared-job":
			f.crossGrace(s, "unfinishedTask", "working")
			startImageDriftUndeclaredJob(s)
			holdImageDriftBudget(s)
			released = f.exit(s)
			liftImageDriftBudget(s, f.kube, true, released)
		case "replaced-attempt":
			f.crossGrace(s, "unfinishedTask", "working")
			released = f.replaceAttempt(s)
		case "removed-task":
			f.crossGrace(s, "unfinishedTask", "working")
			released = f.removeTask(s)
		default:
			s.fail("unknown converted case %s", name)
		}
	})
	if name != "backlog-stops-with-report-pending" {
		r.step("eviction-follows-release-and-names-original-uid", func(s *upgradeStep) { f.evicted(s, released) })
	}
	r.step("observed-kubernetes-and-launcher-without-job-scan", f.noJobScan)
}

func (f *convertedKind) openDue(s *upgradeStep) {
	r := f.r
	before := time.Now()
	var answer api.PodUpdateResponse
	s.await(3*time.Minute, "the controller to open the real update round for the original image", func() (bool, string) {
		grant := (&handoffRow{t: r.t, d: r.d}).controllerGrant()
		status, raw := r.d.request(http.MethodPost, "/legion/v1/issues/pod-update", api.PodUpdateRequest{GrantID: grant, Issue: r.issue}, false)
		if status != http.StatusOK {
			return false, fmt.Sprintf("HTTP %d %s", status, raw)
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			s.fail("read update round: %v (%s)", err, raw)
		}
		return answer.Round == supervise.PodRound(r.pod1.UID), string(raw)
	})
	f.due = before
	f.dueConfirmed = time.Now()
	s.note("controller's round %s for original image %s, new image %s, reasons %q, requested at %s", answer.Round, r.images[0], r.images[1], answer.Reasons, before.Format(time.RFC3339Nano))
}

func (f *convertedKind) active(s *upgradeStep) string {
	r := f.r
	return s.await(time.Minute, "a live ACP turn of the original process", func() (bool, string) {
		state, ok := f.stream.latest(r.pod1.UID, string(claim.RoleImplementer), false)
		if !ok || state.Child == nil || state.Child.Agent == nil || state.Child.Agent.Turn == "" ||
			state.Child.Generation != f.generation || state.Child.Agent.Session != r.session || state.Child.PID != f.pid || r.model.holding() == 0 {
			return false, fmt.Sprintf("launcher %+v, model request %d", state, r.model.holding())
		}
		s.note("launcher reports turn %s of session %s and PID %d; provider response %d is open", state.Child.Agent.Turn, r.session, f.pid, r.model.holding())
		return true, state.Child.Agent.Turn
	})
}

func (f *convertedKind) activeAttempt(s *upgradeStep) {
	a, found := taskAttemptOf(f.workflow(s), f.started.Attempt)
	if !found || !a.Current || a.Report != nil {
		s.fail("attempt %s has already ended: %+v", f.started.Attempt, a)
	}
	s.note("Dispatch still shows current attempt %s, launch %d, with no report", a.ID, f.started.Launch)
}

func (f *convertedKind) endTurn(s *upgradeStep, action *upgradeAction, turn string) convertedKindFrame {
	r := f.r
	at := time.Now()
	if held := r.model.holding(); held == 0 || !r.model.let(held, action) {
		s.fail("the provider turn ended before it could be released")
	}
	var ended convertedKindFrame
	s.await(4*time.Minute, "the original launcher's turn-end frame", func() (bool, string) {
		var found bool
		ended, found = f.stream.endAfter(r.pod1.UID, r.session, f.generation, turn, at)
		return found, fmt.Sprintf("%+v", ended.end)
	})
	s.note("observed turn %s end from session %s generation %d of original UID %s at %s", ended.end.End.Turn,
		r.session, ended.end.Generation, r.pod1.UID, ended.at.Format(time.RFC3339Nano))
	return ended
}

func (f *convertedKind) declareWait(s *upgradeStep, own bool) {
	wake := time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339)
	flags, reason := "--no-own-job", "fixture checks"
	command := ""
	if own {
		flags, reason = "--own-job", "fixture job"
		marker := convertedKindMarker(claim.RoleImplementer, "own-job")
		command = fmt.Sprintf(`marker=%q
nohup sh -c 'until test -e "$1-stop"; do sleep 1; done; touch "$1-done"' own-job "$marker" </dev/null >/dev/null 2>&1 &
echo "$!" >"$marker-pid"
`, marker)
	}
	f.endTurn(s, &upgradeAction{kind: "wait", command: command + fmt.Sprintf("dispatch declare-wait --waiting-on %q --wake-at %q %s", reason, wake, flags)}, "")
	f.observeWait(s, own)
}

func (f *convertedKind) observeWait(s *upgradeStep, own bool) {
	s.await(2*time.Minute, "the exact Dispatch wait of the installed worker", func() (bool, string) {
		for _, w := range f.workflow(s).TaskWaits() {
			if w.Attempt == f.started.Attempt && w.Launch == f.started.Launch && w.Session == f.started.Session &&
				w.ID != "" && w.Current && w.OwnJob != nil && *w.OwnJob == own && w.WakeAt.After(time.Now()) {
				f.waitID = w.ID
				s.note("current wait %s for %q, own-job=%t, launch %d, session %s, deadline %s", w.ID, w.WaitingOn, own, w.Launch, w.Session, w.WakeAt)
				return true, w.ID
			}
		}
		return false, "no current wait with the original attempt, launch, session and job kind"
	})
	if own {
		f.exec(s, `kill -0 "$(cat "$1-pid")"`, convertedKindMarker(claim.RoleImplementer, "own-job"))
	}
}

func (f *convertedKind) waitEnded(s *upgradeStep) {
	s.await(2*time.Minute, "Dispatch ends the original worker's declared wait", func() (bool, string) {
		for _, w := range f.workflow(s).TaskWaits() {
			if w.ID == f.waitID && w.Attempt == f.started.Attempt && !w.Current && w.EndedAt != nil {
				s.note("original wait %s ended at %s with reason %s", w.ID, w.EndedAt, w.EndReason)
				return true, w.ID
			}
		}
		return false, f.waitID
	})
}

func (f *convertedKind) hold(s *upgradeStep, after time.Time, present, absent string) {
	r := f.r
	line := s.await(3*time.Minute, "eligible sweep still observes "+present, func() (bool, string) {
		f.still(s)
		for raw := range strings.Lines(r.d.logs.String()) {
			var event map[string]any
			if json.Unmarshal([]byte(raw), &event) != nil || event["issue"] != r.issue || event["pod"] != r.pod1.UID {
				continue
			}
			ts, err := time.Parse(time.RFC3339Nano, fmt.Sprint(event["time"]))
			if err != nil || ts.Before(after) {
				continue
			}
			if present == "unsent" && strings.Contains(fmt.Sprint(event["reason"]), "holds 1 unsent reports") {
				return true, strings.TrimSpace(raw)
			}
			if present == "background" && !strings.Contains(fmt.Sprint(event[present]), "async-job") {
				continue
			}
			if event["msg"] == backgroundWaitLine && event[present] != nil && (absent == "" || event[absent] == nil) {
				return true, strings.TrimSpace(raw)
			}
		}
		return false, r.claimLine()
	})
	s.note("original pod UID %s retained with zero eviction calls: %s", r.pod1.UID, line)
}

func (f *convertedKind) crossGrace(s *upgradeStep, present, absent string) {
	f.hold(s, f.due, present, absent)
	f.hold(s, f.dueConfirmed.Add(f.grace+time.Second), present, absent)
	s.note("the installed clock elapsed %s after the confirmed update round, exceeding the former %s grace", time.Since(f.dueConfirmed).Round(time.Second), f.grace)
}

func (f *convertedKind) still(s *upgradeStep) {
	r := f.r
	if got := f.kube.evictions(); len(got) != 0 {
		s.fail("want the original UID %s and no eviction while held, got %+v", r.pod1.UID, got)
	}
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID || pod.DeletionTimestamp != nil {
		s.fail("want the original pod %s and no eviction, got %+v, %v", r.pod1.UID, pod, err)
	}
}

func (f *convertedKind) evicted(s *upgradeStep, released time.Time) {
	r := f.r
	f.kube.assertEviction(s)
	calls := f.kube.evictions()
	if released.IsZero() || len(calls) == 0 {
		s.fail("missing eviction request or release time: %+v, %s", calls, released)
	}
	first := slices.MinFunc(calls, func(a, b imageDriftKubernetesCall) int { return a.At.Compare(b.At) })
	if !first.At.After(released) {
		s.fail("eviction request %+v did not follow the observed release at %s", calls, released)
	}
	f.receipt.Release, f.receipt.FirstEviction = &released, &first
	ctx, cancel := context.WithTimeout(r.t.Context(), 3*time.Minute)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			s.fail("Kubernetes did not mark original UID %s EvictionByEvictionAPI: %v", r.pod1.UID, ctx.Err())
		case event, ok := <-f.watch.ResultChan():
			if !ok || event.Type == watch.Error {
				s.fail("original pod watch ended: %+v", event)
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok || string(pod.UID) != r.pod1.UID {
				continue
			}
			evicted := slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
				return c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue && c.Reason == "EvictionByEvictionAPI"
			})
			if event.Type == watch.Deleted && !evicted {
				s.fail("original pod left without EvictionByEvictionAPI")
			}
			if evicted {
				r.report.EvictedUID = r.pod1.UID
				replacement := s.await(3*time.Minute, "original Kubernetes UID becomes absent", func() (bool, string) {
					got, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
					if apierrors.IsNotFound(err) {
						return true, "original pod absent"
					}
					if err == nil && string(got.UID) != r.pod1.UID {
						if upgradePodOf(*got).WorkerImage != r.images[1] {
							s.fail("successor UID %s does not use the new image", got.UID)
						}
						return true, fmt.Sprintf("successor UID %s", got.UID)
					}
					return false, fmt.Sprint(err)
				})
				if f.expectSuccessor {
					s.await(5*time.Minute, "a distinct successor UID running the new image", func() (bool, string) {
						for _, pod := range r.livePods(s) {
							if pod.UID != r.pod1.UID && !pod.Deleting && pod.Phase == string(corev1.PodRunning) && pod.WorkerImage == r.images[1] {
								r.report.Successor = &pod
								s.note("receipt preceded eviction of %s and successor pod %s UID %s image %s", r.pod1.UID, pod.Name, pod.UID, r.images[1])
								return true, pod.UID
							}
						}
						return false, r.claimLine()
					})
				}
				s.note("first eviction request at %s followed the observed release at %s; original UID %s had EvictionByEvictionAPI; %s",
					first.At.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano), r.pod1.UID, replacement)
				return
			}
		}
	}
}

const convertedReportCommand = `set -eu
commit=$(git rev-parse --verify HEAD)
body=$(printf '%s%s%s' \
  '{"summary":"Converted image update fixture finished","commit":"' "$commit" \
  '","body":"{\"summary\":\"Converted image update fixture finished\"}"}')
dispatch report --body "$body"
printf '\nREPORT-COMMAND-RETURNED\n'`

func (f *convertedKind) saveReport(s *upgradeStep, mode int32) {
	f.reports.mode.Store(mode)
	since := time.Now()
	if !s.r.model.let(s.r.model.holding(), &upgradeAction{kind: "report", command: convertedReportCommand}) {
		s.fail("the task's open turn did not accept the real dispatch report command")
	}
	s.await(4*time.Minute, "the exact saved submission reaches the Dispatch boundary", func() (bool, string) {
		request, ok := f.reports.submission(f.started.Attempt)
		if !ok {
			return false, "no report request"
		}
		if request.Binding != f.started.BindingID || request.Launch != f.started.Launch ||
			request.Key == "" || !request.At.After(since) || request.Summary != convertedKindReportSummary {
			s.fail("unexpected report request %+v", request)
		}
		s.note("saved report key %s, attempt %s, launch %d, binding %s, gate mode %d", request.Key, f.started.Attempt, request.Launch, request.Binding, mode)
		return true, request.Key
	})
	if mode == convertedKindPending {
		f.pending(s)
		return
	}
	f.awaitReportState(s, 1, 0)
	request, ok := f.reports.find(f.started.Attempt, func(row convertedKindReport) bool { return row.Status == http.StatusServiceUnavailable })
	if !ok || request.Key == "" {
		s.fail("the not-yet answer for the saved report was not observed")
	}
	s.note("Dispatch boundary returned HTTP 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE under key %s", request.Key)
	f.readSavedReport(s)
}

func (f *convertedKind) pending(s *upgradeStep) {
	f.awaitReportState(s, 1, 1)
	f.still(s)
	original, ok := taskAttemptOf(f.workflow(s), f.started.Attempt)
	if !ok || original.Report != nil {
		s.fail("the unopened Dispatch response gate still produced a receipt for the original attempt: %+v", original)
	}
	f.readSavedReport(s)
}

func (f *convertedKind) readSavedReport(s *upgradeStep) launcherwire.SavedReport {
	request, ok := f.reports.submission(f.started.Attempt)
	if !ok || request.Key == "" {
		s.fail("no report key is available for task attempt %s", f.started.Attempt)
	}
	dir := filepath.Join(launcher.RoleStateHome(string(claim.RoleImplementer)), "agent", "saved")
	raw := f.exec(s, `cat "$1"`, filepath.Join(dir, request.Key+launcherwire.SavedRequestSuffix))
	parsed, err := launcherwire.DecodeSavedRequest([]byte(raw))
	saved, ok := parsed.(launcherwire.SavedReport)
	if err != nil || !ok || saved.Key != request.Key || saved.Issue != f.started.Issue || saved.Attempt != f.started.Attempt ||
		saved.Launch != f.started.Launch || saved.BindingID != f.started.BindingID || saved.Session != f.started.Session {
		s.fail("the report on the original pod does not have the observed attempt, key, binding, launch and session (%v)", err)
	}
	s.note("original pod has saved report %s at %s for attempt %s launch %d session %s", saved.Key, saved.SavedAt, saved.Attempt, saved.Launch, saved.Session)
	return saved
}

func (f *convertedKind) awaitReportState(s *upgradeStep, unsent, unanswered int) {
	r := f.r
	s.await(3*time.Minute, "the installed launcher's report counts", func() (bool, string) {
		state, ok := f.stream.latest(r.pod1.UID, string(claim.RoleImplementer), false)
		if !ok || state.UnsentReportsUnknown || state.UnsentReports != unsent || state.UnansweredReports != unanswered {
			return false, fmt.Sprintf("unsent %d, unanswered %d, unknown %t, state observed %t", state.UnsentReports, state.UnansweredReports, state.UnsentReportsUnknown, ok)
		}
		s.note("launcher of %s reports %d unsent and %d unanswered", r.pod1.UID, unsent, unanswered)
		return true, "known report counts"
	})
}

func (f *convertedKind) reportDuringTurn(s *upgradeStep, keepTurn bool) {
	r := f.r
	held := r.model.holding()
	at := time.Now()
	if !r.model.let(held, &upgradeAction{kind: "report", holdEnd: keepTurn, command: convertedReportCommand}) {
		s.fail("the model did not accept the report command for its active turn")
	}
	f.awaitReceipt(s)
	if keepTurn {
		s.await(2*time.Minute, "the same turn's next provider request is still held", func() (bool, string) {
			now := r.model.holding()
			return now != 0 && now != held, fmt.Sprint(now)
		})
		return
	}
	s.await(2*time.Minute, "launcher sends the end after the accepted report", func() (bool, string) {
		end, ok := f.stream.endAfter(r.pod1.UID, r.session, f.generation, "", at)
		return ok, fmt.Sprintf("%+v", end.end)
	})
}

func (f *convertedKind) reportFromIdle(s *upgradeStep) time.Time {
	f.still(s)
	f.r.model.enqueue(upgradeAction{kind: "report", command: convertedReportCommand})
	f.tell(s, f.r.implementer, "Finish the fixture and submit its report.")
	return f.awaitReceipt(s)
}

func (f *convertedKind) acceptReport(s *upgradeStep) time.Time {
	f.pending(s)
	at := time.Now()
	f.reports.mode.Store(convertedKindForward)
	got := f.awaitReceipt(s)
	if got.Before(at) {
		s.fail("the report was accepted before the response gate opened")
	}
	return got
}

func (f *convertedKind) awaitReceipt(s *upgradeStep) time.Time {
	var at time.Time
	s.await(4*time.Minute, "real Dispatch readback shows the accepted report under the original launch", func() (bool, string) {
		row, ok := f.reports.accepted(f.started.Attempt)
		if !ok {
			return false, "no completed Dispatch response"
		}
		got, err := f.client.RunReportReceipt(s.r.t.Context(), f.started.Issue, f.started.Attempt, row.Receipt.ID)
		if err != nil || got.ID == "" || got.ID != row.Receipt.ID || !got.ForLaunch(f.started.Issue, f.started.Attempt, f.started.Launch, f.started.Session) ||
			got.Commit != f.r.origin.head(f.r.origin.branch) || got.Summary != convertedKindReportSummary ||
			got.Status != report.Accepted && got.Status != report.Applied {
			s.fail("Dispatch readback does not match the launcher submission: got %+v, wire %+v, error %v", got, row, err)
		}
		attempt, found := taskAttemptOf(f.workflow(s), f.started.Attempt)
		if !found || attempt.Report == nil || attempt.Report.ID != got.ID || attempt.Report.ReceivedAt == nil {
			return false, "the workflow snapshot has not published the exact receipt's storage time"
		}
		at = attempt.Report.ReceivedAt.UTC()
		f.receipt.AcceptedReport = attempt.Report
		s.note("Dispatch accepted key %s as receipt %s for attempt %s launch %d session %s and commit %s at %s (readback status %s)", row.Key, got.ID, got.Run, got.Launch, got.Session, got.Commit, at, got.Status)
		return true, got.ID
	})
	return at
}

func (f *convertedKind) tell(s *upgradeStep, token claim.Token, text string) {
	r := f.r
	if err := rigPublishKept(r.t.Context(), r.listener, r.tools.envoyToken, "notifications.role."+string(token), text, nil,
		"converted-drift-"+upgradeHex(r.t, 8), rigLaunchSession); err != nil {
		s.fail("publish the worker's next turn: %v", err)
	}
}

func (f *convertedKind) exit(s *upgradeStep) time.Time {
	return f.awaitExit(s, f.signalExit(s))
}

func (f *convertedKind) signalExit(s *upgradeStep) time.Time {
	r := f.r
	f.still(s)
	at := time.Now()
	f.exec(s, `test "$(ps -p "$1" -o lstart= | xargs)" = "$2"
kill -KILL "$1"
while test -d "/proc/$1"; do sleep .1; done`, strconv.Itoa(f.pid), strings.Join(strings.Fields(f.processStamp), " "))
	s.note("signalled the exact original pod %s PID %d and observed disappearance from /proc", r.pod1.UID, f.pid)
	return at
}

func (f *convertedKind) awaitExit(s *upgradeStep, after time.Time) time.Time {
	r := f.r
	var observed time.Time
	s.await(2*time.Minute, "the installed launcher reports exit of the original process generation", func() (bool, string) {
		exit, at := f.stream.exitAfter(r.pod1.UID, string(claim.RoleImplementer), f.generation, after)
		if !at.IsZero() {
			observed = at.UTC()
			s.note("launcher reports generation %d exited with code %d and signal %q, arriving at %s", exit.Generation, exit.Code, exit.Signal, observed)
		}
		return !observed.IsZero(), fmt.Sprintf("%+v", exit)
	})
	r.report.OriginalExited = &observed
	return observed
}

func (f *convertedKind) stopRunner(s *upgradeStep) time.Time {
	r := f.r
	f.still(s)
	at := time.Now()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/stop", nil, true)
	if status != http.StatusOK {
		s.fail("stop the original converted runner without waiting for its report: HTTP %d %s", status, body)
	}
	return f.awaitExit(s, at)
}

func (f *convertedKind) backlog(s *upgradeStep) {
	r := f.r
	f.pending(s)
	at := time.Now()
	dispatchCallAs(r.t, f.board.base, http.MethodPatch, "/api/v2/issues/"+r.issue, map[string]string{"status": "backlog"}, nil, asPerson)
	f.awaitExit(s, at)
	if elapsed := time.Since(at); elapsed > 45*time.Second {
		s.fail("Backlog took %s to stop the process while the report was unanswered, want at most 45 seconds", elapsed)
	}
	f.still(s)
	view := f.workflow(s)
	if view.Status != "backlog" || view.Lifecycle == nil || view.Lifecycle.Holding == nil {
		s.fail("Dispatch did not record a holding Backlog stop: %+v", view.Lifecycle)
	}
	if _, accepted := f.reports.accepted(f.started.Attempt); accepted {
		s.fail("the Backlog stop waited for the open report's delivery")
	}
	f.exec(s, `test ! -d "/proc/$1"`, strconv.Itoa(f.pid))
	f.readSavedReport(s)
	s.note("Backlog immediately stopped generation %d, PID %d in original pod %s after %s while Dispatch still withheld the report", f.generation, f.pid, r.pod1.UID, time.Since(at).Round(time.Millisecond))
}

func (f *convertedKind) retireAuthority(s *upgradeStep) time.Time {
	r := f.r
	f.still(s)
	saved := f.readSavedReport(s)
	var input report.Submission
	if err := json.Unmarshal([]byte(saved.Body), &input); err != nil {
		s.fail("decode the original saved report body: %v", err)
	}
	input.BindingID, input.Session = uuid.NewString(), ""
	body, err := json.Marshal(input)
	if err != nil {
		s.fail("encode the invalid binding in the report body: %v", err)
	}
	saved.Body = string(body)
	data, err := json.Marshal(saved)
	if err != nil {
		s.fail("encode the report with its original saved identity: %v", err)
	}
	path := filepath.Join(launcher.RoleStateHome(string(claim.RoleImplementer)), "agent", "saved", saved.Key+launcherwire.SavedRequestSuffix)
	f.exec(s, `cp -p -- "$1" "$1.tmp"; printf '%s' "$2" >"$1.tmp"; mv -- "$1.tmp" "$1"`, path, string(data))
	if changed := f.readSavedReport(s); changed.Body != saved.Body {
		s.fail("the saved request on pod %s does not contain the binding treatment", r.pod1.UID)
	}
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID || pod.Status.PodIP == "" {
		s.fail("read the original sender's pod IP for the report refusal: %v", err)
	}
	retired, err := f.client.RetireReportLaunch(r.t.Context(), f.started.Issue, f.started.Attempt, f.started.Launch)
	if err != nil || !retired.Retired {
		s.fail("retire the original sender at Dispatch: %+v %v", retired, err)
	}
	attempt, found := taskAttemptOf(f.workflow(s), f.started.Attempt)
	index := slices.IndexFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == f.started.Launch
	})
	if !found || index < 0 || !attempt.Launches[index].Retired {
		s.fail("Dispatch did not record retirement of attempt %s launch %d: %+v", f.started.Attempt, f.started.Launch, attempt.Launches)
	}
	s.note("Dispatch shows attempt %s launch %d retired with snapshot binding %q. The saved report names binding %s",
		f.started.Attempt, f.started.Launch, attempt.Launches[index].BindingID, saved.BindingID)
	f.reports.rejectedBinding = input.BindingID
	f.reports.mode.Store(convertedKindRejectBinding)
	s.await(3*time.Minute, "the original launcher observes a coded refusal of the retired sender", func() (bool, string) {
		x, ok := f.reports.refused(f.started.Attempt)
		if !ok || x.Key != saved.Key {
			return false, "no RUN_REPORT_FORBIDDEN reply"
		}
		if x.Source != pod.Status.PodIP || x.Body != saved.Body || x.Launch != saved.Launch || x.Binding != input.BindingID {
			s.fail("the actual Dispatch refusal did not answer the changed report body sent from original pod %s", r.pod1.UID)
		}
		state, seen := f.stream.latest(r.pod1.UID, string(claim.RoleImplementer), false)
		if !seen || !slices.ContainsFunc(state.ReportAuthorityRefusals, func(refused shimwire.LauncherReportAuthorityRefusal) bool {
			return refused.Key == saved.Key && refused.Issue == saved.Issue && refused.Attempt == saved.Attempt &&
				refused.Launch == saved.Launch && refused.BindingID == saved.BindingID
		}) {
			return false, fmt.Sprintf("the launcher did not classify the exact authority refusal: %+v", state.ReportAuthorityRefusals)
		}
		s.note("Dispatch refused the modified body of report %s from pod %s with HTTP 403 RUN_REPORT_FORBIDDEN, and the launcher classified it under the retired outer binding %s",
			x.Key, r.pod1.UID, f.started.BindingID)
		return true, x.Key
	})
	return f.dispatchTransition(s, "retired", saved.Attempt, saved.Launch)
}

func (f *convertedKind) awaitNextRun(s *upgradeStep) {
	r := f.r
	s.await(4*time.Minute, "another converted run in the same pod after the not-yet answer", func() (bool, string) {
		f.still(s)
		state, ok := f.stream.latest(r.pod1.UID, string(claim.RoleImplementer), false)
		if !ok || state.Child == nil || state.Child.Agent == nil || state.Child.Generation <= f.generation || state.Child.PID == f.pid || state.UnsentReportsUnknown || state.UnsentReports != 0 {
			return false, fmt.Sprintf("%+v", state)
		}
		s.note("successor generation %d PID %d session %s issued fresh launcher state on pod %s with zero report holds after generation %d", state.Child.Generation, state.Child.PID, state.Child.Agent.Session, r.pod1.UID, f.generation)
		return true, state.Child.Agent.Session
	})
	f.readSavedReport(s)
}

func (f *convertedKind) plantUnreadable(s *upgradeStep) {
	saved := filepath.Join(launcher.RoleStateHome(string(claim.RoleImplementer)), "agent", "saved")
	f.exec(s, `test -f "$1/task.json"; ln -s "$1/fixture-absent" "$1/unreadable-report.json"; test -L "$1/unreadable-report.json"; if cat "$1/unreadable-report.json" >/dev/null 2>&1; then exit 1; fi`, saved)
	f.exit(s)
	f.awaitReportState(s, 0, 0)
	s.note("the installed report directory held a file the kernel could not open and the launcher named zero holds after the original process ended")
}

func convertedKindMarker(role claim.Role, suffix string) string {
	return filepath.Join(launcher.RoleStateHome(string(role)), "converted-drift-"+suffix)
}

type convertedWriterActivity struct {
	at      time.Time
	sampled time.Time
	session string
	work    claim.BackgroundWork
}

type convertedWriterDone struct {
	at      time.Time
	written time.Time
	uid     string
}

const convertedWriterDonePath = "/fixture/writer-done"

func (f *convertedKind) observeWriterActivity(t *testing.T) {
	t.Helper()
	r := f.r
	next := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(r.apiPort))})
	f.daemonURL = serveRoleProfileHTTP(t, r.bind, r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == convertedWriterDonePath {
			at := time.Now()
			data, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 256))
			written, timeErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
			uid := req.Header.Get("Fixture-Pod-UID")
			if err != nil || timeErr != nil || uid == "" {
				http.Error(w, "the writer must supply its completion clock and pod UID", http.StatusBadRequest)
				return
			}
			f.activityMu.Lock()
			if f.writerDone.at.IsZero() {
				f.writerDone = convertedWriterDone{at: at, written: written, uid: uid}
			}
			f.activityMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/legion/v1/claims/activity" {
			next.ServeHTTP(w, req)
			return
		}
		at := time.Now()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, "could not read the activity report", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var activity claim.ActivityRequest
		if json.Unmarshal(body, &activity) != nil || activity.ClaimToken != f.plugin {
			next.ServeHTTP(w, req)
			return
		}
		response := httptest.NewRecorder()
		next.ServeHTTP(response, req)
		if response.Code == http.StatusNoContent {
			f.activityMu.Lock()
			f.writerActivity = append(f.writerActivity, convertedWriterActivity{
				at: at, sampled: activity.Activity.At, session: activity.SessionID, work: activity.Activity.BackgroundWork,
			})
			f.activityMu.Unlock()
		}
		for name, values := range response.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(response.Code)
		_, _ = io.Copy(w, response.Body)
	}))
}

func (f *convertedKind) writerReport(after, sampledAfter time.Time, running bool) (convertedWriterActivity, bool) {
	f.activityMu.Lock()
	defer f.activityMu.Unlock()
	for _, sample := range f.writerActivity {
		if sample.at.After(after) && sample.sampled.After(sampledAfter) && sample.session == f.writerSession && sample.work.Running == running &&
			(!running || slices.Contains(sample.work.Kinds, "async-job")) {
			return sample, true
		}
	}
	return convertedWriterActivity{}, false
}

func (f *convertedKind) startWriter(s *upgradeStep) {
	r := f.r
	marker := convertedKindMarker(claim.RoleTester, "writer")
	f.pluginModel.enqueue(upgradeAction{kind: "writer", background: true, command: fmt.Sprintf(`set -eu
marker=%q
until test -f "$marker-stop"; do
  printf writing >"$marker"
  sleep 1
done
printf done >"$marker"
date -u '+%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ' |
  curl --fail --silent --show-error --max-time 10 -H "Fixture-Pod-UID: ${POD_UID:?}" \
    --data-binary @- %q`, marker, f.daemonURL+convertedWriterDonePath)})
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{
		Tree: r.issue, Issue: r.issue, Role: claim.RoleTester, OldPrompt: "Start the fixture writer.",
	}, true)
	if status != http.StatusCreated {
		s.fail("start the separate installed plugin worker: HTTP %d %s", status, body)
	}
	imageDriftExec(s, "the plugin's active writer", `test "$(cat `+strconv.Quote(marker)+`)" = writing`, true)
	s.await(time.Minute, "a plugin process on the original pod", func() (bool, string) {
		pid, ok, err := readPodRoleProcess(r.kubeconfig, r.kubeContext, roleProfileNamespace, r.pod1.Name, claim.RoleTester)
		if err == nil && ok {
			worker := operatorClaimOf(r.listed(f.plugin))
			if worker.Session == "" || worker.Generation == 0 || worker.Locator == nil || worker.Locator.Sandbox == nil ||
				worker.Locator.Sandbox.PodUID != r.pod1.UID {
				return false, "the writer's exact plugin session, generation and pod UID are not registered"
			}
			f.writerSession, f.writerGeneration = worker.Session, worker.Generation
			s.note("plugin claim %s PID %d started %s on pod %s", f.plugin, pid.PID, pid.Started, r.pod1.UID)
		}
		return err == nil && ok, fmt.Sprintf("%+v: %v", pid, err)
	})
	s.await(time.Minute, "the original plugin session reports its running writer to the daemon", func() (bool, string) {
		got, ok := f.writerReport(time.Time{}, time.Time{}, true)
		saved, found, err := r.st.ClaimActivity(r.t.Context(), f.plugin, f.writerGeneration)
		if !ok || err != nil || !found || !saved.Background || saved.At.Before(got.sampled) {
			return false, fmt.Sprintf("running sample %+v, stored %+v: %v", got, saved, err)
		}
		s.note("the daemon accepted the running async-job report from plugin session %s at %s", got.session, got.at.Format(time.RFC3339Nano))
		return true, fmt.Sprintf("%+v", got)
	})
}

func (f *convertedKind) stopWriter(s *upgradeStep) time.Time {
	f.still(s)
	worker := operatorClaimOf(f.r.listed(f.plugin))
	if worker.Session != f.writerSession || worker.Generation != f.writerGeneration ||
		worker.Locator == nil || worker.Locator.Sandbox == nil || worker.Locator.Sandbox.PodUID != f.r.pod1.UID {
		s.fail("the original plugin writer changed before its release: %+v", worker)
	}
	signalled := time.Now()
	marker := convertedKindMarker(claim.RoleTester, "writer")
	f.exec(s, `test "$(cat "$1")" = writing; touch "$1-stop"`, marker)
	var done convertedWriterDone
	s.await(time.Minute, "the original pod's writer sends its completion marker", func() (bool, string) {
		f.activityMu.Lock()
		defer f.activityMu.Unlock()
		done = f.writerDone
		if !done.at.IsZero() && (done.uid != f.r.pod1.UID || !done.at.After(signalled)) {
			s.fail("the writer completion marker does not follow the signal on the original pod: %+v", done)
		}
		return !done.at.IsZero(), fmt.Sprintf("%+v", done)
	})
	s.note("writer completion marker from original UID %s at %s, worker clock %s", done.uid,
		done.at.Format(time.RFC3339Nano), done.written.Format(time.RFC3339Nano))
	var ended convertedWriterActivity
	s.await(time.Minute, "the daemon accepts a fresh idle sample after the original writer completes", func() (bool, string) {
		var found bool
		ended, found = f.writerReport(done.at, done.written, false)
		return found, fmt.Sprintf("%+v", ended)
	})
	f.receipt.Writer = &convertedWriterReceipt{
		PodUID: done.uid, Session: f.writerSession, Generation: f.writerGeneration,
		Completed: done.at.UTC(), WriterTime: done.written.UTC(), Idle: ended.at.UTC(), Sampled: ended.sampled.UTC(),
	}
	s.note("observed writer end from plugin session %s generation %d of original UID %s at %s, worker sample %s", f.writerSession,
		f.writerGeneration, done.uid, ended.at.Format(time.RFC3339Nano), ended.sampled.Format(time.RFC3339Nano))
	return ended.at
}

func (f *convertedKind) releaseMixed(s *upgradeStep, reportFirst bool) time.Time {
	f.crossGrace(s, "background", "")
	f.hold(s, f.dueConfirmed.Add(f.grace+time.Second), "reportOwed", "")
	if reportFirst {
		got := f.acceptReport(s)
		f.hold(s, got, "background", "reportOwed")
		ended := f.stopWriter(s)
		if !ended.After(got) {
			s.fail("observed writer end at %s before the report was accepted at %s", ended, got)
		}
		return ended
	}
	got := f.stopWriter(s)
	f.hold(s, got.Add(upgradeTick), "reportOwed", "background")
	accepted := f.acceptReport(s)
	if !accepted.After(got) {
		s.fail("report was accepted at %s before observing the writer end at %s", accepted, got)
	}
	return accepted
}

func (f *convertedKind) controlClusterJobRequest(s *upgradeStep) {
	cfg, err := kubeClient(config.Kubernetes{Kubeconfig: f.kube.config, Context: "kind-proof"})
	if err != nil {
		s.fail("read the observed daemon kubeconfig: %v", err)
	}
	const jobs = "/apis/batch/v1/jobs"
	ctx, cancel := context.WithTimeout(s.r.t.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Host+jobs, nil)
	if err != nil {
		s.fail("make a cluster-wide jobs request: %v", err)
	}
	before := time.Now()
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		s.fail("send the cluster-wide jobs request through the daemon observer: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		s.fail("the disposable daemon's cluster-wide jobs request returned HTTP %d, want 403", response.StatusCode)
	}
	for _, call := range f.kube.operations() {
		if call.At.After(before) && call.Path == jobs && call.Method == http.MethodGet && call.Status == response.StatusCode && convertedKubernetesJobScan(call) {
			f.receipt.JobsControl = &call
			s.note("the daemon recorder saw the planted %s %s returned by Kubernetes with HTTP %d at %s",
				call.Method, call.Path, call.Status, call.At.Format(time.RFC3339Nano))
			return
		}
	}
	s.fail("the daemon recorder missed the planted cluster-wide jobs request")
}

func convertedKubernetesJobScan(call imageDriftKubernetesCall) bool {
	return strings.HasSuffix(call.Path, "/exec") ||
		strings.HasPrefix(call.Path, "/apis/batch/") && slices.Contains(strings.Split(call.Path, "/"), "jobs")
}

func (f *convertedKind) noJobScan(s *upgradeStep) {
	out := f.stream.outboundAfter(f.receipt.AuditStart)
	outAfterDue := f.stream.outboundAfter(f.due)
	calls, callsAfterDue := 0, 0
	for _, frame := range out {
		if convertedJobScan(frame) {
			s.fail("the daemon searched for jobs through launcher frame %q", frame)
		}
	}
	for _, call := range f.kube.operations() {
		if call.At.Before(f.receipt.AuditStart) {
			continue
		}
		calls++
		if !call.At.Before(f.due) {
			callsAfterDue++
		}
		if convertedKubernetesJobScan(call) {
			s.fail("the daemon searched or executed in the pod after initial boot began: %+v", call)
		}
	}
	if len(outAfterDue) == 0 || callsAfterDue == 0 {
		s.fail("no observed launcher traffic or Kubernetes calls during the installed update")
	}
	f.receipt.LauncherFrames, f.receipt.LauncherAfterDue = out, len(outAfterDue)
	s.note("observed %d launcher writes and %d Kubernetes calls since before the first boot, including %d and %d after due, with no job inspection request",
		len(out), calls, len(outAfterDue), callsAfterDue)
}

func convertedJobScan(frame string) bool {
	return strings.Contains(frame, "job") || frame == "launcher_admission" || frame == "launcher_exec" || frame == "launcher_run_command"
}

func (f *convertedKind) replaceAttempt(s *upgradeStep) time.Time {
	r := f.r
	f.still(s)
	f.activeAttempt(s)
	ctx := r.t.Context()
	held := f.started
	closed, err := f.client.CloseTaskRelease(ctx, held.Issue, held.TaskKey, dispatch.TaskReleaseClose{
		TeamRun: held.TeamRun, Attempt: held.Attempt,
	})
	if err != nil || closed.ClosedAt == nil || closed.ReleaseID == "" {
		s.fail("close original attempt %s before a fresh take: %+v %v", held.Attempt, closed, err)
	}
	f.still(s)
	_, err = f.client.OpenTaskRelease(ctx, held.Issue, held.TaskKey, dispatch.TaskReleaseOpen{
		TeamRun: held.TeamRun, ReleaseID: closed.ReleaseID,
		Ended: []dispatch.TaskLaunchEnd{{Attempt: held.Attempt, Number: held.Launch, BindingID: held.BindingID}},
	})
	if err != nil {
		s.fail("reopen the released local task %s with launch %d and binding %s: %v", held.TaskKey, held.Launch, held.BindingID, err)
	}
	for _, slot := range f.workflow(s).Tasks {
		if slot.Key != held.TaskKey || slot.Attempt != "" {
			continue
		}
		_, err = f.client.TakeTask(ctx, held.Issue, held.TaskKey, dispatch.TaskTake{TeamRun: held.TeamRun, RequestID: uuid.NewString(),
			ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs})
		if err != nil {
			view := f.workflow(s)
			if !slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool {
				return a.Current && a.TaskKey == held.TaskKey && a.ID != held.Attempt
			}) {
				s.fail("retake the released task: %v", err)
			}
		}
		break
	}
	s.await(3*time.Minute, "Dispatch shows a different attempt for the same task", func() (bool, string) {
		view := f.workflow(s)
		previous, found := taskAttemptOf(view, held.Attempt)
		for _, current := range view.Attempts {
			if found && !previous.Current && previous.Report == nil && current.Current && current.TaskKey == held.TaskKey && current.ID != held.Attempt {
				s.note("task %s replaced attempt %s (launch %d, no report) with attempt %s", held.TaskKey, held.Attempt, held.Launch, current.ID)
				return true, current.ID
			}
		}
		return false, fmt.Sprintf("%+v", view.Attempts)
	})
	return f.dispatchTransition(s, "released", held.Attempt, 0)
}

func (f *convertedKind) removeTask(s *upgradeStep) time.Time {
	r := f.r
	f.still(s)
	f.activeAttempt(s)
	doc := &personHandoverRig{t: r.t, baseURL: f.board.base}
	updated := doc.uploadDocument(r.issue, "image-update-plan.md", "The previous task has been removed.\n")
	if updated != f.planArtifact {
		s.fail("the revised plan document has ID %s, want %s", updated, f.planArtifact)
	}
	_, err := f.client.PutTaskPlan(r.t.Context(), r.issue, workflow.PlanID(r.issue, r.generation), dispatch.TaskPlanWrite{
		Generation: r.generation, Source: "owner", Group: "owner", PlanDocument: &dispatch.PlanDocument{ArtifactID: f.planArtifact, Version: 2}, Tasks: []dispatch.WorkflowTask{},
		Cancellations: []report.PlanTaskCancellation{{Task: convertedKindTask, Reason: "The fixture needs no further work."}},
	})
	if err != nil {
		s.fail("remove the started task from its selected plan: %v", err)
	}
	s.await(2*time.Minute, "Dispatch shows cancellation of the exact task and team", func() (bool, string) {
		view := f.workflow(s)
		for _, task := range view.Tasks {
			if task.Key == f.started.TaskKey && task.TeamRun == f.started.TeamRun && task.Cancelled && task.Cancellation != nil && task.Cancellation.Version != nil &&
				view.Plan != nil && !slices.ContainsFunc(view.Plan.Tasks, func(x dispatch.WorkflowTask) bool { return x.ID == convertedKindTask }) {
				s.note("Dispatch removed task %s of attempt %s and team %s at plan version %d", task.Key, f.started.Attempt, task.TeamRun, *task.Cancellation.Version)
				return true, task.Key
			}
		}
		return false, fmt.Sprintf("%+v", view)
	})
	return f.dispatchTransition(s, "cancelled", f.started.Attempt, 0)
}

func (f *convertedKind) observeDispatchTransitions(t *testing.T) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatalf("open the disposable Dispatch store for workflow transition observations: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	f.dispatchAudit = conn
	_, err = conn.Exec(t.Context(), `
		create table image_drift_transitions (
			issue text not null, task text, attempt text not null, launch bigint not null,
			kind text not null, at timestamptz not null default clock_timestamp()
		);
		create function image_drift_slot_transition() returns trigger language plpgsql as $observe$
		begin
			if old.attempt is not null then
				if new.cancelled and not old.cancelled then
					insert into image_drift_transitions(issue, task, attempt, launch, kind)
						values (new.issue_key, new.task_key, old.attempt::text, 0, 'cancelled');
				elsif new.attempt is null and new.release_id is not null then
					insert into image_drift_transitions(issue, task, attempt, launch, kind)
						values (new.issue_key, new.task_key, old.attempt::text, 0, 'released');
				end if;
			end if;
			return new;
		end;
		$observe$;
		create function image_drift_launch_transition() returns trigger language plpgsql as $observe$
		begin
			insert into image_drift_transitions(issue, attempt, launch, kind)
				values (new.issue_key, new.run_id::text, new.launch, 'retired');
			return new;
		end;
		$observe$;
		create trigger image_drift_slot_transition after update on workflow_task_slots
			for each row execute function image_drift_slot_transition();
		create trigger image_drift_launch_transition after update of retired on workflow_run_launches
			for each row when (new.retired and not old.retired) execute function image_drift_launch_transition();
	`)
	if err != nil {
		t.Fatalf("observe exact Dispatch workflow transitions in the disposable store: %v", err)
	}
}

func (f *convertedKind) dispatchTransition(s *upgradeStep, kind, attempt string, launch uint64) time.Time {
	var at *time.Time
	err := f.dispatchAudit.QueryRow(f.r.t.Context(), `
		select min(at) from image_drift_transitions
		where issue = $1 and (task is null or task = $2) and attempt = $3 and launch = $4 and kind = $5
	`, f.started.Issue, f.started.TaskKey, attempt, int64(launch), kind).Scan(&at)
	if err != nil || at == nil || !at.After(f.due) {
		s.fail("no committed Dispatch transition %s for %s launch %d after the update was due: %v (%v)", kind, attempt, launch, at, err)
	}
	s.note("Dispatch committed %s for task %s attempt %s launch %d at %s", kind, f.started.TaskKey, attempt, launch, at.UTC())
	return at.UTC()
}

const convertedKindRejectBinding = 3

type convertedKindReport struct {
	Key, Attempt, Binding, Source, Body, Code, Summary string
	At                                                 time.Time
	Launch                                             uint64
	Status                                             int
	Receipt                                            report.Receipt
}

type convertedKindReportGate struct {
	upstream        atomic.Pointer[httputil.ReverseProxy]
	mode            atomic.Int32
	rejectedBinding string
	mu              sync.Mutex
	rows            []convertedKindReport
}

func (gate *convertedKindReportGate) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	next := gate.upstream.Load()
	if next == nil {
		http.Error(w, "Dispatch is starting", http.StatusServiceUnavailable)
		return
	}
	_, path, isRun := strings.Cut(req.URL.Path, "/runs/")
	attempt, op, _ := strings.Cut(path, "/")
	if req.Method != http.MethodPut || !isRun || op != "reports" {
		next.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "unread report", http.StatusBadRequest)
		return
	}
	var submission report.Submission
	if json.Unmarshal(body, &submission) != nil {
		http.Error(w, "invalid report body", http.StatusBadRequest)
		return
	}
	source, _, _ := net.SplitHostPort(req.RemoteAddr)
	row := convertedKindReport{At: time.Now(), Key: req.Header.Get("Idempotency-Key"), Attempt: attempt,
		Source: source, Body: string(body), Binding: submission.BindingID, Launch: submission.Launch, Summary: submission.Summary}
	gate.keep(row)
	switch gate.mode.Load() {
	case convertedKindPending:
		select {
		case <-req.Context().Done():
			return
		case <-time.After(2 * time.Second):
		}
		http.Error(w, "fixture holds the Dispatch connection", http.StatusBadGateway)
		return
	case convertedKindNotYet:
		row.Status = http.StatusServiceUnavailable
		row.At = time.Now()
		gate.keep(row)
		w.Header().Set("Idempotency-Key", row.Key)
		answerRefusal(w, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", "the fixture has no pull identity yet")
		return
	case convertedKindRejectBinding:
		if submission.BindingID != gate.rejectedBinding {
			http.Error(w, "the original report body is still held", http.StatusBadGateway)
			return
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	response := httptest.NewRecorder()
	next.ServeHTTP(response, req)
	row.Status = response.Code
	var result struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &result)
	row.Code = result.Code
	row.At = time.Now()
	_ = json.Unmarshal(response.Body.Bytes(), &row.Receipt)
	gate.keep(row)
	for key, values := range response.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(response.Code)
	_, _ = io.Copy(w, response.Body)
}

func (gate *convertedKindReportGate) keep(row convertedKindReport) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.rows = append(gate.rows, row)
}

func (gate *convertedKindReportGate) submission(attempt string) (convertedKindReport, bool) {
	return gate.find(attempt, func(row convertedKindReport) bool { return row.Status == 0 })
}

func (gate *convertedKindReportGate) accepted(attempt string) (convertedKindReport, bool) {
	return gate.find(attempt, func(row convertedKindReport) bool { return row.Status/100 == 2 && row.Receipt.ID != "" })
}

func (gate *convertedKindReportGate) refused(attempt string) (convertedKindReport, bool) {
	return gate.find(attempt, func(row convertedKindReport) bool {
		return row.Status == http.StatusForbidden && row.Code == "RUN_REPORT_FORBIDDEN"
	})
}

func (gate *convertedKindReportGate) find(attempt string, test func(convertedKindReport) bool) (convertedKindReport, bool) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	for _, row := range gate.rows {
		if row.Attempt == attempt && test(row) {
			return row, true
		}
	}
	return convertedKindReport{}, false
}

type convertedKindStream struct {
	mu     sync.Mutex
	frames []convertedKindFrame
	pause  atomic.Pointer[chan struct{}]
}

type convertedKindFrame struct {
	at                        time.Time
	uid, role, launcher, kind string
	held, written             bool
	state                     *shimwire.LauncherState
	end                       *shimwire.LauncherTurnEnded
}

func (s *convertedKindStream) withhold() {
	resume := make(chan struct{})
	s.pause.Store(&resume)
}

func (s *convertedKindStream) release() {
	if resume := s.pause.Swap(nil); resume != nil {
		close(*resume)
	}
}

func (s *convertedKindStream) add(row convertedKindFrame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, row)
}

func (s *convertedKindStream) latest(uid, role string, held bool) (shimwire.LauncherState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range slices.Backward(s.frames) {
		if row.uid == uid && row.role == role && row.held == held && row.state != nil {
			return *row.state, true
		}
	}
	return shimwire.LauncherState{}, false
}

func (s *convertedKindStream) endAfter(uid, session string, generation uint64, turn string, after time.Time) (convertedKindFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.frames {
		if row.uid == uid && row.at.After(after) && row.end != nil && row.end.Session == session &&
			row.end.Generation == generation && row.end.End.Turn != "" && (turn == "" || row.end.End.Turn == turn) {
			return row, true
		}
	}
	return convertedKindFrame{}, false
}

func (s *convertedKindStream) exitAfter(uid, role string, generation uint64, after time.Time) (shimwire.LauncherExit, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.frames {
		if row.uid == uid && row.role == role && row.at.After(after) && row.state != nil && !row.held &&
			row.state.LastExit != nil && row.state.LastExit.Generation == generation {
			return *row.state.LastExit, row.at
		}
	}
	return shimwire.LauncherExit{}, time.Time{}
}

func (s *convertedKindStream) outboundAfter(after time.Time) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, row := range s.frames {
		if row.written && row.at.After(after) {
			out = append(out, row.kind)
		}
	}
	return out
}

type convertedKindListener struct {
	net.Listener
	stream *convertedKindStream
}

func (l *convertedKindListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &convertedKindConn{Conn: conn, reader: bufio.NewReader(conn), stream: l.stream, closed: make(chan struct{})}, nil
}

type convertedKindConn struct {
	net.Conn
	reader              *bufio.Reader
	stream              *convertedKindStream
	once                sync.Once
	closed              chan struct{}
	readTail            []byte
	writeMu             sync.Mutex
	writeTail           []byte
	uid, role, launcher string
}

func (c *convertedKindConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (c *convertedKindConn) Read(p []byte) (int, error) {
	if len(c.readTail) == 0 {
		line, err := c.reader.ReadBytes('\n')
		if len(line) == 0 {
			return 0, err
		}
		frame, _ := shimwire.Decode(line)
		switch x := frame.(type) {
		case shimwire.LauncherHello:
			c.uid, c.role, c.launcher = x.PodUID, x.Role, x.LauncherID
			c.stream.add(convertedKindFrame{at: time.Now(), uid: c.uid, role: c.role, launcher: c.launcher, kind: x.FrameType()})
		case shimwire.LauncherState:
			row := convertedKindFrame{at: time.Now(), uid: c.uid, role: c.role, launcher: c.launcher, kind: x.FrameType(), state: &x}
			if res := c.stream.pause.Load(); res != nil && c.role == string(claim.RoleImplementer) && x.Child != nil && x.Child.Agent != nil {
				row.held = true
				c.stream.add(row)
				select {
				case <-*res:
				case <-c.closed:
					return 0, net.ErrClosed
				}
				row.held, row.at = false, time.Now()
			}
			c.stream.add(row)
		case shimwire.LauncherTurnEnded:
			c.stream.add(convertedKindFrame{at: time.Now(), uid: c.uid, role: c.role, launcher: c.launcher, kind: x.FrameType(), end: &x})
		}
		c.readTail = line
	}
	n := copy(p, c.readTail)
	c.readTail = c.readTail[n:]
	return n, nil
}

func (c *convertedKindConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.writeTail = append(c.writeTail, p...)
	for {
		line, rest, ok := bytes.Cut(c.writeTail, []byte{'\n'})
		if !ok {
			break
		}
		c.writeTail = rest
		var header struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &header) == nil && header.Type != "" {
			c.stream.add(convertedKindFrame{at: time.Now(), kind: header.Type, written: true})
		}
	}
	return c.Conn.Write(p)
}
