package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var burstableLiveStub = []string{"/bin/sh", "-c", "exec sleep infinity", "burstable-stub"}

type kindLivePlacement struct {
	controller config.ControllerLaunch
	namespace  string
}

func writeBurstableLiveConfig(t *testing.T, dir, project, streamHost, image, kubeconfig, kubeContext, extra string, placement ...kindLivePlacement) string {
	t.Helper()
	namespace, controllerLine := "legion", ""
	if len(placement) != 0 {
		if placement[0].namespace != "" {
			namespace = placement[0].namespace
		}
		if placement[0].controller != "" {
			controllerLine = "controller: " + string(placement[0].controller) + "\n"
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"envoy-token", "operator-token", "dispatch-token"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("placeholder-"+file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`project: %[1]s
%[8]spostgres_dsn: postgres://legion:legion@127.0.0.1:1/legion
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
    namespace: %[9]s
    image: %[4]s
    storage_class: standard
    kubeconfig: %[5]s
    context: %[6]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
%[7]s`, project, filepath.Join(dir, "state"), streamHost, image, kubeconfig, kubeContext, extra, controllerLine, namespace)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type burstableLiveRuntimeOption func(*sandbox.Options)

func burstableLiveRuntime(ctx context.Context, cfg config.Config, rc *rest.Config, listener *stream.Listener, leakCheckAPI string, log *slog.Logger, cache ghrepo.Repository, options ...burstableLiveRuntimeOption) (*sandbox.Runtime, sandbox.Options, error) {
	setting, err := liveLeakCheckSetting()
	if err != nil {
		return nil, sandbox.Options{}, err
	}
	return burstableLiveRuntimeAt(ctx, cfg, setting, rc, listener, leakCheckAPI, log, cache, options...)
}

func burstableLiveRuntimeAt(ctx context.Context, cfg config.Config, setting leakguard.Setting, rc *rest.Config, listener *stream.Listener, leakCheckAPI string, log *slog.Logger, cache ghrepo.Repository, options ...burstableLiveRuntimeOption) (*sandbox.Runtime, sandbox.Options, error) {
	opts, err := burstableLiveOptions(cfg, setting, leakCheckAPI, log, cache)
	if err != nil {
		return nil, sandbox.Options{}, err
	}
	opts.Conns, opts.StreamURL, opts.Store = listener, listener.Addr(), firstLaunchStore{}
	for _, option := range options {
		option(opts)
	}
	rt, err := sandbox.New(ctx, rc, *opts)
	if err != nil {
		return nil, sandbox.Options{}, fmt.Errorf("sandbox.New: %w", err)
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	return rt, *opts, nil
}

func burstableLiveOptions(cfg config.Config, setting leakguard.Setting, leakCheckAPI string, log *slog.Logger, cache ghrepo.Repository) (*sandbox.Options, error) {
	k := *cfg.Runtime.Kubernetes
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	cfg.LeakCheck = setting
	opts, err := rigSandboxOptions(cfg, k, project, lookup(nil), log)
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	opts.Tokens = publicCloneTokens{}
	opts.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := opts.RoleApps.Of(ctx, issue, role)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		rendered := ghconfig.Render("ghs_placeholder", string(app), time.Now().Add(time.Hour))
		owner := strings.ToLower(repo.Owner())
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	})
	opts.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		rendered := ghconfig.Render("ghs_placeholder", string(appauth.Review), time.Now().Add(time.Hour))
		owner := strings.ToLower(cache.Owner())
		if defaultOwner != "" {
			owner = defaultOwner
		}
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	}
	opts.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return nil }
	opts.CacheRepositories = func() []ghrepo.Repository { return []ghrepo.Repository{cache} }
	opts.Agent = burstableLiveStub
	opts.LeakCheck = leakCheckSource(outboxTokens{}, leakCheckAPI, opts.LeakCheckSetting)
	return &opts, nil
}

func serveLiveLeakCheck(t *testing.T) string {
	t.Helper()
	setting, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := outboxTokens{}.ReadToken(context.Background(), appauth.Implement, setting.Repository.Owner())
	if err != nil {
		t.Fatal(err)
	}
	tarball := leakguardtest.GitHubTarball(t, liveLeakCheckMembers())
	route := "/repos/" + setting.Repository.String() + "/tarball/"
	return githubtest.Server(t, githubtest.Spec{Token: lease.Token, Handle: func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, route) {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = w.Write(tarball)
	}})
}

func liveLeakCheckMembers() map[string]leakguardtest.Member {
	return map[string]leakguardtest.Member{
		leakguardtest.CheckName:    {Body: "#!/bin/sh\n" + leakguardtest.AnswersHelp(os.DevNull), Mode: 0o755},
		leakguardtest.ProgramName:  {Body: leakguardtest.Program, Mode: 0o644},
		leakguardtest.ReadmeName:   {Body: leakguardtest.Readme, Mode: 0o644},
		leakguardtest.MustPassName: {Body: leakguardtest.MustPass, Mode: 0o644},
		"gitleaks.toml":            {Body: "# stand-in scanner config\n", Mode: 0o644},
	}
}

func liveLeakCheckSetting() (leakguard.Setting, error) {
	return liveLeakCheckSettingAt(ghroute.ReadsProvenCheckTag)
}

func liveLeakCheckSettingAt(tag string) (leakguard.Setting, error) {
	members := liveLeakCheckMembers()
	digest, err := leakguard.Manifest(tag, func(name string) ([]byte, error) {
		member, ok := members[name]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(member.Body), nil
	})
	if err != nil {
		return leakguard.Setting{}, fmt.Errorf("the stand-in check's manifest digest: %w", err)
	}
	return leakguard.Setting{Repository: leakCheckSetting.Repository, ManifestSHA256: digest}, nil
}

const liveSessionDSN = "postgres://legion:not-a-secret@sessions.internal.example:5432/sessions"

func liveProvidersSecret(cfg config.Config, log *slog.Logger) (*corev1.Secret, error) {
	k := *cfg.Runtime.Kubernetes
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	opts, err := rigSandboxOptions(cfg, k, project, lookup(nil), log)
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	data := map[string][]byte{}
	for _, key := range opts.ProviderKeys {
		data[key] = []byte("placeholder-" + key)
	}
	for _, name := range opts.ProvidersSecrets {
		data[name] = []byte("placeholder-" + name)
	}
	if key := opts.SessionStore.DSNSecretKey(); key != "" {
		data[key] = []byte(liveSessionDSN)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(project), Namespace: k.Namespace}, Data: data}, nil
}

func liveRootSpec(project, issue string, token claim.Token, bootToken, prompt string, repo ghrepo.Repository, defaultBranch string) runtime.SpawnSpec {
	return runtime.SpawnSpec{
		Claim: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleArchitect, Generation: 1, BootToken: bootToken,
		Secrets: map[string]string{"ENVOY_TOKEN": "placeholder-envoy-token"},
		Prompt:  runtime.PromptParts{RolePromptPaths: []string{prompt}}, Repository: repo, DefaultBranch: defaultBranch,
		PhaseCommits: builtinCommits(claim.RoleArchitect),
	}
}

func builtinCommits(role claim.Role) runtime.PhaseCommits {
	return runtime.PhaseCommits{Known: true, Commits: stepplan.Deployment{Roles: stepplan.BuiltinRoles()}.CommitsInPhase(role, nil)}
}

type firstLaunchStore struct{}

func (firstLaunchStore) TreeLive(context.Context, string, string) (bool, error) { return true, nil }

func (firstLaunchStore) IssueRunsElsewhere(context.Context, string, string, string) (string, error) {
	return "", nil
}

func (firstLaunchStore) IssueSandboxHome(_ context.Context, _, issue string) (string, error) {
	return issue, nil
}

func (firstLaunchStore) ReadIssueHome(_ context.Context, _, issue, _, _ string) (runtime.IssueHome, error) {
	return runtime.IssueHome{Tree: issue, TreeLive: true, OwnTreeLive: true}, nil
}

func (s firstLaunchStore) ActOnIssueHome(ctx context.Context, project, issue, tree string, act func(context.Context, runtime.IssueHome) error) error {
	home, err := s.ReadIssueHome(ctx, project, issue, tree, "")
	if err != nil {
		return err
	}
	return act(ctx, home)
}

func (firstLaunchStore) ClaimLive(context.Context, claim.Token) (bool, error) { return false, nil }
func (firstLaunchStore) IssueClaims(context.Context, string, string) ([]supervise.Claim, error) {
	return nil, nil
}
func (firstLaunchStore) IssuesClaims(context.Context, string, []string) ([]supervise.Claim, error) {
	return nil, nil
}
func (firstLaunchStore) ReadClaim(context.Context, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}
func (firstLaunchStore) LongClaimIssues(context.Context, string, string, time.Time, int) ([]string, error) {
	return nil, nil
}
func (firstLaunchStore) PlanAgents(context.Context, string, string) (map[claim.Agent]claim.Role, error) {
	return nil, nil
}
func (firstLaunchStore) RunningTaskBranches(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (firstLaunchStore) OpenRetroClaims(context.Context, string) ([]claim.Token, error) {
	return nil, nil
}
func (firstLaunchStore) GatewayClass(context.Context, string, string) (runtime.GatewayClass, error) {
	return runtime.GatewayClass{}, nil
}
func (firstLaunchStore) GatewayClasses(context.Context, string) (map[string]runtime.GatewayClass, error) {
	return nil, nil
}
func (firstLaunchStore) RaiseGatewayClass(context.Context, string, string, int64, bool) (runtime.GatewayClass, error) {
	return runtime.GatewayClass{}, nil
}

type publicCloneTokens struct{}

func (publicCloneTokens) Token(context.Context, ghrepo.Repository) (string, error) {
	return "public-repository-needs-no-token", nil
}

func TestBurstableKindLeakCheckInstalls(t *testing.T) {
	t.Parallel()
	setting, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	reader := leakCheckSource(outboxTokens{}, serveLiveLeakCheck(t), setting)
	ctx := context.Background()
	served, err := reader.Get(ctx, ghroute.ReadsProvenCheckTag)
	if err != nil {
		t.Fatalf("the runtime's read of the stand-in check: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "leak-check")
	if _, err := leakguard.InstallServed(ctx, leakguard.ServedInstall{Dir: dir, BuildDir: t.TempDir(), Tag: served.Tag, Body: served.Body, Start: procgroup.NoReaper}); err != nil {
		t.Fatalf("the launcher's install of the stand-in check: %v", err)
	}
	env := []string{leakguard.TagVariable + "=" + ghroute.ReadsProvenCheckTag, leakguard.CheckerVar + "=" + setting.ManifestSHA256}
	if installed, err := leakguard.Installed(env, dir); err != nil || installed == "" {
		t.Fatalf("the install at %s reads back as %q, %v; want the check at %s under the manifest digest %s", dir, installed, err, ghroute.ReadsProvenCheckTag, setting.ManifestSHA256)
	}
}
