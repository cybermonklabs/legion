package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newPluginSupervisor(t *testing.T, contract int, relaunchable bool) (*supervisor, *fake.Runtime) {
	t.Helper()
	rt := fake.NewRuntime()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:             supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:           supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:     contract,
		PluginRelaunchable: relaunchable,
		RefreshGate:        supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	return sup, rt
}

func pluginTestLocator(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
}

func TestRunRelaunchesAClaimOnAnotherPluginContractAtBootOnlyForWorkItOwesChargingNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	architect, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFiles := map[claim.Token]string{
		architect:   filepath.Join(cfg.StateDir, "architect.jsonl"),
		implementer: filepath.Join(cfg.StateDir, "implementer.jsonl"),
	}
	contracts := map[claim.Token]int{architect: 0, implementer: 23}
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: architect, Project: project, Tree: root, Issue: root, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateReady, Session: "ses_architect", SessionFile: sessionFiles[architect],
			PluginContract: contracts[architect], Locator: pluginTestLocator(architect)},
		supervise.Claim{Token: implementer, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateReady, Session: "ses_implementer", SessionFile: sessionFiles[implementer],
			PluginContract: contracts[implementer], Locator: pluginTestLocator(implementer), Pending: owedTask(implementer)},
	)
	rt := fake.NewRuntime()
	rt.RefuseRunningPrevious = true
	o := fakeRuntime(rt, &built{})
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	stale := *pluginTestLocator(implementer)
	testwait.Eventually(t, "the stale-plugin relaunch of "+string(implementer), func() bool {
		loc := d.claim(implementer).Locator
		return loc != nil && loc.Incarnation != stale.Incarnation
	})
	resumes := resumesOf(rt, implementer)
	if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != sessionFiles[implementer] || resumes[0].Spec.Generation != 2 {
		t.Fatalf("resumed %+v, want one resume of %s's recorded session at generation 2", resumes, implementer)
	}
	if c := d.claim(implementer); c.Generation != 2 || c.Budgets.LaunchFailures != 0 || c.Budgets.Deaths != 0 {
		t.Fatalf("%s after the stale-plugin relaunch is at generation %d with budgets %+v, want generation 2 and zero budgets",
			implementer, c.Generation, c.Budgets)
	}
	wantStoppedBeforeResumed(t, rt, stale)

	if c := d.claim(architect); c.Generation != 1 || c.Locator == nil || c.Locator.Incarnation != pluginTestLocator(architect).Incarnation {
		t.Fatalf("the idle %s owing no work = generation %d on %+v, want its process kept at generation 1", architect, c.Generation, c.Locator)
	}
	if resumes := resumesOf(rt, architect); len(resumes) != 0 {
		t.Fatalf("resumed %+v, want no relaunch of %s: an older plugin alone restarts no agent", resumes, architect)
	}
	lines := loggedLines(t, logs.String(), "supervise: the process speaks another plugin contract; relaunching it onto the current plugin")
	if len(lines) != 1 || lines[0]["claim"] != string(implementer) || lines[0]["pluginContract"] != float64(contracts[implementer]) ||
		lines[0]["daemonApiVersion"] != float64(api.DaemonAPIVersion()) || lines[0]["trigger"] != "boot" {
		t.Fatalf("relaunch log lines = %+v, want one naming %s, pluginContract %d, daemonApiVersion %d, trigger boot",
			lines, implementer, contracts[implementer], api.DaemonAPIVersion())
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("spawned %v, want the relaunch to resume the recorded session instead", calls)
	}
}

func TestAStalePluginRelaunchTheLaunchPathRefusesIsRetriedAtTheNextSweep(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	stale, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	current, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(cfg.StateDir, "implementer.jsonl")
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: stale, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_implementer", SessionFile: sessionFile,
			PluginContract: 0, Locator: pluginTestLocator(stale),
			Pending: &supervise.Delivery{ID: "outbox:1", Task: "implement the plan", Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now().Add(-time.Minute)},
		},
		supervise.Claim{Token: current, Project: project, Tree: root, Issue: root, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateReady, Session: "ses_architect", SessionFile: filepath.Join(cfg.StateDir, "architect.jsonl"),
			PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(current)},
	)
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 20 * time.Millisecond
	var refuse atomic.Bool
	refuse.Store(true)
	var asked atomic.Int64
	o.checkLaunch = func(context.Context, supervise.Claim) error {
		asked.Add(1)
		if refuse.Load() {
			return fmt.Errorf("launch claim: %w", treelifecycle.ErrCleanupReserved)
		}
		return nil
	}
	logs := &syncBuffer{}

	startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the launch gate asked more than once while refusing "+string(stale), func() bool {
		return asked.Load() > 1
	})
	if c := storedClaim(t, cfg, stale); c.PluginRelaunchFor != 0 || c.State != supervise.StateIdle || c.Generation != 1 {
		t.Fatalf("the stale claim after the refused boot relaunch = %+v, want it exactly as it was: idle at generation 1, no relaunch marked", c)
	}
	if p := storedClaim(t, cfg, stale).Pending; p == nil || p.ID != "outbox:1" || p.Interrupted {
		t.Fatalf("pending after the refused relaunch = %+v, want the waiting task untouched", p)
	}
	if lines := loggedLines(t, logs.String(), "relaunching it onto the current plugin"); len(lines) != 0 {
		t.Fatalf("logs %s carry a relaunching line while the refusal lasted, want none", logs.String())
	}
	if calls := resumesOf(rt, stale); len(calls) != 0 {
		t.Fatalf("resumed %v while the launch path refuses every attempt, want none", calls)
	}

	refuse.Store(false)

	testwait.Eventually(t, "the sweep's retry of "+string(stale), func() bool {
		return len(resumesOf(rt, stale)) == 1
	})
	resume := resumesOf(rt, stale)[0]
	if resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
		t.Fatalf("resumed %+v, want the recorded session at generation 2", resume.Spec)
	}
	if c := storedClaim(t, cfg, stale); c.PluginRelaunchFor != api.DaemonAPIVersion() {
		t.Fatalf("PluginRelaunchFor after the sweep's relaunch = %d, want %d", c.PluginRelaunchFor, api.DaemonAPIVersion())
	}
	if p := storedClaim(t, cfg, stale).Pending; p == nil || p.ID != "outbox:1" || p.Interrupted {
		t.Fatalf("pending after the sweep's relaunch = %+v, want the task still waiting for the process the relaunch starts", p)
	}
	testwait.Eventually(t, "the sweep-triggered relaunch line", func() bool {
		return len(loggedLines(t, logs.String(), `"trigger":"sweep"`)) > 0
	})
	if calls := resumesOf(rt, current); len(calls) != 0 {
		t.Fatalf("resumed the current claim %v, want it untouched across every sweep", calls)
	}
}

func TestRunLeavesAClaimAtTheDaemonsContractAloneAtBoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	current, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	currentSessionFile := filepath.Join(cfg.StateDir, "architect.jsonl")
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: current, Project: project, Tree: root, Issue: root, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateReady, Session: "ses_architect", SessionFile: currentSessionFile,
			PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(current)},
		supervise.Claim{Token: stale, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateReady, Session: "ses_implementer", SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
			PluginContract: 0, Locator: pluginTestLocator(stale), Pending: owedTask(stale)},
	)
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the other claim's stale-plugin relaunch, proving the boot pass ran", func() bool {
		return len(resumesOf(rt, stale)) == 1
	})

	if resumes := resumesOf(rt, current); len(resumes) != 0 {
		t.Fatalf("resumed %v, want the current-contract claim left alone", resumes)
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("spawned %v, want nothing relaunched for the current-contract claim", calls)
	}
	if final := d.claim(current); final.Generation != 1 || !claimHeldIn(final, supervise.StateReady, d.stored(current)) {
		t.Fatalf("claim after the boot pass = %+v, want untouched", final)
	}
	if budgets := d.claim(current).Budgets; budgets.LaunchFailures != 0 || budgets.Deaths != 0 {
		t.Fatalf("budgets of the untouched claim = %+v, want zero", budgets)
	}
	lines := loggedLines(t, logs.String(), "supervise: the process speaks another plugin contract; relaunching it onto the current plugin")
	for _, line := range lines {
		if line["claim"] == string(current) {
			t.Fatalf("relaunch log line named the current-contract claim: %+v", line)
		}
	}
}

func TestStaleKubernetesPluginRefreshFollowsTheLaunchBackend(t *testing.T) {
	t.Parallel()
	const issue, pod = "LEGION-451", "7d2b5e90-1c4a-4e36-b8f7-03a9c6d1e5b8"
	for _, tc := range []struct {
		name        string
		role        claim.Role
		standing    phase.Phase
		recorded    runtime.Backend
		launch      runtime.Backend
		selected    bool
		admitScoped bool
	}{
		{name: "unlisted Claude reviewer", role: claim.RoleReviewer, standing: phase.Reviewing,
			recorded: runtime.BackendClaude, launch: runtime.BackendOmp},
		{name: "unlisted former global Codex implementer", role: claim.RoleImplementer, standing: phase.Implementing,
			recorded: runtime.BackendCodex, launch: runtime.BackendOmp},
		{name: "listed former global Codex implementer", role: claim.RoleImplementer, standing: phase.Implementing,
			recorded: runtime.BackendCodex, selected: true},
		{name: "selected Codex implementer", role: claim.RoleImplementer, standing: phase.Implementing,
			recorded: runtime.BackendCodex, launch: runtime.BackendCodex, selected: true, admitScoped: true},
		{name: "removed scoped Codex implementer", role: claim.RoleImplementer, standing: phase.Implementing,
			recorded: runtime.BackendCodex, admitScoped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := openClaimsStore(t, isolatedOutboxPool(t))
			cfg := config.Config{
				Project: "LEGION", StateDir: t.TempDir(), CodexIssues: []string{},
				WorkerBackends:      map[claim.Role]runtime.Backend{claim.RoleReviewer: runtime.BackendOmp, claim.RoleImplementer: runtime.BackendOmp},
				DispatchTokenBroker: true,
				Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
					AgentSecrets: &config.AgentSecretsConfig{ExchangeAudience: "agent-secrets"},
					Sandbox: config.SandboxConfig{Type: config.SandboxMicroVM,
						MicroVM: &config.MicroVMConfig{ComputeClass: "example-microvm"}},
					Pod: config.PodConfig{
						Env: map[string]string{runtime.CodexURLVariable: "https://models.example/v1",
							runtime.CodexModelVariable: "openai/gpt-example:xhigh"},
						Volumes: []corev1.Volume{{Name: "gateway", VolumeSource: corev1.VolumeSource{
							Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
								ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "models.example", Path: filepath.Base(runtime.CodexPodTokenFile)},
							}}},
						}}},
						VolumeMounts: []corev1.VolumeMount{{Name: "gateway", MountPath: filepath.Dir(runtime.CodexPodTokenFile)}},
					},
				}},
			}
			if tc.selected {
				cfg.CodexIssues = []string{issue}
			}
			if err := cfg.CheckCodex(); err != nil {
				t.Fatalf("the fixture's Codex configuration: %v", err)
			}
			readPolicy := func() *codexIssuePolicy {
				policy, err := readCodexIssuePolicy(ctx, cfg, st.Pool())
				if err != nil {
					t.Fatal(err)
				}
				return policy
			}
			var policy *codexIssuePolicy
			if tc.selected && tc.admitScoped {
				policy = readPolicy()
			}
			admissionConfig := cfg
			admissionConfig.CodexIssues = nil
			if tc.admitScoped {
				admissionConfig.CodexIssues = []string{issue}
			}
			records := codexAdmissionRecords{Store: record.NewStore(), cfg: admissionConfig}
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, records, runningRoot(issue, phase.Admitted), phase.Admitted)
				return err
			}); err != nil {
				t.Fatalf("admit %s through the production admission recorder: %v", issue, err)
			}
			c := previousClaim(t, cfg, issue, issue, tc.role, supervise.StateReady)
			c.PluginContract, c.Pending = api.DaemonAPIVersion()-1, owedTask(c.Token)
			c.SessionRun.Backend = tc.recorded
			if tc.recorded == runtime.BackendCodex {
				c.Session = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
			}
			locator := func(generation uint64) runtime.Locator {
				return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation(pod, generation),
					Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-451", PodUID: pod, Container: runtime.IssuePodContainer, Generation: generation}}
			}
			c.Locator = new(locator(c.Generation))
			seedWorkflowTreeIn(t, st, c.Project, runningRoot(issue, tc.standing), c)
			stored, err := st.LiveClaims(ctx, c.Project)
			if err != nil || len(stored) != 1 || stored[0].Token != c.Token || stored[0].RecordedSessionBackend() != tc.recorded {
				t.Fatalf("restore %s with recorded backend %s: claims %v, error %v", c.Token, tc.recorded, stored, err)
			}
			if policy == nil {
				policy = readPolicy()
			}
			promptBundle, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			builder := specs{
				stateDir: cfg.StateDir, project: c.Project, runtimeName: cfg.Runtime.Name, prompts: promptBundle, log: quietLogger(),
				backendFor: cfg.BackendFor, codexIssues: policy, plugins: &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1"},
			}
			spec, err := builder.SpawnSpec(ctx, stored[0])
			if tc.launch == "" {
				var mismatch *codexAdmissionMismatch
				if !errors.As(err, &mismatch) {
					t.Fatalf("building the launch of %s: %v, want an admission mismatch", c.Token, err)
				}
			} else if err != nil || spec.Backend != tc.launch || spec.KeepIssueVolume != (tc.launch == runtime.BackendCodex) {
				t.Fatalf("building the launch of %s: backend %q, keep volume %t, error %v; want %q, keep volume %t",
					c.Token, spec.Backend, spec.KeepIssueVolume, err, tc.launch, tc.launch == runtime.BackendCodex)
			}

			sup, rt := newPluginSupervisor(t, api.DaemonAPIVersion(), true)
			onTheClaimsStore(sup, st, false)
			gated := gateLaunch(st, &projectRelease{}, nil)
			gated.codexIssues = policy
			sup.deps.Store = gated
			sup.deps.Specs, sup.deps.NoPluginInstall = builder, noPluginInstallWithAdmission(cfg, policy)
			sup.deps.Worker = func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) }
			rt.ScriptSpawn(fake.SpawnResult{Locator: locator(c.Generation + 1)})
			if _, err := sup.restore(ctx, stored); err != nil {
				t.Fatalf("restore the claim from the store: %v", err)
			}
			queuedForRefresh := false
			s := &supervision{cfg: cfg, log: quietLogger(), supervisor: sup, plan: plan{pluginRelaunchable: true, codexIssues: policy},
				refreshGate: sup.deps.RefreshGate,
				afterRefreshAdmit: func(token claim.Token, _ *supervise.RefreshCredit) {
					queuedForRefresh = token == c.Token
				}}

			s.refreshStalePlugins(ctx, stored, "boot")
			if want := tc.launch == runtime.BackendOmp || tc.selected && !tc.admitScoped; queuedForRefresh != want {
				t.Errorf("refresh queued %s = %t, want %t before the launch gate", c.Token, queuedForRefresh, want)
			}
			done := make(chan struct{})
			sup.drained(c.Token, done)
			testwait.ReceiveWithin(t, 10*time.Second, "the stale-plugin refresh", "the claim's inbox must drain", done)
			after, found, err := st.ReadClaim(ctx, c.Token)
			if err != nil || !found {
				t.Fatalf("read %s after refresh: found %t, error %v", c.Token, found, err)
			}
			stops, launches, resumes := rt.CallsOf("Stop"), rt.CallsOf("Spawn"), rt.CallsOf("Resume")
			if tc.launch != runtime.BackendOmp {
				if len(stops)+len(launches)+len(resumes) != 0 || after.Generation != c.Generation || after.Session != c.Session {
					t.Fatalf("refresh touched protected Codex claim %s: runtime methods %v, generation %d, session %q",
						c.Token, rt.Methods(), after.Generation, after.Session)
				}
				return
			}
			if len(stops) != 1 || stops[0].Locator.Incarnation != c.Locator.Incarnation || len(launches) != 1 || len(resumes) != 0 {
				t.Fatalf("refresh of stale %s using configured %s made runtime calls %v; want Stop of the old process and one fresh Spawn",
					tc.recorded, tc.launch, rt.Methods())
			}
			if launch := launches[0].Spec; launch.Claim != c.Token || launch.Backend != runtime.BackendOmp || launch.Generation != c.Generation+1 ||
				after.Generation != launch.Generation || after.Abandoned.Session != c.Session || after.PluginRelaunchFor != api.DaemonAPIVersion() {
				t.Errorf("refresh launched %s on %s at generation %d; stored generation %d, abandoned %q, refresh contract %d",
					launch.Claim, launch.Backend, launch.Generation, after.Generation, after.Abandoned.Session, after.PluginRelaunchFor)
			}
		})
	}
}

func TestBootLeavesALaunchingClaimToItsRegistration(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	c := supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, PluginContract: 0, Locator: pluginTestLocator(token),
	}
	if _, err := sup.restore(context.Background(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, claims: []supervise.Claim{c}, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(0)}

	s.refreshStalePlugins(context.Background(), s.claims, "boot")

	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the claim is not supervised")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if final := m.Claim(); final.Generation != 1 || final.State != supervise.StateLaunching {
		t.Fatalf("claim after the boot pass = %+v, want untouched", final)
	}
	if calls := rt.Methods(); len(calls) > 0 {
		t.Fatalf("asked the runtime %v, want nothing", calls)
	}
}

func TestBootTakesEveryClaimOutOfItsPluginRoundAndRefreshesTheLiveOne(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	live, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	suspended, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	round := supervise.PluginRoundPrefix + "24"
	now := time.Now()
	inRound := func(token claim.Token, role claim.Role, state supervise.ClaimState, loc *runtime.Locator) supervise.Claim {
		return supervise.Claim{
			Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: role,
			Generation: 1, State: state, Session: "ses_" + string(role), SessionFile: "/sessions/" + string(role) + ".jsonl",
			PluginContract: 23, Locator: loc,
			UpdateRound: round, UpdateReasons: "plugin", UpdateOpenedAt: &now, UpdateSignalledAt: &now,
			Pending: &supervise.Delivery{ID: "outbox:" + string(token), Task: "implement the plan", QueuedAt: now},
		}
	}
	claims := []supervise.Claim{
		inRound(live, claim.RoleImplementer, supervise.StateIdle, pluginTestLocator(live)),
		inRound(suspended, claim.RoleTester, supervise.StateQueued, nil),
	}
	passed := make(chan struct{})
	var passedOnce sync.Once
	letEndsGo := func() { passedOnce.Do(func() { close(passed) }) }
	t.Cleanup(letEndsGo)
	sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, ends := ev.(supervise.PodUpdateEnded); ends && token == live {
			<-passed
		}
	}
	if _, err := sup.restore(context.Background(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	logs := &syncBuffer{}
	s := &supervision{log: jsonLogger(logs), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(0)}

	s.endPluginRounds(s.claims)
	s.refreshStalePlugins(context.Background(), s.claims, "boot")
	letEndsGo()

	for _, token := range []claim.Token{live, suspended} {
		m, ok := sup.Machine(token)
		if !ok {
			t.Fatalf("%s is not supervised", token)
		}
		testwait.Eventually(t, "the end of "+string(token)+"'s plugin round", func() bool {
			return m.Claim().UpdateRound == ""
		})
		if c := m.Claim(); c.UpdateSignalledAt != nil || c.UpdateReasons != "" || c.UpdateOpenedAt != nil {
			t.Errorf("the claim of %s after the boot's end = %+v, want every field the round wrote cleared", token, c)
		}
		if c := m.Claim(); c.Pending == nil {
			t.Errorf("the claim of %s holds no task after the end, want the one the round was holding back", token)
		}
	}
	lines := loggedLines(t, logs.String(), "an earlier daemon left these claims in a plugin update round")
	if len(lines) != 1 || lines[0]["claims"] != float64(len(claims)) {
		t.Fatalf("the de-round pass logged %+v, want one line naming %d claims (log: %s)", lines, len(claims), logs.String())
	}

	testwait.Eventually(t, "the stale-plugin relaunch of the live claim", func() bool {
		return len(resumesOf(rt, live)) == 1
	})
	m, _ := sup.Machine(live)
	testwait.Returns(t, "the live claim's machine's decisions in flight to end", m.Wait)
	if c := m.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the live claim after the boot's two passes is %s, want %s: the lane refreshes it in this same pass",
			c.State, supervise.StateLaunching)
	}
	if calls := resumesOf(rt, suspended); len(calls) != 0 {
		t.Fatalf("resumed the suspended claim %v, want it left suspended: it has no process to replace", calls)
	}
	sus, _ := sup.Machine(suspended)
	testwait.Returns(t, "the queued claim's machine's decisions in flight to end", sus.Wait)
	if c := sus.Claim(); c.State != supervise.StateQueued {
		t.Fatalf("the suspended claim after the boot's two passes is %s, want %s", c.State, supervise.StateQueued)
	}
}

func TestBootLeavesAStaleClaimInATurnRunningAndTheEndAskedAfterItEndsIt(t *testing.T) {
	t.Parallel()
	sup, _ := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	now := time.Now()
	c := supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(token),
		Pending: &supervise.Delivery{ID: "delivery-1", Task: "implement the plan", QueuedAt: now, DeliveredAt: now, ConfirmedAt: now},
	}
	if _, err := sup.restore(context.Background(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the claim is not supervised")
	}
	if err := m.Handle(context.Background(), supervise.RequestEnd{Claim: token}); !errors.Is(err, supervise.ErrInTurn) {
		t.Fatalf("end mid-turn = %v, want ErrInTurn", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, claims: []supervise.Claim{c}, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(0)}

	s.refreshStalePlugins(context.Background(), s.claims, "boot")

	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if held := m.Claim(); held.State != supervise.StateWorking {
		t.Fatalf("the claim after the boot pass = %s, want it left %s: its turn is not the boot pass's to cut",
			held.State, supervise.StateWorking)
	}

	if err := m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the turn ended: %v", err)
	}

	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if err := m.Handle(context.Background(), supervise.RequestEnd{Claim: token}); err != nil {
		t.Fatalf("the end asked again after the turn = %v, want the session ended", err)
	}
	testwait.Eventually(t, "the end asked after the turn to end the stale claim", func() bool {
		return m.Claim().State == supervise.StateQueued
	})
	if final := m.Claim(); final.Budgets != (supervise.Budgets{}) || final.Session != "ses_impl" {
		t.Fatalf("the ended claim = budgets %+v on %q, want zero budgets and its session kept", final.Budgets, final.Session)
	}
}

func TestAKubernetesDaemonWithNoPluginSourceRelaunchesNothing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	no := false
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.pluginRelaunchable = &no
	logs := &syncBuffer{}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateReady, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(token), Pending: owedTask(token),
	})

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	lines := loggedLines(t, logs.String(), "supervise: the process speaks another plugin contract, and this daemon knows no plugin versions to relaunch it onto")
	if len(lines) != 1 || lines[0]["pluginContract"] != float64(1) || lines[0]["daemonApiVersion"] != float64(api.DaemonAPIVersion()) {
		t.Fatalf("the no-source log lines = %+v, want one naming pluginContract 1 and daemonApiVersion %d", lines, api.DaemonAPIVersion())
	}
	if c := d.claim(token); c.Generation != 1 || !claimHeldIn(c, supervise.StateReady, d.stored(token)) || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the stale claim = %+v, want untouched and uncharged", c)
	}

	fresh := d.spawn(architect())
	launch := lastLaunch(t, rt, fresh)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_fresh", OmpSessionFile: "/sessions/fresh.jsonl", AgentID: "agent", PluginContract: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("a stale registration with no plugin source = %d %s, want 200 (accepted)", status, body)
	}
	if c := d.claim(fresh); c.PluginContract != 1 || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the freshly registered stale claim = %+v, want pluginContract 1 recorded and uncharged", c)
	}
}

func jsonLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

func TestAStaleRegistrationIsRelaunchedAtOnceChargingNothing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	rt.RefuseRunningPrevious = true
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	token := d.spawn(architect())
	launch := lastLaunch(t, rt, token)
	var registered runtime.Locator
	testwait.Eventually(t, "the spawned process", func() bool {
		loc := d.claim(token).Locator
		if loc != nil {
			registered = *loc
		}
		return loc != nil
	})
	answered := make(chan struct{})
	var stoppedAfterAnswer atomic.Bool
	rt.HoldStop(func(loc runtime.Locator) {
		if loc.Claim != token {
			return
		}
		select {
		case <-answered:
			stoppedAfterAnswer.Store(true)
		case <-time.After(refusalWait):
		}
	})

	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_architect", OmpSessionFile: "/sessions/architect.jsonl",
		AgentID: "agent", PluginContract: 1,
	}, false)
	close(answered)

	wantSentence := fmt.Sprintf("pi-legion speaks daemon API contract 1; this daemon requires %d: the daemon is relaunching this process onto the current plugin", api.DaemonAPIVersion())
	if status != http.StatusConflict || !strings.Contains(string(body), wantSentence) {
		t.Fatalf("stale register = %d %s, want 409 naming %q", status, body, wantSentence)
	}
	testwait.Eventually(t, "the uncharged relaunch", func() bool {
		loc := d.claim(token).Locator
		return loc != nil && loc.Incarnation != registered.Incarnation
	})
	if !stoppedAfterAnswer.Load() {
		t.Fatal("the relaunch stopped the process that registered before the refusal reached it, want the refusal first")
	}
	if c := d.claim(token); c.Generation != 2 || !claimHeldIn(c, supervise.StateLaunching, nil) || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the claim after the first stale registration is %s at generation %d with budgets %+v, want launching at generation 2, charged nothing",
			c.State, c.Generation, c.Budgets)
	}
	if c := d.claim(token); c.PluginContract != 1 {
		t.Fatalf("recorded pluginContract = %d, want 1", c.PluginContract)
	}
	if resumes := resumesOf(rt, token); len(resumes) != 1 {
		t.Fatalf("resumed %+v, want one resume", resumes)
	}
	wantStoppedBeforeResumed(t, rt, registered)
}

const refusalWait = 10 * time.Second

func wantStoppedBeforeResumed(t *testing.T, rt *fake.Runtime, stale runtime.Locator) {
	t.Helper()
	stopped, resumed := -1, -1
	for i, call := range rt.Calls() {
		switch {
		case stopped < 0 && call.Method == "Stop" && call.Locator.Claim == stale.Claim && call.Locator.Incarnation == stale.Incarnation:
			stopped = i
		case resumed < 0 && call.Method == "Resume" && call.Spec.Claim == stale.Claim:
			resumed = i
		}
	}
	if stopped < 0 || resumed < 0 || stopped > resumed {
		t.Fatalf("the runtime saw %v, want %s's process %s suspended before its claim's first resume", rt.Methods(), stale.Claim, stale.Incarnation)
	}
}

func TestAStaleControllerRegistrationIsRelaunchedAtOnce(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	launch := controllerLaunched(t, rt, token)

	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_controller", OmpSessionFile: "/sessions/controller.jsonl",
		AgentID: "ses_controller", PluginContract: 1,
	}, false)

	wantSentence := fmt.Sprintf("pi-legion speaks daemon API contract 1; this daemon requires %d: the daemon is relaunching this process onto the current plugin", api.DaemonAPIVersion())
	if status != http.StatusConflict || !strings.Contains(string(body), wantSentence) {
		t.Fatalf("the controller's stale register = %d %s, want 409 naming %q", status, body, wantSentence)
	}
	testwait.Eventually(t, "the controller's uncharged relaunch", func() bool {
		c := d.claim(token)
		return c.Generation == 2 && claimHeldIn(c, supervise.StateLaunching, nil)
	})
	if c := d.claim(token); c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the controller's first stale registration was charged: %+v", c.Budgets)
	}
}

func TestARelaunchedProcessStillStaleIsChargedUntilWorkerDied(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RolePlanner, Claim: "planner", HandoffRecord: "plan-1", HandoffVersion: 1})
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.PluginContract = 24
	sup.deps.PluginRelaunchable = true
	sup.deps.Limits.LaunchFailures = 2
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, jsonLogger(&logs), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}).claimDurableState)
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(planner, conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}

	register := func() error {
		return machine.Handle(ctx, supervise.RequestRegister{
			Claim: planner, Generation: machine.Claim().Generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl",
			CapabilityHash: []byte("planner-capability"), PluginContract: 1,
		})
	}
	wantStale := func(err error) {
		t.Helper()
		var refusal claim.Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("register = %v, want the stale-plugin refusal", err)
		}
	}

	wantStale(register())
	if got := machine.Claim().State; got != supervise.StateLaunching {
		t.Fatalf("after the first stale registration the planner is %s, want launching", got)
	}
	wantStale(register())
	if got := machine.Claim().Budgets.LaunchFailures; got != 1 {
		t.Fatalf("launchFailures after the second stale registration = %d, want 1", got)
	}
	wantStale(register())
	failed := machine.Claim()
	if failed.State != supervise.StateExhausted {
		t.Fatalf("after its relaunches ran out the planner is %s, want exhausted", failed.State)
	}
	if calls := rt.CallsOf("Resume"); len(calls) != 2 {
		t.Fatalf("Resume calls = %d, want 2: the first stale registration's uncharged relaunch and the second's charged one; the third's charge ends the claim in exhausted instead", len(calls))
	}

	wantFailureOnlyLogged(t, pool, &logs, claim.RolePlanner, supervise.CauseStalePlugin)
}

func TestPrepareResolvesThePluginPairFromTheConfiguration(t *testing.T) {
	t.Parallel()
	t.Run("kubernetes, the file names a pair", func(t *testing.T) {
		cfg := kubernetesConfig(t, "https://127.0.0.1:1")
		cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}

		p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		want := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}
		if p.plugins == nil || *p.plugins != *want || p.pluginsSource != "legion.yaml" || !p.pluginRelaunchable {
			t.Fatalf("plugins = %+v, source %q, relaunchable %t; want %+v, \"legion.yaml\", true", p.plugins, p.pluginsSource, p.pluginRelaunchable, want)
		}
	})
	t.Run("kubernetes, the file names none", func(t *testing.T) {
		cfg := kubernetesConfig(t, "https://127.0.0.1:1")
		cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))

		p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if p.plugins != nil || p.pluginsSource != "" || p.pluginRelaunchable {
			t.Fatalf("plugins = %+v, source %q, relaunchable %t; want nil, \"\", false", p.plugins, p.pluginsSource, p.pluginRelaunchable)
		}
	})
}

func TestResolvedPlugins(t *testing.T) {
	t.Parallel()
	k9 := &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
	pair := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}
	for _, tc := range []struct {
		name       string
		kubernetes *config.Kubernetes
		actors     *config.Actors
		wantPair   *runtime.PluginInstall
		wantSource string
	}{
		{"tmux (no kubernetes block)", nil, nil, nil, ""},
		{"kubernetes, no plugins", &config.Kubernetes{}, nil, nil, ""},
		{"kubernetes, the file's pair", &config.Kubernetes{Plugins: k9}, nil, pair, "legion.yaml"},
		{"kubernetes, the binary's pair", &config.Kubernetes{Plugins: k9, PluginsFromBinary: true}, nil, pair, "binary"},
		{"actors, no plugins", nil, &config.Actors{}, nil, ""},
		{"actors, the file's pair", nil, &config.Actors{Plugins: k9}, pair, "legion.yaml"},
		{"actors, the binary's pair", nil, &config.Actors{Plugins: k9, PluginsFromBinary: true}, pair, "binary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{Runtime: config.Runtime{Kubernetes: tc.kubernetes, Actors: tc.actors}}
			pair, source := ResolvedPlugins(cfg)
			if (pair == nil) != (tc.wantPair == nil) || (pair != nil && *pair != *tc.wantPair) || source != tc.wantSource {
				t.Fatalf("ResolvedPlugins = %+v, %q; want %+v, %q", pair, source, tc.wantPair, tc.wantSource)
			}
		})
	}
}

// TestAStalePluginRelaunchInstallsThePairUnderActors: under runtime actors, as under runtime
// kubernetes, the relaunch of an Oh My Pi claim on an older plugin contract carries the daemon's
// pair, which the actor runtime installs into the role's generation (runtime/actors/actorstart
// ompArgv, rolestart.StartArgv).
//
// Control: a claim on the daemon's own contract, a tmux daemon, a Claude Code role and a daemon that
// knows no pair get none.
func TestAStalePluginRelaunchInstallsThePairUnderActors(t *testing.T) {
	t.Parallel()
	pair := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}
	stale := supervise.Claim{Session: "ses-1", PluginContract: api.DaemonAPIVersion() - 1}
	current := supervise.Claim{Session: "ses-1", PluginContract: api.DaemonAPIVersion()}
	for _, tc := range []struct {
		name    string
		rt      string
		plugins *runtime.PluginInstall
		claim   supervise.Claim
		backend runtime.Backend
		want    bool
	}{
		{"actors, a stale claim", config.RuntimeActors, pair, stale, runtime.BackendOmp, true},
		{"kubernetes, a stale claim", "kubernetes", pair, stale, runtime.BackendOmp, true},
		{"control: actors, a claim on the daemon's contract", config.RuntimeActors, pair, current, runtime.BackendOmp, false},
		{"control: tmux, a stale claim", "tmux", pair, stale, runtime.BackendOmp, false},
		{"control: actors, a stale Claude Code claim", config.RuntimeActors, pair, stale, runtime.BackendClaude, false},
		{"control: actors, no pair", config.RuntimeActors, nil, stale, runtime.BackendOmp, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := specs{runtimeName: tc.rt, plugins: tc.plugins}.stalePluginInstall(tc.claim, tc.backend)
			if (got != nil) != tc.want || got != nil && *got != *pair {
				t.Fatalf("stalePluginInstall = %+v, want the pair %+v: %t", got, pair, tc.want)
			}
		})
	}
}

func TestLogPlugins(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	logPlugins(jsonLogger(&buf), config.Config{}, &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}, "legion.yaml")
	if got := buf.String(); !strings.Contains(got, `"msg":"daemon: stale-plugin relaunches install"`) || !strings.Contains(got, `"piLegion":"9.7.0"`) ||
		!strings.Contains(got, `"piEnvoy":"9.6.1"`) || !strings.Contains(got, `"source":"legion.yaml"`) {
		t.Fatalf("logPlugins with a pair wrote %q", got)
	}
	buf.Reset()
	const credential = "madeUpPluginUser0123:madeUpPluginPassword0123"
	privateURL := "https://" + credential + "@cache.example/pi-legion.tgz?X-Amz-Signature=madeUpSignature0123"
	logPlugins(jsonLogger(&buf), config.Config{}, &runtime.PluginInstall{PiLegion: privateURL, PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}, "legion.yaml")
	got := buf.String()
	if want := `"piLegion":"` + api.PluginSourceOf(privateURL) + `"`; !strings.Contains(got, want) {
		t.Fatalf("logPlugins with a private tarball URL wrote %q, want %s, its piLegion as the state shows it", got, want)
	}
	for _, secret := range []string{credential, "madeUpSignature0123"} {
		for i := 0; i+10 <= len(secret); i++ {
			if strings.Contains(got, secret[i:i+10]) {
				t.Fatalf("logPlugins with a private tarball URL wrote %q, which holds %q of its credential", got, secret[i:i+10])
			}
		}
	}
	buf.Reset()
	logPlugins(jsonLogger(&buf), config.Config{}, nil, "")
	if got := buf.String(); !strings.Contains(got, `"level":"WARN"`) || !strings.Contains(got, "this daemon knows no plugin versions to relaunch a stale process onto; set runtime.kubernetes.plugins") {
		t.Fatalf("logPlugins with no pair wrote %q", got)
	}
	buf.Reset()
	logPlugins(jsonLogger(&buf), config.Config{Runtime: config.Runtime{Name: config.RuntimeActors, Actors: &config.Actors{}}}, nil, "")
	if got := buf.String(); !strings.Contains(got, "set runtime.actors.plugins") {
		t.Fatalf("an actors daemon's logPlugins with no pair wrote %q, want it to name runtime.actors.plugins", got)
	}
}
