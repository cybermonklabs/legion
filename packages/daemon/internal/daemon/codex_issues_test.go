package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	for _, tc := range []struct {
		key      string
		refusal  api.PodUpdateRefusal
		guidance string
	}{
		{legacy, api.PodUpdateAdmissionConflict, "remove its key"},
		{retired, api.PodUpdateNoClaim, ""},
		{owed, api.PodUpdateNoClaim, ""},
		{operatorTree, api.PodUpdateNoClaim, ""},
	} {
		key := tc.key
		t.Run("refuse/"+key, func(t *testing.T) {
			c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateQueued)
			if err := deps.Store.CheckLaunch(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("CheckLaunch = %v, want the issue's scoped Codex refusal", err)
			}
			if _, err := deps.Specs.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("SpawnSpec = %v, want the issue's scoped Codex refusal", err)
			}
			_, err := s.requestPodUpdate(ctx, key)
			var refused *api.PodUpdateRefused
			if !errors.As(err, &refused) || refused.Refusal != tc.refusal || !strings.Contains(refused.Message, tc.guidance) {
				t.Errorf("requestPodUpdate for %s = %T %v, want refusal %v with guidance %q", key, err, err, tc.refusal, tc.guidance)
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
		_, err = reopened.requestPodUpdate(ctx, selected)
		var refused *api.PodUpdateRefused
		if !errors.As(err, &refused) || refused.Refusal != api.PodUpdateNoClaim {
			t.Errorf("requestPodUpdate after removal = %T %v, want NO_CLAIM", err, err)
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

func TestScopedCodexWorkerResumeTaskNamesTheRetainedCheckout(t *testing.T) {
	t.Parallel()
	testScopedCodexResumeTask(t, claim.RoleImplementer, phase.Implementing, "D4")
}

func TestScopedCodexOwnerResumeTaskNamesTheRetainedCheckout(t *testing.T) {
	t.Parallel()
	testScopedCodexResumeTask(t, claim.RoleArchitect, phase.Accepting, "D5")
}

func TestScopedCodexOwnerAcceptanceNoticeNamesTheRetainedCheckout(t *testing.T) {
	t.Parallel()
	r := newScopedCodexTaskRig(t, claim.RoleArchitect, phase.Reviewing)
	c := r.claims[r.selected]
	pool := r.daemon.storePool()
	records := record.NewStore()
	reviewer, err := claim.NewToken(c.Project, c.Issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	const number, head = 86, "code"
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen,
			Issue: c.Issue, Repo: scopedTaskRepository, Number: number, Branch: claim.IssueBranch(c.Issue),
			HeadSHA: head, CheckedHead: head, Failing: []string{}, Generation: 1, Snapshot: "settled",
			CheckRuns: []record.AttemptRun{{Name: "pr-checks-result", ID: 1}, {Name: "review", ID: 2}},
		}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: c.Issue, Role: claim.RoleReviewer, Claim: reviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: head}})
	}); err != nil {
		t.Fatalf("record the approved pull request whose merge state is still unknown: %v", err)
	}
	topic := notify.RoleTopicPrefix + string(c.Token)
	summary := noticeSummary(record.OwnerStepNotice, c.Issue)
	r.notices.holds(string(c.Token), c.Session)
	result, err := r.apply(t.Context(), "github", "read-clean-merge-state", intake.PullRequestMergeability{
		Repo: scopedTaskRepository, Number: number, Base: "main", HeadSHA: head,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Now(),
	})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the clean merge state: %+v, %v", result.Refusal, err)
	}
	if issue := readIssue(t, pool, c.Issue); issue == nil || issue.Phase != phase.Accepting {
		t.Fatalf("the approved issue after the clean merge state = %+v, want accepting", issue)
	}
	var notice listenerPublish
	testwait.Eventually(t, "the first owner acceptance notice to publish to its architect", func() bool {
		for _, published := range r.notices.acceptedOn(topic) {
			if published.Message == summary {
				notice = published
				return true
			}
		}
		return false
	})
	want := "directory /legion/workspaces/" + scopedTaskRepository + "/" + strings.ToLower(c.Issue) + "."
	if !strings.Contains(notice.Payload, want) {
		t.Fatalf("the first owner acceptance notice to %s = %q, want it to name %q", c.Token, notice.Payload, want)
	}
}

const (
	scopedTaskRepository = "acme/widgets"
	scopedTaskSecret     = "resume task fixture secret"
)

type scopedCodexTaskRig struct {
	daemon            *daemon
	pods              *sandbox.Runtime
	claims            map[string]supervise.Claim
	selected, sibling string
	logs              *syncBuffer
	notices           *noticeListener
	apply             func(context.Context, string, string, intake.Fact) (intake.Result, error)
}

type resumeTaskPodRuntime struct {
	*fake.Runtime
	pods *sandbox.Runtime
}

func (r resumeTaskPodRuntime) VirtualWorkspaceOf(loc runtime.Locator) (bool, error) {
	return r.pods.VirtualWorkspaceOf(loc)
}

func newScopedCodexTaskRig(t *testing.T, role claim.Role, at phase.Phase) *scopedCodexTaskRig {
	t.Helper()
	ctx := t.Context()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	selected, sibling := cfg.Project+"-1", cfg.Project+"-2"
	cfg.CodexIssues = []string{selected}
	repo := ghrepo.MustParse(scopedTaskRepository)
	k := cfg.Runtime.Kubernetes
	k.Sandbox = config.SandboxConfig{
		Type: config.SandboxMicroVM,
		MicroVM: &config.MicroVMConfig{
			ComputeClass: "example-microvm",
			StorageClass: "example-microvm-rwo",
			RuntimeClass: "microvm",
			DefaultMemory: 4096,
		},
		Virtual: &config.VirtualConfig{Repositories: []string{scopedTaskRepository}, DiskSize: "20Gi",
			Listing: config.VirtualListingWhole, GitCache: "https://git-cache.example"},
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	hash := sha256.Sum256([]byte(scopedTaskSecret))
	kube := newIssueSandboxAPI()
	claims := map[string]supervise.Claim{}
	for _, key := range []string{selected, sibling} {
		token, err := claim.NewToken(project, key, role)
		if err != nil {
			t.Fatal(err)
		}
		name := sandbox.SandboxName(token)
		podLabels := map[string]any{"legion.dev/project": project, "legion.dev/sandbox": name}
		object := issueSandbox(name, "sandbox-"+key, key, key)
		if key == selected {
			object = keptIssueSandbox(name, "sandbox-"+key, key, key, "Running")
			templates := object["spec"].(map[string]any)["volumeClaimTemplates"].([]any)
			labels := templates[0].(map[string]any)["metadata"].(map[string]any)["labels"].(map[string]any)
			labels["legion.dev/project"] = project
			labels["legion.dev/scoped-issue-volume"] = "true"
		} else {
			podLabels["legion.dev/workspace"] = "virtual"
		}
		object["metadata"].(map[string]any)["labels"].(map[string]any)["legion.dev/project"] = project
		object["spec"].(map[string]any)["podTemplate"] = map[string]any{
			"metadata": map[string]any{"labels": podLabels},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": runtime.IssuePodContainer}}},
		}
		kube.putLocked("sandboxes", name, object)
		uid := kube.createPodLocked(name, object)
		loc := podUpdateLocator(token, key, uid)
		loc.Sandbox.Name = name
		c := supervise.Claim{
			Token: token, Project: project, Tree: key, Issue: key, Role: role,
			Generation: 1, ServingGeneration: 1, State: supervise.StateIdle,
			Session: "ses-" + key, SessionFile: "/sessions/" + key + ".jsonl",
			CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion(),
			Locator: loc, WorkingRepository: &repo,
		}
		c.SessionRun.Backend = runtime.BackendOmp
		if key == selected && role == claim.RoleImplementer {
			c.SessionRun.Backend = runtime.BackendCodex
			c.Session = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
		}

		issue := record.Issue{Key: key, Tree: key, Project: cfg.Project, Repo: scopedTaskRepository, GitHubRepo: scopedTaskRepository,
			DefaultBranch: "main", Title: "Resume in the existing checkout", Phase: at, Generation: 1,
			Status: "in_progress", HandedOver: true, Rank: "U"}
		if at == phase.Reviewing {
			issue.Status = "needs_review"
		}
		if key == selected {
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.NewStore().MarkProcessed(ctx, tx, codexAdmissionSource(cfg.Project), key)
				return err
			}); err != nil {
				t.Fatalf("record the selected issue's first admission: %v", err)
			}
		}
		const entry = 1
		if role == claim.RoleImplementer {
			c.GivenEntry = entry
		}
		seedWorkflowTreeIn(t, st, project, issue, c)
		if role == claim.RoleImplementer {
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token}); err != nil {
					return err
				}
				_, err := recordtest.SeedEntry(ctx, tx, records, key, role, record.RunEntry{Entry: entry, Task: "Implement the issue."}, time.Now())
				return err
			}); err != nil {
				t.Fatalf("record the implementer's entry: %v", err)
			}
		}
		claims[key] = c
	}
	policy, err := readCodexIssuePolicy(ctx, cfg, st.Pool())
	if err != nil {
		t.Fatal(err)
	}
	if scoped, err := policy.admitted(ctx, selected); err != nil || !scoped {
		t.Fatalf("read the fixture's scoped admission for %s: selected=%t, err=%v", selected, scoped, err)
	}

	url := kube.serve(t)
	log := quietLogger()
	opts := issueSandboxOptions(t, st, log)
	opts.Project, opts.DispatchProject = project, cfg.Project
	opts.Sandbox, err = sandboxConfig(k.Sandbox)
	if err != nil {
		t.Fatal(err)
	}
	pods, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(resumeTaskPodRuntime{Runtime: rt, pods: pods}, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	if at == phase.Reviewing {
		o.holdOutbox = func(row record.OutboxRow) bool {
			return row.Issue == selected && row.Kind == record.OutboxKindStepRecord
		}
	}
	r := &scopedCodexTaskRig{pods: pods, claims: claims, selected: selected, sibling: sibling,
		logs: &syncBuffer{}, notices: newNoticeListener()}
	listener := httptest.NewServer(r.notices)
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = apply
	}
	r.daemon = startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	return r
}

func testScopedCodexResumeTask(t *testing.T, role claim.Role, at phase.Phase, rule string) {
	t.Helper()
	r := newScopedCodexTaskRig(t, role, at)
	for _, tc := range []struct{ name, key, root string }{
		{"virtual_sibling", r.sibling, "/vws/workspaces"},
		{"selected_issue", r.selected, "/legion/workspaces"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := r.claims[tc.key]
			if virtual, err := r.pods.VirtualWorkspaceOf(*c.Locator); err != nil || virtual != (tc.key == r.sibling) {
				t.Fatalf("read the fixture's live workspace for %s: virtual=%t, err=%v", c.Token, virtual, err)
			}
			held := r.daemon.claim(c.Token)
			if held.State != string(api.ClaimRunning) || held.InTurn || held.Pending != nil {
				t.Fatalf("claim %s before the task request = %s, in turn %t, pending %+v, want running between turns with no pending delivery",
					c.Token, held.State, held.InTurn, held.Pending)
			}
			status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/task",
				api.ClaimTaskRequest{ClaimToken: c.Token, SessionID: c.Session, Secret: scopedTaskSecret}, false)
			if status != http.StatusOK {
				t.Fatalf("claims/task for %s answered %d %s, want 200", c.Token, status, body)
			}
			var answer api.ClaimTaskResponse
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			if answer.DeliveryID != "" || !strings.Contains(answer.Task, "Resume the existing phase work.") {
				t.Fatalf("claims/task for %s answered %+v, want a direct resume task without a delivery ID", c.Token, answer)
			}
			want := "directory " + tc.root + "/" + scopedTaskRepository + "/" + strings.ToLower(tc.key) + "."
			if !strings.Contains(answer.Task, want) {
				t.Errorf("claims/task for %s = %q, want it to name %q", c.Token, answer.Task, want)
			}
		})
	}
	if got := strings.Count(r.logs.String(), `"rule":"`+rule+`"`); got != len(r.claims) {
		t.Errorf("claims/task logged %d %s answers, want %d", got, rule, len(r.claims))
	}
}
