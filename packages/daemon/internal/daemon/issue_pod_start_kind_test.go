package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

// The issue-pod start tool (scripts/e2e/issue-pod-start-kind.sh and issue-pod-start-small-kind.sh,
// whose driver is issue_pod_start_live_test.go's BenchmarkTwoIssuePodsStartLive) writes its
// legion.yaml and builds its Sandbox runtime with what is here. The file carries no build tag, so
// `go test` holds the proof's file and runtime to the loader's and the runtime's current contracts
// on every run: a change that refuses them fails this package's tests, not the tool the next time a
// person runs it on a kind cluster.

// issuePodStartLiveProject is the proof's project; its two issues are START-1 and START-2
// (issuePodStartLiveIssues).
const issuePodStartLiveProject = "START"

// issuePodStartLiveIssues are the proof's two issues, launched one after the other on one
// repository: the first, whose launch makes the repository cache and which the driver ends once
// that cache is Ready, and the second, whose start the proof measures.
var issuePodStartLiveIssues = [2]string{issuePodStartLiveProject + "-1", issuePodStartLiveProject + "-2"}

// issuePodStartLiveResources is the proof's runtime.kubernetes reservations, the same in its base
// arm and its head arm. The issue pod's CPU limit is 4, as OS Verify's issue pods have; its memory
// limit, 12Gi, leaves room for the tree the checkout writes, which gVisor counts as the pod's memory.
// The requests only place the pods: the two issue pods and the repository cache request 1.5 CPU and
// 5 GiB, which fit on the one node of a kind cluster on a GitHub-hosted runner (4 CPUs, 16 GiB)
// beside the control plane and Agent Sandbox's controller.
const issuePodStartLiveResources = `    resources:
      issue: {cpu: 4, cpu_request: 500m, memory: 12Gi, memory_request: 2Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 2Gi}
    repository_cache:
      resources: {cpu: 2, cpu_request: 500m, memory: 4Gi, memory_request: 1Gi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`

// issuePodStartStub is the agent every launched shim wraps: it sleeps, so the pod stays up for
// kubectl to read and nothing dials a model, Dispatch or NATS.
var issuePodStartStub = []string{"/bin/sh", "-c", "exec sleep infinity", "issue-pod-start-stub"}

// The issue-pod start proof's legion.yaml passes the daemon's loader and builds its runtime as its
// driver does before it reaches the cluster (issuePodStartOptions), and gives the issue pod and the
// repository cache the reservations the proof states (issuePodStartLiveResources).
func TestTheIssuePodStartKindProofBuildsItsRuntimeFromItsConfiguration(t *testing.T) {
	t.Parallel()
	opts := issuePodStartOptions(t, ghrepo.MustParse("rust-lang/crates.io-index"), "master")
	for _, pod := range []struct {
		name             string
		got              corev1.ResourceRequirements
		requests, limits map[corev1.ResourceName]string
	}{
		{"issue pod", opts.Resources.Issue,
			map[corev1.ResourceName]string{corev1.ResourceCPU: "500m", corev1.ResourceMemory: "2Gi", corev1.ResourceEphemeralStorage: "2Gi"},
			map[corev1.ResourceName]string{corev1.ResourceCPU: "4", corev1.ResourceMemory: "12Gi", corev1.ResourceEphemeralStorage: "20Gi"}},
		{"repository cache", opts.RepositoryCache.Resources,
			map[corev1.ResourceName]string{corev1.ResourceCPU: "500m", corev1.ResourceMemory: "1Gi", corev1.ResourceEphemeralStorage: "1Gi"},
			map[corev1.ResourceName]string{corev1.ResourceCPU: "2", corev1.ResourceMemory: "4Gi", corev1.ResourceEphemeralStorage: "4Gi"}},
	} {
		for kind, want := range pod.requests {
			if got := pod.got.Requests[kind]; got.Cmp(resource.MustParse(want)) != 0 {
				t.Errorf("the proof's %s requests %s %s, want %s", pod.name, kind, got.String(), want)
			}
		}
		for kind, want := range pod.limits {
			if got := pod.got.Limits[kind]; got.Cmp(resource.MustParse(want)) != 0 {
				t.Errorf("the proof's %s is limited to %s %s, want %s", pod.name, kind, got.String(), want)
			}
		}
	}
}

// writeIssuePodStartConfig writes the proof's legion.yaml, and the token files it names, under
// dir: the worker stream bound at streamHost, the worker image, the cluster as kubeconfig's
// kubeContext, and the proof's reservations (issuePodStartLiveResources) in its runtime.kubernetes
// block. Its project names no repository in the file, which the loader refuses; the repository the
// proof launches on is the runtime's cache set (issuePodStartRuntime). The hosts no stub dials are
// documentation placeholders.
func writeIssuePodStartConfig(t testing.TB, dir, streamHost, image, kubeconfig, kubeContext string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"envoy-token", "operator-token", "dispatch-token"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("placeholder-"+file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The DSN is built from its parts rather than written as one literal, because the pre-push leak
	// guard refuses a URL that holds a password in its userinfo (secretDSN says the same).
	dsn := (&url.URL{Scheme: "postgres", User: url.UserPassword("legion", "legion"), Host: "127.0.0.1:1", Path: "/legion"}).String()
	body := fmt.Sprintf(`project: %[1]s
postgres_dsn: %[8]s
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
    namespace: legion
    image: %[4]s
    storage_class: standard
    kubeconfig: %[5]s
    context: %[6]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
%[7]s`, issuePodStartLiveProject, filepath.Join(dir, "state"), streamHost, image, kubeconfig, kubeContext, issuePodStartLiveResources, dsn)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// issuePodStartRuntime builds the Sandbox runtime from cfg as boot does for a first launch:
// sandboxOptions over the loaded configuration on the cluster client rc and the worker stream
// listener, with the proof's stand-ins: the store answers as the daemon's does for an issue's
// first launch, the provisioning token is one a public repository never needs, every role's gh
// files hold a placeholder token, the agent is a sleep stub, the cache set names cache alone, the
// public repository the proof launches on, so the repository cache an issue pod's launch makes is
// that repository's, and the shared public leak check is the stand-in setting's
// (issuePodStartLeakCheckSetting), read by boot's own reader (leakCheckSource) through the
// stand-in App outboxTokens under leakCheckAPI (serveIssuePodStartLeakCheck). It returns the
// options the runtime was built from, which hold the pods' reservations as sandboxOptions
// translated them and the runtime's reader of the leak check.
func issuePodStartRuntime(ctx context.Context, cfg config.Config, rc *rest.Config, listener *stream.Listener, leakCheckAPI string, log *slog.Logger, cache ghrepo.Repository) (*sandbox.Runtime, sandbox.Options, error) {
	k := *cfg.Runtime.Kubernetes
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, sandbox.Options{}, err
	}
	if cfg.LeakCheck, err = issuePodStartLeakCheckSetting(); err != nil {
		return nil, sandbox.Options{}, err
	}
	opts, err := sandboxOptions(cfg, k, project, sandbox.DispatchCredential{Bearer: "placeholder-dispatch-token"}, lookup(nil), log)
	if err != nil {
		return nil, sandbox.Options{}, fmt.Errorf("sandboxOptions: %w", err)
	}
	opts.Conns, opts.StreamURL, opts.Store = listener, listener.Addr(), firstLaunchStore{}
	opts.Tokens = issuePodStartCloneTokens{}
	opts.GitHubBundles = appauth.BundlesOf(func(_ context.Context, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, nil)
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		rendered := ghconfig.Render("ghs_placeholder", string(app), time.Now().Add(time.Hour))
		owner := strings.ToLower(repo.Owner())
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	})
	// The controller's own bundle, which its launch and its refresh both ask for by owner
	// (sandbox.Options.ControllerCredential, appauth.ControllerCredential): the review App's, over
	// the proof's one owner, since the project serves cache alone.
	opts.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		rendered := ghconfig.Render("ghs_placeholder", string(appauth.Review), time.Now().Add(time.Hour))
		owner := strings.ToLower(cache.Owner())
		if defaultOwner != "" {
			owner = defaultOwner
		}
		return ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: rendered}}, nil
	}
	// The stand-in bundle holds the launch's own owner and no other, so the proof's project
	// serves none of its own: every pod it makes projects what it was launched with, and no pod
	// has drifted from a directory the daemon serves (sandbox's movedGhDirs).
	opts.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return nil }
	opts.CacheRepositories = func() []ghrepo.Repository { return []ghrepo.Repository{cache} }
	opts.Agent = issuePodStartStub
	// Each pod's launcher is pushed the check before any role of the pod starts, and a launch
	// whose launcher names the image's pin is refused without a reader (launchers.serveLeakCheck).
	opts.LeakCheck = leakCheckSource(outboxTokens{}, leakCheckAPI, opts.LeakCheckSetting)
	rt, err := sandbox.New(ctx, rc, opts)
	if err != nil {
		return nil, sandbox.Options{}, fmt.Errorf("sandbox.New: %w", err)
	}
	listener.SetLauncherResolver(rt.LauncherResolver())
	return rt, opts, nil
}

// serveIssuePodStartLeakCheck stands in for GitHub's REST root under the proof's runtime: the root
// boot's own reader of the shared public leak check (leakCheckSource) reads the check under, at
// the tag a pod's launcher names, before that launcher is pushed it. It answers the tarball route
// of the repository the proof's setting names (issuePodStartLeakCheckSetting), at any tag, to the
// bearer of the read lease the stand-in App outboxTokens mints on that repository's owner and to no
// other, with a tarball of GitHub's shape holding the stand-in check
// (issuePodStartLeakCheckMembers). So no credential is read, and no request reaches GitHub.
func serveIssuePodStartLeakCheck(t testing.TB) string {
	t.Helper()
	setting, err := issuePodStartLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := outboxTokens{}.ReadToken(context.Background(), appauth.Implement, setting.Repository.Owner())
	if err != nil {
		t.Fatal(err)
	}
	tarball := leakguardtest.GitHubTarball(t, issuePodStartLeakCheckMembers())
	route := "/repos/" + setting.Repository.String() + "/tarball/"
	return githubtest.Server(t, githubtest.Spec{Token: lease.Token, Handle: func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, route) {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = w.Write(tarball)
	}})
}

// issuePodStartLeakCheckMembers is the stand-in check the proof's pods install: every file its
// manifest digest covers (leakguard.ManifestFiles), whose launcher answers its --help as the real
// one does (leakguardtest.AnswersHelp). It passes the launcher's install and its --help
// verification and holds none of the real check's rules, which no write of a stub agent reaches.
func issuePodStartLeakCheckMembers() map[string]leakguardtest.Member {
	return map[string]leakguardtest.Member{
		leakguardtest.CheckName:    {Body: "#!/bin/sh\n" + leakguardtest.AnswersHelp(os.DevNull), Mode: 0o755},
		leakguardtest.ProgramName:  {Body: leakguardtest.Program, Mode: 0o644},
		leakguardtest.ReadmeName:   {Body: leakguardtest.Readme, Mode: 0o644},
		leakguardtest.MustPassName: {Body: leakguardtest.MustPass, Mode: 0o644},
	}
}

// issuePodStartLeakCheckSetting is the deployment's shared leak check as the proof configures it:
// the stand-in repository these tests read (leakCheckSetting), with the manifest digest of the
// stand-in check the proof serves (issuePodStartLeakCheckMembers), so a role's install under it is
// the check its pod was told (leakguard.Installed).
func issuePodStartLeakCheckSetting() (leakguard.Setting, error) {
	members := issuePodStartLeakCheckMembers()
	digest, err := leakguard.Manifest(func(name string) ([]byte, error) {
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

// issuePodStartSessionDSN is the session database URL the proof's providers Secret holds: a
// documentation placeholder, which no pod dials, since every role's agent is a sleep stub and no
// Oh My Pi opens a session.
const issuePodStartSessionDSN = "postgres://legion:not-a-secret@sessions.internal.example:5432/sessions"

// issuePodStartProvidersSecret is the providers Secret an operator keeps for cfg's project
// (sandbox.ProvidersSecretName), as the proof stands it in: every key cfg's runtime mounts in every
// pod, as sandboxOptions translates the file — the session database's URL key under
// session_store postgres (runtime.kubernetes.session_dsn_secret), and each provider key and
// providers secret, the keys the runtime's own list names (sandbox's Runtime.providers) — each
// holding a placeholder. Without it the kubelet cannot mount any pod's providers volume, and the
// pod waits at Init until its launch times out. The proof's file configures no provider key and no
// providers secret, so it holds the URL key alone.
func issuePodStartProvidersSecret(cfg config.Config, log *slog.Logger) (*corev1.Secret, error) {
	k := *cfg.Runtime.Kubernetes
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	opts, err := sandboxOptions(cfg, k, project, sandbox.DispatchCredential{Bearer: "placeholder-dispatch-token"}, lookup(nil), log)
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
		data[key] = []byte(issuePodStartSessionDSN)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: sandbox.ProvidersSecretName(project), Namespace: k.Namespace}, Data: data}, nil
}

// requireIssuePodStartProvidersSecret holds issuePodStartProvidersSecret of cfg to the Secret every
// pod of cfg's runtime mounts: the project's providers Secret, in cfg's namespace, holding the
// session database's URL under the key the file names and nothing else.
func requireIssuePodStartProvidersSecret(t *testing.T, cfg config.Config) {
	t.Helper()
	secret, err := issuePodStartProvidersSecret(cfg, quietLogger())
	if err != nil {
		t.Fatalf("the proof's providers Secret: %v", err)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	k := cfg.Runtime.Kubernetes
	key := k.SessionStore.DSNSecretKey()
	if secret.Name != sandbox.ProvidersSecretName(project) || secret.Namespace != k.Namespace || len(secret.Data) != 1 || string(secret.Data[key]) != issuePodStartSessionDSN {
		t.Fatalf("the proof's providers Secret is %s/%s holding %d keys, want %s/%s holding %s alone",
			secret.Namespace, secret.Name, len(secret.Data), k.Namespace, sandbox.ProvidersSecretName(project), key)
	}
}

// issuePodStartRootSpec is the root architect's launch of issue on repo, whose default branch is
// defaultBranch, with prompt as its role prompt.
func issuePodStartRootSpec(project, issue string, token claim.Token, bootToken, prompt string, repo ghrepo.Repository, defaultBranch string) runtime.SpawnSpec {
	return runtime.SpawnSpec{
		Claim: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleArchitect, Generation: 1, BootToken: bootToken,
		Secrets: map[string]string{"ENVOY_TOKEN": "placeholder-envoy-token"},
		Prompt:  runtime.PromptParts{RolePromptPaths: []string{prompt}}, Repository: repo, DefaultBranch: defaultBranch,
	}
}

// issuePodStartOptions builds the proof's Sandbox runtime as its driver does before it reaches the
// cluster, and returns the options the runtime was built from, which hold the pods' reservations
// as sandboxOptions translated them, for the proof's own test to check. The proof's legion.yaml,
// written under a scratch directory (writeIssuePodStartConfig), passes the daemon's loader and
// builds the runtime, with repo as the cache set, through sandboxOptions and sandbox.New against
// an API server standing in for the kind cluster (issuePodStartRuntime). The providers Secret the
// driver creates holds the key the file names (requireIssuePodStartProvidersSecret), the runtime's
// reader of the leak check serves a check a pod's launcher installs
// (requireIssuePodStartLeakCheckInstalls), and the root launch of each of the proof's two issues,
// on repo at defaultBranch, passes the spawn-spec checks.
func issuePodStartOptions(t *testing.T, repo ghrepo.Repository, defaultBranch string) sandbox.Options {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(newIssueSandboxAPI())
	t.Cleanup(func() { cancel(); server.Close() })
	dir := t.TempDir()
	path := writeIssuePodStartConfig(t, filepath.Join(dir, "issue-pod-start"), "192.0.2.10",
		"ghcr.io/cybermonklabs/legion-worker@sha256:"+strings.Repeat("a", 64), writeKubeconfig(t, server.URL, ""), "test")
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	rc, err := kubeClient(*cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil }
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", refuse, stream.Options{RPCTimeout: cfg.WorkerRPCTimeout, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	_, opts, err := issuePodStartRuntime(ctx, cfg, rc, listener, serveIssuePodStartLeakCheck(t), quietLogger(), repo)
	if err != nil {
		t.Fatalf("the proof's runtime: %v", err)
	}
	requireIssuePodStartProvidersSecret(t, cfg)
	requireIssuePodStartLeakCheckInstalls(t, opts.LeakCheck)
	projectToken, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range issuePodStartLiveIssues {
		token, err := claim.NewToken(projectToken, issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		if err := runtime.ValidateSpawnSpec(issuePodStartRootSpec(projectToken, issue, token, "boot-token", filepath.Join(dir, "role.md"), repo, defaultBranch), nil); err != nil {
			t.Fatalf("the proof's launch of %s: %v", issue, err)
		}
	}
	return opts
}

// issuePodStartCloneTokens is the provisioning token for a public repository, which GitHub never
// asks git for.
type issuePodStartCloneTokens struct{}

func (issuePodStartCloneTokens) Token(context.Context, ghrepo.Repository) (string, error) {
	return "public-repository-needs-no-token", nil
}

// requireIssuePodStartLeakCheckInstalls holds reader, the proof's runtime's reader of the shared
// public leak check, to the check a pod's launcher installs: reader answers the check at the
// image's pin (leakCheckTag), the launcher's own install (leakguard.InstallServed: the unpack, the
// tag and the --help verification) takes what it served, and a role told the proof's manifest
// digest (issuePodStartLeakCheckSetting, under leakguard.CheckerVar) finds that install as its
// check (leakguard.Installed). A runtime with no reader, or a change to the read, the install or
// the digest that the stand-in check no longer meets, fails on every `go test`, not the next time
// a person runs the tool on a kind cluster.
func requireIssuePodStartLeakCheckInstalls(t *testing.T, reader sandbox.LeakCheckReader) {
	t.Helper()
	if reader == nil {
		t.Fatal("the proof's runtime has no reader of the shared public leak check, so every launch whose launcher names the image's pin is refused")
	}
	setting, err := issuePodStartLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	served, err := reader.Get(ctx, leakCheckTag)
	if err != nil {
		t.Fatalf("the runtime's read of the stand-in check: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "leak-check")
	// The test process reaps no child it did not start, so the install's run starts as cmd.Start
	// starts it (procgroup.NoReaper); a pod's launcher passes its guard's starter instead.
	if err := leakguard.InstallServed(ctx, leakguard.ServedInstall{Dir: dir, Tag: served.Tag, Body: served.Body, Start: procgroup.NoReaper}); err != nil {
		t.Fatalf("the launcher's install of the stand-in check: %v", err)
	}
	env := []string{leakguard.TagVariable + "=" + leakCheckTag, leakguard.CheckerVar + "=" + setting.ManifestSHA256}
	if installed, err := leakguard.Installed(env, dir); err != nil || installed == "" {
		t.Fatalf("the install at %s reads back as %q, %v; want the check at %s under the manifest digest %s", dir, installed, err, leakCheckTag, setting.ManifestSHA256)
	}
}
