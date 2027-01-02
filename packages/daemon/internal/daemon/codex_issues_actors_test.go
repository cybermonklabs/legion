package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// codex_issues under actors: the daemon admits the listed issue fresh, and its implementer's launch
// then runs Codex, whose start in the issue's actor runs Codex behind the Codex bridge, while the
// implementer of an issue the list does not name launches Oh My Pi in its own actor. Before the
// listed issue's Legion admission its implementer launches nothing, as under Kubernetes. The
// listed implementer's launch installs no Oh My Pi plugin (NoPluginInstall), as a project-wide
// Codex implementer's does not, so the stale-plugin lane neither counts nor relaunches it; the
// other implementer's launch installs one. The start is the one the actor runtime sends: the
// daemon's actor start input (actorStartInput) with the spec's claim, generation and boot token
// that the claim's machine sets (supervise Machine.spawnSpec), in the issue's workspace.
func TestScopedCodexStartsTheListedImplementerOnCodexInItsActor(t *testing.T) {
	t.Parallel()
	const selected, sibling = "LEGION-391", "LEGION-392"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	cfg := testConfig(t)
	cfg.Project, cfg.EnvoyURL = "LEGION", ""
	block := testActorsBlock()
	block.Env[runtime.CodexURLVariable] = "https://models.example/v1"
	block.Env[runtime.CodexModelVariable] = "openai/gpt-example:xhigh"
	cfg.Runtime = config.Runtime{Name: config.RuntimeActors, Actors: block}
	cfg.CodexIssues = []string{selected}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendOmp}
	if err := cfg.CheckCodex(); err != nil {
		t.Fatalf("codex_issues under actors: %v", err)
	}

	putOutboxIssue(t, pool, record.NewStore(), runningRoot(sibling, phase.Implementing))
	logger := quietLogger()
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	_, admission, _ := composeWorkflow(ProjectRecords(cfg.Project), cfg, engineCfg, workflowtest.Core, time.Now, logger)

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	opts := fakeRuntime(rt, &built{})
	repo := ghrepo.MustParse("acme/widgets")
	p := plan{project: "legion", stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket), clock: stillClock{},
		prompts: composer, release: &projectRelease{}, repositories: newRepositories(cfg.Project, ghrepo.Renames{}),
		newRuntime: opts.runtime,
		identityAs: func(_ context.Context, app appauth.AppRole, _ claim.Role, _ ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: string(app)}, nil
		},
		launchRepository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		}}
	planRole := planRoleOnPool(pool)
	s, err := openSupervision(ctx, cfg, logger, p, st, liveClaimsOf(t, st, "legion"), nil, roleApps(planRole), planRole, nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.stop)
	deps := s.supervisor.deps

	listed := previousClaim(t, cfg, selected, selected, claim.RoleImplementer, supervise.StateQueued)
	other := previousClaim(t, cfg, sibling, sibling, claim.RoleImplementer, supervise.StateQueued)
	listed.Session, listed.SessionFile, other.Session, other.SessionFile = "", "", "", ""
	if _, err := deps.Specs.SpawnSpec(ctx, listed); err == nil || !strings.Contains(err.Error(), "codex_issues") {
		t.Fatalf("SpawnSpec of the listed implementer before its Legion admission = %v, want the codex_issues admission refusal", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: selected, Title: "Fresh issue", ResolvedRepo: "acme/widgets", Status: "todo", Rank: "m", HandedOver: true, LastSeq: 2},
	}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
	if got := readIssue(t, pool, selected); got.Key != selected || got.Generation != 1 {
		t.Fatalf("the listed issue's first Legion admission: %+v", got)
	}

	start := func(c supervise.Claim, spec runtime.SpawnSpec) []string {
		t.Helper()
		spec.Claim, spec.Project, spec.Tree, spec.Issue, spec.Role = c.Token, c.Project, c.Tree, c.Issue, c.Role
		spec.Generation, spec.BootToken = c.Generation, "boot-"+string(c.Token)
		dir, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
		if err != nil {
			t.Fatalf("the workspace of %s: %v", c.Token, err)
		}
		in := actorStartInput(cfg, block)
		in.Spec, in.Project, in.StopGrace, in.ActorUID, in.Workspace = spec, c.Project, cfg.WorkerStopTimeout, "actor-"+strings.ToLower(c.Issue), dir
		frame, err := actorstart.Frame(in)
		if err != nil {
			t.Fatalf("the actor start of %s: %v", c.Token, err)
		}
		return frame.Argv
	}
	for _, tc := range []struct {
		c         supervise.Claim
		backend   runtime.Backend
		program   string
		noInstall bool
	}{
		{listed, runtime.BackendCodex, actorstart.ImageCodex.Binary, true},
		{other, runtime.BackendOmp, "/opt/omp/bin/omp", false},
	} {
		spec, err := deps.Specs.SpawnSpec(ctx, tc.c)
		if err != nil {
			t.Fatalf("SpawnSpec of %s: %v", tc.c.Token, err)
		}
		if spec.Backend != tc.backend || spec.Repository != repo {
			t.Errorf("the launch of %s has backend %q in %s, want %q in %s", tc.c.Token, spec.Backend, spec.Repository, tc.backend, repo)
		}
		argv := start(tc.c, spec)
		if bridged := slices.Contains(argv, "codex-bridge"); !slices.Contains(argv, tc.program) || bridged != (tc.backend == runtime.BackendCodex) {
			t.Errorf("the actor start of %s runs %q, want %s, behind the Codex bridge only for Codex", tc.c.Token, argv, tc.program)
		}
		if got := deps.NoPluginInstall(tc.c); got != tc.noInstall {
			t.Errorf("NoPluginInstall(%s) = %t, want %t: a Codex launch installs no Oh My Pi plugin, and an Oh My Pi launch does", tc.c.Token, got, tc.noInstall)
		}
	}
}
