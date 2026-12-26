package daemon

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestScopedCodexUsesOnlyTheFreshIssueAdmission(t *testing.T) {
	t.Parallel()
	const selected, child, sibling, legacy, retired, owed = "LEGION-371", "LEGION-372", "LEGION-373", "LEGION-374", "LEGION-375", "LEGION-376"
	const operatorTree = "LEGION-377"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Project, cfg.EnvoyURL = "LEGION", ""
	cfg.CodexIssues = []string{selected, legacy, retired, owed, operatorTree}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendOmp}
	cfg.RoleConfigFiles = map[claim.Role][]string{claim.RoleImplementer: {"/etc/legion-roles/implementer.yml"}}
	cfg.DispatchTokenBroker = true
	cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
		URL: "https://secrets.example", Audience: "agent-secrets", ExchangeAudience: "legion-broker-exchange",
		TokenExpirySeconds: 1800,
	}
	cfg.Runtime.Kubernetes.Sandbox = config.SandboxConfig{Type: config.SandboxMicroVM,
		MicroVM: &config.MicroVMConfig{ComputeClass: "example-microvm"}}
	cfg.Runtime.Kubernetes.Pod = config.PodConfig{
		Env: map[string]string{runtime.CodexURLVariable: "https://models.example/v1",
			runtime.CodexModelVariable: "openai/gpt-example:xhigh"},
		Volumes: []corev1.Volume{
			{Name: "gateway", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "models.example", Path: "token"}},
			}}}},
			{Name: "role-overlays", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "role-overlays"},
			}}},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "gateway", MountPath: "/var/run/operator"},
			{Name: "role-overlays", MountPath: "/etc/legion-roles"},
		},
	}
	if err := cfg.CheckCodex(); err != nil {
		t.Fatalf("the fixture's Codex config: %v", err)
	}

	records := record.NewStore()
	if _, err := st.OpenTreeLifecycle(ctx, "legion", operatorTree, treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{sibling, legacy, retired, owed} {
		standing := phase.Implementing
		if key == retired {
			standing = phase.Done
		}
		putOutboxIssue(t, pool, records, runningRoot(key, standing))
	}
	for _, key := range []string{sibling, legacy, retired} {
		if _, err := st.OpenTreeLifecycle(ctx, "legion", key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
		c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateReady)
		c.SessionRun.Backend = runtime.BackendOmp
		if key == retired {
			c.State, c.Session, c.SessionFile = supervise.StateQueued, "", ""
		} else {
			c.Locator = podUpdateLocator(c.Token, key, "pod-"+key)
		}
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: selected, Project: cfg.Project, Seq: 1,
			Status: record.Carry("triage"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatal(err)
	}

	logger := quietLogger()
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	_, admission, _ := composeWorkflow(ProjectRecords(cfg.Project), cfg, engineCfg, workflowtest.Core, time.Now, logger)

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := fakeRuntime(fake.NewRuntime(), &built{})
	p := plan{project: "legion", stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket), clock: stillClock{},
		prompts: composer, release: &projectRelease{}, repositories: newRepositories(cfg.Project, ghrepo.Renames{}),
		newRuntime: opts.runtime, plugins: &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1"},
		identityAs: func(_ context.Context, app appauth.AppRole, _ claim.Role, _ ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: string(app)}, nil
		}}
	custom := planRoleOn(selected, record.PlanRole{Role: "builder", Type: "implementation", Model: "omp-example", Prompt: "Build the task."})
	s, err := openSupervision(ctx, cfg, logger, p, st, nil, roleApps(custom), custom, nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.stop)
	deps := s.supervisor.deps
	fresh := previousClaim(t, cfg, selected, selected, claim.RoleImplementer, supervise.StateQueued)
	fresh.Session, fresh.SessionFile = "", ""
	if _, err := deps.Specs.SpawnSpec(ctx, fresh); err == nil || !strings.Contains(err.Error(), "codex_issues") {
		t.Errorf("SpawnSpec for the Dispatch triage copy = %v, want an admission refusal", err)
	}
	operatorTrees := codexOperatorTrees{TreeLifecycles: st, policy: s.plan.codexIssues}
	_, err = operatorTrees.OpenOperatorTreeLifecycle(ctx, "legion", selected, func(context.Context, pgx.Tx) error {
		t.Error("operator spawn opened a lifecycle before the scoped issue's first Legion admission")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "codex_issues") {
		t.Errorf("OpenOperatorTreeLifecycle for the Dispatch triage copy = %v, want an admission refusal", err)
	}

	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: selected, Title: "Fresh issue", ResolvedRepo: "acme/widgets", Status: "todo", Rank: "m", HandedOver: true, LastSeq: 2},
		{Key: operatorTree, Title: "Existing operator tree", ResolvedRepo: "acme/widgets", Status: "todo", Rank: "n", HandedOver: true, LastSeq: 3},
	}, 0, intake.DispatchConsumerPosition{Idle: true})
	if got := readIssue(t, pool, selected); got.Key != selected || got.Generation != 1 {
		t.Fatalf("first Legion admission: %+v", got)
	}
	for _, tc := range []struct {
		issue, tree string
		role        claim.Role
		backend     runtime.Backend
		keep, plan  bool
		app         appauth.AppRole
	}{
		{selected, selected, claim.RoleArchitect, runtime.BackendOmp, true, false, appauth.Review},
		{selected, selected, claim.RoleImplementer, runtime.BackendCodex, true, false, appauth.Implement},
		{selected, selected, claim.RoleReviewer, runtime.BackendOmp, true, false, appauth.Review},
		{selected, selected, "builder", runtime.BackendOmp, true, true, appauth.Implement},
		{child, selected, claim.RoleImplementer, runtime.BackendOmp, false, false, appauth.Implement},
		{sibling, sibling, claim.RoleImplementer, runtime.BackendOmp, false, false, appauth.Implement},
		{"", "", claim.RoleController, runtime.BackendOmp, false, false, ""},
	} {
		t.Run(tc.issue+"/"+string(tc.role), func(t *testing.T) {
			c := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: tc.role}
			if tc.issue != "" {
				c = previousClaim(t, cfg, tc.tree, tc.issue, tc.role, supervise.StateReady)
			}
			if tc.backend == runtime.BackendCodex {
				c = fresh
			}
			if tc.issue == sibling {
				stored, found, err := st.ReadClaim(ctx, c.Token)
				if err != nil || !found {
					t.Fatalf("read the live sibling: found %t, error %v", found, err)
				}
				c = stored
			}
			spec, err := deps.Specs.SpawnSpec(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			if spec.Backend != tc.backend || spec.KeepIssueVolume != tc.keep || spec.PlanRole != tc.plan {
				t.Errorf("launch has backend %q, keep volume %t, plan role %t; want %q, %t, %t", spec.Backend, spec.KeepIssueVolume, spec.PlanRole, tc.backend, tc.keep, tc.plan)
			}
			if spec.Env["GIT_AUTHOR_NAME"] != string(tc.app) {
				t.Errorf("git identity = %q, want %q", spec.Env["GIT_AUTHOR_NAME"], tc.app)
			}
			if tc.issue == sibling && (spec.Plugins == nil || deps.NoPluginInstall(c)) {
				t.Error("the sibling's stale Oh My Pi session lost its plugin install")
			}
		})
	}
	for _, key := range []string{legacy, retired, owed, operatorTree} {
		t.Run("refuse/"+key, func(t *testing.T) {
			c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateQueued)
			if err := deps.Store.CheckLaunch(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("CheckLaunch = %v, want the issue's scoped Codex refusal", err)
			}
			if _, err := deps.Specs.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("SpawnSpec = %v, want the issue's scoped Codex refusal", err)
			}
			if _, err := s.requestPodUpdate(ctx, key); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("requestPodUpdate = %v, want the issue's scoped Codex refusal", err)
			}
		})
	}
	for _, key := range []string{sibling, legacy, retired} {
		c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateQueued)
		stored, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || stored.RecordedSessionBackend() != runtime.BackendOmp {
			t.Errorf("the recorded claim of %s changed backend: found %t, backend %q, error %v", key, found, stored.RecordedSessionBackend(), err)
		}
		if key != retired && podOf(stored.Locator) != "pod-"+key {
			t.Errorf("the recorded pod of %s = %q, want %q", key, podOf(stored.Locator), "pod-"+key)
		}
	}
	t.Run("restore after the operator removes the key", func(t *testing.T) {
		changed := cfg
		changed.CodexIssues = []string{legacy}
		p.stream = "unix://" + filepath.Join(cfg.StateDir, "removed-key.sock")
		p.release = &projectRelease{}
		reopened, err := openSupervision(ctx, changed, logger, p, st, nil, roleApps(custom), custom, nil, 0, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reopened.stop)
		c := previousClaim(t, cfg, selected, selected, claim.RoleImplementer, supervise.StateQueued)
		c.SessionRun.Backend = runtime.BackendCodex
		if _, err := reopened.supervisor.deps.Specs.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
			t.Errorf("SpawnSpec after removal = %v, want a scoped Codex refusal", err)
		}
		if _, err := reopened.requestPodUpdate(ctx, selected); err == nil || !strings.Contains(err.Error(), "codex_issues") {
			t.Errorf("requestPodUpdate after removal = %v, want a scoped Codex refusal", err)
		}

		c.Session, c.SessionRun.Backend = "ses-recorded-backend", runtime.BackendOmp
		c.Abandoned = supervise.AbandonedSession{Session: "ses-scoped-history"}
		childHistory := previousClaim(t, cfg, selected, child, claim.RoleImplementer, supervise.StateQueued)
		legacyHistory := previousClaim(t, cfg, legacy, legacy, claim.RoleImplementer, supervise.StateQueued)
		reopened.recorder.Restore(ctx, "legion", []supervise.Claim{c, childHistory, legacyHistory})
		for session, want := range map[string]runtime.Backend{
			c.Session:             runtime.BackendOmp,
			c.Abandoned.Session:   runtime.BackendCodex,
			childHistory.Session:  runtime.BackendOmp,
			legacyHistory.Session: runtime.BackendOmp,
		} {
			row, found, err := st.AgentConversation(ctx, session)
			if err != nil || !found || row.Harness != want {
				t.Errorf("history of %s has backend %q, found %t, error %v; want %q", session, row.Harness, found, err, want)
			}
		}
	})
}
