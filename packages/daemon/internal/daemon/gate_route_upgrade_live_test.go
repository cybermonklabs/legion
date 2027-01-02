//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	gateRouteReleaseEnv    = "LEGION_E2E_GATE_ROUTE_RELEASE"
	gateRouteReleaseRef    = "legion-v35.2.2"
	gateRouteReleaseCommit = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7"
	formerGateRoute        = "/legion/v1/gates/register"
)

// TestTheFormerGateRouteIsServedBeforeTheUpgradeAndRefusedAfterItLive boots legion-v35.2.2, a
// release that still served POST /legion/v1/gates/register, with its own Dispatch. The architect it
// launches registers its root's document, and the release answers 200 and records the design gate.
// Dispatch is then upgraded through the release that holds the covered migrations to the candidate,
// and the candidate daemon boots over the same database. The same call is refused with 410
// ROUTE_REMOVED and records nothing.
func TestTheFormerGateRouteIsServedBeforeTheUpgradeAndRefusedAfterItLive(t *testing.T) {
	if os.Getenv(gateRouteReleaseEnv) == "" {
		t.Skip(gateRouteReleaseEnv + " names no build of " + gateRouteReleaseRef +
			"; //packages/daemon/internal/daemon:gate_route_upgrade_live_test supplies one")
	}
	fixtureenv.Live(t)
	release, covered := gateRouteRunfile(t, gateRouteReleaseEnv), gateRouteRunfile(t, coveredMigrationsDispatchEnv)
	t.Setenv(coveredMigrationsDispatchEnv, covered)
	var writer struct{ Ref, Commit string }
	if body, err := os.ReadFile(filepath.Join(release, "writer.json")); err != nil || json.Unmarshal(body, &writer) != nil {
		t.Fatalf("read the identity of the build %s: %v", release, err)
	}
	if writer.Ref != gateRouteReleaseRef || writer.Commit != gateRouteReleaseCommit {
		t.Fatalf("the build %s is %s at %s, want %s at %s", release, writer.Ref, writer.Commit, gateRouteReleaseRef, gateRouteReleaseCommit)
	}
	legion := filepath.Join(release, "legion")
	version, err := exec.Command(legion, "version").Output()
	if err != nil || !strings.Contains(string(version), "commit "+gateRouteReleaseCommit) {
		t.Fatalf("%s version says %q, want commit %s: %v", legion, version, gateRouteReleaseCommit, err)
	}
	entries, err := exec.Command(legion, "version", "--contracts").Output()
	header := strings.Fields(strings.SplitN(string(entries), "\n", 2)[0])
	if err != nil || len(header) != 2 || header[0] != "contract" {
		t.Fatalf("%s version --contracts says %q: %v", legion, entries, err)
	}
	contract, err := strconv.Atoi(header[1])
	if err != nil {
		t.Fatalf("the contract of %s: %v", gateRouteReleaseRef, err)
	}
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatalf("the released daemon runs the tmux runtime: %v", err)
	}

	nats := testnats.InProcessURL(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, binary: filepath.Join(release, "dispatch")})
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = testdb.PlainDatabase(t, "legion_gate_route_upgrade")
	cfg.DispatchURL = board.base
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "The former gate route " + cfg.Project}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": "acme/widgets"}, nil)
	notices := httptest.NewServer(newNoticeListener())
	t.Cleanup(notices.Close)

	work := t.TempDir()
	home := filepath.Join(work, "home")
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	seed := filepath.Join(work, "seed")
	git.Run(work, fixturegit.InitWorkTree(seed, "main")...)
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("The former gate route\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(seed, "git", "add", "README")
	head := git.Run(seed, "git", "commit-tree", git.Run(seed, "git", "write-tree"), "-m", "Seed the former gate route")
	git.Run(seed, "git", "update-ref", "refs/heads/main", head)
	gitRoot := filepath.Join(work, "git")
	widgets := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(widgets), 0o700); err != nil {
		t.Fatal(err)
	}
	git.Run(work, fixturegit.InitBare(widgets, "main")...)
	git.Run(widgets, "git", "fetch", seed, "refs/heads/main:refs/heads/main")
	for _, root := range []string{filepath.Join(home, ".omp"), filepath.Join(home, ".omp", "profiles", "legion")} {
		for _, pkg := range []string{"pi-legion", "pi-envoy"} {
			dir := filepath.Join(root, "plugins", "node_modules", "@sjawhar", pkg)
			if err := os.MkdirAll(filepath.Join(dir, "dist"), 0o700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","legion":{"daemonApiVersion":%d}}`, "@sjawhar/"+pkg, contract)
			if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	omp := filepath.Join(work, "omp")
	if err := testexec.WriteFile(omp, []byte(`#!/bin/sh
root="$HOME/.omp"
[ -n "${OMP_PROFILE:-}" ] && root="$root/profiles/$OMP_PROFILE"
case "$1" in
--version) echo omp/18.18.6; exit 0 ;;
--help) printf '%s\n' '      --resume-in-cwd  Resume in the current working directory'; exit 0 ;;
models) printf '%s\n' LEGION_PLUGIN_LOADED=yes "LEGION_PLUGIN_LOADED_FROM=file://$root/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" LEGION_PLUGIN_ENVOY_INTERFACE=1 LEGION_ENVOY_INTERFACE=1 "LEGION_ENVOY_LOADED_FROM=file://$root/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" LEGION_PROMPT_AGENTS=resolved LEGION_AGENT_MODELS=resolved LEGION_PROMPT_SKILLS=resolved >&2; exit 0 ;;
esac
if [ "$#" -eq 4 ] && [ "$1" = config ] && [ "$2" = get ] && [ "$3" = retry.modelFallback ] && [ "$4" = --json ]; then
  printf '%s\n' '{"key":"retry.modelFallback","value":false,"type":"boolean"}'
  exit 0
fi
while read -r _; do :; done
`), 0o700); err != nil {
		t.Fatal(err)
	}
	app := func(role string) string {
		body := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`,
			role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return "printf '%s\\n' " + shellQuote(body)
	}
	file, err := json.Marshal(map[string]any{
		"project": cfg.Project, "bind": "127.0.0.1", "port": cfg.Port, "daemon_url": cfg.DaemonURL,
		"postgres_dsn": cfg.PostgresDSN, "state_dir": cfg.StateDir, "operator_token_file": cfg.OperatorTokenFile,
		"dispatch_url": cfg.DispatchURL, "dispatch_token_file": cfg.DispatchTokenFile,
		"dispatch_token_broker": true, "envoy_url": notices.URL, "nats_urls": cfg.NatsURLs, "admission_cap": 4,
		"projects": map[string]any{cfg.Project: map[string]any{}}, "runtime": "tmux",
		"github_apps": map[string]any{"implement": map[string]any{"app_id": "1", "token_command": app("implement")},
			"review": map[string]any{"app_id": "2", "token_command": app("review")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(work, "legion.yaml")
	if err := os.WriteFile(configFile, file, 0o600); err != nil {
		t.Fatal(err)
	}
	proxy, ca := loopbackGitHub(t, gitRoot, head, nil)
	env := append(fixtureenv.Isolated(home),
		"PATH="+strings.Join([]string{workerbin.LauncherDir(cfg.StateDir), tmuxOnlyDir(t, tmuxPath), release, os.Getenv("PATH")}, string(os.PathListSeparator)),
		"HOME="+home, "TMUX_TMPDIR="+cfg.StateDir, "TMUX=", "OMP_PROFILE=", "PI_PROFILE=", liveOmpPathEnv+"="+omp, "LEGION_LISTEN_FD=3",
		"HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "ALL_PROXY=", "https_proxy="+proxy, "http_proxy=", "all_proxy=",
		"NO_PROXY=127.0.0.0/8,localhost,::1", "no_proxy=", "SSL_CERT_FILE="+ca, "GIT_SSL_CAINFO="+ca)
	if gh := os.Getenv(toolEnv("gh")); gh != "" {
		env = append(env, toolEnv("gh")+"="+gh)
	} else if gh, err := exec.LookPath("gh"); err == nil {
		env = append(env, toolEnv("gh")+"="+gh)
	}
	env = sharedScratchBroker().withDaemonIdentity(env)
	socket := takeHeldSocket(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
	logs := &syncBuffer{}
	start := exec.Command(legion, "start", "--config", configFile)
	start.Dir, start.Env, start.ExtraFiles = home, env, []*os.File{socket}
	start.Stdout, start.Stderr = logs, logs
	if err := start.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = start.Wait(); close(exited) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		stopLegion(t, start, exited)
		kill := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(cfg.Project), "kill-server")
		kill.Env = append(fixtureenv.Isolated(home), "TMUX_TMPDIR="+cfg.StateDir)
		_ = kill.Run()
	}
	t.Cleanup(stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of %s:\n%s", gateRouteReleaseRef, logs.String())
		}
	})
	earlier := &daemon{t: t, cfg: cfg, base: cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(2*time.Minute, 200*time.Millisecond, func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		resp, err := earlier.client.Get(cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var health api.Health
		return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&health) == nil && health.Project == project
	}) {
		t.Fatalf("%s did not serve project %s within 2m", gateRouteReleaseRef, project)
	}
	select {
	case <-exited:
		t.Fatalf("%s exited before it served", gateRouteReleaseRef)
	default:
	}

	key := createBlockersIssue(t, board.base, cfg.Project, "Register the design gate before the upgrade", "", nil)
	artifact := dispatchPrimaryArtifact(t, board.base, key)
	setDispatchStatus(t, board.base, key, "todo")
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	bootFile := filepath.Join(runtime.SecretsDir(cfg.StateDir), string(architect))
	var boot []byte
	testwait.Eventually(t, gateRouteReleaseRef+" to launch the architect of "+key, func() bool {
		boot, err = os.ReadFile(bootFile)
		return err == nil && len(strings.TrimSpace(string(boot))) != 0
	})
	session := "ses_" + string(architect)
	status, body := earlier.request(http.MethodPost, "/legion/v1/claims/register", map[string]any{
		"bootToken": strings.TrimSpace(string(boot)), "sessionId": session, "ompSessionFile": filepath.Join(cfg.StateDir, session+".jsonl"),
		"agentId": "agent-" + session, "pluginContract": contract,
	}, false)
	var registered struct {
		Secret string `json:"secret"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil || registered.Secret == "" {
		t.Fatalf("%s refused the registration of the architect of %s: %d %s", gateRouteReleaseRef, key, status, body)
	}
	status, body = earlier.request(http.MethodPost, "/legion/v1/grants",
		map[string]any{"sessionId": session, "secret": registered.Secret, "tree": key, "issue": key}, false)
	var granted struct {
		GrantID string `json:"grantId"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
		t.Fatalf("%s refused the grant of the architect of %s: %d %s", gateRouteReleaseRef, key, status, body)
	}
	call := map[string]any{"grantId": granted.GrantID, "issue": key, "artifactId": artifact, "version": 1}
	status, body = earlier.request(http.MethodPost, formerGateRoute, call, false)
	if status != http.StatusOK {
		t.Fatalf("before the upgrade, %s answered POST %s = %d, want 200: %s", gateRouteReleaseRef, formerGateRoute, status, body)
	}
	pool, err := pgx.Connect(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close(context.Background()) })
	recorded := func() (string, int) {
		t.Helper()
		var gates string
		var facts int
		if err := pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(g) order by g.step)::text, '[]')
			from design_gates g where g.issue = $1`, key).Scan(&gates); err != nil {
			t.Fatalf("read the design gates of %s: %v", key, err)
		}
		if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where event_id like $1`, "gate:"+key+":%").Scan(&facts); err != nil {
			t.Fatalf("read the registrations of %s: %v", key, err)
		}
		return gates, facts
	}
	gates, facts := recorded()
	if !strings.Contains(gates, artifact) || facts != 1 {
		t.Fatalf("after its 200, %s recorded the design gates %s and %d registrations of %s, want the gate of %s and one registration",
			gateRouteReleaseRef, gates, facts, key, artifact)
	}
	stop()
	if !board.stop() {
		t.Fatalf("the Dispatch of %s did not stop", gateRouteReleaseRef)
	}
	board.binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	runCoveredRelease(t, board)
	board.start()

	rebindHeldPorts(t, &cfg)
	candidate := fakeRuntime(fake.NewRuntime(), &built{})
	candidate.workflowTokens = &workflowTokenRecorder{}
	upgraded := startDaemon(t, cfg, candidate)
	gates, facts = recorded()
	status, body = upgraded.request(http.MethodPost, formerGateRoute, call, false)
	if status != http.StatusGone {
		t.Fatalf("after the upgrade to the candidate, POST %s = %d, want 410 ROUTE_REMOVED: %s", formerGateRoute, status, body)
	}
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != "ROUTE_REMOVED" {
		t.Fatalf("after the upgrade to the candidate, POST %s answered %s, want code ROUTE_REMOVED: %v", formerGateRoute, body, err)
	}
	if after, afterFacts := recorded(); after != gates || afterFacts != facts {
		t.Fatalf("the candidate's refusal changed the design gates of %s from %s to %s and its registrations from %d to %d",
			key, gates, after, facts, afterFacts)
	}
}

func gateRouteRunfile(t *testing.T, variable string) string {
	t.Helper()
	value := os.Getenv(variable)
	if value != "" && !filepath.IsAbs(value) && os.Getenv("TEST_SRCDIR") != "" {
		value = filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(value))
	}
	if value == "" || !filepath.IsAbs(value) {
		t.Fatalf("%s must name a build by its absolute path or a Bazel runfile, not %q", variable, value)
	}
	if _, err := os.Stat(value); err != nil {
		t.Fatalf("%s names %s: %v", variable, value, err)
	}
	return value
}
