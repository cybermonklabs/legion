//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const startReplacesModelNamespace = "legion"

var startReplacesModelTimes = startReplacesTimes{left: 45 * time.Second, settles: 100 * time.Second, again: 10 * time.Second}

type startReplacesModelPod struct {
	uid, name, account string
	contract           int
	slots              map[claim.Agent]bool
}

type startReplacesModel struct {
	*localRuntime
	rig *startReplacesRig

	turn   sync.Mutex
	mu     sync.Mutex
	made   int
	drifts bool
	unread bool
	pods   map[string]*startReplacesModelPod
	outs   map[string]runtime.Locator
	ins    map[string]runtime.Locator
}

func (m *startReplacesModel) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return m.start(ctx, nil, spec)
}

func (m *startReplacesModel) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return m.start(ctx, prev, spec)
}

func (m *startReplacesModel) start(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	m.turn.Lock()
	defer m.turn.Unlock()
	m.mu.Lock()
	pod := m.pods[spec.Issue]
	m.mu.Unlock()
	if pod == nil {
		pod = m.make(ctx, spec.Issue)
	}
	if slot, _ := spec.Claim.Slot(); !pod.slots[slot] {
		return runtime.Locator{}, runtime.NoProcessStarted(fmt.Errorf("launch %s: %w", spec.Claim, runtime.AwaitsPodUpdate(runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim,
			Sandbox: &runtime.SandboxLocator{Namespace: startReplacesModelNamespace, Name: pod.name, PodUID: pod.uid}}, spec.Issue, "the slot "+string(slot))))
	}
	if spec.ResumeSessionFile != "" {
		if err := m.stored(ctx, spec.ResumeSessionFile); err != nil {
			return runtime.Locator{}, err
		}
	}
	if prev != nil {
		if inner, ok := m.inner(*prev); ok {
			if err := m.awaitGone(ctx, inner); err != nil {
				return runtime.Locator{}, err
			}
		}
	}
	inner, err := m.launch(ctx, spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	outer := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(pod.uid, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: startReplacesModelNamespace, Name: pod.name, PodUID: pod.uid, Container: runtime.IssuePodContainer, Generation: spec.Generation}}
	m.mu.Lock()
	m.outs[inner.Incarnation], m.ins[outer.Incarnation+string(spec.Claim)] = outer, inner
	m.mu.Unlock()
	return outer, nil
}

func (m *startReplacesModel) stored(ctx context.Context, file string) error {
	conn, err := ompsessions.ConnectURL(ctx, m.rig.sessions)
	if err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrSessionStore, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	_, found, err := ompsessions.Written(ctx, conn, file)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", runtime.ErrSessionStore, err)
	case !found:
		return fmt.Errorf("the session file %s: %w", file, runtime.ErrSessionFileMissing)
	}
	return nil
}

func (m *startReplacesModel) livePanes(issue string) []*localPane {
	m.localRuntime.mu.Lock()
	defer m.localRuntime.mu.Unlock()
	var live []*localPane
	for _, pane := range m.panes {
		if pane.spec.Issue == issue && pane.running() {
			live = append(live, pane)
		}
	}
	return live
}

func (m *startReplacesModel) make(ctx context.Context, issue string) *startReplacesModelPod {
	slots := map[claim.Agent]bool{}
	for _, role := range claim.Roles {
		slots[claim.Agent(role)] = true
	}
	planned, err := m.rig.st.PlanAgents(ctx, m.rig.project, issue)
	if err != nil {
		m.rig.t.Errorf("read the agents of the plan of %s: %v", issue, err)
	}
	for agent := range planned {
		slots[agent] = true
	}
	m.mu.Lock()
	m.made++
	pod := &startReplacesModelPod{uid: startReplacesID(m.rig.project + " pod " + strconv.Itoa(m.made)), name: "legion-" + strings.ToLower(issue),
		account: m.rig.account, contract: api.DaemonAPIVersion(), slots: slots}
	m.pods[issue] = pod
	m.mu.Unlock()
	if _, err := m.rig.kube.CoreV1().Pods(startReplacesModelNamespace).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: pod.name, Namespace: startReplacesModelNamespace, UID: types.UID(pod.uid),
			Labels: map[string]string{"legion.dev/project": m.rig.project, "legion.dev/issue": issue}},
		Spec: corev1.PodSpec{ServiceAccountName: pod.account},
	}, metav1.CreateOptions{}); err != nil {
		m.rig.t.Errorf("create the model pod of %s: %v", issue, err)
	}
	return pod
}

func (m *startReplacesModel) replace(ctx context.Context, issue string) {
	m.mu.Lock()
	old := m.pods[issue]
	m.mu.Unlock()
	for _, pane := range m.livePanes(issue) {
		_ = syscall.Kill(-pane.pid, syscall.SIGKILL)
		waitGone(pane, localStopGrace)
	}
	if err := m.rig.kube.CoreV1().Pods(startReplacesModelNamespace).Delete(ctx, old.name, metav1.DeleteOptions{}); err != nil {
		m.rig.t.Errorf("delete the model pod of %s: %v", issue, err)
	}
	m.make(ctx, issue)
}

func (m *startReplacesModel) inner(outer runtime.Locator) (runtime.Locator, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inner, ok := m.ins[outer.Incarnation+string(outer.Claim)]
	return inner, ok
}

func (m *startReplacesModel) Stop(ctx context.Context, outer runtime.Locator) error {
	if inner, ok := m.inner(outer); ok {
		return m.localRuntime.Stop(ctx, inner)
	}
	return nil
}

func (m *startReplacesModel) Release(ctx context.Context, k runtime.Known) error {
	if k.Locator != nil {
		if inner, ok := m.inner(*k.Locator); ok {
			return m.localRuntime.Release(ctx, runtime.Known{Claim: k.Claim, Locator: &inner})
		}
	}
	return nil
}

func (m *startReplacesModel) Probe(ctx context.Context, outer runtime.Locator) (runtime.Observation, error) {
	inner, ok := m.inner(outer)
	if !ok {
		return runtime.Observation{Locator: outer, Kind: runtime.Gone, At: time.Now(), Detail: "the model made no such process"}, nil
	}
	seen, err := m.localRuntime.Probe(ctx, inner)
	seen.Locator = outer
	return seen, err
}

func (m *startReplacesModel) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	seen, err := m.localRuntime.Observe(ctx)
	if err != nil {
		return nil, err
	}
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		for observation := range seen {
			m.mu.Lock()
			outer, ok := m.outs[observation.Locator.Incarnation]
			m.mu.Unlock()
			if !ok {
				continue
			}
			observation.Locator = outer
			select {
			case out <- observation:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (m *startReplacesModel) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	mapped := make([]runtime.Known, 0, len(known))
	for _, k := range known {
		if k.Locator != nil {
			if inner, ok := m.inner(*k.Locator); ok {
				k.Locator = &inner
			} else {
				k.Locator = nil
			}
		}
		mapped = append(mapped, k)
	}
	return m.localRuntime.ReconcileOrphans(ctx, mapped, grace)
}

func (m *startReplacesModel) PodDrift(_ context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	issue, _ := k.Claim.IssueKey()
	m.mu.Lock()
	defer m.mu.Unlock()
	pod := m.pods[issue]
	if pod == nil || k.Locator == nil || k.Locator.Sandbox == nil || k.Locator.Sandbox.PodUID != pod.uid {
		return nil, runtime.ErrPodGone
	}
	if m.unread {
		return nil, errors.New("the model cannot read its pod")
	}
	var reasons runtime.DriftReasons
	if m.drifts && pod.account != m.rig.account {
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftAccount, Text: "account " + pod.account + ", now " + m.rig.account})
	}
	if m.drifts && pod.contract < api.DaemonAPIFloor() {
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftFloor, Text: fmt.Sprintf("contract %d, below the floor %d", pod.contract, api.DaemonAPIFloor())})
	}
	return reasons, nil
}

func (m *startReplacesModel) PodLacks(issue string, slot claim.Agent, _ claim.Role) (string, runtime.PodLack) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pod := m.pods[issue]; pod != nil && !pod.slots[slot] {
		return pod.uid, runtime.PodLack{Slot: true}
	}
	return "", runtime.PodLack{}
}

func (m *startReplacesModel) PodSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	planned, err := m.rig.st.PlanAgents(ctx, m.rig.project, issue)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pod := m.pods[issue]
	if pod == nil || pod.uid != podUID {
		return nil, nil
	}
	var lacks []string
	for agent := range planned {
		if !pod.slots[agent] {
			lacks = append(lacks, string(agent))
		}
	}
	if len(lacks) == 0 {
		return nil, nil
	}
	slices.Sort(lacks)
	return runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: "slots, now also " + strings.Join(lacks, ", ")}}, nil
}

func (m *startReplacesModel) FindTaskProcess(_ context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	issue, _ := token.IssueKey()
	slot, _ := token.Slot()
	m.mu.Lock()
	defer m.mu.Unlock()
	pod := m.pods[issue]
	if pod == nil {
		return runtime.Locator{}, false, nil
	}
	if !pod.slots[slot] {
		return runtime.Locator{}, false, nil
	}
	incarnation := runtime.SandboxIncarnation(pod.uid, generation)
	for _, outer := range m.outs {
		if outer.Claim == token && outer.Incarnation == incarnation {
			return outer, true, nil
		}
	}
	return runtime.Locator{}, false, nil
}

func (m *startReplacesModel) WorkspaceWork(_ context.Context, issue string, _ claim.Token, _ []string) (runtime.WorkspaceWork, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return runtime.WorkspaceWork{Head: startReplacesRepositoryHead, PodUID: m.pods[issue].uid}, nil
}

func (m *startReplacesModel) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	m.turn.Lock()
	defer m.turn.Unlock()
	if err := due(ctx); err != nil {
		return err
	}
	issue, _ := k.Claim.IssueKey()
	m.replace(ctx, issue)
	return nil
}

func newStartReplacesModel(t *testing.T, name string, drifts bool) *startReplacesRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &startReplacesRig{t: t, ctx: ctx, name: name, work: t.TempDir(), log: &syncBuffer{}, started: time.Now().UTC(),
		client: &http.Client{Transport: &http.Transport{}}, contracts: map[string]int{},
		account: "first-account", nextAccount: "next-account", namespace: startReplacesModelNamespace, kube: kubefake.NewSimpleClientset()}
	r.logger = slog.New(slog.NewJSONHandler(r.log, nil))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", r.log.String())
		}
	})
	var err error
	database := testdb.PlainDatabase(t, "legion_sr")
	if r.sessions, err = startReplacesSessions(ctx, database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dropping, done := testwait.TeardownContext(t)
		defer done()
		if err := dropStartReplacesSessions(dropping, database, r.sessions); err != nil {
			t.Errorf("drop the model's session store: %v", err)
		}
	})
	t.Cleanup(cancel)

	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN = database
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: startReplacesModelNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
	}}
	streamSocket, streamPort := heldSocket(t)
	cfg.WorkerStreamPort = streamPort
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	cfg.PodUpdateGrace = 720 * time.Minute
	cfg.ProbeInterval = 2 * time.Second
	cfg.WorkerWakesPerMinute = 0
	if r.project, err = claim.ProjectToken(cfg.Project); err != nil {
		t.Fatal(err)
	}
	r.listener = &startReplacesListener{noticeListener: newNoticeListener()}
	r.control = newStartReplacesControl(func(issue string) int {
		r.mu.Lock()
		defer r.mu.Unlock()
		if contract, set := r.contracts[issue]; set {
			return contract
		}
		return api.DaemonAPIVersion()
	}, func(token claim.Token, session string) { r.listener.holds(string(token), session) })
	r.board = &startReplacesBoard{board: newLiveDispatch(t, cfg.Project)}
	r.github = &startReplacesGitHub{}
	control := r.serve("127.0.0.1", r.control)
	cfg.EnvoyURL = r.serve("127.0.0.1", r.listener)
	cfg.DispatchURL = r.serve("127.0.0.1", sharedScratchBroker().answersWhoami(r.board))
	r.githubURL = r.serve("127.0.0.1", r.github)
	r.cfg = cfg

	work := t.TempDir()
	legion := buildProofLegion(t, proofCheckoutRoot(t), work)
	model := &startReplacesModel{localRuntime: newLocalRuntime(t, cfg.StateDir, legion, startReplacesAgentScript(t, work, control, r.sessions), filepath.Join(work, "home"), "legion"),
		rig: r, drifts: drifts, pods: map[string]*startReplacesModelPod{}, outs: map[string]runtime.Locator{}, ins: map[string]runtime.Locator{}}
	model.daemonURL, model.envoyURL, model.natsURLs = cfg.DaemonURL, cfg.EnvoyURL, cfg.NatsURLs
	apiSocket := takeHeldSocket(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port)))
	relaunches := false
	r.configure = func(_ string, plugins bool) { relaunches = plugins }
	r.overrides = func() overrides {
		o := model.daemonOverrides(model)
		o.listen, o.streamListen = heldSocketListen(apiSocket, cfg.Port), heldSocketListen(streamSocket, cfg.WorkerStreamPort)
		o.workflowTokens = startReplacesTokens{&workflowTokenRecorder{}}
		o.githubAPI = r.githubURL
		o.orphanSweep, o.outboxSweep, o.podLoadSettle = 2*time.Second, time.Second, time.Millisecond
		o.controllerFirstWake = time.Hour
		o.pluginRelaunchable = &relaunches
		return o
	}
	r.lowerContract = func(issue string, _ startReplacesPod, contract int) {
		model.mu.Lock()
		defer model.mu.Unlock()
		model.pods[issue].contract = contract
	}
	r.recordedContract = func(issue string, _ startReplacesPod) int {
		model.mu.Lock()
		defer model.mu.Unlock()
		return model.pods[issue].contract
	}
	r.hideDrift = func(hidden bool) {
		model.mu.Lock()
		defer model.mu.Unlock()
		model.unread = hidden
	}
	if r.st, err = store.Open(ctx, database); err != nil {
		t.Fatal(err)
	}
	r.st.Pool().UseProject(r.cfg.Project)
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	if err := sqlcheck.Load(ctx, r.st.Pool()); err != nil {
		t.Fatalf("SETUP-FAIL load the tables of the statement guard: %v", err)
	}
	r.recordOutbox()
	r.watchPods()
	return r
}

func startReplacesAgentScript(t *testing.T, work, control, sessions string) string {
	t.Helper()
	source, dsn, script := filepath.Join(work, "agent.js"), filepath.Join(work, "session-dsn"), filepath.Join(work, "agent")
	if err := os.MkdirAll(filepath.Join(work, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{source: startReplacesAgentSource, dsn: sessions + "\n",
		script: "#!/bin/sh\nOMP_SESSION_SQL_DSN_FILE='" + dsn + "' exec bun -e \"$(cat '" + source + "')\" '" + control + "' \"$@\"\n"} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return script
}

func (r *startReplacesRig) judged() (passed, failed []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if row.SetupFault != "" {
			failed = append(failed, row.Name+"/SETUP: "+row.SetupFault)
		}
		for _, assertion := range row.Assertions {
			if assertion.OK {
				passed = append(passed, row.Name+"/"+assertion.Name)
			} else {
				failed = append(failed, row.Name+"/"+assertion.Name)
			}
		}
	}
	slices.Sort(passed)
	slices.Sort(failed)
	return passed, failed
}

func (r *startReplacesRig) wantJudged(wantPassed, wantFailed []string) {
	r.t.Helper()
	passed, failed := r.judged()
	slices.Sort(wantPassed)
	slices.Sort(wantFailed)
	if !slices.Equal(passed, wantPassed) || !slices.Equal(failed, wantFailed) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var shown []string
		for _, row := range r.rows {
			for _, assertion := range row.Assertions {
				shown = append(shown, fmt.Sprintf("%s/%s ok=%t: expected %s; observed %s", row.Name, assertion.Name, assertion.OK, assertion.Expected, assertion.Observed))
			}
			shown = append(shown, fmt.Sprintf("%s marks %v notes %v", row.Name, slices.Sorted(maps.Keys(row.Marks)), row.Notes))
		}
		r.t.Errorf("the rows passed\n  %v\nand failed\n  %v\nwant passed\n  %v\nand failed\n  %v\n%s", passed, failed, wantPassed, wantFailed, strings.Join(shown, "\n"))
	}
	if unserved := r.board.unserved(); len(unserved) > 0 {
		r.t.Logf("Dispatch requests that the stand-in does not serve: %v", unserved)
	}
	if unserved := r.github.unserved(); len(unserved) > 0 {
		r.t.Logf("GitHub requests that the stand-in does not serve: %v", unserved)
	}
}
