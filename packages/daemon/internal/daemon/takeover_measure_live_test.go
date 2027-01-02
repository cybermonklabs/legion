//go:build e2e

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

type takeoverSize struct {
	name                        string
	live, done, cap             int
	planned, kill, control      int
	settle, launchWait, runWait time.Duration
	delayMethod, delayPath      string
	delay                       time.Duration
	history                     bool
	dumpBoot                    bool
}

func parseTakeoverPlan(t *testing.T, plan string) []takeoverSize {
	t.Helper()
	var sizes []takeoverSize
	for _, part := range strings.Split(plan, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, rest, _ := strings.Cut(part, ":")
		s := takeoverSize{name: name, settle: 30 * time.Second, launchWait: 20 * time.Minute, runWait: 10 * time.Minute,
			delayMethod: http.MethodGet, delayPath: "^/api/v2/issues$", delay: 8 * time.Second, history: true}
		for _, kv := range strings.Split(rest, ",") {
			key, value, _ := strings.Cut(strings.TrimSpace(kv), "=")
			number, _ := strconv.Atoi(value)
			duration, _ := time.ParseDuration(value)
			switch key {
			case "live":
				s.live = number
			case "done":
				s.done = number
			case "cap":
				s.cap = number
			case "planned":
				s.planned = number
			case "kill":
				s.kill = number
			case "control":
				s.control = number
			case "settle":
				s.settle = duration
			case "launchwait":
				s.launchWait = duration
			case "runwait":
				s.runWait = duration
			case "delay":
				s.delay = duration
			case "delaypath":
				s.delayPath = value
			case "delaymethod":
				s.delayMethod = value
			case "history":
				s.history = value != "0"
			case "dump":
				s.dumpBoot = value == "1"
			case "":
			default:
				t.Fatalf("TAKEOVER_PLAN: unknown key %q in %q", key, part)
			}
		}
		sizes = append(sizes, s)
	}
	return sizes
}

type takeoverCall struct {
	Start, End time.Time
	Method     string
	Path       string
	Query      string
	Key        string
	Status     int
	Delayed    time.Duration
}

type takeoverProxy struct {
	mu      sync.Mutex
	target  *url.URL
	calls   []takeoverCall
	url     string
	armed   *regexp.Regexp
	method  string
	delay   time.Duration
	armedAt time.Time
}

type takeoverStatus struct {
	http.ResponseWriter
	status int
}

func (s *takeoverStatus) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *takeoverStatus) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func newTakeoverProxy(t *testing.T) *takeoverProxy {
	t.Helper()
	p := &takeoverProxy{}
	reverse := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		p.mu.Lock()
		to := p.target
		p.mu.Unlock()
		r.SetURL(to)
	}, FlushInterval: -1}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := takeoverCall{Start: time.Now(), Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Key: r.Header.Get("Idempotency-Key")}
		if d := p.take(r); d > 0 {
			c.Delayed = d
			select {
			case <-time.After(d):
			case <-r.Context().Done():
			}
		}
		recorder := &takeoverStatus{ResponseWriter: w, status: http.StatusOK}
		reverse.ServeHTTP(recorder, r)
		c.Status, c.End = recorder.status, time.Now()
		p.mu.Lock()
		p.calls = append(p.calls, c)
		p.mu.Unlock()
	}))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

func (p *takeoverProxy) arm(method, path string, delay time.Duration, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed, p.method, p.delay, p.armedAt = regexp.MustCompile(path), method, delay, at
}

func (p *takeoverProxy) take(r *http.Request) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.armed == nil || r.Method != p.method || !p.armed.MatchString(r.URL.Path) || time.Now().Before(p.armedAt) {
		return 0
	}
	p.armed = nil
	return p.delay
}

func (p *takeoverProxy) since(at time.Time) []takeoverCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []takeoverCall
	for _, c := range p.calls {
		if !c.Start.Before(at) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

type takeoverGitHub struct {
	mu    sync.Mutex
	calls []takeoverCall
}

func (g *takeoverGitHub) record(_ http.ResponseWriter, r *http.Request) bool {
	g.mu.Lock()
	g.calls = append(g.calls, takeoverCall{Start: time.Now(), End: time.Now(), Method: r.Method, Path: r.URL.Path})
	g.mu.Unlock()
	return false
}

func (g *takeoverGitHub) since(at time.Time) []takeoverCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []takeoverCall
	for _, c := range g.calls {
		if !c.Start.Before(at) {
			out = append(out, c)
		}
	}
	return out
}

type takeoverEntry struct {
	At     time.Time
	Msg    string
	Fields map[string]any
	Raw    string
}

type takeoverDaemon struct {
	name    string
	cmd     *exec.Cmd
	spawned time.Time
	exited  chan struct{}
	exitAt  time.Time
	exitErr error
	mu      sync.Mutex
	entries []takeoverEntry
}

func (d *takeoverDaemon) snapshot() []takeoverEntry {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.entries)
}

func (d *takeoverDaemon) read(r io.Reader, file io.Writer) {
	reader := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			_, _ = io.WriteString(file, line)
			entry := takeoverEntry{At: time.Now(), Raw: strings.TrimSpace(line)}
			var fields map[string]any
			if json.Unmarshal([]byte(line), &fields) == nil {
				entry.Fields = fields
				if msg, ok := fields["msg"].(string); ok {
					entry.Msg = msg
				}
				if at, ok := fields["time"].(string); ok {
					if parsed, err := time.Parse(time.RFC3339Nano, at); err == nil {
						entry.At = parsed
					}
				}
				entry.Raw = ""
			}
			d.mu.Lock()
			d.entries = append(d.entries, entry)
			d.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

type takeoverWorld struct {
	t                         *testing.T
	root, broker, admin       string
	legion, contract, standin string
	seedRepo, seedSHA         string
	dispatch                  *scratchDispatch
	proxy                     *takeoverProxy
	github                    *takeoverGitHub
	ghProxy, ghCA             string
	tmuxLinkDir, tmuxPath     string
	stats                     *pgxpool.Pool
	js                        jetstream.JetStream
	statsOn                   bool
	evidence                  string
	envoy                     *httptest.Server
}

func (w *takeoverWorld) envoyURL() string {
	if w.envoy == nil {
		w.envoy = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			rw.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(rw, "{}")
		}))
		w.t.Cleanup(w.envoy.Close)
	}
	return w.envoy.URL
}

type takeoverProject struct {
	w                   *takeoverWorld
	size                takeoverSize
	key, token          string
	home, stateDir, cfg string
	dsn                 string
	pool                *pgxpool.Pool
	env                 []string
	socket              *os.File
	base                string
	tmuxServer          string
	wrapper             string
	cur                 *takeoverDaemon
	daemons             int
	liveKeys, doneKeys  []string
	newKeys             []string
	cap                 int
}

func TestTakeoverMeasureLive(t *testing.T) {
	plan := os.Getenv("TAKEOVER_PLAN")
	if plan == "" {
		t.Skip("TAKEOVER_PLAN names the sizes and the runs of the takeover measurement")
	}
	w := &takeoverWorld{t: t, broker: os.Getenv("LEGION_TEST_NATS_URL"), admin: os.Getenv("LEGION_TEST_PG_DSN")}
	if w.broker == "" || w.admin == "" {
		t.Fatal("LEGION_TEST_NATS_URL and LEGION_TEST_PG_DSN must name the Job's NATS and PostgreSQL")
	}
	w.root = proofCheckoutRoot(t)
	w.evidence = os.Getenv("TAKEOVER_EVIDENCE")
	if w.evidence == "" {
		w.evidence = t.TempDir()
	}
	if err := os.MkdirAll(w.evidence, 0o700); err != nil {
		t.Fatal(err)
	}
	sizes := parseTakeoverPlan(t, plan)
	w.build()
	w.services()
	for _, size := range sizes {
		if !t.Run(size.name, func(t *testing.T) { w.measure(t, size) }) {
			w.note("size %s failed", size.name)
		}
	}
}

func (w *takeoverWorld) note(format string, args ...any) {
	fmt.Printf("TAKEOVER-NOTE %s %s\n", time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
}

func (w *takeoverWorld) build() {
	t := w.t
	started := time.Now()
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	rankGo(t, filepath.Join(w.root, "packages/daemon"), nil, "build", "-o", bin+string(os.PathSeparator), "./cmd/legion", "./cmd/legiond")
	w.legion = filepath.Join(bin, "legion")
	w.contract = strings.TrimSpace(rankRun(t, w.root, "bash", "scripts/daemon-contract.sh"))
	w.standin, w.seedRepo, w.seedSHA = rankStandinAndSeed(t, w.root, t.TempDir())
	w.tmuxLinkDir, w.tmuxPath = hosttool.LinkDir(t, "tmux")
	w.note("built legion, legiond and the OMP stand-in in %s; daemon contract %s", time.Since(started).Round(time.Millisecond), w.contract)
}

func (w *takeoverWorld) services() {
	t := w.t
	started := time.Now()
	dispatchLog := evidenceFile(t, filepath.Join(w.evidence, "dispatch.log"))
	w.proxy = newTakeoverProxy(t)
	w.dispatch = startScratchDispatchOn(t, scratchDispatchOptions{root: w.root, natsURL: w.broker, log: dispatchLog,
		env: []string{"DISPATCH_SERVER_URL=" + w.proxy.url}})
	target, err := url.Parse(w.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	w.proxy.mu.Lock()
	w.proxy.target = target
	w.proxy.mu.Unlock()
	w.github = &takeoverGitHub{}
	w.js = workflowJetStream(t, w.broker)
	home := t.TempDir()
	gitRoot := filepath.Join(home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", "--depth=1", w.seedRepo, "refs/heads/main:refs/heads/main")
	w.ghProxy, w.ghCA = loopbackGitHub(t, gitRoot, w.seedSHA, w.github.record)
	pool, err := pgxpool.New(t.Context(), w.admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w.stats = pool
	if _, err := pool.Exec(t.Context(), "create extension if not exists pg_stat_statements"); err != nil {
		w.note("pg_stat_statements is not available, so the PostgreSQL split is not measured: %v", err)
	} else {
		var rows int64
		if err := pool.QueryRow(t.Context(), "select count(*) from pg_stat_statements").Scan(&rows); err != nil {
			w.note("pg_stat_statements does not answer, so the PostgreSQL split is not measured: %v", err)
		} else {
			w.statsOn = true
		}
	}
	w.note("scratch Dispatch at %s behind the timing proxy %s; GitHub stand-in behind %s; services ready in %s; pg_stat_statements %t",
		w.dispatch.base, w.proxy.url, w.ghProxy, time.Since(started).Round(time.Millisecond), w.statsOn)
}

var takeoverClient = &http.Client{Timeout: 2 * time.Minute}

func (w *takeoverWorld) call(method, path string, body any, identity scratchIdentity) (int, []byte, error) {
	if identity == asSession && method != http.MethodGet {
		fields := map[string]any{}
		if body != nil {
			encoded, _ := json.Marshal(body)
			_ = json.Unmarshal(encoded, &fields)
		}
		fields["actor"] = map[string]string{"kind": "session", "id": scratchSession}
		body = fields
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequest(method, w.dispatch.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if identity == asSession {
		request.Header.Set("Authorization", "Bearer "+scratchAgentToken)
	} else {
		request.Header.Set("X-Dispatch-User", "smoke")
	}
	response, err := takeoverClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

func (w *takeoverWorld) createIssue(project, title string, done bool, priority int) (string, error) {
	status, answer, err := w.call(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": personHandoverSpec, "force": true, "labels": []string{"legion"},
	}, asSession)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return "", fmt.Errorf("create %q = %d: %s", title, status, answer)
	}
	var created scratchIssue
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		return "", fmt.Errorf("create %q answered %s", title, answer)
	}
	patch := map[string]any{"status": "todo"}
	if done {
		patch["status"] = "done"
	}
	if priority >= 0 {
		patch["priority"] = priority
	}
	if len(patch) > 0 {
		status, answer, err = w.call(http.MethodPatch, "/api/v1/issues/"+created.Key, patch, asPerson)
		if err != nil {
			return created.Key, err
		}
		if status != http.StatusOK {
			return created.Key, fmt.Errorf("patch %s %v = %d: %s", created.Key, patch, status, answer)
		}
	}
	return created.Key, nil
}

var takeoverWords = []string{"amber", "basalt", "cedar", "delta", "ember", "fjord", "garnet", "harbor", "indigo", "juniper",
	"kelp", "lumen", "marble", "nectar", "onyx", "prism", "quartz", "raven", "sable", "tundra", "umber", "velvet", "willow", "yarrow", "zephyr"}

func takeoverTitle(kind string, n int) string {
	a := takeoverWords[n%len(takeoverWords)]
	b := takeoverWords[(n/len(takeoverWords))%len(takeoverWords)]
	c := takeoverWords[(n/(len(takeoverWords)*len(takeoverWords)))%len(takeoverWords)]
	return fmt.Sprintf("%s %s %s %s work item %d", kind, a, b, c, n)
}

func (w *takeoverWorld) measure(t *testing.T, size takeoverSize) {
	p := &takeoverProject{w: w, size: size, cap: size.cap}
	p.seedDispatch(t)
	p.prepare(t)
	p.firstBoot(t)
	var runs []string
	for range size.control {
		runs = append(runs, "control")
	}
	for i := range max(size.planned, size.kill) {
		if i < size.planned {
			runs = append(runs, "planned")
		}
		if i < size.kill {
			runs = append(runs, "kill")
		}
	}
	for n, kind := range runs {
		if !p.run(t, n+1, kind) {
			w.note("size %s: run %d (%s) ended the size", size.name, n+1, kind)
			break
		}
	}
	p.stop(t, p.cur)
}

func (p *takeoverProject) seedDispatch(t *testing.T) {
	w := p.w
	started := time.Now()
	p.key = strings.ToUpper(p.size.name[:1]) + strings.ToUpper(randomSuffix(t)[:7])
	dispatchCall(t, w.dispatch.base, http.MethodPost, "/api/v2/projects", map[string]any{"key": p.key, "name": "Takeover " + p.size.name}, nil)
	dispatchCall(t, w.dispatch.base, http.MethodPatch, "/api/v2/projects/"+p.key, map[string]string{"default_repository": "acme/widgets"}, nil)
	type job struct {
		n    int
		done bool
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var failures []string
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			for j := range jobs {
				kind := "Live"
				if j.done {
					kind = "Done"
				}
				key, err := w.createIssue(p.key, takeoverTitle(kind, j.n), j.done, -1)
				mu.Lock()
				if err != nil {
					failures = append(failures, err.Error())
				} else if j.done {
					p.doneKeys = append(p.doneKeys, key)
				} else {
					p.liveKeys = append(p.liveKeys, key)
				}
				mu.Unlock()
			}
		})
	}
	for n := range p.size.live {
		jobs <- job{n: n}
	}
	for n := range p.size.done {
		jobs <- job{n: p.size.live + n, done: true}
	}
	close(jobs)
	group.Wait()
	if len(failures) > 0 {
		w.note("size %s: %d of %d Dispatch writes failed; the first: %s", p.size.name, len(failures), p.size.live+p.size.done, failures[0])
	}
	if len(p.liveKeys) == 0 {
		t.Fatalf("size %s: Dispatch holds no live issue of the project", p.size.name)
	}
	w.note("size %s: project %s in Dispatch: %d live issues, %d done issues, written in %s", p.size.name, p.key,
		len(p.liveKeys), len(p.doneKeys), time.Since(started).Round(time.Millisecond))
}

func (p *takeoverProject) prepare(t *testing.T) {
	w := p.w
	p.tmuxServer = "legion-" + strings.ToLower(p.key)
	p.home = testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), p.tmuxServer))
	p.stateDir = filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(p.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p.wrapper, _ = standinOMP(t, p.home, w.contract, w.standin)
	p.dsn = testdb.PlainDatabase(t, "legion_takeover")
	pool, err := pgxpool.New(t.Context(), p.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	p.pool = pool
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	listener := ln.(*net.TCPListener)
	t.Cleanup(func() { _ = listener.Close() })
	p.socket, err = listener.File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.socket.Close() })
	p.base = "http://" + listener.Addr().String()
	p.env = sharedScratchBroker().withDaemonIdentity(archivedDaemonEnv(p.home, p.stateDir, w.tmuxLinkDir, w.legion, p.wrapper, w.ghProxy, w.ghCA))
	t.Cleanup(func() {
		cleanup := exec.Command(w.tmuxPath, "-L", p.tmuxServer, "kill-server")
		cleanup.Env = p.env
		_ = cleanup.Run()
	})
	p.writeConfig(t)
}

func (p *takeoverProject) writeConfig(t *testing.T) {
	w := p.w
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(p.base, "http://"))
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
	}
	operator := writeSecret(t, "operator-token-"+strings.ToLower(p.key), "takeover-operator-"+randomSuffix(t)+randomSuffix(t))
	dispatchToken := writeSecret(t, "dispatch-token-"+strings.ToLower(p.key), w.dispatch.token)
	body := fmt.Sprintf(`project: %s
bind: %s
port: %s
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
dispatch_token_broker: true
envoy_url: %q
nats_urls: [%q]
admission_cap: %d
worker_wakes_per_minute: 0
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, p.key, host, port, p.base, p.dsn, p.stateDir, operator, w.proxy.url, dispatchToken, w.envoyURL(), w.broker,
		p.cap, p.key, p.wrapper, app("implement"), app("review"))
	p.cfg = filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(p.cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (p *takeoverProject) start(t *testing.T) *takeoverDaemon {
	p.daemons++
	d := &takeoverDaemon{name: fmt.Sprintf("%s-%d", p.size.name, p.daemons), exited: make(chan struct{})}
	file, err := os.OpenFile(filepath.Join(p.w.evidence, "daemon-"+d.name+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(p.w.legion, "start", "--config", p.cfg)
	cmd.Dir = p.home
	cmd.Env = p.env
	cmd.ExtraFiles = []*os.File{p.socket}
	cmd.Stdout, cmd.Stderr = writer, writer
	d.spawned = time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	d.cmd = cmd
	go d.read(reader, file)
	go func() {
		d.exitErr = cmd.Wait()
		d.exitAt = time.Now()
		close(d.exited)
	}()
	return d
}

func (p *takeoverProject) stop(t *testing.T, d *takeoverDaemon) {
	if d == nil {
		return
	}
	select {
	case <-d.exited:
		return
	default:
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.exited:
	case <-time.After(60 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.exited
	}
}

func (p *takeoverProject) ready(timeout time.Duration, d *takeoverDaemon) (time.Time, bool) {
	deadline := time.Now().Add(timeout)
	told := time.Now()
	for time.Now().Before(deadline) {
		select {
		case <-d.exited:
			return time.Time{}, false
		default:
		}
		if time.Since(told) > 30*time.Second {
			told = time.Now()
			p.w.note("size %s: %s does not serve yet; its last lines:\n%s", p.size.name, d.name, p.tail(d, 4))
		}
		response, err := pollClient.Get(p.base + "/readyz")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return time.Now(), true
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return time.Time{}, false
}

func (p *takeoverProject) tail(d *takeoverDaemon, n int) string {
	entries := d.snapshot()
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}
	var b strings.Builder
	for _, e := range entries {
		line := e.Raw
		if line == "" {
			encoded, _ := json.Marshal(e.Fields)
			line = string(encoded)
		}
		if len(line) > 600 {
			line = line[:600]
		}
		fmt.Fprintf(&b, "%s %s\n", e.At.UTC().Format(time.RFC3339Nano), line)
	}
	return b.String()
}

type takeoverCounts struct {
	Claims      map[string]int64 `json:"claims"`
	Issues      int64            `json:"issues"`
	LiveIssues  int64            `json:"liveIssues"`
	Outbox      int64            `json:"outbox"`
	OutboxDue   int64            `json:"outboxDue"`
	OutboxKinds map[string]int64 `json:"outboxKinds"`
	Launches    int64            `json:"taskLaunches"`
	Pending     int64            `json:"dispatchPending"`
	AckPending  int64            `json:"dispatchAckPending"`
	Panes       int              `json:"panes"`
	ReadErrors  []string         `json:"readErrors,omitempty"`
}

func (p *takeoverProject) counts(ctx context.Context) takeoverCounts {
	c := takeoverCounts{Claims: map[string]int64{}}
	fail := func(what string, err error) { c.ReadErrors = append(c.ReadErrors, what+": "+err.Error()) }
	rows, err := p.pool.Query(ctx, "select state, count(*) from claims group by 1")
	if err != nil {
		fail("claims", err)
	} else {
		for rows.Next() {
			var state string
			var n int64
			if err := rows.Scan(&state, &n); err == nil {
				c.Claims[state] = n
			}
		}
		rows.Close()
	}
	if err := p.pool.QueryRow(ctx, "select count(*), count(*) filter (where phase <> 'done') from issues").Scan(&c.Issues, &c.LiveIssues); err != nil {
		fail("issues", err)
	}
	if err := p.pool.QueryRow(ctx, "select count(*), count(*) filter (where next_at <= now()) from outbox").Scan(&c.Outbox, &c.OutboxDue); err != nil {
		fail("outbox", err)
	}
	if kinds, err := p.pool.Query(ctx, "select kind, count(*) from outbox group by 1"); err != nil {
		fail("outbox kinds", err)
	} else {
		c.OutboxKinds = map[string]int64{}
		for kinds.Next() {
			var kind string
			var n int64
			if kinds.Scan(&kind, &n) == nil {
				c.OutboxKinds[kind] = n
			}
		}
		kinds.Close()
	}
	if err := p.pool.QueryRow(ctx, "select count(*) from task_agent_launches").Scan(&c.Launches); err != nil {
		fail("task_agent_launches", err)
	}
	if consumer, err := p.w.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-"+p.key+"-dispatch"); err != nil {
		fail("dispatch consumer", err)
	} else if info, err := consumer.Info(ctx); err != nil {
		fail("dispatch consumer info", err)
	} else {
		c.Pending, c.AckPending = int64(info.NumPending), int64(info.NumAckPending)
	}
	list := exec.CommandContext(ctx, p.w.tmuxPath, "-L", p.tmuxServer, "list-panes", "-a", "-F", "#{pane_pid}")
	list.Env = p.env
	if out, err := list.Output(); err != nil {
		fail("tmux panes", err)
	} else {
		c.Panes = len(strings.Fields(string(out)))
	}
	return c
}

func (p *takeoverProject) liveAgents(ctx context.Context) int64 {
	var n int64
	_ = p.pool.QueryRow(ctx, "select count(*) from claims where state in ('ready', 'working', 'idle', 'registered', 'shim_connected')").Scan(&n)
	return n
}

func (p *takeoverProject) firstBoot(t *testing.T) {
	w := p.w
	started := time.Now()
	p.cur = p.start(t)
	at, ok := p.ready(10*time.Minute, p.cur)
	if !ok {
		t.Fatalf("size %s: the first daemon did not serve:\n%s", p.size.name, p.tail(p.cur, 80))
	}
	w.note("size %s: first boot served at %s after its start", p.size.name, at.Sub(started).Round(time.Millisecond))
	target := int64(min(p.size.cap, p.size.live))
	deadline := time.Now().Add(p.size.launchWait)
	var live int64
	for time.Now().Before(deadline) {
		live = p.liveAgents(t.Context())
		if live >= target {
			break
		}
		select {
		case <-p.cur.exited:
			t.Fatalf("size %s: the first daemon exited while it launched:\n%s", p.size.name, p.tail(p.cur, 80))
		case <-time.After(5 * time.Second):
		}
	}
	counts, _ := json.Marshal(p.counts(t.Context()))
	w.note("size %s: %d of %d agents live %s after the first start; counts %s", p.size.name, live, target, time.Since(started).Round(time.Second), counts)
	if p.size.history {
		p.stop(t, p.cur)
		p.seedHistory(t)
		p.cur = p.start(t)
		if _, ok := p.ready(10*time.Minute, p.cur); !ok {
			t.Fatalf("size %s: the daemon did not serve after the history seed:\n%s", p.size.name, p.tail(p.cur, 80))
		}
		counts, _ = json.Marshal(p.counts(t.Context()))
		w.note("size %s: history seeded; counts %s", p.size.name, counts)
	}
}

func (p *takeoverProject) seedHistory(t *testing.T) {
	w := p.w
	ctx := t.Context()
	var issueProject, claimProject string
	if err := p.pool.QueryRow(ctx, "select project from issues limit 1").Scan(&issueProject); err != nil {
		w.note("size %s: no issue row to copy the project from: %v", p.size.name, err)
		return
	}
	if err := p.pool.QueryRow(ctx, "select project from claims limit 1").Scan(&claimProject); err != nil {
		w.note("size %s: no claim row to copy the project from: %v", p.size.name, err)
		return
	}
	tag, err := p.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select k, k, $2, 'done work item', 'done', 1, 'done', lpad(substr(k, strpos(k, '-') + 1), 8, '0'), 0 from unnest($1::text[]) as k
on conflict do nothing`, p.doneKeys, issueProject)
	if err != nil {
		w.note("size %s: the done issues' rows were not written: %v", p.size.name, err)
	} else {
		w.note("size %s: %d done issue rows written", p.size.name, tag.RowsAffected())
	}
	tag, err = p.pool.Exec(ctx, `insert into claims (`+claimColumnsForHistory+`)
select format('legion-%s-%s-%s', $1::text, lower(i.key), r.role), $1::text, i.tree, i.key, r.role, 1, 'ses-hist-' || lower(i.key) || '-' || r.role, '',
	'retired', repeat(md5(i.key || r.role), 28), 0, 0, 0, 0
from issues i cross join unnest(array['architect', 'planner', 'implementer', 'tester', 'reviewer']) as r(role)
where i.phase = 'done'
on conflict do nothing`, claimProject)
	if err != nil {
		w.note("size %s: the retired claims were not written: %v", p.size.name, err)
	} else {
		w.note("size %s: %d retired claims written", p.size.name, tag.RowsAffected())
	}
	_, _ = p.pool.Exec(ctx, "analyze claims")
	_, _ = p.pool.Exec(ctx, "analyze issues")
}

const claimColumnsForHistory = `token, project, tree, issue, role, generation, session, session_file, state, failure,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak`

type takeoverSample struct {
	At        time.Time
	Sums      map[string][2]float64
	HoldA     bool
	HoldB     bool
	Listening bool
	Shims     int
}

func takeoverUnixSockets(path string) (listening bool, connected int) {
	data, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return false, -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[len(fields)-1] != path {
			continue
		}
		switch fields[5] {
		case "01":
			listening = true
		case "03":
			connected++
		}
	}
	return listening, connected
}

func (p *takeoverProject) sample(ctx context.Context, apid, bpid int) takeoverSample {
	s := takeoverSample{At: time.Now(), Sums: map[string][2]float64{}}
	s.Listening, s.Shims = takeoverUnixSockets(filepath.Join(p.stateDir, streamSocket))
	var dispatchDB string
	if u, err := url.Parse(p.w.dispatch.database); err == nil {
		dispatchDB = strings.TrimPrefix(u.Path, "/")
	}
	var daemonDB string
	if u, err := url.Parse(p.dsn); err == nil {
		daemonDB = strings.TrimPrefix(u.Path, "/")
	}
	if p.w.statsOn {
		rows, err := p.w.stats.Query(ctx, `select case when d.datname = $1 then 'daemon' else 'dispatch' end,
  case when s.query ~* 'pg_(try_)?advisory' then 'lock'
       when s.query ~* '^\s*(begin|commit|rollback|set|reset|savepoint|release|show|discard|deallocate)\M' then 'txn'
       when s.query ~* '^\s*(select|with|values|table|fetch)\M' and s.query !~* '\m(insert|update|delete|merge)\M' then 'read'
       else 'write' end,
  sum(s.calls)::float8, sum(s.total_exec_time)::float8
from pg_stat_statements s join pg_database d on d.oid = s.dbid
where d.datname in ($1, $2) group by 1, 2`, daemonDB, dispatchDB)
		if err == nil {
			for rows.Next() {
				var db, class string
				var calls, ms float64
				if rows.Scan(&db, &class, &calls, &ms) == nil {
					s.Sums[db+"/"+class] = [2]float64{calls, ms}
				}
			}
			rows.Close()
		}
	}
	prefix := "legion " + p.key + " boot %"
	rows, err := p.w.stats.Query(ctx, "select application_name from pg_stat_activity where application_name like $1", prefix)
	if err == nil {
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				if apid > 0 && strings.Contains(name, " pid "+strconv.Itoa(apid)+" ") {
					s.HoldA = true
				}
				if bpid > 0 && strings.Contains(name, " pid "+strconv.Itoa(bpid)+" ") {
					s.HoldB = true
				}
			}
		}
		rows.Close()
	}
	return s
}

type takeoverWindow struct {
	From, To       string
	Seconds        float64
	DispatchReads  int
	DispatchReadS  float64
	DispatchWrites int
	DispatchWriteS float64
	DispatchDelayS float64
	GitHubCalls    int
	PG             map[string][2]float64
}

type takeoverRun struct {
	Size        string                `json:"size"`
	Run         int                   `json:"run"`
	Kind        string                `json:"kind"`
	Loss        time.Time             `json:"loss"`
	Marks       map[string]float64    `json:"marks"`
	Order       []string              `json:"order"`
	Windows     []takeoverWindow      `json:"windows"`
	Before      takeoverCounts        `json:"before"`
	After       takeoverCounts        `json:"after"`
	NewIssue    string                `json:"newIssue"`
	NewLines    map[string]float64    `json:"newIssueLines"`
	FirstSend   string                `json:"firstSend"`
	Messages    map[string]int        `json:"messages,omitempty"`
	BootReads   map[string][2]float64 `json:"bootReadsByPath"`
	Failed      string                `json:"failed,omitempty"`
	ShimsBefore int                   `json:"shimsBefore"`
	ShimsMax    int                   `json:"shimsMax"`
}

var takeoverStageOrder = []string{"prompts", "config", "appauth", "store", "launcher", "admission", "outbox", "intake", "api"}

func (p *takeoverProject) run(t *testing.T, n int, kind string) bool {
	w := p.w
	ctx := t.Context()
	a := p.cur
	if _, ok := p.ready(2*time.Minute, a); !ok {
		w.note("size %s run %d: the daemon does not serve before the loss:\n%s", p.size.name, n, p.tail(a, 60))
		return false
	}
	time.Sleep(p.size.settle)
	r := takeoverRun{Size: p.size.name, Run: n, Kind: kind, Marks: map[string]float64{}, NewLines: map[string]float64{}}
	r.Before = p.counts(ctx)
	if w.statsOn {
		_, _ = w.stats.Exec(ctx, "select pg_stat_statements_reset()")
	}
	samples := []takeoverSample{p.sample(ctx, a.cmd.Process.Pid, 0)}
	r.Loss = time.Now()
	signal := syscall.SIGTERM
	if kind == "kill" {
		signal = syscall.SIGKILL
	}
	if err := a.cmd.Process.Signal(signal); err != nil {
		t.Fatalf("signal the daemon: %v", err)
	}
	filed := make(chan string, 1)
	go func() {
		key, err := w.createIssue(p.key, takeoverTitle("Next", 100000+len(p.newKeys)+n), false, 0)
		if err != nil {
			w.note("size %s run %d: the next issue was not filed: %v", p.size.name, n, err)
		}
		filed <- key
	}()
	mark := func(name string, at time.Time) {
		if at.IsZero() {
			return
		}
		if _, ok := r.Marks[name]; !ok {
			r.Marks[name] = at.Sub(r.Loss).Seconds()
		}
	}
	select {
	case <-a.exited:
	case <-time.After(2 * time.Minute):
		w.note("size %s run %d: the old daemon did not exit in 2 minutes after %s; killed", p.size.name, n, signal)
		_ = a.cmd.Process.Kill()
		<-a.exited
	}
	mark("a_exit", a.exitAt)
	if kind == "control" {
		w.proxy.arm(p.size.delayMethod, p.size.delayPath, p.size.delay, time.Now())
	}
	b := p.start(t)
	p.cur = b
	mark("b_spawn", b.spawned)
	newKey := ""
	done := make(chan struct{})
	var sampled sync.WaitGroup
	var sampleMu sync.Mutex
	sampled.Go(func() {
		for {
			s := p.sample(ctx, a.cmd.Process.Pid, b.cmd.Process.Pid)
			sampleMu.Lock()
			samples = append(samples, s)
			sampleMu.Unlock()
			select {
			case <-done:
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	})
	readyAt, ok := p.ready(p.size.runWait, b)
	if !ok {
		close(done)
		sampled.Wait()
		r.Failed = "the new daemon did not serve"
		w.note("size %s run %d: the new daemon did not serve:\n%s", p.size.name, n, p.tail(b, 120))
		p.report(&r, a, b, samples, "")
		return false
	}
	mark("b_ready", readyAt)
	deadline := time.Now().Add(p.size.runWait)
	for time.Now().Before(deadline) {
		if newKey == "" {
			select {
			case newKey = <-filed:
				p.newKeys = append(p.newKeys, newKey)
			default:
			}
		}
		registered := false
		if newKey != "" {
			mentions := takeoverMentions(newKey)
			for _, e := range b.snapshot() {
				if strings.HasPrefix(e.Msg, "api: claim registered") && mentions.MatchString(fmt.Sprint(e.Fields)) {
					registered = true
					break
				}
			}
		}
		sent := false
		for _, c := range w.proxy.since(b.spawned) {
			if strings.HasPrefix(c.Key, "legion-outbox:") {
				sent = true
				break
			}
		}
		if registered && sent {
			break
		}
		select {
		case <-b.exited:
			deadline = time.Now()
		case <-time.After(500 * time.Millisecond):
		}
	}
	time.Sleep(5 * time.Second)
	close(done)
	sampled.Wait()
	r.After = p.counts(ctx)
	p.report(&r, a, b, samples, newKey)
	return true
}

func (p *takeoverProject) report(r *takeoverRun, a, b *takeoverDaemon, samples []takeoverSample, newKey string) {
	w := p.w
	r.NewIssue = newKey
	entries := b.snapshot()
	at := func(name string, t time.Time) {
		if !t.IsZero() {
			if _, ok := r.Marks[name]; !ok {
				r.Marks[name] = t.Sub(r.Loss).Seconds()
			}
		}
	}
	if len(entries) > 0 {
		at("b_first_line", entries[0].At)
	}
	r.Messages = map[string]int{}
	mentions := takeoverMentions(newKey)
	for _, e := range entries {
		switch {
		case e.Msg == "legion workflow boot stage":
			if stage, ok := e.Fields["stage"].(string); ok {
				at("stage_"+stage, e.At)
			}
		case strings.HasPrefix(e.Msg, "daemon: opening the store"):
			at("b_store_open", e.At)
		case e.Msg == "legion daemon took its project's hold":
			at("b_hold", e.At)
		case e.Msg == "legion daemon took the leader epoch of its project":
			at("b_epoch", e.At)
		case e.Msg == "legion daemon started":
			at("b_started", e.At)
		}
		if newKey != "" && (mentions.MatchString(e.Raw) || mentions.MatchString(fmt.Sprint(e.Fields))) {
			key := e.Msg
			if key == "" {
				key = e.Raw
				if len(key) > 120 {
					key = key[:120]
				}
			}
			if _, ok := r.NewLines[key]; !ok {
				r.NewLines[key] = e.At.Sub(r.Loss).Seconds()
			}
		}
		msg := e.Msg
		if msg == "" {
			msg = "(text) " + e.Raw
		}
		if len(msg) > 140 {
			msg = msg[:140]
		}
		r.Messages[msg]++
	}
	aEntries := a.snapshot()
	for _, e := range aEntries {
		if e.At.Before(r.Loss) {
			continue
		}
		if e.Msg == "legion daemon stopped" {
			at("a_stopped_line", e.At)
		}
		at("a_last_line", e.At)
	}
	shimsBefore := 0
	if len(samples) > 0 {
		shimsBefore = samples[0].Shims
	}
	r.ShimsBefore = shimsBefore
	for i, s := range samples {
		if i > 0 && samples[i-1].HoldA && !s.HoldA {
			at("a_hold_gone", s.At)
		}
		if s.HoldB {
			at("b_hold_session", s.At)
		}
		if s.At.After(b.spawned) && s.Listening {
			at("b_stream_listen", s.At)
		}
		if s.At.After(b.spawned) && s.Shims > 0 {
			at("shim_first_dial", s.At)
		}
		if s.At.After(b.spawned) && shimsBefore > 0 && s.Shims >= shimsBefore {
			at("shim_all_dialed", s.At)
		}
		if s.Shims > r.ShimsMax && s.At.After(b.spawned) {
			r.ShimsMax = s.Shims
		}
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Msg, "worker-stream: the launcher acceptor is installed") {
			at("b_launcher_acceptor", e.At)
		}
	}
	calls := w.proxy.since(b.spawned)
	for _, c := range calls {
		if strings.HasPrefix(c.Key, "legion-outbox:") {
			at("first_outbox_send", c.Start)
			at("first_outbox_send_end", c.End)
			if r.FirstSend == "" {
				r.FirstSend = c.Method + " " + c.Path + " " + strconv.Itoa(c.Status)
			}
		}
		if c.Method != http.MethodGet {
			at("first_dispatch_write", c.Start)
		}
		at("first_dispatch_call", c.Start)
	}
	if v, ok := r.NewLines["api: claim registered"]; ok {
		r.Marks["new_work_registered"] = v
	}
	type named struct {
		name string
		at   float64
	}
	var order []named
	for name, v := range r.Marks {
		order = append(order, named{name, v})
	}
	sort.Slice(order, func(i, j int) bool { return order[i].at < order[j].at })
	r.Order = nil
	for _, o := range order {
		r.Order = append(r.Order, o.name)
	}
	r.BootReads = map[string][2]float64{}
	readyCut := r.Loss.Add(time.Duration(r.Marks["b_ready"] * float64(time.Second)))
	for _, c := range calls {
		if c.Start.After(readyCut) {
			continue
		}
		key := c.Method + " " + c.Path
		if strings.Count(c.Path, "/") > 4 {
			parts := strings.Split(c.Path, "/")
			for i, part := range parts {
				if strings.Contains(part, "-") && strings.ToUpper(part) == part {
					parts[i] = "{key}"
				}
			}
			key = c.Method + " " + strings.Join(parts, "/")
		}
		v := r.BootReads[key]
		r.BootReads[key] = [2]float64{v[0] + 1, v[1] + c.End.Sub(c.Start).Seconds()}
	}
	gh := w.github.since(b.spawned)
	for i := range len(order) - 1 {
		from, to := order[i], order[i+1]
		start := r.Loss.Add(time.Duration(from.at * float64(time.Second)))
		end := r.Loss.Add(time.Duration(to.at * float64(time.Second)))
		win := takeoverWindow{From: from.name, To: to.name, Seconds: to.at - from.at, PG: map[string][2]float64{}}
		for _, c := range calls {
			if c.Start.Before(start) || !c.Start.Before(end) {
				continue
			}
			d := c.End.Sub(c.Start).Seconds()
			if c.Method == http.MethodGet {
				win.DispatchReads++
				win.DispatchReadS += d
			} else {
				win.DispatchWrites++
				win.DispatchWriteS += d
			}
			win.DispatchDelayS += c.Delayed.Seconds()
		}
		for _, c := range gh {
			if !c.Start.Before(start) && c.Start.Before(end) {
				win.GitHubCalls++
			}
		}
		first, last := takeoverSampleAt(samples, start), takeoverSampleAt(samples, end)
		if first != nil && last != nil {
			for k, v := range last.Sums {
				u := first.Sums[k]
				if d := [2]float64{v[0] - u[0], v[1] - u[1]}; d[0] != 0 || d[1] != 0 {
					win.PG[k] = [2]float64{d[0], d[1] / 1000}
				}
			}
		}
		r.Windows = append(r.Windows, win)
	}
	if r.Run != 1 && !p.size.dumpBoot {
		r.Messages = nil
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		w.note("encode the run: %v", err)
		return
	}
	fmt.Printf("TAKEOVER-RESULT %s\n", encoded)
	if p.size.dumpBoot && r.Run == 1 {
		fmt.Printf("TAKEOVER-BOOTLOG %s run %d\n%s", p.size.name, r.Run, p.tail(b, 400))
	}
}

func takeoverMentions(key string) *regexp.Regexp {
	if key == "" {
		return regexp.MustCompile(`\A\z.`)
	}
	return regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(key) + `\b`)
}

func takeoverSampleAt(samples []takeoverSample, at time.Time) *takeoverSample {
	var best *takeoverSample
	for i := range samples {
		if samples[i].At.After(at) {
			break
		}
		best = &samples[i]
	}
	if best == nil && len(samples) > 0 {
		best = &samples[0]
	}
	return best
}
