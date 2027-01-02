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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

//nolint:paralleltest // fixtureenv.Live and the kind setup use the test process environment and one cluster.
func TestImageDriftNativeKind(t *testing.T) {
	fixtureenv.Live(t)
	driverLog := roleProfileEnv(t, liveDaemonLogEnv)
	for _, arm := range []struct {
		name         string
		remove, kept bool
	}{
		{name: "task-report-accepted"},
		{name: "task-removed-from-owner-plan", remove: true},
		{name: "kept-volume-report", kept: true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			proof := startNativeImageDrift(t, driverLog, arm.remove, arm.kept)
			defer proof.run.writeReport()
			proof.run.step("native-task-started-in-original-pod", proof.original)
			proof.run.step("image-replacement-due-with-the-same-unfinished-task", proof.makeDue)
			if arm.kept {
				proof.run.step("original-launcher-sends-the-saved-report", proof.leaveSavedReport)
			}
			proof.run.step("original-uid-and-process-survive-the-grace-period", proof.hold)
			if arm.remove {
				proof.run.step("owner-plan-cancels-the-exact-task", proof.removeTask)
			} else {
				proof.run.step("dispatch-accepts-the-exact-launch-report", proof.completeTask)
			}
			proof.run.step("only-the-eligible-original-uid-is-evicted", proof.evicted)
			if arm.kept {
				proof.run.step("successor-launcher-reads-the-same-report-from-the-same-volume", proof.keptReport)
			}
		})
	}
}

type nativeImageDrift struct {
	run       *upgradeRun
	world     *releaseWorld
	worker    *releaseCase
	kube      *imageDriftKubernetes
	wire      *releaseWire
	transport *nativeImageDriftDispatch
	kept      bool
	before    dispatch.WorkflowAttempt
	launch    report.Submission
	eligible  time.Time
	request   launcherwire.SavedReport
	saved     []byte
	volume    nativeImageDriftVolume
	receipt   nativeImageDriftReceipt
}

type nativeImageDriftReceipt struct {
	OriginalUID   string                             `json:"originalUid"`
	Process       releasePodProcess                  `json:"originalProcess"`
	HeldAt        time.Time                          `json:"heldAt"`
	Round         upgradeRound                       `json:"round"`
	Task          string                             `json:"task"`
	Attempt       string                             `json:"attempt"`
	Launch        uint64                             `json:"launch"`
	Session       string                             `json:"session"`
	Binding       string                             `json:"binding"`
	Accepted      *report.Receipt                    `json:"accepted,omitempty"`
	Cancelled     *dispatch.WorkflowTaskCancellation `json:"cancelled,omitempty"`
	Eviction      *imageDriftKubernetesCall          `json:"eviction,omitempty"`
	SuccessorUID  string                             `json:"successorUid,omitempty"`
	OriginalDisk  *nativeImageDriftVolume            `json:"originalDisk,omitempty"`
	SuccessorDisk *nativeImageDriftVolume            `json:"successorDisk,omitempty"`
	ReportKey     string                             `json:"reportKey,omitempty"`
	SavedBytes    []byte                             `json:"savedBytes,omitempty"`
	ReadBytes     []byte                             `json:"readBytes,omitempty"`
	ReportCalls   []nativeImageDriftCall             `json:"reportCalls,omitempty"`
	QuietUntil    time.Time                          `json:"quietUntil,omitempty"`
}

func startNativeImageDrift(t *testing.T, driverLog string, remove, kept bool) *nativeImageDrift {
	t.Helper()
	dir := filepath.Join(filepath.Dir(driverLog), filepath.Base(t.Name()))
	t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
	r := newUpgradeRun(t)
	const project = "KIND"
	r.project = project
	var err error
	r.ptoken, err = claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	r.controller = claim.ControllerToken(r.ptoken)
	r.tools.apply(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(r.ptoken), Namespace: roleProfileNamespace},
		Data:       map[string][]byte{"SESSION_DSN": []byte(r.sessionDSN)},
	})

	var env []string
	env = append(env, createsStaged...)
	if kept {
		account := sharedScratchBroker().accountFile
		upstream := &http.Client{Timeout: 10 * time.Second}
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodPost || req.URL.Path != "/v1/oauth/introspect" || req.ParseForm() != nil {
				http.Error(w, "unexpected introspection request", http.StatusBadRequest)
				return
			}
			if answer := sharedScratchBroker().answer(req.PostForm.Get("token")); answer.Active {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(answer)
				return
			}
			forward, err := http.NewRequestWithContext(req.Context(), req.Method, r.broker.URL+req.URL.Path, strings.NewReader(req.PostForm.Encode()))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			forward.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response, err := upstream.Do(forward)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer response.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(response.StatusCode)
			_, _ = io.Copy(w, response.Body)
		}))
		t.Cleanup(broker.Close)
		env = append(env, "DISPATCH_AGENT_SECRETS_URL="+broker.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+account)
	}
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{
		root: roleProfileEnv(t, testbuild.RootEnv), natsURL: r.natsURL, env: env,
		log: evidenceFile(t, filepath.Join(dir, "dispatch.log")),
	})
	transport := newNativeImageDriftDispatch(t, r, scratch.base)
	scratch.acceptProofsAt(transport.url)
	dispatchCall(t, scratch.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Native image drift test"}, nil)
	dispatchCall(t, scratch.base, http.MethodPatch, "/api/v2/projects/"+project, map[string]string{"default_repository": upgradeRepository.String()}, nil)
	if kept {
		if _, err := personGet(scratchDispatchClient, scratch.base, "kind-proof-operator@example.com", "/api/v1/whoami"); err != nil {
			t.Fatalf("sign in the kind fixture worker's principal: %v", err)
		}
	}

	worldRig := &rig{liveAgentProof: liveAgentProof{liveProof: liveProof{t: t, st: r.st, project: r.ptoken, records: record.NewStore()}}, scratch: scratch}
	worldRig.cfg.Project = project
	issue := firstMessageIssue(t, worldRig, "Image drift with a native task", false)
	var child struct{ Key string }
	dispatchCall(t, scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Independent child", "parent": issue}, &child)
	if child.Key == "" {
		t.Fatal("Dispatch created no child to keep the issue open after task completion")
	}
	dispatchCall(t, scratch.base, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "backlog"}, nil)
	r.issue, r.generation = issue, 1
	r.implementer, err = claim.NewToken(r.ptoken, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	r.report.Project, r.report.Issue, r.report.Implementer, r.report.Controller = project, issue, string(r.implementer), string(r.controller)
	r.origin.setBranch(claim.IssueBranch(issue), r.origin.head(r.origin.branch))
	r.model.mu.Lock()
	r.model.issue, r.model.implementer, r.model.controller = issue, string(r.implementer), string(r.controller)
	r.model.queue = []upgradeAction{{kind: "identity", command: `printf 'NATIVE-ORIGINAL %s\n' "${POD_UID:?missing pod UID}"`}}
	r.model.mu.Unlock()

	p := &nativeImageDrift{run: r, wire: &releaseWire{t: t}, transport: transport, kept: kept}
	p.kube = observeImageDriftKubernetes(t, r)
	t.Cleanup(func() { cleanImageDriftSandbox(t, r) })
	p.worker = &releaseCase{name: "native", issue: issue, token: r.implementer}
	if remove {
		p.worker.name = "L"
	}
	p.world = &releaseWorld{t: t, r: worldRig}
	if kept {
		p.request.Key = "a81cbd10-7310-4bf1-bd25-" + upgradeHex(t, 6)
	}
	t.Cleanup(func() {
		p.receipt.ReportCalls = transport.callsOf(p.request.Key)
		body, err := json.MarshalIndent(p.receipt, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "native-image-drift.json"), body, 0o600)
		}
		if err != nil {
			t.Errorf("write native image drift evidence: %v", err)
		}
	})
	r.step("boot-with-native-dispatch", func(s *upgradeStep) { p.boot(s, r.images[0]) })
	return p
}

func (p *nativeImageDrift) boot(s *upgradeStep, image string) {
	r, t := p.run, p.run.t
	r.boots++
	dir := filepath.Join(r.evidence, "boot-"+strconv.Itoa(r.boots))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.fail("create the daemon's evidence directory: %v", err)
	}
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)),
		EnvoyURL: r.listener, DispatchURL: p.transport.url, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Kubeconfig: p.kube.config, Context: "kind-proof",
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	r.cfg = loadRoleProfileConfig(t, path)
	r.cfg.Gates.Design = config.DesignGateOff.Steps()
	r.cfg.Linger = 0
	if p.kept {
		r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
		r.cfg.Runtime.Kubernetes.Sandbox = config.SandboxConfig{
			Type: config.SandboxMicroVM, CanaryIssues: []string{r.issue},
			MicroVM: &config.MicroVMConfig{ComputeClass: "test-microvm", RuntimeClass: "gvisor", StorageClass: "standard", DefaultMemory: 256, KeepVolume: true},
		}
		if r.boots > 1 {
			r.cfg.Runtime.Kubernetes.Setup = []string{"/bin/sh", "-ec", `
if [ "${POD_UID:?}" != "$1" ]; then
    { printf '%s\n' "$POD_UID"; cat -- "$2"; } > "$3.tmp"
    mv -- "$3.tmp" "$3"
fi`, "read-kept-report", r.pod1.UID, p.savedPath(), p.readPath()}
		}
	}
	if r.boots == 1 {
		p.world.r.cfg = r.cfg
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		identity := sharedScratchBroker().withDaemonIdentity(os.Environ())
		cfg := r.cfg
		cfg.EnvoyTokenFile = r.envoyTokenFile
		transport, err := settledDispatch(ctx, cfg, func(key string) string {
			value, _ := envValue(identity, key)
			return value
		}, quietLogger())
		if err != nil {
			s.fail("authorize the test daemon's Dispatch client: %v", err)
		}
		p.world.tasks = daemonDispatchClient(cfg, transport, "")
		p.seed(s)
	}
	listen := upgradeSocketListen(r.streamSocket, r.streamPort)
	log := slog.New(slog.NewJSONHandler(evidenceFile(t, filepath.Join(dir, "daemon.log")), &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLoggingFor(t, t, r.cfg, overrides{
		listen: upgradeSocketListen(r.apiSocket, r.apiPort),
		streamListen: func(network, address string) (net.Listener, error) {
			listener, err := listen(network, address)
			if err != nil {
				return nil, err
			}
			return &imageDriftListener{Listener: listener, wire: p.wire}, nil
		},
		workflowTokens: roleProfileTokens{&workflowTokenRecorder{}}, githubAPI: r.github,
		idleTick: upgradeTick, orphanSweep: upgradeTick,
	}, log)
	p.world.r.d = r.d
	s.note("installed daemon uses image %s", image)
}

func (p *nativeImageDrift) seed(s *upgradeStep) {
	r, t := p.run, p.run.t
	dispatchCall(t, p.world.r.scratch.base, http.MethodPatch, "/api/v1/issues/"+r.issue,
		map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	task := dispatch.WorkflowTask{
		ID: "implementer", Role: "implementer", Type: string(stepplan.BuiltinRoles()["implementer"].Type),
		Agent: "implementer", Needs: []string{}, Merges: new(false),
	}
	plan := dispatch.TaskPlanWrite{Generation: r.generation, Source: "default", Group: "owner"}
	if p.worker.name == "L" {
		plan.Source, plan.PlanDocument = "owner", p.world.planDocument(p.worker)
		task.BlockID = p.worker.blockID
	}
	plan.Tasks = []dispatch.WorkflowTask{task}
	if selected, err := p.world.tasks.PutTaskPlan(t.Context(), r.issue, workflow.PlanID(r.issue, r.generation), plan); err != nil ||
		selected.Source != plan.Source || len(selected.Tasks) != 1 || selected.Tasks[0].Role != task.Role {
		s.fail("select the original native task of %s: plan %+v, error %v", r.issue, selected, err)
	}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := p.world.r.records.PutStanding(ctx, tx, record.Issue{
			Key: r.issue, Repo: upgradeRepository.String(), DefaultBranch: r.origin.branch, GitHubRepo: upgradeRepository.String(),
			Tree: r.issue, Project: r.project, Title: "Image drift with a native task", Generation: r.generation,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", HandedOver: true,
		}, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		return p.world.r.admit(ctx, tx, r.issue)
	}); err != nil {
		s.fail("seed the daemon's admitted issue: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.ptoken, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
		s.fail("open the issue's runtime lifetime: %v", err)
	}
}

func (p *nativeImageDrift) original(s *upgradeStep) {
	r := p.run
	var output string
	s.await(10*time.Minute, "a finished model turn and one running original pod", func() (bool, string) {
		for _, req := range r.model.since(0, "implementer") {
			if id, out, ok := r.model.output(req.seq); ok && strings.HasPrefix(id, "upgrade_identity_") {
				output = out
				break
			}
		}
		c := operatorClaimOf(r.listed(r.implementer))
		pods := r.livePods(s)
		if c.Session == "" || c.LastTurnEnd == nil || !claimHeldIn(c, supervise.StateIdle, nil) || len(pods) != 1 || pods[0].Phase != string(corev1.PodRunning) {
			return false, fmt.Sprintf("%s, pods %+v, model output %q", r.claimLine(), pods, output)
		}
		if pods[0].UID == "" || !slices.Contains(pods[0].Images, r.images[0]) || !strings.Contains(output, "NATIVE-ORIGINAL "+pods[0].UID) {
			return false, fmt.Sprintf("original pod %+v and model output %q", pods[0], output)
		}
		r.pod1, r.session = pods[0], c.Session
		return true, pods[0].UID
	})
	p.before, p.launch = firstMessageImplementationReport(r.t, p.world.r, p.world.tasks, r.issue, r.origin.head(r.origin.branch))
	if p.before.ID == "" || p.before.TaskKey == "" || p.before.Task != "implementer" || p.launch.Session != r.session || p.launch.Launch == 0 || p.launch.BindingID == "" {
		s.fail("Dispatch did not identify the original native task and launch: %+v, session %q, launch %+v", p.before, r.session, p.launch)
	}
	r.process1 = r.process(s, r.pod1)
	r.report.OriginalProcess = r.process1
	p.receipt.OriginalUID, p.receipt.Process = r.pod1.UID, r.process1
	p.receipt.Task, p.receipt.Attempt = p.before.TaskKey, p.before.ID
	p.receipt.Launch, p.receipt.Session, p.receipt.Binding = p.launch.Launch, r.session, p.launch.BindingID
	if p.kept {
		path := filepath.Join(launcher.RoleStateHome("implementer"), "agent/saved", launcherwire.TaskFile)
		var started launcherwire.TaskStarted
		data, err := p.exec(r.pod1.Name, nil, "cat", "--", path)
		if err != nil || json.Unmarshal(data, &started) != nil || started.Issue != r.issue || started.TaskKey != p.before.TaskKey ||
			started.Attempt != p.before.ID || started.Launch != p.launch.Launch || started.Session != r.session || started.BindingID != p.launch.BindingID {
			s.fail("launcher has no matching dispatch task start on pod %s: %s (%v)", r.pod1.UID, data, err)
		}
		p.volume = p.mountedVolume(s, r.pod1)
		p.receipt.OriginalDisk = &p.volume
	}
	p.unfinished(s)
	s.note("pod %s process %d started %s holds native task %s attempt %s launch %d session %s binding %s", r.pod1.UID, r.process1.PID, r.process1.Started, p.before.TaskKey, p.before.ID, p.launch.Launch, r.session, p.launch.BindingID)
}

func (p *nativeImageDrift) makeDue(s *upgradeStep) {
	r := p.run
	r.d.stop()
	p.boot(s, r.images[1])
	r.sameProcess(s)
	r.noRound(s)
	const slot = claim.Agent("implementer-2")
	token, err := claim.AgentToken(r.ptoken, r.issue, slot)
	if err != nil {
		s.fail("name the missing role slot: %v", err)
	}
	row, err := record.NewOutboxRow(r.issue, record.SuperviseRequest{
		Op: "start", Tree: r.issue, Role: claim.RoleImplementer, Claim: token, Generation: r.generation,
	}, time.Now().UTC())
	if err != nil {
		s.fail("build the request for the missing slot %s: %v", token, err)
	}
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().Enqueue(ctx, tx, row)
	}); err != nil {
		s.fail("request a start in the missing slot %s: %v", token, err)
	}
	s.await(3*time.Minute, "an image update round for the original UID and missing slot", func() (bool, string) {
		round := r.round(s)
		if round.Round == supervise.PodRound(r.pod1.UID) && round.OpenedAt != nil && strings.Contains(round.Reasons, string(slot)) {
			p.receipt.Round = round
			return true, fmt.Sprintf("%+v", round)
		}
		return false, fmt.Sprintf("%+v", round)
	})
	s.note("update round %s is due on the second image because %s is missing: %s", p.receipt.Round.Round, token, p.receipt.Round.Reasons)
}

func (p *nativeImageDrift) unfinished(s *upgradeStep) {
	r := p.run
	snapshot := p.snapshot(s)
	var taskOpen, launchOpen bool
	for _, task := range snapshot.Tasks {
		taskOpen = taskOpen || task.Key == p.before.TaskKey && task.Attempt == p.before.ID && !task.Cancelled && task.ClosedAt == nil
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == p.before.ID && attempt.TaskKey == p.before.TaskKey && attempt.Current && attempt.Report == nil {
			for _, launch := range attempt.Launches {
				launchOpen = launchOpen || launch.Number == p.launch.Launch && launch.Session == r.session && !launch.Retired && launch.EndedAt == nil
			}
		}
	}
	claim := operatorClaimOf(r.listed(r.implementer))
	if snapshot.NativePlan() == nil || !taskOpen || !launchOpen || claim.Session != r.session || claim.InTurn || claim.LastTurnEnd == nil {
		s.fail("original native task or idle launch did not stand: task open=%t, launch open=%t, plan=%+v, claim=%s", taskOpen, launchOpen, snapshot.Plan, r.claimLine())
	}
}

func (p *nativeImageDrift) hold(s *upgradeStep) {
	r := p.run
	observeImageDriftHold(s, p.kube, "unfinishedTask", "working", *p.receipt.Round.OpenedAt)
	deadline := p.receipt.Round.OpenedAt.Add(time.Duration(upgradeRoundGraceMinutes)*time.Minute + 2*upgradeTick)
	s.await(max(0, time.Until(deadline))+upgradeTick, "the original UID, process and native task beyond the update grace", func() (bool, string) {
		if calls := p.kube.evictions(); len(calls) != 0 {
			s.fail("eviction before the native task ended: %+v", calls)
		}
		r.sameProcess(s)
		p.unfinished(s)
		return !time.Now().Before(deadline), r.claimLine()
	})
	p.receipt.HeldAt = time.Now().UTC()
	s.note("after the grace period the same pod %s and process %d still own the original native task and recorded zero eviction requests", r.pod1.UID, r.process1.PID)
}

func (p *nativeImageDrift) beforeTransition(s *upgradeStep) {
	r := p.run
	r.sameProcess(s)
	p.unfinished(s)
	if calls := p.kube.evictions(); len(calls) != 0 {
		s.fail("eviction before the native task transition: %+v", calls)
	}
	pods := r.kube.CoreV1().Pods(roleProfileNamespace)
	pod, err := pods.Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID || pod.DeletionTimestamp != nil {
		s.fail("original pod not live at the native task transition: %+v, %v", pod, err)
	}
	r.eviction, err = pods.Watch(r.t.Context(), metav1.ListOptions{FieldSelector: "metadata.name=" + pod.Name, ResourceVersion: pod.ResourceVersion})
	if err != nil {
		s.fail("watch eviction of the original UID: %v", err)
	}
	r.t.Cleanup(r.eviction.Stop)
	p.eligible = time.Now().UTC()
}

func (p *nativeImageDrift) completeTask(s *upgradeStep) {
	p.beforeTransition(s)
	r := p.run
	receipt, err := p.world.tasks.SubmitRunReport(r.t.Context(), r.issue, p.before.ID, p.launch)
	if err != nil || !receipt.ForLaunch(r.issue, p.before.ID, p.launch.Launch, p.launch.Session) || receipt.Status != report.Accepted || receipt.Commit != p.launch.Commit {
		s.fail("Dispatch did not accept the exact original launch report: %+v, %v", receipt, err)
	}
	for _, attempt := range p.snapshot(s).Attempts {
		if attempt.ID == p.before.ID && attempt.TaskKey == p.before.TaskKey && attempt.Report != nil && attempt.Report.ID == receipt.ID &&
			attempt.Report.Status == report.Accepted && attempt.Report.ReceivedAt != nil && !attempt.Report.ReceivedAt.Before(p.eligible.Truncate(time.Microsecond)) {
			p.receipt.Accepted = attempt.Report
			p.eligible = *attempt.Report.ReceivedAt
			s.note("Dispatch persisted accepted report %s for native attempt %s launch %d before eviction", receipt.ID, receipt.Run, receipt.Launch)
			return
		}
	}
	s.fail("Dispatch's workflow snapshot does not contain its accepted report %s for attempt %s", receipt.ID, p.before.ID)
}

func (p *nativeImageDrift) removeTask(s *upgradeStep) {
	p.beforeTransition(s)
	p.world.removeTask(p.worker)
	snapshot := p.snapshot(s)
	plan := snapshot.NativePlan()
	if plan == nil || plan.Source != "owner" || plan.Version == nil || *plan.Version <= 1 ||
		plan.ArtifactID == nil || *plan.ArtifactID != p.worker.document || slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "implementer" }) {
		s.fail("the selected owner plan did not remove the original task: %+v", plan)
	}
	for _, task := range snapshot.Tasks {
		if task.Key == p.before.TaskKey && task.Cancelled && task.Cancellation != nil && task.Cancellation.PlanID == plan.ID &&
			task.Cancellation.Version != nil && *task.Cancellation.Version == int64(*plan.Version) {
			p.receipt.Cancelled = task.Cancellation
			path := "/api/v2/issues/" + p.run.issue + "/plans/" + plan.ID
			for _, call := range p.transport.callsOf("") {
				if call.Path == path && call.Method == http.MethodPut && call.Status/100 == 2 && !call.At.Before(p.eligible) {
					p.eligible = call.At
					s.note("owner plan %s version %d cancelled native task %s from attempt %s", plan.ID, *plan.Version, task.Key, p.before.ID)
					return
				}
			}
			s.fail("no successful Dispatch request selected owner plan %s version %d", plan.ID, *plan.Version)
		}
	}
	s.fail("Dispatch records no cancellation for the exact task %s in the selected owner plan: %+v", p.before.TaskKey, snapshot.Tasks)
}

func (p *nativeImageDrift) snapshot(s *upgradeStep) dispatch.WorkflowSnapshot {
	snapshot, err := p.world.tasks.WorkflowSnapshot(p.run.t.Context(), p.run.issue)
	if err != nil || snapshot.Issue != p.run.issue {
		s.fail("read Dispatch's native task workflow for %s: returned issue %q, error %v", p.run.issue, snapshot.Issue, err)
	}
	return snapshot
}

func (p *nativeImageDrift) evicted(s *upgradeStep) {
	p.awaitOriginalEviction(s)
	p.kube.assertEviction(s)
	calls := p.kube.evictions()
	if len(calls) != 1 || calls[0].At.Before(p.eligible) || calls[0].Account != p.kube.account || calls[0].Project != p.kube.project {
		s.fail("want exactly one eviction request after the native task ended at %s, from the installed daemon identity: %+v", p.eligible, calls)
	}
	p.receipt.Eviction = &calls[0]
}

func (p *nativeImageDrift) awaitOriginalEviction(s *upgradeStep) {
	r := p.run
	defer r.eviction.Stop()
	ctx, cancel := context.WithTimeout(r.t.Context(), 3*time.Minute)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			s.fail("Kubernetes recorded no eviction of original pod %s: %v", r.pod1.UID, ctx.Err())
		case event, ok := <-r.eviction.ResultChan():
			if !ok || event.Type == watch.Error {
				s.fail("Kubernetes stopped the eviction watch: %+v", event)
			}
			pod, ok := event.Object.(*corev1.Pod)
			if !ok || string(pod.UID) != r.pod1.UID {
				continue
			}
			if slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
				return condition.Type == corev1.DisruptionTarget && condition.Status == corev1.ConditionTrue &&
					condition.Reason == "EvictionByEvictionAPI"
			}) {
				r.report.EvictedUID = r.pod1.UID
				s.note("Kubernetes recorded EvictionByEvictionAPI for original UID %s", r.pod1.UID)
				return
			}
			if event.Type == watch.Deleted || pod.DeletionTimestamp != nil {
				s.fail("original pod %s was removed without EvictionByEvictionAPI", r.pod1.UID)
			}
		}
	}
}

type nativeImageDriftVolume struct {
	Volume string `json:"podVolume"`
	Mount  string `json:"mount"`
	Claim  string `json:"claim"`
	PVCUID string `json:"pvcUid"`
	PV     string `json:"pv"`
	PVUID  string `json:"pvUid"`
}

func (p *nativeImageDrift) mountedVolume(s *upgradeStep, identity upgradePod) nativeImageDriftVolume {
	r := p.run
	kube := r.kube.CoreV1()
	pod, err := kube.Pods(roleProfileNamespace).Get(r.t.Context(), identity.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != identity.UID || pod.DeletionTimestamp != nil {
		s.fail("read mount on exact live pod %s: %v", identity.UID, err)
	}
	claimName := sandbox.IssueClaimName(r.implementer)
	for _, volume := range pod.Spec.Volumes {
		if volume.PersistentVolumeClaim == nil || volume.PersistentVolumeClaim.ClaimName != claimName {
			continue
		}
		for _, container := range pod.Spec.Containers {
			if container.Name != runtime.IssuePodContainer {
				continue
			}
			for _, mount := range container.VolumeMounts {
				if mount.Name != volume.Name || !strings.HasPrefix(p.savedPath(), mount.MountPath+"/") {
					continue
				}
				pvc, err := kube.PersistentVolumeClaims(roleProfileNamespace).Get(r.t.Context(), claimName, metav1.GetOptions{})
				if err != nil || pvc.Status.Phase != corev1.ClaimBound || pvc.UID == "" || pvc.Spec.VolumeName == "" {
					s.fail("read the bound claim %s mounted in pod %s: pvc %+v, error %v", claimName, identity.UID, pvc, err)
				}
				pv, err := kube.PersistentVolumes().Get(r.t.Context(), pvc.Spec.VolumeName, metav1.GetOptions{})
				if err != nil || pv.Status.Phase != corev1.VolumeBound || pv.UID == "" || pv.Spec.ClaimRef == nil ||
					pv.Spec.ClaimRef.Name != claimName || pv.Spec.ClaimRef.Namespace != roleProfileNamespace || pv.Spec.ClaimRef.UID != pvc.UID {
					s.fail("volume %s does not bind the exact claim %s (%s): pv %+v, error %v", pvc.Spec.VolumeName, claimName, pvc.UID, pv, err)
				}
				return nativeImageDriftVolume{Volume: volume.Name, Mount: mount.MountPath, Claim: claimName, PVCUID: string(pvc.UID), PV: pv.Name, PVUID: string(pv.UID)}
			}
		}
	}
	s.fail("pod %s has no issue volume for %s mounted over %s", identity.UID, claimName, p.savedPath())
	return nativeImageDriftVolume{}
}

func (p *nativeImageDrift) savedPath() string {
	return filepath.Join(launcher.RoleStateHome("implementer"), "agent/saved", p.request.Key+launcherwire.SavedRequestSuffix)
}

func (p *nativeImageDrift) readPath() string {
	return filepath.Join(launcher.VolumeRoot, "scratch", "native-retained-"+p.request.Key)
}

func (p *nativeImageDrift) exec(pod string, stdin []byte, argv ...string) ([]byte, error) {
	r := p.run
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	args := []string{"--kubeconfig", r.kubeconfig, "--context", r.kubeContext, "-n", roleProfileNamespace, "exec", "-i", pod, "-c", runtime.IssuePodContainer, "--"}
	cmd := exec.CommandContext(ctx, "kubectl", append(args, argv...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd.CombinedOutput()
}

func (p *nativeImageDrift) leaveSavedReport(s *upgradeStep) {
	r := p.run
	badBinding := "a81cbd10-7310-4bf1-bd26-" + upgradeHex(r.t, 6)
	input := p.launch
	input.BindingID, input.Session = badBinding, ""
	body, err := json.Marshal(input)
	if err != nil {
		s.fail("encode the deliberately unauthorized worker report: %v", err)
	}
	p.request = launcherwire.SavedReport{
		Key: p.request.Key, Method: http.MethodPut, Path: "/api/v2/issues/" + r.issue + "/runs/" + p.before.ID + "/reports",
		Body: string(body), Issue: r.issue, Attempt: p.before.ID, Launch: p.launch.Launch, BindingID: p.launch.BindingID,
		Session: p.launch.Session, SavedAt: time.Now().UTC().Truncate(time.Millisecond), Number: 1,
	}
	p.saved, err = json.Marshal(p.request)
	if err != nil {
		s.fail("encode saved launcher report: %v", err)
	}
	out, err := p.exec(r.pod1.Name, p.saved, "sh", "-ec", `test ! -e "$1"; umask 077; cat > "$1.tmp"; mv -- "$1.tmp" "$1"`, "leave-report", p.savedPath())
	if err != nil {
		s.fail("save the worker report on the original pod %s: %v: %s", r.pod1.UID, err, out)
	}
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID || pod.Status.PodIP == "" {
		s.fail("read the original transport source pod %s: %+v (%v)", r.pod1.UID, pod, err)
	}
	s.await(3*time.Minute, "real Dispatch to refuse the original launcher's exact report bytes and key", func() (bool, string) {
		calls := p.transport.callsOf(p.request.Key)
		for _, call := range calls {
			if call.Method != p.request.Method || call.Path != p.request.Path || call.Body != p.request.Body || call.Source != pod.Status.PodIP {
				s.fail("the recorded saved report came from somewhere other than the original pod or had different bytes: %+v", call)
			}
			if call.Status == http.StatusForbidden && strings.Contains(call.Answer, "RUN_REPORT_FORBIDDEN") {
				return true, call.Answer
			}
		}
		return false, fmt.Sprintf("%+v", calls)
	})
	p.receipt.ReportKey, p.receipt.SavedBytes = p.request.Key, p.saved
	s.note("Dispatch refused the incorrect binding of report %s sent by the original launcher from pod %s (%s)", p.request.Key, r.pod1.UID, pod.Status.PodIP)
}

func (p *nativeImageDrift) keptReport(s *upgradeStep) {
	r := p.run
	var successor upgradePod
	s.await(10*time.Minute, "the launcher-started read of the retained bytes in a new UID on the new image", func() (bool, string) {
		pods := r.livePods(s)
		if len(pods) != 1 || pods[0].UID == "" || pods[0].UID == r.pod1.UID || pods[0].Phase != string(corev1.PodRunning) || !slices.Contains(pods[0].Images, r.images[1]) {
			return false, fmt.Sprintf("pods %+v", pods)
		}
		successor = pods[0]
		output, err := p.exec(successor.Name, nil, "cat", "--", p.readPath())
		if err != nil {
			return false, fmt.Sprintf("read %s in pod %s: %s (%v)", p.readPath(), successor.UID, output, err)
		}
		uid, body, found := bytes.Cut(output, []byte("\n"))
		if !found || string(uid) != successor.UID || !bytes.Equal(body, p.saved) {
			s.fail("the successor launcher's receipt has UID %q and bytes %q, want %s and %q", uid, body, successor.UID, p.saved)
		}
		p.receipt.ReadBytes = body
		return true, successor.UID
	})
	volume := p.mountedVolume(s, successor)
	if volume != p.volume {
		s.fail("successor %s mounts %+v, original %s mounted %+v", successor.UID, volume, r.pod1.UID, p.volume)
	}
	p.receipt.SuccessorUID, p.receipt.SuccessorDisk = successor.UID, &volume
	r.report.Successor = &successor
	quietUntil := time.Now().Add(time.Minute)
	s.await(time.Minute+upgradeTick, "a minute of observed report transport after the successor reads the file", func() (bool, string) {
		for _, call := range p.transport.callsOf(p.request.Key) {
			if !call.At.Before(successor.Created) {
				s.fail("the retained report was resent after the successor pod was created: %+v", call)
			}
		}
		return !time.Now().Before(quietUntil), fmt.Sprintf("%d original report requests", len(p.transport.callsOf(p.request.Key)))
	})
	p.receipt.QuietUntil = time.Now().UTC()
	s.note("successor %s launcher read %d original bytes from PVC %s (%s) and PV %s (%s), with no stale report request", successor.UID, len(p.saved), volume.Claim, volume.PVCUID, volume.PV, volume.PVUID)
}

type nativeImageDriftCall struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Source string    `json:"source"`
	Key    string    `json:"key"`
	Body   string    `json:"body"`
	Status int       `json:"status"`
	Answer string    `json:"answer"`
}

type nativeImageDriftDispatch struct {
	url   string
	mu    sync.Mutex
	calls []nativeImageDriftCall
}

func newNativeImageDriftDispatch(t *testing.T, r *upgradeRun, upstream string) *nativeImageDriftDispatch {
	t.Helper()
	origin, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	recorder := &nativeImageDriftDispatch{}
	recorder.url = serveRoleProfileHTTP(t, r.bind, r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		if req.Method != http.MethodPut || (!strings.HasSuffix(path, "/reports") && !strings.Contains(path, "/plans/")) {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		source, _, _ := net.SplitHostPort(req.RemoteAddr)
		call := nativeImageDriftCall{At: time.Now().UTC(), Method: req.Method, Path: path, Source: source,
			Key: req.Header.Get("Idempotency-Key"), Body: string(body)}
		response := httptest.NewRecorder()
		proxy.ServeHTTP(response, req)
		call.Status, call.Answer = response.Code, response.Body.String()
		recorder.mu.Lock()
		recorder.calls = append(recorder.calls, call)
		recorder.mu.Unlock()
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	return recorder
}

func (d *nativeImageDriftDispatch) callsOf(key string) []nativeImageDriftCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	var calls []nativeImageDriftCall
	for _, call := range d.calls {
		if key == "" || call.Key == key {
			calls = append(calls, call)
		}
	}
	return calls
}
