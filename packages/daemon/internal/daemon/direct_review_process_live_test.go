//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/relaywire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/control"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type directReviewProcessRig struct {
	t                                                *testing.T
	dsn, project, base, stateDir, proxy, ca          string
	dispatch, envoy, broker                          string
	operatorTokenFile, dispatchTokenFile, configPath string
	home, standin, tmuxPath, tmuxDir, tmuxServer     string
	socket                                           *os.File
	port                                             int
	mu                                               sync.Mutex
	running                                          bool
}

func newDirectReviewProcessRig(t *testing.T, provider func(http.ResponseWriter, *http.Request) bool) *directReviewProcessRig {
	t.Helper()
	const project = "LEGION"
	const tmuxServer = "legion-legion"
	dsn := testdb.Database(t, "legion_direct_review")
	home := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), tmuxServer))
	root := proofCheckoutRoot(t)
	standin, seed, head := rankStandinAndSeed(t, root, t.TempDir())
	gitRoot := filepath.Join(home, "git")
	repository := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(repository), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(repository, "main")...)
	git.Run(repository, "git", "fetch", "--depth=1", seed, "refs/heads/main:refs/heads/main")
	proxy, ca := loopbackGitHub(t, gitRoot, head, provider)
	socket, port := heldSocket(t)
	tmuxDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	r := &directReviewProcessRig{
		t: t, dsn: dsn, project: project, stateDir: testtmp.Dir(t, control.SocketName), proxy: proxy, ca: ca,
		dispatch: directReviewDispatch(t, project), envoy: directReviewEnvoy(t), broker: workflowNATS(t),
		operatorTokenFile: rankWriteFile(t, "operator-token", "direct-review-operator\n"),
		dispatchTokenFile: rankWriteFile(t, "dispatch-token", workflowDispatchToken+"\n"),
		configPath:        filepath.Join(home, "legion.yaml"), home: home, standin: standin,
		tmuxPath: tmuxPath, tmuxDir: tmuxDir, tmuxServer: tmuxServer, socket: socket, port: port,
	}
	t.Cleanup(func() { _ = r.tmuxCommand("kill-server").Run() })
	return r
}

func (r *directReviewProcessRig) tmuxCommand(args ...string) *exec.Cmd {
	cmd := exec.Command(r.tmuxPath, append([]string{"-L", r.tmuxServer}, args...)...)
	cmd.Dir = r.home
	cmd.Env = append(fixtureenv.Isolated(r.home), "TMUX_TMPDIR="+r.home, "TMUX=")
	return cmd
}

func (r *directReviewProcessRig) idlePane(token claim.Token, generation uint64) runtime.Locator {
	t := r.t
	t.Helper()
	cmd := r.tmuxCommand("new-session", "-d", "-P", "-F", "#{window_id} #{pane_id} #{pane_pid}",
		"bash", "-c", "exec -a omp sleep infinity")
	out, err := cmd.CombinedOutput()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) != 3 {
		t.Fatalf("start an idle fixture pane: %v\n%s", err, out)
	}
	pid, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("read the idle pane's PID: %v", err)
	}
	start, err := registry.ProcessStart(pid)
	if err != nil {
		t.Fatalf("read the start of idle pane process %d: %v", pid, err)
	}
	_, ticks, ok := strings.Cut(strings.TrimPrefix(start, "linux:"), ":")
	if !ok {
		t.Fatalf("read the kernel start ticks of idle pane process %d: %q", pid, start)
	}
	return runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: fields[2] + ":" + ticks,
		Tmux: &runtime.TmuxLocator{Window: fields[0], Pane: fields[1], Generation: generation}}
}

func (r *directReviewProcessRig) start(legion string) func() {
	t := r.t
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		t.Fatal("stop the installed daemon before starting its replacement")
	}
	if !filepath.IsAbs(legion) {
		t.Fatalf("installed legion path must be absolute: %q", legion)
	}
	daemon := filepath.Join(filepath.Dir(legion), "legiond")
	if _, err := os.Stat(daemon); err != nil {
		t.Fatalf("find the installed legiond beside %s: %v", legion, err)
	}
	version := strings.Fields(rankRun(t, r.home, legion, "version", "--contracts"))
	if len(version) < 2 || version[0] != "contract" {
		t.Fatalf("read the daemon API contract from %s: %q", legion, version)
	}
	contract, err := strconv.Atoi(version[1])
	if err != nil || contract < 1 {
		t.Fatalf("invalid daemon API contract from %s: %q", legion, version[1])
	}
	wrapper, standinLog := standinOMP(t, r.home, strconv.Itoa(contract), r.standin)
	r.base = fmt.Sprintf("http://127.0.0.1:%d", r.port)
	app := func(role string) string {
		lease := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(lease)
	}
	cfg := fmt.Sprintf(`project: %s
bind: 127.0.0.1
port: %d
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
dispatch_token_broker: true
envoy_url: %q
nats_urls: [%q]
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, r.project, r.port, r.base, r.dsn, r.stateDir, r.operatorTokenFile, r.dispatch, r.dispatchTokenFile,
		r.envoy, r.broker, r.project, wrapper, app("implement"), app("review"))
	if err := os.WriteFile(r.configPath, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write installed daemon configuration: %v", err)
	}
	logs := &syncBuffer{}
	cmd := exec.Command(legion, "start", "--config", r.configPath)
	cmd.Dir = r.home
	cmd.Env = sharedScratchBroker().withDaemonIdentity(archivedDaemonEnv(r.home, r.stateDir, r.tmuxDir, legion, wrapper, r.proxy, r.ca))
	cmd.ExtraFiles = []*os.File{r.socket}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start installed daemon %s: %v", legion, err)
	}
	r.running = true
	exited := make(chan struct{})
	var exit error
	go func() {
		exit = cmd.Wait()
		close(exited)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			stopLegion(t, cmd, exited)
			r.running = false
			if exit != nil {
				t.Errorf("installed daemon %s exited: %v\n%s", legion, exit, logs.String())
			}
		})
	}
	t.Cleanup(stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("installed daemon %s log:\n%s", legion, logs.String())
			if out, err := os.ReadFile(standinLog); err == nil {
				t.Logf("Oh My Pi stand-in stderr:\n%s", out)
			}
		}
	})
	if !testwait.Holds(35*time.Second, 50*time.Millisecond, func() bool {
		select {
		case <-exited:
			t.Fatalf("installed daemon %s exited before readiness: %v\n%s", legion, exit, logs.String())
		default:
		}
		resp, err := pollClient.Get(r.base + "/readyz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("installed daemon %s did not serve /readyz:\n%s", legion, logs.String())
	}
	return stop
}

func directReviewDispatch(t *testing.T, project string) string {
	t.Helper()
	broker := sharedScratchBroker()
	projectPath := "/api/v1/projects/" + project
	projectPathV2 := "/api/v2/projects/" + project
	key := project + "-208"
	return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write := func(body any) {
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("write local Dispatch response to %s %s: %v", r.Method, r.URL.Path, err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/whoami":
			caller, _ := broker.presented(r)
			var project any
			if len(caller.Projects) == 1 {
				project = caller.Projects[0]
			}
			write(map[string]any{"session": caller.Session, "project": project, "owner": caller.Person})
		case "GET " + projectPath + "/legion/daemon":
			write(nil)
		case "PUT " + projectPath + "/controller", "PUT " + projectPathV2 + "/controller":
			var publication struct {
				Session       *string `json:"session"`
				StatusSession *string `json:"status_session"`
				Revision      int64   `json:"revision"`
			}
			if err := json.NewDecoder(r.Body).Decode(&publication); err != nil {
				t.Errorf("read local Dispatch controller publication: %v", err)
				http.Error(w, "invalid controller publication", http.StatusBadRequest)
				return
			}
			write(publication)
		case "GET /api/v1/github/app-installation/" + directReviewRepository,
			"GET /api/v2/repositories/" + directReviewRepository + "/app-installation":
			write(map[string]bool{"installed": true})
		case "GET /api/v1/projects":
			write([]map[string]string{{"key": project, "default_repo": "acme/widgets"}})
		case "GET /api/v1/issues":
			write([]any{})
		case "GET /api/v2/issues":
			write(dispatchtest.Page(r.URL.Query(), []any{}))
		case "GET /api/v1/issues/" + key, "GET /api/v2/issues/" + key:
			write(map[string]any{"key": key, "project": project, "status": "in_progress", "external_links": []any{}})
		case "GET /api/v1/issues/" + key + "/events":
			write([]any{})
		case "GET /api/v2/issues/" + key + "/workflow":
			write(map[string]any{"issue": key, "open": false})
		case "PUT " + projectPath + "/gated-steps", "PUT /api/v1/issues/" + key + "/design-gates":
			w.WriteHeader(http.StatusNoContent)
		case "POST " + projectPath + "/delivery-rank":
			r.URL.Path = "/api/v2/projects/" + project + "/delivery-rank"
			serveFixtureRank(t, w, r, project, nil)
		default:
			if r.Method == http.MethodPut && (strings.HasPrefix(r.URL.Path, "/api/v1/issues/"+key+"/steps/") ||
				strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+key+"/steps/")) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if !servedBootCall(t, w, r, project) {
				t.Errorf("local Dispatch received unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}
	})
}

func directReviewEnvoy(t *testing.T) string {
	t.Helper()
	notices := newNoticeListener()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write := func(body any) { _ = json.NewEncoder(w).Encode(body) }
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/interests/subscribe":
			var req listenerwire.SubscribeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SessionID == "" {
				http.Error(w, "a session ID is required", http.StatusBadRequest)
				return
			}
			if req.Topics == nil {
				req.Topics = []string{}
			}
			write(listenerwire.SubscribeResponse{
				Interest: listenerwire.Interest{SessionID: req.SessionID, MachineID: "test", Dir: req.Dir, Topics: req.Topics},
				Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", Subject: relaywire.DeliverSubject(req.SessionID), StreamID: "stream-1", Gap: new(bool)},
			})
		case "POST /v1/roles/set":
			var req listenerwire.RoleSetRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SessionID == "" || req.Role == "" {
				http.Error(w, "a role and session ID are required", http.StatusBadRequest)
				return
			}
			notices.holds(req.Role, req.SessionID)
			write(listenerwire.Interest{SessionID: req.SessionID, MachineID: "test", Dir: "/tmp", Topics: []string{}})
		case "GET /healthz":
			write(map[string]string{"status": "healthy"})
		default:
			if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sessions/") {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			notices.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestDirectReviewProcessRigSmoke(t *testing.T) {
	t.Parallel()
	legacy := os.Getenv("DIRECT_REVIEW_LEGACY_LEGION")
	candidate := os.Getenv("DIRECT_REVIEW_CANDIDATE_LEGION")
	if legacy == "" && candidate == "" {
		t.Skip("set DIRECT_REVIEW_LEGACY_LEGION and DIRECT_REVIEW_CANDIDATE_LEGION to the installed releases")
	}
	r := newDirectReviewProcessRig(t, nil)
	db, err := pgxpool.New(t.Context(), r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var schemaPresent bool
	const schemaQuery = `select to_regclass('public.claims') is not null`
	if err := db.QueryRow(t.Context(), schemaQuery).Scan(&schemaPresent); err != nil || schemaPresent {
		t.Fatalf("claims schema before either start: present=%t, err=%v", schemaPresent, err)
	}
	stop := r.start(legacy)
	base := r.base
	if err := db.QueryRow(t.Context(), schemaQuery).Scan(&schemaPresent); err != nil || !schemaPresent {
		t.Fatalf("claims schema after starting %s: present=%t, err=%v", legacy, schemaPresent, err)
	}
	t.Logf("%s migrated the claims schema and served %s/readyz", legacy, base)
	stop()
	stop = r.start(candidate)
	defer stop()
	if r.base != base {
		t.Fatalf("after restart the daemon serves %s, want %s", r.base, base)
	}
	t.Logf("%s reopened the migrated database and served %s/readyz", candidate, r.base)
}
