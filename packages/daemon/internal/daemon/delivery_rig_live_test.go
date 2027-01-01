//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const (
	deliveryImplementApp = "legion-implement"
	deliveryReviewApp    = "legion-review"
)

type deliveryRigOptions struct {
	Project, Repository, Source             string
	NATSURL, ListenerURL, WebhookURL        string
	WebhookSecret, EnvoyToken               string
	EnvoyAccountTokenFile, Instructions     string
	AdmissionCap                            int
	WithoutDesignGate, ParentStatusRule, CI bool
	ListenerEnv, DispatchEnv                []string
	RepositoryOptions                       []githubtest.RepoOption
	Hub                                     *githubtest.Hub
}

type deliveryRig struct {
	t                                                    *testing.T
	opts                                                 deliveryRigOptions
	hub                                                  *githubtest.Hub
	repo                                                 *githubtest.GitRepo
	project, repository, source, work, evidence, private string
	home, stateDir, profile, sessionDir, configPath      string
	legion, omp, tmux, tmuxRoot, gh, ghDir, bun          string
	base, natsURL, listenerURL, dispatchURL              string
	operatorFile, envoyToken, webhookSecret, accountFile string
	secretFiles                                          []string
	env, paneEnv                                         []string
	githubClient                                         *http.Client
	dispatch                                             *scratchDispatch
	daemonCmd                                            *exec.Cmd
	daemonExit                                           <-chan struct{}
	daemonSocket                                         *os.File
	daemonPort                                           int
	daemonDSN, sourceCommit                              string
	buildStamps                                          []string
	modelUnavailable                                     string
	modelJournal                                         string
	wakeup                                               chan struct{}

	watchMu       sync.Mutex
	paneChecked   map[string]int
	paneUnread    map[string]string
	paneViolation error
	paneFailed    chan struct{}
	// runCtx ends, with the violation as its cause, when the pane watcher ends the run, so
	// every wait stops then, as the script's waits did on pane-endpoint-violation.txt.
	runCtx    context.Context
	runCancel context.CancelCauseFunc
}

func startDeliveryRig(t *testing.T, opts deliveryRigOptions) *deliveryRig {
	t.Helper()
	fixtureenv.Live(t)
	r := &deliveryRig{t: t, opts: opts, project: opts.Project, repository: opts.Repository, work: t.TempDir(), private: t.TempDir(),
		wakeup: make(chan struct{}, 1), paneChecked: make(map[string]int), paneUnread: make(map[string]string), paneFailed: make(chan struct{})}
	r.runCtx, r.runCancel = context.WithCancelCause(t.Context())
	if r.project == "" {
		t.Fatal("delivery rig requires a Dispatch project")
	}
	owner, name, ok := strings.Cut(r.repository, "/")
	if !ok || owner == "" || name == "" {
		t.Fatalf("delivery rig repository %q must be owner/name", r.repository)
	}
	if root := os.Getenv("LEGION_E2E_EVIDENCE_DIR"); root != "" {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		var err error
		r.evidence, err = os.MkdirTemp(root, t.Name()+"-")
		if err != nil {
			t.Fatal(err)
		}
	} else {
		r.evidence = t.TempDir()
	}
	t.Logf("delivery evidence: %s", r.evidence)
	r.home = filepath.Join(r.work, "omp-home")
	r.stateDir = filepath.Join(r.work, "state")
	r.profile = "delivery-" + strings.ToLower(r.project)
	r.sessionDir = filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "sessions")
	r.modelJournal = filepath.Join(r.private, "model-keys")

	r.natsURL = opts.NATSURL
	if r.natsURL == "" && os.Getenv(rigNATSBinEnv) == "" {
		r.natsURL = os.Getenv("LEGION_TEST_NATS_URL")
	}
	r.hub = opts.Hub
	if r.hub == nil {
		r.hub = newDeliveryHub(t, r.repository, opts.CI)
	}
	r.repo = r.hub.Repository(owner, name, "main", opts.RepositoryOptions...)
	for _, endpoint := range []string{r.natsURL, opts.ListenerURL, opts.WebhookURL} {
		if endpoint != "" {
			u, err := url.Parse(endpoint)
			if err != nil || u.Hostname() == "" || u.User != nil {
				t.Fatal("delivery rig endpoint must have a hostname and no credentials")
			}
			r.hub.AllowDirect(u.Hostname())
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	r.paneEnv = append(r.hub.Env(), "GIT_ALLOW_PROTOCOL=file:https", "CURL_CA_BUNDLE="+r.hub.CAFile(), "ALL_PROXY=", "all_proxy=")
	r.env = append(fixtureenv.Isolated(r.home), r.paneEnv...)
	r.env = slices.DeleteFunc(r.env, func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(runtime.SessionPlacingNames, name) || slices.Contains(runtime.SessionIdentityNames, name) || name == "PI_PROFILE" || name == "PI_CONFIG_FILES" {
			return true
		}
		for _, prefix := range []string{"ANTHROPIC_", "CLAUDE_", "DISPATCH_", "ENVOY_", "NATS_", "AGENT_SECRETS_"} {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	})
	r.env = append(r.env, "XDG_DATA_HOME="+filepath.Join(r.home, ".local/share"), "XDG_CACHE_HOME="+filepath.Join(r.home, ".cache"))
	r.githubClient = r.githubHTTPClient()
	if _, err := r.githubRead(t.Context(), "/repos/"+r.repository, nil); err != nil {
		t.Fatalf("read the fixture repository through the GitHub guard: %v", err)
	}
	for _, slug := range []string{deliveryImplementApp, deliveryReviewApp} {
		r.secretFiles = append(r.secretFiles, r.hub.AppKeyFile(slug))
	}
	// Quit processes before this scan, while the Hub and all private files still exist.
	t.Cleanup(r.collectDeliveryEvidence)
	if os.Getenv("LEGION_E2E_PLANT_GITHUB_REQUEST") == "1" {
		r.plantGitHubRequest()
	}

	r.tmux = deliveryTool(t, "tmux")
	r.gh = deliveryGH(t)
	// The staging runner runs "gh" from PATH, so singleNodeBun puts this directory first on its
	// PATH. The daemon's PATH, which panes inherit, keeps Legion's gh wrapper first.
	r.ghDir = filepath.Join(r.work, "gh-bin")
	if err := os.MkdirAll(r.ghDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.gh, filepath.Join(r.ghDir, "gh")); err != nil {
		t.Fatal(err)
	}
	r.bun = deliveryTool(t, "bun")
	for _, tool := range []string{"git", "jj", "go"} {
		deliveryTool(t, tool)
	}
	natsBinary := ""
	if r.natsURL == "" {
		var err error
		natsBinary, err = exec.LookPath(cmp.Or(os.Getenv(rigNATSBinEnv), "nats-server"))
		if err != nil {
			t.Fatalf("delivery rig requires LEGION_E2E_NATS_BIN (or nats-server on PATH) or LEGION_TEST_NATS_URL: %v", err)
		}
	}
	model := deliveryModelInputs()
	r.modelUnavailable = model.unavailable
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		if r.modelUnavailable != "" {
			t.Fatalf("UNKNOWN: agent steps: %s; LEGION_TEST_PG_DSN is also unset, so only the Hub could start", r.modelUnavailable)
		}
		t.Fatal("LEGION_TEST_PG_DSN is required for the delivery rig's isolated PostgreSQL databases")
	}

	r.source = r.cleanDeliverySource(cmp.Or(opts.Source, os.Getenv("LEGION_E2E_SOURCE")))
	if r.modelUnavailable == "" {
		for _, relative := range []string{"node_modules", "packages/pi-envoy/node_modules", "packages/pi-legion/node_modules"} {
			path := filepath.Join(r.source, relative)
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				t.Fatalf("LEGION_E2E_SOURCE %s needs the installed dependency directory %s. Run bun install --frozen-lockfile --ignore-scripts in that checkout before the test.", r.source, relative)
			}
		}
	}
	r.legion = r.buildDeliveryBinary("daemon", "legion", "./cmd/legion", r.relayTrustsHub()...)
	if _, err := os.Stat(filepath.Join(r.source, "packages", "daemon", "cmd", "legiond")); err == nil {
		r.buildDeliveryBinary("daemon", "legiond", "./cmd/legiond")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	dispatchBin := r.buildDeliveryBinary("envoy", "dispatch", "./cmd/dispatch", "-tags", "testhooks")
	if r.natsURL == "" {
		r.natsURL = r.startDeliveryNATS(natsBinary)
	}
	r.watchDispatchEvents()
	r.envoyToken = cmp.Or(opts.EnvoyToken, deliverySecret(t))
	r.webhookSecret = cmp.Or(opts.WebhookSecret, deliverySecret(t))
	if opts.ListenerURL != "" {
		if opts.EnvoyToken == "" || opts.WebhookSecret == "" {
			t.Fatal("a supplied listener requires its EnvoyToken and WebhookSecret")
		}
		r.listenerURL, r.accountFile = opts.ListenerURL, opts.EnvoyAccountTokenFile
	} else {
		r.listenerURL = r.startDeliveryListener()
	}
	if r.accountFile != "" {
		r.secretFiles = append(r.secretFiles, r.accountFile)
	}
	r.hub.SetWebhook(cmp.Or(opts.WebhookURL, strings.TrimRight(r.listenerURL, "/")+"/webhook/github"), r.webhookSecret)
	// The single-node proof's relay ended the run when the listener refused a delivery.
	t.Cleanup(r.requireWebhooksDelivered)
	r.startDeliveryDispatch(dispatchBin)
	if r.modelUnavailable == "" {
		r.prepareDeliveryDaemon(model)
		r.startDaemon()
		r.startPaneWatcher()
	}
	return r
}

func newDeliveryHub(t *testing.T, repository string, ci bool) *githubtest.Hub {
	t.Helper()
	owner, _, _ := strings.Cut(repository, "/")
	return githubtest.NewHub(t, githubtest.HubSpec{CI: ci, Installations: map[string]int64{owner: 77}, Apps: []githubtest.HubApp{
		{Slug: deliveryImplementApp, ID: 1}, {Slug: deliveryReviewApp, ID: 2},
	}})
}

func deliveryTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("delivery rig requires %s: %v", name, err)
	}
	return path
}

// deliveryGH returns the compiled GitHub CLI, found as TestHubRealGitHubCLI finds it. A gh on PATH
// can be a wrapper that hands the call to a token broker or a leak check; in the live Job that
// wrapper exited 2 after the Hub had answered the staging runner's reads with 200.
func deliveryGH(t *testing.T) string {
	t.Helper()
	gh := deliveryTool(t, "gh")
	if compiled := lookpath.CompiledOn(os.Getenv("PATH"), "gh"); compiled != "" {
		return compiled
	}
	if _, compiled, _ := lookpath.Kind("/usr/local/libexec/gh-real"); compiled {
		return "/usr/local/libexec/gh-real"
	}
	t.Fatalf("gh at %s is a wrapper and its compiled CLI was not found", gh)
	return ""
}

func deliverySecret(t *testing.T) string {
	t.Helper()
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(secret[:])
}

func (r *deliveryRig) command(ctx context.Context, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = slices.Clone(r.env)
	return cmd
}

func (r *deliveryRig) cleanDeliverySource(source string) string {
	r.t.Helper()
	if source == "" {
		source = proofCheckoutRoot(r.t)
	}
	root, err := filepath.Abs(source)
	if err != nil {
		r.t.Fatal(err)
	}
	git := func(args ...string) string {
		r.t.Helper()
		out, err := r.command(r.t.Context(), "git", append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			r.t.Fatalf("LEGION_E2E_SOURCE %s: git %s: %v\n%s", root, strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := git("rev-parse", "--verify", "HEAD")
	r.sourceCommit = commit
	if dirty := git("status", "--porcelain", "--untracked-files=no"); dirty != "" {
		r.t.Fatalf("LEGION_E2E_SOURCE %s has tracked changes at %s:\n%s", root, commit, dirty)
	}
	r.writeEvidence("release.txt", []byte(fmt.Sprintf("release tree: %s\nrelease commit: %s\nrelease tags: %s\n", root, commit, git("tag", "--points-at", "HEAD"))))
	return root
}

func (r *deliveryRig) buildDeliveryBinary(pkg, name, target string, flags ...string) string {
	r.t.Helper()
	binary := filepath.Join(r.work, name)
	args := append([]string{"build", "-buildvcs=true", "-o", binary}, flags...)
	cmd := r.command(r.t.Context(), "go", append(args, target)...)
	cmd.Dir = filepath.Join(r.source, "packages", pkg)
	cmd.Env = append(cmd.Env, "GOWORK=off", "GOFLAGS=")
	log := r.openLog("build.log", nil)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		r.t.Fatalf("build %s from %s: %v (see logs/build.log)", target, cmd.Dir, err)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		r.t.Fatalf("read Go build information for %s: %v", name, err)
	}
	var revision, modified string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value
		}
	}
	if revision != r.sourceCommit || modified == "" {
		r.t.Fatalf("%s was built from revision %q (modified=%q), want %s", name, revision, modified, r.sourceCommit)
	}
	stamp := fmt.Sprintf("%s: revision %s modified=%s", name, revision, modified)
	if len(flags) != 0 {
		stamp += " flags=" + strings.Join(flags, " ")
	}
	r.buildStamps = append(r.buildStamps, stamp)
	r.writeEvidence("release-builds.txt", []byte(strings.Join(r.buildStamps, "\n")+"\n"))
	return binary
}

// relayTrustsHub returns the build flags that add one file to the rig's legion. `legion gh` sends
// each call through a relay that trusts the system roots alone (gh_relay_roots_linux.go) and no CA
// that its caller names, so each pane's gh call refused the Hub's certificate and reached no route.
// The added file makes the Hub's CA that relay's only root, as the Hub's environment does for Go:
// a relay call that missed the proxy then fails its handshake with real GitHub. No production build
// has the file.
func (r *deliveryRig) relayTrustsHub() []string {
	r.t.Helper()
	ca, err := os.ReadFile(r.hub.CAFile())
	if err != nil {
		r.t.Fatal(err)
	}
	file := filepath.Join(r.private, "hub-relay-roots.go")
	writeProofFile(r.t, file, fmt.Sprintf(`package main

import (
	"crypto/x509"
	"sync"
)

func init() {
	ghRelayRoots = sync.OnceValue(func() *x509.CertPool {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(%q)) {
			panic("the delivery rig's Hub CA holds no certificate")
		}
		return pool
	})
}
`, ca))
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {
		filepath.Join(r.source, "packages", "daemon", "cmd", "legion", "zz_delivery_rig_hub_roots.go"): file,
	}})
	if err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(r.private, "legion-overlay.json")
	writeProofFile(r.t, path, string(overlay))
	return []string{"-overlay", path}
}

func (r *deliveryRig) openLog(name string, also io.Writer) io.Writer {
	r.t.Helper()
	dir := filepath.Join(r.evidence, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	return sessionsLog(r.t, dir, name, also)
}

func (r *deliveryRig) startDeliveryNATS(binary string) string {
	r.t.Helper()
	output := &syncBuffer{}
	cmd := r.command(context.Background(), binary, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", r.t.TempDir())
	cmd.Stdout = r.openLog("nats.log", output)
	cmd.Stderr = cmd.Stdout
	startSessionsProcess(r.t, "NATS", cmd)
	return r.waitLogURL("NATS client port", output, `Listening for client connections on (127\.0\.0\.1:[0-9]+)`, "nats://")
}

func (r *deliveryRig) waitLogURL(what string, log *syncBuffer, pattern, prefix string) string {
	r.t.Helper()
	expr := regexp.MustCompile(pattern)
	var base string
	sessionsAwait(r.t, what, 60*time.Second, func() bool {
		if m := expr.FindStringSubmatch(log.String()); m != nil {
			base = prefix + m[1]
		}
		return base != ""
	})
	return base
}

func (r *deliveryRig) startDeliveryListener() string {
	r.t.Helper()
	// The listener uses these buckets as soon as it starts, before Dispatch starts.
	buckets := r.buildDeliveryBinary("envoy", "fixturebuckets", "./internal/testnats/cmd/fixturebuckets")
	if out, err := r.command(r.t.Context(), buckets, "-url", r.natsURL).CombinedOutput(); err != nil {
		r.t.Fatalf("provision Envoy's NATS streams and buckets: %v\n%s", err, out)
	}
	issuer := r.buildDeliveryBinary("envoy", "dev-oidc-issuer", "./cmd/dev-oidc-issuer")
	const audience, principal = "envoy-listener-e2e", "system:serviceaccount:e2e:dispatch"
	r.accountFile = filepath.Join(r.private, "dispatch-listener-token")
	issue := r.command(context.Background(), issuer, "--token", audience+"="+principal+"="+r.accountFile)
	issuerLog := &syncBuffer{}
	issue.Stdout = r.openLog("oidc.log", issuerLog)
	issue.Stderr = issue.Stdout
	startSessionsProcess(r.t, "OpenID Connect issuer", issue)
	issuerURL := r.waitLogURL("OpenID Connect issuer URL", issuerLog, `issuer listening url=(http://127\.0\.0\.1:[0-9]+)`, "")

	binary := r.buildDeliveryBinary("envoy", "listener", "./cmd/listener")
	fd, port := heldSocket(r.t)
	cmd := r.command(context.Background(), binary)
	cmd.Env = append(cmd.Env, "ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_PROXY_PORT=0",
		fmt.Sprintf("PORT=%d", port), "NATS_URLS="+r.natsURL, "ENVOY_MACHINE_ID="+strings.ToLower(r.project),
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+r.webhookSecret, "ENVOY_VERDICT_APP_ID=2", "ENVOY_REVIEWER_APP_ID=2",
		"ENVOY_API_TOKEN="+r.envoyToken, "ENVOY_OIDC_ISSUER="+issuerURL, "ENVOY_OIDC_AUDIENCE="+audience, "ENVOY_DISPATCH_PRINCIPAL="+principal)
	cmd.Env = append(cmd.Env, r.opts.ListenerEnv...)
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stdout = r.openLog("listener.log", nil)
	cmd.Stderr = cmd.Stdout
	startSessionsProcess(r.t, "Envoy listener", cmd)
	_ = fd.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	sessionsAwait(r.t, "Envoy to serve /v1/sessions", 60*time.Second, func() bool {
		_, err := deliveryHTTP(r.t.Context(), pollClient, http.MethodGet, base+"/v1/sessions", "Authorization", "Bearer "+r.envoyToken, nil, nil)
		return err == nil
	})
	return base
}

func (r *deliveryRig) startDeliveryDispatch(binary string) {
	r.t.Helper()
	if r.opts.CI {
		pem, err := os.ReadFile(r.hub.AppKeyFile(deliveryImplementApp))
		if err != nil {
			r.t.Fatalf("read the Hub App key for Dispatch: %v", err)
		}
		r.opts.DispatchEnv = append(slices.Clone(r.opts.DispatchEnv),
			"DISPATCH_APP_CLIENT_ID=1", "DISPATCH_APP_ID=1", "DISPATCH_APP_SLUG="+deliveryImplementApp,
			"DISPATCH_APP_PEM_B64="+base64.StdEncoding.EncodeToString(pem),
			"DISPATCH_GITHUB_API_BASE=https://api.github.com", "DISPATCH_VERDICT_APP_ID=2")
	}
	env := append(slices.Clone(r.env), "ENVOY_URL="+r.listenerURL, "ENVOY_TOKEN="+r.envoyToken)
	if r.accountFile != "" {
		env = append(env, "ENVOY_ACCOUNT_TOKEN_FILE="+r.accountFile)
	}
	env = append(env, r.opts.DispatchEnv...)
	// The scratch helper owns Dispatch's HOME and keeps the same listening socket on restart.
	env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "HOME=") })
	r.dispatch = startScratchDispatchOn(r.t, scratchDispatchOptions{
		root: r.source, binary: binary, natsURL: r.natsURL, log: r.openLog("dispatch.log", nil), env: env,
	})
	r.dispatchURL = r.dispatch.base
	if err := r.personRequest(http.MethodPost, "/api/v2/projects", map[string]string{"key": r.project, "name": "Delivery proof " + r.project}, nil); err != nil {
		r.t.Fatal(err)
	}
	if err := r.personRequest(http.MethodPatch, "/api/v2/projects/"+r.project, map[string]string{"default_repository": r.repository}, nil); err != nil {
		r.t.Fatal(err)
	}
	if r.opts.ParentStatusRule {
		if !r.dispatch.stop() {
			r.t.Fatal("Dispatch did not stop before enabling the parent status rule")
		}
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.project)
		r.dispatch.start()
	}
}

type deliveryModel struct {
	rigModelInputs
	route, unavailable string
}

func deliveryModelInputs() deliveryModel {
	in := deliveryModel{route: os.Getenv("LEGION_E2E_MODEL_ROUTE")}
	in.base = os.Getenv(rigModelBaseEnv)
	in.command = os.Getenv(rigModelKeyCommandEnv)
	in.file = cmp.Or(os.Getenv("LEGION_E2E_ANTHROPIC_KEY_FILE"), os.Getenv(rigModelKeyFileEnv))
	in.id = strings.TrimPrefix(cmp.Or(os.Getenv(rigModelIDEnv), rigModelDefault), "anthropic/")
	if in.route == "" {
		switch {
		case in.command != "":
			in.route = "gateway"
		case in.file != "":
			in.route = "key-file"
		default:
			in.unavailable = "set LEGION_E2E_MODEL_ROUTE, LEGION_E2E_MODEL_KEY_COMMAND, or LEGION_E2E_MODEL_KEY_FILE"
			return in
		}
	}
	switch in.route {
	case "gateway":
		in.base = cmp.Or(in.base, os.Getenv("LEGION_E2E_MODEL_GATEWAY_URL"))
		if in.command != "" || in.file != "" {
			if in.base == "" {
				in.unavailable = "set LEGION_E2E_MODEL_BASE_URL or LEGION_E2E_MODEL_GATEWAY_URL for the supplied key"
			}
		} else if _, err := exec.LookPath("hawk-token"); err != nil || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
			in.unavailable = "gateway needs LEGION_E2E_MODEL_KEY_COMMAND, a key file, or hawk-token with DBUS_SESSION_BUS_ADDRESS"
		}
	case "key-file":
		in.base = cmp.Or(in.base, "https://api.anthropic.com")
		if in.command == "" && in.file == "" {
			in.unavailable = "key-file requires LEGION_E2E_ANTHROPIC_KEY_FILE or LEGION_E2E_MODEL_KEY_FILE"
		}
	default:
		in.unavailable = "LEGION_E2E_MODEL_ROUTE must be gateway or key-file"
	}
	return in
}

func (r *deliveryRig) requireModel() {
	r.t.Helper()
	if r.modelUnavailable != "" {
		r.t.Fatalf("UNKNOWN: agent steps: %s", r.modelUnavailable)
	}
}

func (r *deliveryRig) prepareDeliveryDaemon(model deliveryModel) {
	t := r.t
	t.Helper()
	deliveryTool(t, "jq")
	r.omp = cmp.Or(os.Getenv(liveOmpPathEnv), os.Getenv("LEGION_TEST_OMP"))
	if r.omp == "" {
		pin, err := os.ReadFile(filepath.Join(r.source, ".omp-pin"))
		if err != nil {
			t.Fatal(err)
		}
		mise := deliveryTool(t, "mise")
		cmd := r.command(t.Context(), mise, "where", strings.TrimSpace(string(pin)))
		cmd.Dir = r.source
		cmd.Env = append(cmd.Env, "HOME="+os.Getenv("HOME"))
		where, err := cmd.Output()
		if err != nil {
			t.Fatalf("locate the checkout's Oh My Pi pin %q with mise: %v", strings.TrimSpace(string(pin)), err)
		}
		r.omp = filepath.Join(strings.TrimSpace(string(where)), "bin", "omp")
	}
	r.omp = deliveryTool(t, r.omp)
	r.tmuxRoot = testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), r.tmuxServer()))
	path := strings.Join([]string{workerbin.LauncherDir(r.stateDir), filepath.Dir(r.legion), os.Getenv("PATH")}, string(os.PathListSeparator))
	r.env = append(r.env, "PATH="+path, "LEGION_OMP_PATH="+r.omp, "LEGION_BUN_PATH="+r.bun, "LEGION_GH_PATH="+r.gh,
		"OMP_PROFILE="+r.profile, "TMUX=", "TMUX_TMPDIR="+r.tmuxRoot, "LEGION_E2E_RUN="+r.work)
	for _, entry := range []string{"OMP_PROFILE=" + r.profile, rigRunEnv + "=" + r.work,
		"XDG_CONFIG_HOME=" + filepath.Join(r.stateDir, "home/.config"), "XDG_CACHE_HOME=" + filepath.Join(r.stateDir, "home/.cache"),
		"XDG_DATA_HOME=" + filepath.Join(r.stateDir, "home/.local/share"), "XDG_STATE_HOME=" + filepath.Join(r.stateDir, "home/.local/state")} {
		r.paneEnv = append(r.paneEnv, entry)
	}
	r.env = sharedScratchBroker().withDaemonIdentity(r.env)
	r.installDeliveryProfile(model)

	r.operatorFile = r.privateFile("operator-token", deliverySecret(t))
	envoyFile := r.privateFile("envoy-token", r.envoyToken)
	dispatchFile := r.privateFile("dispatch-token", r.dispatch.token)
	r.secretFiles = append(r.secretFiles, sharedScratchBroker().accountFile, sharedScratchBroker().machineTokenFile)
	instructions := filepath.Join(r.work, "instructions.md")
	writeProofFile(t, instructions, r.opts.Instructions)
	fd, port := heldSocket(t)
	r.daemonSocket, r.daemonPort = fd, port
	r.daemonDSN = testdb.PlainDatabase(t, "delivery_legion")
	r.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	r.configPath = filepath.Join(r.work, "legion.yaml")
	var settings strings.Builder
	fmt.Fprintf(&settings, `project: %q
bind: 127.0.0.1
port: %d
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
envoy_url: %q
envoy_token_file: %q
nats_urls: [%q]
dispatch_url: %q
dispatch_token_broker: true
dispatch_token_file: %q
projects: {%s: {}}
admission_cap: %d
worker_wakes_per_minute: 0
instructions: %q
github_apps:
  implement: {app_id: "1", private_key_command: %q}
  review: {app_id: "2", private_key_command: %q}
`, r.project, port, r.daemonDSN, r.stateDir, r.operatorFile, r.listenerURL, envoyFile, r.natsURL,
		r.dispatchURL, dispatchFile, r.project, cmp.Or(r.opts.AdmissionCap, 6), instructions,
		"cat -- "+shellQuote(r.hub.AppKeyFile(deliveryImplementApp)), "cat -- "+shellQuote(r.hub.AppKeyFile(deliveryReviewApp)))
	if r.opts.WithoutDesignGate {
		settings.WriteString("gates:\n  design: off\n")
	}
	settings.WriteString("runtime:\n  tmux:\n    pane_env:\n")
	for _, entry := range r.paneEnv {
		key, value, _ := strings.Cut(entry, "=")
		if key == "GH_HOST" {
			continue // The runtime clears GH_HOST when it gives a pane its App credentials.
		}
		fmt.Fprintf(&settings, "      %s: %q\n", key, value)
	}
	writeProofFile(t, r.configPath, settings.String())
	t.Cleanup(func() { r.stopDaemon(); r.killDeliveryTmux() })
}

func (r *deliveryRig) installDeliveryProfile(model deliveryModel) {
	r.t.Helper()
	installEnv := append(slices.Clone(r.env), "HOME="+os.Getenv("HOME"))
	if model.route == "gateway" && model.base != "" {
		installEnv = append(installEnv, "LEGION_E2E_MODEL_GATEWAY_URL="+model.base)
	}
	installLog := r.openLog("plugins.log", nil)
	install := func(script string, args ...string) string {
		r.t.Helper()
		cmd := r.command(r.t.Context(), "bash", append([]string{filepath.Join(r.source, "scripts", "e2e", "lib", script)}, args...)...)
		cmd.Dir, cmd.Env, cmd.Stderr = r.source, installEnv, installLog
		out, err := cmd.Output()
		if err != nil {
			r.t.Fatalf("%s from %s: %v (see logs/plugins.log)", script, r.source, err)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(filepath.Join(r.home, ".omp"), 0o700); err != nil {
		r.t.Fatal(err)
	}
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		install("install-plugin-profile.sh", "--package", pkg, "--profile", r.profile, "--home", r.home, "--dest", filepath.Join(r.work, pkg), "--omp-path", r.omp)
	}
	if model.command == "" && model.file == "" {
		model.command = "exec " + shellQuote(install("install-model-gateway.sh", "--profile", r.profile, "--home", r.home,
			"--dest", filepath.Join(r.private, "hawk"), "--cache-dir", filepath.Join(r.private, "hawk-cache")))
		if model.base == "" {
			model.base = install("model-gateway-url.sh")
		}
	}
	if model.file != "" && model.command == "" {
		path, err := filepath.Abs(model.file)
		if err != nil {
			r.t.Fatal(err)
		}
		if body, err := os.ReadFile(path); err != nil || len(bytes.TrimSpace(body)) == 0 {
			r.t.Fatalf("model key file %s cannot supply a key: %v", path, err)
		}
		model.command = "cat -- " + shellQuote(path)
	}
	u, err := url.Parse(model.base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		r.t.Fatal("model base URL must be an HTTP or HTTPS URL without credentials")
	}
	model.base = strings.TrimRight(u.String(), "/")
	// Record each key returned to a pane outside the evidence directory, including rotations.
	keyCommand := filepath.Join(r.private, "model-key")
	body := "#!/bin/sh\numask 077\nkey=$(\n" + strings.TrimPrefix(model.command, "!") + "\n) || exit\n" +
		"test -n \"$key\" || exit 1\nprintf '%s\\n' \"$key\" >> " + shellQuote(r.modelJournal) + "\nprintf '%s\\n' \"$key\"\n"
	if err := os.WriteFile(keyCommand, []byte(body), 0o700); err != nil {
		r.t.Fatal(err)
	}
	// A key the endpoint refuses fails every agent turn; in one live Job the gateway refused each of
	// 187 turns for the token's audience over four hours. One model list read shows it first.
	r.checkDeliveryModelKey(keyCommand, model.route, model.base)
	model.command = "exec " + shellQuote(keyCommand)
	profile := &rig{home: r.home, profile: r.profile, liveAgentProof: liveAgentProof{liveProof: liveProof{t: r.t}}}
	profile.writeProfile(model.rigModelInputs)
	cmd := r.command(r.t.Context(), r.omp, "config", "list")
	cmd.Stdout, cmd.Stderr = installLog, installLog
	if err := cmd.Run(); err != nil {
		r.t.Fatalf("initialise the Oh My Pi profile: %v (see logs/plugins.log)", err)
	}
}

func (r *deliveryRig) checkDeliveryModelKey(command, route, base string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), time.Minute)
	defer cancel()
	key, err := r.command(ctx, command).Output()
	if err != nil || len(bytes.TrimSpace(key)) == 0 {
		r.t.Fatalf("read the %s model route's key: %v", route, err)
	}
	proxy, err := url.Parse(r.hub.ProxyURL())
	if err != nil {
		r.t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	status := func(key string) (int, string) {
		r.t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
		if err != nil {
			r.t.Fatal("invalid model list URL")
		}
		request.Header.Set("anthropic-version", "2023-06-01")
		// omp sends its key as x-api-key on both routes, so the check does too.
		if key != "" {
			request.Header.Set("x-api-key", key)
		}
		response, err := client.Do(request)
		if err != nil {
			r.t.Fatalf("the %s model route could not read GET /v1/models through the guard", route)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(response.Body, 300))
		return response.StatusCode, strings.Join(strings.Fields(string(body)), " ")
	}
	if got, body := status(strings.TrimSpace(string(key))); got != http.StatusOK {
		r.t.Fatalf("the %s model route answered GET /v1/models with HTTP %d: %s", route, got, body)
	}
	if base != "https://api.anthropic.com" {
		if got, _ := status(""); got == http.StatusOK {
			r.t.Fatalf("the %s model endpoint answered GET /v1/models with HTTP 200 without a key", route)
		}
	}
}

func (r *deliveryRig) tmuxServer() string { return "legion-" + strings.ToLower(r.project) }

func (r *deliveryRig) startDaemon() {
	r.t.Helper()
	if r.configPath == "" || r.daemonCmd != nil {
		r.t.Fatal("daemon start requires a prepared, stopped delivery daemon")
	}
	cmd := r.command(context.Background(), r.legion, "start", "--config", r.configPath)
	cmd.Dir = r.work
	cmd.ExtraFiles = []*os.File{r.daemonSocket}
	cmd.Env = append(cmd.Env, "LEGION_LISTEN_FD=3")
	cmd.Stdout = r.openLog("daemon.log", nil)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		r.t.Fatalf("start delivery daemon: %v", err)
	}
	exited := make(chan struct{})
	r.daemonCmd, r.daemonExit = cmd, exited
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(exited) }()
	sessionsAwait(r.t, "the delivery daemon's /healthz", 180*time.Second, func() bool {
		select {
		case <-exited:
			r.t.Fatalf("delivery daemon exited before readiness: %v (see logs/daemon.log)", exitErr)
		default:
		}
		_, err := deliveryHTTP(r.t.Context(), pollClient, http.MethodGet, r.base+"/healthz", "", "", nil, nil)
		return err == nil
	})
}

func (r *deliveryRig) stopDaemon() {
	if r.daemonCmd != nil {
		stopLegion(r.t, r.daemonCmd, r.daemonExit)
		r.daemonCmd, r.daemonExit = nil, nil
	}
}

func (r *deliveryRig) restartDaemon() { r.stopDaemon(); r.startDaemon() }

func (r *deliveryRig) killDeliveryTmux() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = r.command(ctx, r.tmux, "-L", r.tmuxServer(), "kill-server").Run()
}

func (r *deliveryRig) watchDispatchEvents() {
	r.t.Helper()
	conn, err := nats.Connect(r.natsURL)
	if err != nil {
		r.t.Fatalf("connect the delivery test to NATS: %v", err)
	}
	r.t.Cleanup(conn.Close)
	_, err = conn.Subscribe("notifications.dispatch.issue.>", func(*nats.Msg) {
		select {
		case r.wakeup <- struct{}{}:
		default:
		}
	})
	if err == nil {
		err = conn.FlushTimeout(5 * time.Second)
	}
	if err != nil {
		r.t.Fatalf("subscribe to Dispatch issue events: %v", err)
	}
}

func (r *deliveryRig) privateFile(name, value string) string {
	r.t.Helper()
	path := filepath.Join(r.private, name)
	writeProofFile(r.t, path, value+"\n")
	r.secretFiles = append(r.secretFiles, path)
	return path
}

func deliveryHTTP(ctx context.Context, client *http.Client, method, target, header, value string, payload, result any) (json.RawMessage, error) {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if header != "" {
		req.Header.Set(header, value)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return data, fmt.Errorf("%s %s returned %s", method, target, resp.Status)
	}
	if result != nil {
		if err := json.Unmarshal(data, result); err != nil {
			return data, fmt.Errorf("decode %s: %w", target, err)
		}
	}
	return data, nil
}

var deliveryDispatchClient = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{}}

func (r *deliveryRig) personRequest(method, path string, payload, result any) error {
	_, err := deliveryHTTP(r.t.Context(), deliveryDispatchClient, method, r.dispatchURL+path, "X-Dispatch-User", "smoke", payload, result)
	return err
}

func (r *deliveryRig) personIssue(title, spec, parent string) (string, error) {
	payload := map[string]any{"project": r.project, "title": title, "spec": spec, "force": true}
	if parent != "" {
		payload["parent"] = parent
	}
	var issue struct{ Key string }
	err := r.personRequest(http.MethodPost, "/api/v2/issues", payload, &issue)
	if err == nil && issue.Key == "" {
		err = errors.New("create issue returned no key")
	}
	return issue.Key, err
}

func (r *deliveryRig) patchIssue(key string, fields map[string]any) error {
	return r.personRequest(http.MethodPatch, "/api/v2/issues/"+url.PathEscape(key), fields, nil)
}

func (r *deliveryRig) setStatus(key, status string) error {
	return r.patchIssue(key, map[string]any{"status": status})
}

func (r *deliveryRig) addLabel(key, label string) error {
	var issue struct{ Labels []string }
	if _, err := r.dispatchRead(r.t.Context(), "/api/v1/issues/"+url.PathEscape(key), &issue); err != nil {
		return err
	}
	if slices.Contains(issue.Labels, label) {
		return nil
	}
	return r.patchIssue(key, map[string]any{"labels": append(issue.Labels, label)})
}

func (r *deliveryRig) moveParent(key, parent string) error {
	fields := map[string]any{"parent": nil}
	if parent != "" {
		fields["parent"] = parent
	}
	return r.patchIssue(key, fields)
}

func (r *deliveryRig) dispatchRead(ctx context.Context, path string, result any) (json.RawMessage, error) {
	return deliveryHTTP(ctx, deliveryDispatchClient, http.MethodGet, r.dispatchURL+path, "Authorization", "Bearer "+r.dispatch.token, nil, result)
}

func (r *deliveryRig) dispatchIssue(ctx context.Context, key string, result any) (json.RawMessage, error) {
	return r.dispatchRead(ctx, "/api/v1/issues/"+url.PathEscape(key), result)
}

func (r *deliveryRig) dispatchWorkflow(ctx context.Context, key string, result any) (json.RawMessage, error) {
	return r.dispatchRead(ctx, "/api/v2/issues/"+url.PathEscape(key)+"/workflow", result)
}

func (r *deliveryRig) dispatchClose(ctx context.Context, key string, result any) (json.RawMessage, error) {
	return r.dispatchRead(ctx, "/api/v2/issues/"+url.PathEscape(key)+"/close", result)
}

type deliveryStepTask struct {
	Task     string                   `json:"task"`
	Needs    *[]string                `json:"needs"`
	Document *report.StepPlanDocument `json:"document"`
	Steps    []report.StepRecord      `json:"steps"`
}

func (r *deliveryRig) dispatchSteps(ctx context.Context, key string) ([]deliveryStepTask, json.RawMessage, error) {
	var page struct {
		Total *int               `json:"total"`
		Items []deliveryStepTask `json:"items"`
	}
	body, err := r.dispatchRead(ctx, "/api/v2/issues/"+url.PathEscape(key)+"/step-tasks?limit=200", &page)
	if err == nil && (page.Total == nil || *page.Total != len(page.Items)) {
		err = fmt.Errorf("%s step-task page does not account for its total (read %d rows)", key, len(page.Items))
	}
	return page.Items, body, err
}

type deliveryEvent struct {
	Seq     int64          `json:"seq"`
	At      time.Time      `json:"created_at"`
	Type    string         `json:"type"`
	Actor   dispatch.Actor `json:"actor"`
	Payload struct {
		Status, Body string
		Changed      []string
		Claim        struct {
			Actor struct {
				Origin struct {
					SessionTitle string `json:"session_title"`
				}
			}
		}
	} `json:"payload"`
}

func (r *deliveryRig) dispatchEvents(ctx context.Context, key string) ([]deliveryEvent, []json.RawMessage, error) {
	all := []deliveryEvent{}
	raw := []json.RawMessage{}
	var after int64
	for {
		var page []json.RawMessage
		path := fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", url.PathEscape(key), after)
		if _, err := r.dispatchRead(ctx, path, &page); err != nil {
			return nil, raw, err
		}
		if page == nil {
			return nil, raw, errors.New("Dispatch returned no event array")
		}
		for _, item := range page {
			var event deliveryEvent
			if err := json.Unmarshal(item, &event); err != nil {
				return nil, raw, err
			}
			all = append(all, event)
		}
		raw = append(raw, page...)
		if len(page) < 200 {
			return all, raw, nil
		}
		next := all[len(all)-1].Seq
		if next <= after {
			return nil, raw, fmt.Errorf("Dispatch event pagination did not advance after %d", after)
		}
		after = next
	}
}

func (r *deliveryRig) legionRead(ctx context.Context, result any, args ...string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := r.command(ctx, r.legion, append(args, "--json", "--config", r.configPath)...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("legion %s: %w", strings.Join(args, " "), err)
	}
	return out, json.Unmarshal(out, result)
}

func (r *deliveryRig) daemonState(ctx context.Context) (api.State, json.RawMessage, error) {
	var state api.State
	data, err := r.legionRead(ctx, &state, "state")
	return state, data, err
}

func (r *deliveryRig) claimsList(ctx context.Context) ([]api.OperatorClaim, json.RawMessage, error) {
	var reply struct {
		Claims []api.OperatorClaim `json:"claims"`
	}
	data, err := r.legionRead(ctx, &reply, "claims", "list", "--operator-token-file", r.operatorFile)
	if err == nil && reply.Claims == nil {
		err = errors.New("claims list returned no claims array")
	}
	return reply.Claims, data, err
}

func (r *deliveryRig) githubHTTPClient() *http.Client {
	r.t.Helper()
	pem, err := os.ReadFile(r.hub.CAFile())
	if err != nil {
		r.t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		r.t.Fatal("GitHub guard CA file has no certificate")
	}
	proxy, err := url.Parse(r.hub.ProxyURL())
	if err != nil {
		r.t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	r.t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (r *deliveryRig) githubRead(ctx context.Context, path string, result any) (json.RawMessage, error) {
	return deliveryHTTP(ctx, r.githubClient, http.MethodGet, "https://api.github.com"+path, "", "", nil, result)
}

// plantGitHubRequest sends one request to a GitHub host from each kind of client the tests
// start: curl, Bun's fetch and node:https, and Node's fetch and node:https. Each must give one
// guard refusal; without NODE_USE_ENV_PROXY three of the four Node-style clients went direct.
func (r *deliveryRig) plantGitHubRequest() {
	r.t.Helper()
	const host = "uploads.github.com"
	const target = "https://" + host + "/"
	const fetch = `fetch("` + target + `").then(() => process.exit(0), () => process.exit(1))`
	const get = `require("node:https").get("` + target + `", () => process.exit(0)).on("error", () => process.exit(1))`
	plants := []struct {
		tool string
		args []string
	}{
		{"curl", []string{"--disable", "--silent", "--show-error", "--max-time", "5", target}},
		{"bun", []string{"-e", fetch}},
		{"bun", []string{"-e", get}},
		{"node", []string{"-e", fetch}},
		{"node", []string{"-e", get}},
	}
	if _, err := exec.LookPath("node"); err != nil {
		r.t.Logf("no node on PATH, so no Node process runs in this test: the two Node plants are skipped")
		plants = plants[:3]
	}
	for _, plant := range plants {
		before := len(r.hub.RealGitHub())
		ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
		out, err := r.command(ctx, plant.tool, plant.args...).CombinedOutput()
		cancel()
		after := r.hub.RealGitHub()
		if err == nil || len(after) != before+1 || after[before].Method != http.MethodConnect ||
			(after[before].Host != host && after[before].Host != host+":443") {
			r.t.Errorf("planted %s request did not produce one GitHub guard refusal for %s (%v, %d new refusals): %s", plant.tool, target, err, len(after)-before, out)
			continue
		}
		r.t.Logf("GitHub guard refused the planted %s request to %s: %v\n%s", plant.tool, after[before].Target, err, out)
	}
	r.hub.RequireNoRealGitHub(r.t)
	r.t.FailNow()
}

func (r *deliveryRig) startPaneWatcher() {
	ctx, cancel := context.WithCancel(r.t.Context())
	done := make(chan struct{})
	r.t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !r.checkLivePanes(ctx) {
					return
				}
			}
		}
	}()
}

func (r *deliveryRig) checkLivePanes(ctx context.Context) bool {
	if failed, _ := r.hub.WebhookState(); failed != nil {
		r.watchMu.Lock()
		defer r.watchMu.Unlock()
		r.endRun(webhookRefusal(failed))
		return false
	}
	claims, _, err := r.claimsList(ctx)
	if err != nil {
		return true
	}
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	for _, claim := range claims {
		if claim.Locator == nil || claim.Locator.Incarnation == "" {
			continue
		}
		inc := claim.Locator.Incarnation
		if r.paneChecked[inc] != 0 {
			continue
		}
		pid, env, err := r.deliveryPaneEnvironment(inc)
		if err != nil {
			r.paneUnread[inc] = err.Error()
			continue
		}
		if err := r.deliveryEndpoints(env); err != nil {
			r.endRun(fmt.Errorf("%s pane on %s (incarnation %s, agent PID %d): %w", claim.Role, claim.Issue, inc, pid, err))
			return false
		}
		delete(r.paneUnread, inc)
		r.paneChecked[inc] = pid
	}
	return true
}

// endRun records why the watcher ended the run, stops every wait on the run context and
// stops the agents. The caller holds watchMu.
func (r *deliveryRig) endRun(err error) {
	r.paneViolation = err
	close(r.paneFailed)
	r.runCancel(err)
	r.killDeliveryTmux()
}

// ctx is the run context: the test's own context for a rig without a pane watcher.
func (r *deliveryRig) ctx() context.Context {
	if r.runCtx == nil {
		return r.t.Context()
	}
	return r.runCtx
}

func webhookRefusal(failed *githubtest.HubDelivery) error {
	return fmt.Errorf("the listener did not accept GitHub webhook %s %s (delivery %s) after %d attempts (HTTP %d %s), so the Hub sends no later webhook",
		failed.Event, failed.Action, failed.ID, failed.Attempts, failed.Status, failed.Error)
}

// requireWebhooksDelivered fails the test when the listener did not accept a webhook, or
// when webhooks are still unsent 90 seconds after the run ended.
func (r *deliveryRig) requireWebhooksDelivered() {
	r.t.Helper()
	r.hub.SetWebhook("", "")
	deadline := time.Now().Add(90 * time.Second)
	failed, unsent := r.hub.WebhookState()
	for failed == nil && unsent > 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		failed, unsent = r.hub.WebhookState()
	}
	switch {
	case failed != nil:
		r.t.Error(webhookRefusal(failed))
	case unsent > 0:
		r.t.Errorf("%d GitHub webhooks were still unsent 90 s after the run ended", unsent)
	}
}

func (r *deliveryRig) deliveryPaneEnvironment(incarnation string) (int, map[string]string, error) {
	shim, ticks, err := parseLocalIncarnation(incarnation)
	if err != nil {
		return 0, nil, err
	}
	matches := func() bool {
		at, alive, err := startTicks(shim)
		return err == nil && alive && at == ticks
	}
	read := func(pid int, name string) ([]byte, error) { return os.ReadFile(fmt.Sprintf("/proc/%d/%s", pid, name)) }
	if !matches() {
		return 0, nil, errors.New("the claimed worker-shim process has ended")
	}
	args, _ := read(shim, "cmdline")
	fields := bytes.Split(args, []byte{0})
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", shim))
	if len(fields) < 2 || string(fields[1]) != "worker-shim" || (exe != r.legion && exe != filepath.Join(r.work, "legiond")) {
		return 0, nil, errors.New("the claim does not name this run's worker-shim")
	}
	omp, err := filepath.EvalSymlinks(r.omp)
	if err != nil {
		return 0, nil, err
	}
	pending := []int{shim}
	for len(pending) > 0 {
		pid := pending[0]
		pending = pending[1:]
		if exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); exe == omp {
			entries, err := read(pid, "environ")
			if err != nil || len(entries) == 0 || !matches() {
				return 0, nil, errors.New("the Oh My Pi process environment could not be read while its worker-shim was live")
			}
			values := map[string]string{}
			for _, entry := range strings.Split(string(entries), "\x00") {
				key, value, ok := strings.Cut(entry, "=")
				if _, seen := values[key]; ok && !seen {
					values[key] = value
				}
			}
			return pid, values, nil
		}
		// A child may have been created on a thread other than the process leader.
		threads, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", pid))
		for _, thread := range threads {
			body, _ := os.ReadFile(thread)
			for _, child := range strings.Fields(string(body)) {
				if n, err := strconv.Atoi(child); err == nil && n > 0 {
					pending = append(pending, n)
				}
			}
		}
	}
	return 0, nil, errors.New("no live Oh My Pi descendant of the claimed worker-shim")
}

func (r *deliveryRig) deliveryEndpoints(env map[string]string) error {
	for name, want := range map[string]string{"DISPATCH_URL": r.dispatchURL, "ENVOY_URL": r.listenerURL, "ENVOY_NATS_URL": r.natsURL} {
		if env[name] != want {
			return fmt.Errorf("%s differs from the rig endpoint %s", name, want)
		}
	}
	file, set := env["DISPATCH_TOKEN_FILE"]
	if want := filepath.Join(r.stateDir, "secrets", "dispatch-token"); set && file != want {
		return fmt.Errorf("DISPATCH_TOKEN_FILE differs from %s", want)
	}
	switch env["DISPATCH_TOKEN_BROKER"] {
	case "1":
		if env["AGENT_SECRETS_URL"] != sharedScratchBroker().url || env["AGENT_SECRETS_MACHINE_IDENTITY"] != "pane" {
			return errors.New("the Dispatch broker route does not use the test broker with pane identity")
		}
	case "":
		if !set || env["AGENT_SECRETS_MACHINE_IDENTITY"] == "token-file" {
			return errors.New("the Dispatch file route lacks its token file or uses token-file machine identity")
		}
	default:
		return errors.New("DISPATCH_TOKEN_BROKER is neither 1 nor unset")
	}
	for _, name := range []string{"DISPATCH_TOKEN", "DISPATCH_TOKEN_BROKER_READ", "DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE",
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN", "ANTHROPIC_FOUNDRY_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if _, set := env[name]; set {
			return fmt.Errorf("%s is set", name)
		}
	}
	for _, entry := range r.hub.Env() {
		name, want, _ := strings.Cut(entry, "=")
		if env[name] != want {
			return fmt.Errorf("%s differs from the GitHub guard setting", name)
		}
	}
	return nil
}

type deliveryPaneCensus struct {
	Launched  []string          `json:"launched"`
	Checked   map[string]int    `json:"checked"`
	Unread    map[string]string `json:"unread"`
	Unchecked []string          `json:"unchecked"`
}

func (r *deliveryRig) paneCensus() (deliveryPaneCensus, error) {
	file, err := os.Open(filepath.Join(r.evidence, "logs", "daemon.log"))
	if err != nil {
		return deliveryPaneCensus{}, err
	}
	defer file.Close()
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	result := deliveryPaneCensus{Checked: make(map[string]int), Unread: make(map[string]string)}
	for inc, pid := range r.paneChecked {
		result.Checked[inc] = pid
	}
	for inc, detail := range r.paneUnread {
		result.Unread[inc] = detail
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		var l struct{ Msg, Incarnation string }
		if json.Unmarshal(scanner.Bytes(), &l) != nil || l.Msg != "supervise: launched" {
			continue
		}
		if l.Incarnation == "" {
			return result, errors.New("daemon logged a launch without an incarnation")
		}
		if !slices.Contains(result.Launched, l.Incarnation) {
			result.Launched = append(result.Launched, l.Incarnation)
			if result.Checked[l.Incarnation] == 0 {
				result.Unchecked = append(result.Unchecked, l.Incarnation)
			}
		}
	}
	return result, scanner.Err()
}

func (r *deliveryRig) workerBegan(session string, granted time.Time) (time.Time, error) {
	if !deliverySessionID.MatchString(session) || granted.IsZero() {
		return time.Time{}, errors.New("the worker run lacks a valid session or grant time")
	}
	paths, err := filepath.Glob(filepath.Join(r.sessionDir, "*", "*_"+session+".jsonl"))
	if err != nil {
		return time.Time{}, err
	}
	var began time.Time
	for _, path := range paths {
		header, err := ompsessions.DescribeFile(path, false)
		if err != nil || header.ID != session {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, header.Timestamp)
		if err == nil && !at.IsZero() && (began.IsZero() || at.Before(began)) {
			began = at
		}
	}
	if began.IsZero() {
		return time.Time{}, fmt.Errorf("no Oh My Pi session header for %s gives when its worker began", session)
	}
	if granted.After(began) {
		began = granted
	}
	return began, nil
}

var deliverySessionID = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

func (r *deliveryRig) writeEvidence(name string, body []byte) {
	r.t.Helper()
	path := filepath.Join(r.evidence, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Errorf("create evidence directory for %s: %v", name, err)
		return
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		r.t.Errorf("write evidence %s: %v", name, err)
	}
}

func (r *deliveryRig) evidenceJSON(name string, value any) {
	r.t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		r.t.Errorf("encode evidence %s: %v", name, err)
		return
	}
	r.writeEvidence(name, append(data, '\n'))
}

func (r *deliveryRig) collectDeliveryEvidence() {
	r.hub.SetWebhook("", "")
	// Each list is written as [] when empty, so an empty record is not read as a missing one.
	r.evidenceJSON("github-requests.json", emptyNotNull(r.hub.Requests()))
	r.evidenceJSON("github-unserved.json", emptyNotNull(r.hub.Unserved()))
	r.evidenceJSON("github-guard-other.json", emptyNotNull(r.hub.Other()))
	r.evidenceJSON("github-guard-refusals.json", emptyNotNull(r.hub.RealGitHub()))
	r.evidenceJSON("github-deliveries.json", emptyNotNull(r.hub.Deliveries()))
	rejected := r.hub.RejectedHandshakes()
	r.evidenceJSON("github-rejected-handshakes.json", emptyNotNull(rejected))
	r.t.Logf("GitHub Hub recorded %d requests, %d unserved, %d refused real-GitHub attempts, %d non-GitHub proxy attempts and %d rejected handshakes",
		len(r.hub.Requests()), len(r.hub.Unserved()), len(r.hub.RealGitHub()), len(r.hub.Other()), len(rejected))
	if len(rejected) != 0 {
		r.t.Errorf("a client refused the Hub's certificate %d times, so the Hub saw none of those calls: %+v", len(rejected), rejected)
	}
	r.watchMu.Lock()
	if r.paneViolation != nil {
		r.writeEvidence("pane-endpoint-violation.txt", []byte(r.paneViolation.Error()+"\n"))
		r.t.Error(r.paneViolation)
	}
	r.watchMu.Unlock()
	if _, err := os.Stat(r.sessionDir); err == nil {
		if err := filepath.WalkDir(r.sessionDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
				return err
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(r.sessionDir, path)
			if err == nil {
				r.writeEvidence(filepath.Join("transcripts", rel), body)
			}
			return err
		}); err != nil {
			r.t.Errorf("collect Oh My Pi transcripts: %v", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		r.t.Errorf("inspect Oh My Pi sessions: %v", err)
	}
	paths, err := scanEvidenceSecrets(r.evidence, r.evidenceSecrets())
	for _, path := range paths {
		r.t.Errorf("a sign-in value reached evidence file %s", path)
	}
	if err != nil {
		r.t.Errorf("scan delivery evidence for sign-in values: %v", err)
	}
}

// emptyNotNull gives an empty list for nil, so JSON evidence shows [] rather than null.
func emptyNotNull[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func (r *deliveryRig) evidenceSecrets() []string {
	secrets := []string{r.envoyToken, r.webhookSecret}
	if r.dispatch != nil {
		secrets = append(secrets, r.dispatch.token)
	}
	for _, path := range r.secretFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			r.t.Errorf("read a private fixture key for the evidence scan: %v", err)
			continue
		}
		secrets = append(secrets, base64.StdEncoding.EncodeToString(data))
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" && !strings.HasPrefix(line, "-----") {
				secrets = append(secrets, line)
			}
		}
	}
	if body, err := os.ReadFile(r.modelJournal); err == nil {
		secrets = append(secrets, strings.Split(strings.TrimSpace(string(body)), "\n")...)
	} else if !errors.Is(err, os.ErrNotExist) {
		r.t.Errorf("read the private model key record: %v", err)
	}
	return secrets
}
