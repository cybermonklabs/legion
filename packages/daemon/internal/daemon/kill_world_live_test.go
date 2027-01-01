//go:build e2e && linux

package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	kuberuntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type killWorldDaemon struct {
	Config config.Config
	GitHub string
	Legion string
	Agent  []string
	NewWay bool
}

//nolint:paralleltest // it is the daemon's own process and exits the test binary.
func TestKillWorldDaemonProcess(t *testing.T) {
	path := os.Getenv(killWorldVariable)
	if path == "" {
		return
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var given killWorldDaemon
	if err := json.Unmarshal(body, &given); err != nil {
		t.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	err = run(ctx, given.Config, log, overrides{
		listen: listenOnSharedPort, streamListen: listenOnSharedPort,
		githubAPI: given.GitHub, workflowTokens: idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}},
		probe: func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
			return bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff}, nil
		},
		editSandboxOptions: func(o *sandbox.Options) {
			o.Tools.Legion, o.Agent = given.Legion, given.Agent
			if !given.NewWay {
				o.DispatchURL, o.Dispatch = "", sandbox.DispatchCredential{}
			}
			o.CacheRepositories = func() []ghrepo.Repository { return nil }
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "the daemon ended:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func sharePort(fd uintptr) error {
	return unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
}

func listenOnSharedPort(network, address string) (net.Listener, error) {
	shared := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var refused error
		return errors.Join(raw.Control(func(fd uintptr) { refused = sharePort(fd) }), refused)
	}}
	return shared.Listen(context.Background(), network, address)
}

func keepPort(t *testing.T) int {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if err := errors.Join(sharePort(uintptr(fd)), unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})); err != nil {
		t.Fatal(err)
	}
	name, err := unix.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return name.(*unix.SockaddrInet4).Port
}

type killWorld struct {
	*personHandoverRig
	kube   *issueSandboxAPI
	agents *idleRigAgents
	dirs   *idleRigPods
	legion string
	given  string
	key    string
	spec   string
	pod    string
	disk   string
	front  net.Listener

	sessions string
	way      *killWorldNewWay
	listener *idleRigListener

	process *exec.Cmd
	exited  chan struct{}

	mu      sync.Mutex
	running *killWorldPod
	pods    []*killWorldPod
	watched []string
	begun   []killWorldBegin
	hold    *killWorldHold
	waiting sync.WaitGroup
}

func newKillWorld(t *testing.T, ways ...func(*killWorld)) *killWorld {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close() })
	board := scratchDispatchOptions{natsURL: testnats.URL(t), env: []string{"DISPATCH_PROOF_ORIGINS=http://" + front.Addr().String()}}
	w := &killWorld{front: front, personHandoverRig: newPersonHandoverRigOn(t, board, 1), kube: newIssueSandboxAPI(), disk: t.TempDir()}
	t.Cleanup(func() {
		if err := rolefile.RemoveTree(w.disk); err != nil {
			t.Error(err)
		}
	})
	w.legion = buildProofLegion(t, root, t.TempDir())
	if _, err := w.pool.Exec(t.Context(), killWorldSessionTables); err != nil {
		t.Fatal(err)
	}
	w.agents = newIdleRigAgents(t, w.pool)
	w.agents.plan.KeepsUnsent = true
	agents := httptest.NewServer(http.HandlerFunc(w.serveAgents))
	t.Cleanup(agents.Close)
	w.agents.url = agents.URL
	w.dirs = newIdleRigPods(t, nil, ompsessions.Database{}, nil)
	cluster := httptest.NewServer(http.HandlerFunc(w.serveCluster))
	t.Cleanup(cluster.Close)
	w.kube.url = cluster.URL
	w.kube.silentEviction = os.Getenv("KILLTEST_EVICTION") == "silent"
	w.kube.onPodReady, w.kube.onPodGone, w.kube.onSecret = w.podReady, w.podGone, w.secretWritten

	w.cfg.Port, w.cfg.WorkerStreamPort = keepPort(t), keepPort(t)
	w.cfg.DaemonURL = "http://127.0.0.1:" + strconv.Itoa(w.cfg.Port)
	w.listener = startIdleRigListener(t, w.cfg.NatsURLs[0], "killworld")
	w.cfg.EnvoyURL = w.listener.url
	w.cfg.Linger, w.cfg.WorkerStopTimeout = idleRigLinger, idleRigStopGrace
	w.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Kubeconfig: writeKubeconfig(t, w.kube.url, "test"),
		Namespace:  sandboxNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
		SessionStore: ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: killWorldSessionSecret},
	}}
	sessions, err := url.Parse(w.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	query := sessions.Query()
	query.Del("pool_max_conns")
	sessions.RawQuery = query.Encode()
	w.sessions = sessions.String()
	w.putProviders(map[string]string{killWorldSessionSecret: w.sessions})
	for _, way := range ways {
		way(w)
	}
	tools := t.TempDir()
	given, err := json.Marshal(killWorldDaemon{Config: w.cfg, GitHub: w.github, NewWay: w.way != nil,
		Legion: killWorldAgent(t, idleRigLegionTool(t, tools, w.agents.url)), Agent: idleRigAgentTool(t, tools)})
	if err != nil {
		t.Fatal(err)
	}
	w.given = filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(w.given, given, 0o600); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DisableKeepAlives: true}
	w.d = &daemon{t: t, cfg: w.cfg, transport: transport, client: &http.Client{Transport: transport}, base: w.cfg.DaemonURL}
	w.d.stopped.Store(true)

	issue := w.create(asPerson, "One agent, started by a launcher", map[string]any{"labels": []string{"legion"}})
	w.key, w.spec = issue.Key, issue.PrimaryArtifactID
	w.pod = sandbox.SandboxName(w.architectToken(w.key))
	t.Cleanup(func() {
		w.podGone(w.pod)
		w.awaitLaunchers()
	})
	w.kube.run(t)
	t.Cleanup(w.killDaemon)
	return w
}

func (w *killWorld) putProviders(values map[string]string) {
	w.t.Helper()
	project, err := claim.ProjectToken(w.cfg.Project)
	if err != nil {
		w.t.Fatal(err)
	}
	data := map[string]any{}
	for name, value := range values {
		data[name] = base64.StdEncoding.EncodeToString([]byte(value))
	}
	w.kube.putLocked("secrets", sandbox.ProvidersSecretName(project), map[string]any{
		"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": sandbox.ProvidersSecretName(project), "namespace": sandboxNamespace},
		"data": data,
	})
}

func (w *killWorld) serveCluster(answer http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") == kuberuntime.ContentTypeProtobuf {
		if err := readAsJSON(r); err != nil {
			w.t.Errorf("read %s %s: %v", r.Method, r.URL.Path, err)
			http.Error(answer, err.Error(), http.StatusBadRequest)
			return
		}
	}
	var object map[string]any
	switch {
	case strings.HasSuffix(r.URL.Path, "/customresourcedefinitions/"+agentSandbox.CRD):
		object = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
			"metadata": map[string]any{"name": agentSandbox.CRD},
			"spec":     map[string]any{"versions": []any{map[string]any{"name": "v1beta1", "served": true}}}}
	case strings.HasSuffix(r.URL.Path, "/deployments/"+agentSandbox.ControllerName):
		object = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"name": agentSandbox.ControllerName, "namespace": agentSandbox.ControllerNamespace},
			"status":   map[string]any{"availableReplicas": 1}}
	default:
		w.kube.ServeHTTP(answer, r)
		return
	}
	writeIdleRigJSON(answer, object)
}

func readAsJSON(r *http.Request) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	object, kind, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
	if err != nil {
		return err
	}
	object.GetObjectKind().SetGroupVersionKind(*kind)
	plain, err := json.Marshal(object)
	if err != nil {
		return err
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(plain)), int64(len(plain))
	r.Header.Set("Content-Type", kuberuntime.ContentTypeJSON)
	return nil
}

func (w *killWorld) startDaemon() {
	t := w.t
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	w.process = exec.Command(self, "-test.run=^TestKillWorldDaemonProcess$", "-test.count=1", "-test.timeout=0")
	w.process.Env = append(sharedScratchBroker().withDaemonIdentity(os.Environ()), killWorldVariable+"="+w.given,
		killWorldSessionSecret+"="+w.sessions)
	w.process.Stdout, w.process.Stderr = w.logs, w.logs
	if err := w.process.Start(); err != nil {
		t.Fatal(err)
	}
	process, exited := w.process, make(chan struct{})
	w.exited = exited
	go func() {
		_ = process.Wait()
		close(exited)
	}()
	if !testwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool {
		select {
		case <-exited:
			t.Fatalf("the daemon's process ended before it answered: %v\n%s", process.ProcessState, w.logs.String())
		default:
		}
		response, err := w.d.client.Get(w.cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		defer func() { _ = response.Body.Close() }()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the daemon's process %d did not answer /healthz", process.Process.Pid)
	}
	t.Logf("the daemon runs as process %d", process.Process.Pid)
}

func (w *killWorld) killDaemon() {
	if w.process == nil {
		return
	}
	_ = w.process.Process.Kill()
	<-w.exited
	w.t.Logf("the daemon's process %d is gone: %v", w.process.Process.Pid, w.process.ProcessState)
	w.process = nil
	for _, port := range []int{w.cfg.Port, w.cfg.WorkerStreamPort} {
		if conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			_ = conn.Close()
			w.t.Errorf("port %d still answers after the daemon's death", port)
		}
	}
}

const killWorldSessionSecret = "SESSION_DSN"

const killWorldSessionTables = `create table omp_session_files (path text primary key, content text not null default '', mtime_ms bigint not null,
		title text, title_source text, title_updated_at text, byte_len bigint);
	create table omp_session_files_parts (path text not null, start_offset bigint not null, content text not null, primary key (path, start_offset))`

type killWorldSeen struct {
	Pod        string
	Starts     int
	Launcher   string
	Processes  string
	Session    string
	Generation uint64
	Agents     int
}

func (w *killWorld) see(role claim.Role) killWorldSeen {
	w.t.Helper()
	seen := killWorldSeen{Agents: w.agents.role(w.key, string(role)).Registered}
	w.mu.Lock()
	if p := w.running; p != nil && p.launcher != nil {
		var agent []string
		seen.Launcher, agent = podProcesses(p.launcher.Process.Pid, role)
		seen.Pod, seen.Starts, seen.Processes = p.uid, p.starts, strings.Join(agent, " ")
	}
	w.mu.Unlock()
	if held, ok := w.held(role); ok {
		seen.Session, seen.Generation = held.Session, held.Generation
	}
	return seen
}

func (w *killWorld) held(role claim.Role) (api.OperatorClaim, bool) {
	w.t.Helper()
	token := w.roleToken(w.key, role)
	for _, held := range w.d.claims() {
		if held.Token == token {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

func (w *killWorld) awaitAgent(role claim.Role, what string, is func(api.OperatorClaim) bool) killWorldSeen {
	w.t.Helper()
	var seen killWorldSeen
	var since time.Time
	if !testwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool {
		seen = w.see(role)
		held, _ := w.held(role)
		if held.State == string(api.ClaimFailedToStart) {
			w.t.Fatalf("the daemon gave the %s up: %s; the launchers say:\n%s", role, held.LastDeathCause, w.dirs.log())
		}
		if seen.Processes == "" || seen.Agents == 0 || held.LastReady == nil || held.Session != w.agents.role(w.key, string(role)).Session || !is(held) {
			since = time.Time{}
			return false
		}
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) > 2*idleRigActivityPeriod
	}) {
		held, _ := w.held(role)
		w.t.Fatalf("the agent of the %s never came to be %s: %+v, claim %+v", role, what, seen, held)
	}
	return seen
}

func (w *killWorld) awaitIdleAgent(role claim.Role) killWorldSeen {
	w.t.Helper()
	return w.awaitAgent(role, "ready and idle after its first turn", func(held api.OperatorClaim) bool { return !held.InTurn && held.LastTurnEnd != nil })
}

func (w *killWorld) staysAs(role claim.Role, before killWorldSeen) {
	w.t.Helper()
	time.Sleep(10 * time.Second)
	if after := w.see(role); after != before {
		w.t.Fatalf("10 s later the world holds %+v; want %+v, the same launcher with the same agent", after, before)
	}
}

func (w *killWorld) reportedAt(role claim.Role) time.Time {
	w.t.Helper()
	var at time.Time
	if err := w.pool.QueryRow(w.t.Context(), `select coalesce(activity_at, 'epoch') from claims where token = $1`, string(w.roleToken(w.key, role))).Scan(&at); err != nil {
		w.t.Fatal(err)
	}
	return at
}

func (w *killWorld) tell() {
	w.t.Helper()
	if !w.t.Failed() && !testing.Verbose() {
		return
	}
	w.t.Logf("the launchers' log:\n%s", w.dirs.log())
	w.t.Logf("the daemon's log:\n%s", w.logs.String())
	w.kube.mu.Lock()
	defer w.kube.mu.Unlock()
	w.t.Logf("the cluster was asked for %q, which it does not serve", w.kube.unexpected)
}

func TestAKilledDaemonComesBackToTheSameLauncher(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t)
	t.Cleanup(w.tell)
	w.startDaemon()
	setDispatchStatus(t, w.baseURL, w.key, "todo")
	before := w.awaitIdleAgent(claim.RoleArchitect)
	t.Logf("before the daemon's death: %+v", before)
	if before.Starts != 1 {
		t.Fatalf("the world saw %+v; want one start of the launcher", before)
	}

	w.killDaemon()
	time.Sleep(3 * time.Second)
	w.startDaemon()
	if after := w.awaitIdleAgent(claim.RoleArchitect); after != before {
		t.Fatalf("after the daemon's death the world holds %+v; want %+v, the same launcher with the same agent", after, before)
	}
	w.staysAs(claim.RoleArchitect, before)

	setDispatchStatus(t, w.baseURL, w.key, "backlog")
	var left []string
	if !testwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool {
		var gone bool
		left, gone = w.leftWhenThePodWent()
		return gone
	}) {
		t.Fatal("the daemon that came back did not take the pod down")
	}
	if len(left) > 0 {
		t.Fatalf("when the pod went, %v still ran below its launcher; want none, the agent %s stopped through it", left, before.Processes)
	}
	t.Logf("the daemon that came back stopped the agent %s through the launcher %s that it found, and then took the pod down", before.Processes, before.Launcher)
}

func (w *killWorld) awaitNewAgent(before killWorldSeen) killWorldSeen {
	w.t.Helper()
	after := w.awaitAgent(claim.RoleArchitect, "another one than "+before.Processes, func(held api.OperatorClaim) bool {
		return held.Generation > before.Generation && !held.InTurn && held.LastTurnEnd != nil
	})
	if after.Pod != before.Pod || after.Processes == before.Processes || after.Agents != before.Agents+1 || after.Session != before.Session {
		w.t.Fatalf("the world holds %+v, before %+v; want one more agent, in the same pod and with the same session", after, before)
	}
	return after
}

func TestAnAgentThatEndedStartsASecondTimeInItsPod(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t)
	t.Cleanup(w.tell)
	w.startDaemon()
	setDispatchStatus(t, w.baseURL, w.key, "todo")
	before := w.awaitIdleAgent(claim.RoleArchitect)
	t.Logf("before the agent's end: %+v", before)
	agent := strings.Fields(before.Processes)
	if len(agent) != 3 {
		t.Fatalf("the agent's processes are %v; want role-init, the agent and the child that it leaves", agent)
	}
	w.watch(append([]string{before.Launcher}, agent...))

	w.kill(agent[1])
	after := w.awaitNewAgent(before)
	t.Logf("after the agent's end: %+v", after)
	if after.Starts != before.Starts || after.Launcher != before.Launcher {
		t.Fatalf("after the agent's end the world holds %+v, before %+v; want the same launcher", after, before)
	}
	if old := w.oldWhenItBegan(claim.RoleArchitect, after.Generation); !slices.Equal(old, []string{before.Launcher}) {
		t.Fatalf("as generation %d began, %v of %+v were alive; want the launcher alone", after.Generation, old, before)
	}
	w.staysAs(claim.RoleArchitect, after)
}

func TestALauncherThatDiedComesBackWithANewAgent(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t)
	t.Cleanup(w.tell)
	w.startDaemon()
	setDispatchStatus(t, w.baseURL, w.key, "todo")
	before := w.awaitIdleAgent(claim.RoleArchitect)
	t.Logf("before the launcher's death: %+v", before)
	w.watch(append([]string{before.Launcher}, strings.Fields(before.Processes)...))

	w.kill(before.Launcher)
	after := w.awaitNewAgent(before)
	t.Logf("after the launcher's death: %+v", after)
	if after.Starts != before.Starts+1 || after.Launcher == before.Launcher {
		t.Fatalf("after the launcher's death the world holds %+v, before %+v; want a new launcher", after, before)
	}
	if launcher, agent := w.oldWhenTheLauncherBegan(), w.oldWhenItBegan(claim.RoleArchitect, after.Generation); len(launcher) > 0 || len(agent) > 0 {
		t.Fatalf("as the new launcher began, %v of %+v were alive, and as generation %d began, %v; want none", launcher, before, after.Generation, agent)
	}
	w.staysAs(claim.RoleArchitect, after)
}

func TestADaemonKilledInsideATurnComesBackToTheTurn(t *testing.T) {
	t.Parallel()
	for name, endsWithoutTheDaemon := range map[string]bool{"the turn ends after it came back": false, "the turn ends before it comes back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newKillWorld(t)
			t.Cleanup(w.tell)
			w.agents.setPlan(w.key, string(claim.RoleArchitect), idleRigPlan{StayInTurn: true, KeepsUnsent: true})
			w.startDaemon()
			setDispatchStatus(t, w.baseURL, w.key, "todo")
			inTurn := func(held api.OperatorClaim) bool { return held.InTurn }
			before := w.awaitAgent(claim.RoleArchitect, "inside its first turn", inTurn)
			prompts := len(w.agents.prompts(w.key, string(claim.RoleArchitect)))
			t.Logf("inside the turn: %+v after %d prompts", before, prompts)

			w.killDaemon()
			if endsWithoutTheDaemon {
				w.agents.setPlan(w.key, string(claim.RoleArchitect), idleRigPlan{KeepsUnsent: true})
			}
			time.Sleep(3 * time.Second)
			w.startDaemon()
			if !endsWithoutTheDaemon {
				if after := w.awaitAgent(claim.RoleArchitect, "inside its turn again", inTurn); after != before {
					t.Fatalf("after the daemon's death the world holds %+v; want %+v", after, before)
				}
				w.staysAs(claim.RoleArchitect, before)
				w.agents.setPlan(w.key, string(claim.RoleArchitect), idleRigPlan{KeepsUnsent: true})
			}
			if after := w.awaitIdleAgent(claim.RoleArchitect); after != before {
				t.Fatalf("after the turn's end the world holds %+v; want %+v", after, before)
			}
			w.staysAs(claim.RoleArchitect, before)
			if all := w.agents.prompts(w.key, string(claim.RoleArchitect)); prompts != 1 || len(all) != prompts {
				t.Fatalf("the agent took %d prompts inside the turn and then %+v; want the one, once", prompts, all)
			}
		})
	}
}

func TestAReportLostWithTheDaemonGoesAgain(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t)
	t.Cleanup(w.tell)
	hold := w.holdTurnEnd()
	w.startDaemon()
	setDispatchStatus(t, w.baseURL, w.key, "todo")
	select {
	case <-hold.reached:
	case <-time.After(2 * time.Minute):
		t.Fatal("the agent never came to the end of its first turn")
	}
	before := w.awaitIdleAgent(claim.RoleArchitect)
	t.Logf("after the turn and before its report: %+v", before)

	w.killDaemon()
	close(hold.release)
	time.Sleep(3 * time.Second)
	if lost := "the report of " + before.Session + " is lost and goes again"; !strings.Contains(w.dirs.log(), lost) {
		t.Fatalf("the agent never said %q, so no report was lost", lost)
	}
	back := time.Now()
	w.startDaemon()
	if after := w.awaitIdleAgent(claim.RoleArchitect); after != before {
		t.Fatalf("after the lost report the world holds %+v; want %+v", after, before)
	}
	w.staysAs(claim.RoleArchitect, before)
	if at := w.reportedAt(claim.RoleArchitect); at.Before(back) {
		t.Fatalf("the last report is of %s; want one after %s, when the daemon came back", at, back)
	}
	if all := w.agents.prompts(w.key, string(claim.RoleArchitect)); len(all) != 1 {
		t.Fatalf("the agent took the prompts %+v; want the one, once", all)
	}
}
