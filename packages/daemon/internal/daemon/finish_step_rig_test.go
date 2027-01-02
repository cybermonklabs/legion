//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/hosttool"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// finishCommandVariable names the bundle of the dispatch command that the hosts carry, as Bazel builds
// it. Without it the command runs from this checkout's source.
const finishCommandVariable = "LEGION_TEST_STEP_RECORDS_CLI"

// finishSenders are the callers of Dispatch, each with an address of its own.
var finishSenders = []string{"daemon", "command", "launcher", "test"}

// finishRig is the keeps rig with the worker's side of each launch: the launcher of its pod and the
// agent program that the launcher runs, whose agent finishes through the dispatch command. Each
// caller reaches Dispatch through finishDispatch at an address of its own, which Dispatch accepts
// in a proof.
type finishRig struct {
	*keepsRig
	front   *finishDispatch
	bun     string
	command string
}

func newFinishRig(t *testing.T, project string) *finishRig {
	t.Helper()
	front := newFinishDispatch(t)
	keeps := newKeepsRig(t, project, "DISPATCH_PROOF_ORIGINS="+strings.Join(front.origins(), ","))
	front.forward(t, keeps.board.base)
	keeps.cfg.DispatchURL = front.addresses["daemon"]
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the dispatch command runs under bun: %v", err)
	}
	command := dispatchCLI(liveCheckout(t))
	if os.Getenv(finishCommandVariable) != "" {
		command = dispatchBrokerBundle(t, finishCommandVariable)
	}
	return &finishRig{keepsRig: keeps, front: front, bun: bun, command: command}
}

// finishWrite is one request that reached finishDispatch: who sent it, as its address says, as which
// session and with which key it logged in, and what Dispatch answered, if it got it.
type finishWrite struct {
	sender, method, path, key, session, thumbprint string
	body                                           []byte
	status                                         int
	answer                                         []byte
	forwarded, lost, away                          bool
}

func (w finishWrite) String() string {
	return fmt.Sprintf("%s %s %s key %s as %s: %d forwarded=%t lost=%t away=%t", w.sender, w.method, w.path, w.key, w.session, w.status, w.forwarded, w.lost, w.away)
}

// finishFault is what finishDispatch does with the requests that match: it holds each until release
// is closed, then gives no answer and sends nothing on (away), or sends it on and loses Dispatch's
// reply (lose). With left above 0 it serves only that many requests.
type finishFault struct {
	match   func(finishWrite) bool
	away    bool
	lose    bool
	release chan struct{}
	left    int
}

type finishDispatch struct {
	t         *testing.T
	target    atomic.Pointer[url.URL]
	addresses map[string]string
	mu        sync.Mutex
	writes    []finishWrite
	faults    []*finishFault
}

func newFinishDispatch(t *testing.T) *finishDispatch {
	t.Helper()
	d := &finishDispatch{t: t, addresses: map[string]string{}}
	for _, sender := range finishSenders {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { d.serve(sender, w, r) }))
		t.Cleanup(server.Close)
		d.addresses[sender] = server.URL
	}
	return d
}

func (d *finishDispatch) origins() []string {
	var origins []string
	for _, sender := range finishSenders {
		origins = append(origins, d.addresses[sender])
	}
	return origins
}

func (d *finishDispatch) forward(t *testing.T, base string) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	d.target.Store(target)
}

func (d *finishDispatch) fault(f *finishFault) *finishFault {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.faults = append(d.faults, f)
	return f
}

func (d *finishDispatch) clear(f *finishFault) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.faults = slices.DeleteFunc(d.faults, func(each *finishFault) bool { return each == f })
}

// seen gives the requests that match, in order.
func (d *finishDispatch) seen(match func(finishWrite) bool) []finishWrite {
	d.mu.Lock()
	defer d.mu.Unlock()
	var found []finishWrite
	for _, w := range d.writes {
		if match(w) {
			found = append(found, w)
		}
	}
	return found
}

func (d *finishDispatch) serve(sender string, w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	write := finishWrite{sender: sender, method: r.Method, path: r.URL.Path, key: r.Header.Get("Idempotency-Key"), body: body}
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP "); ok {
		write.session = sharedScratchBroker().answer(token).Session
		write.thumbprint = proofThumbprint(r.Header.Get("DPoP"))
	}
	d.mu.Lock()
	var fault *finishFault
	for _, f := range d.faults {
		if f.match(write) {
			fault = f
			if f.left > 0 {
				if f.left--; f.left == 0 {
					d.faults = slices.DeleteFunc(d.faults, func(each *finishFault) bool { return each == f })
				}
			}
			break
		}
	}
	index := len(d.writes)
	d.writes = append(d.writes, write)
	d.mu.Unlock()
	if fault != nil && fault.release != nil {
		select {
		case <-fault.release:
		case <-r.Context().Done():
			return
		}
	}
	if fault != nil && fault.away {
		d.mu.Lock()
		d.writes[index].away = true
		d.mu.Unlock()
		hangUp(w)
		return
	}
	forward, err := http.NewRequestWithContext(context.WithoutCancel(r.Context()), r.Method, d.target.Load().JoinPath(r.URL.Path).String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	forward.URL.RawQuery = r.URL.RawQuery
	forward.Header = r.Header.Clone()
	response, err := http.DefaultTransport.RoundTrip(forward)
	if err != nil {
		hangUp(w)
		return
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	d.mu.Lock()
	d.writes[index].status, d.writes[index].answer, d.writes[index].forwarded = response.StatusCode, answer, true
	d.writes[index].lost = fault != nil && fault.lose
	d.mu.Unlock()
	if err != nil || fault != nil && fault.lose {
		hangUp(w)
		return
	}
	for name, values := range response.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(answer)
}

// hangUp closes the caller's connection with no answer, as a Dispatch that went away does.
func hangUp(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// reportsTo matches the report writes of one attempt from one sender, or from any when sender is
// empty.
func reportsTo(sender, issue, attempt string) func(finishWrite) bool {
	path := "/api/v2/issues/" + issue + "/runs/" + attempt + "/reports"
	return func(w finishWrite) bool {
		return w.method == http.MethodPut && w.path == path && (sender == "" || w.sender == sender)
	}
}

// finishPod is the pod of one launch: its launcher runs the agent program of host, Claude Code or
// Oh My Pi, over the pod's directory, and the scripted agent runs the dispatch command in the
// environment that the program gives its tools, with the Dispatch login of the pod.
type finishPod struct {
	r       *finishRig
	host    string
	issue   string
	session string
	launch  store.SavedTaskLaunch
	worker  *keepsAgent
	dir     string
	agent   *agentruntest.Agent
	key     *ecdsa.PrivateKey
	token   string
	files   [2]string
	made    time.Time
	stop    func()

	mu    sync.Mutex
	tools []string
	runs  []finishRun
	turns atomic.Int64
	sends atomic.Int64
	ended chan journal.End
}

// finishRun is one run of the dispatch command by the agent.
type finishRun struct {
	args           []string
	code           int
	stdout, stderr string
}

func (c finishRun) String() string {
	return fmt.Sprintf("dispatch %s: exit %d, stdout %q, stderr %q", strings.Join(c.args, " "), c.code, c.stdout, c.stderr)
}

// startPod answers the launch of task id of issue with a pod of host: its launcher opens the
// conversation, and the daemon's side of the agent registers that conversation as its session.
func (r *finishRig) startPod(host, issue, id string) *finishPod {
	t := r.t
	t.Helper()
	saved := r.taskLaunch(issue, id)
	testwait.Eventually(t, "the spawn of task "+id+" of "+issue, func() bool {
		return slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
	})
	p := &finishPod{r: r, host: host, issue: issue, session: uuid.NewString(), dir: testtmp.Dir(t, "agent.sock"),
		made: time.Now().Add(-time.Minute), ended: make(chan journal.End, 64)}
	for _, sub := range []string{"config", "work", "saved", "home"} {
		if err := os.Mkdir(filepath.Join(p.dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.dir, "role.md"), []byte("You are the "+id+" worker."), 0o600); err != nil {
		t.Fatal(err)
	}
	p.login()
	p.agent = &agentruntest.Agent{ConfigDir: filepath.Join(p.dir, "config")}
	p.agent.Put(p.session, "The task waits.")
	if host == "omp" {
		p.ompConversation()
	}
	p.stop = p.start(saved.Claim, p.made)
	p.worker = r.attachSession(saved.Claim, p.session)
	r.claimIn(saved.Claim, supervise.StateWorking, "task "+id+" of "+issue+" working")
	testwait.Eventually(t, "the daemon to bind launch "+id+" of "+issue+" to the pod's session", func() bool {
		launch, found, err := r.built.store.LatestTaskLaunch(t.Context(), issue, saved.Task, saved.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		p.launch = launch
		return found && launch.Session == p.session && launch.BindingID != ""
	})
	p.worker.launch = p.launch
	return p
}

// attachSession is attach with the session that the pod's launcher opened.
func (r *finishRig) attachSession(token claim.Token, session string) *keepsAgent {
	t := r.t
	t.Helper()
	launch := lastLaunch(t, r.rt, token)
	sh := dialShim(t, r.built.address, launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); status != http.StatusOK || err != nil {
		t.Fatalf("register session %s of %s = %d %s (%v)", session, token, status, body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s", token, status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	return &keepsAgent{r: r.keepsRig, token: token, bootToken: launch.BootToken, shim: sh, session: session, secret: registered.Secret,
		generation: launch.Generation, prompt: prompt}
}

// login writes the Dispatch login that the pod's broker gives the agent's processes: a token the
// scratch broker minted for the session, bound to a P-256 key of the pod.
func (p *finishPod) login() {
	t := p.r.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	p.key, p.token = key, sharedScratchBroker().mint(p.session, p.r.cfg.Project, false, keyThumbprint(t, key))
	p.files = [2]string{filepath.Join(p.dir, "home", "dispatch-token"), filepath.Join(p.dir, "home", "dpop-key.pem")}
	if err := errors.Join(os.WriteFile(p.files[0], []byte(p.token+"\n"), 0o600),
		os.WriteFile(p.files[1], pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// ompConversation writes the first row of the conversation where Oh My Pi keeps it in a pane.
func (p *finishPod) ompConversation() {
	t := p.r.t
	t.Helper()
	dir := filepath.Join(p.dir, "home", ".omp", "agent", "sessions", "--work--")
	header := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2027-01-02T00:00:00.000Z","cwd":%q}`, p.session, filepath.Join(p.dir, "work"))
	if err := errors.Join(os.MkdirAll(dir, 0o700),
		os.WriteFile(filepath.Join(dir, "2027-01-02T00-00-00-000Z_"+p.session+".jsonl"), []byte(header+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// start runs the pod's launcher, whose login was made at made, until the returned stop.
func (p *finishPod) start(token claim.Token, made time.Time) (stop func()) {
	t := p.r.t
	t.Helper()
	_ = os.Remove(filepath.Join(p.dir, "agent.sock"))
	home := filepath.Join(p.dir, "home")
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: p.issue, Role: string(token)}, Run: "g1", Conversation: p.session,
		Directory: filepath.Join(p.dir, "work"), Environment: []string{"PATH=/usr/bin:/bin", "HOME=" + home},
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: "implementer", LoginMade: made,
		Socket: filepath.Join(p.dir, "agent.sock"), Journal: filepath.Join(p.dir, "journal"), Saved: filepath.Join(p.dir, "saved"),
		Log: quietLogger(),
	}
	var program agentrun.Program
	var err error
	switch p.host {
	case "omp":
		settings.Environment = append(settings.Environment, ompsessions.StorageVariable+"="+ompsessions.FileStorage)
		program, err = ohmypi.Prepare(ohmypi.Settings{
			Program: []string{"/opt/omp/bin/omp", "acp"}, Environment: settings.Environment, Directory: settings.Directory,
			Socket: settings.Socket, RoleText: filepath.Join(p.dir, "role.md"), SeesFiles: true,
		})
	default:
		program, err = claudecode.Prepare(claudecode.Settings{
			Adapter: []string{"claude-agent-acp"}, Claude: "/usr/bin/claude", Directory: settings.Directory,
			Environment: settings.Environment, ConfigDir: filepath.Join(p.dir, "config"), Temporary: p.dir,
			Socket: settings.Socket, RoleText: filepath.Join(p.dir, "role.md"),
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	role := &finishRole{pod: p, open: make(chan struct{})}
	host := &finishHost{pod: p}
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		_ = agentrun.Run(ctx, settings, program, host, role, finishLauncher{p})
	}()
	stopped := sync.OnceFunc(func() {
		cancel()
		host.end()
		testwait.Receive(t, "the pod's launcher to stop", over)
	})
	t.Cleanup(stopped)
	testwait.Receive(t, "the pod's agent program to run", role.open)
	return stopped
}

// restartLauncher stops the pod's launcher and starts it again over the same directory, as the same
// run when made is the time of the pod's login, and as a later run when it is later.
func (p *finishPod) restartLauncher(made time.Time) {
	p.r.t.Helper()
	p.stop()
	p.stop = p.start(p.launch.Claim, made)
}

// finishRole is the agent's daemon as the launcher sees it: it keeps each end of a turn.
type finishRole struct {
	pod  *finishPod
	once sync.Once
	open chan struct{}
}

func (d *finishRole) TurnEnded(_ context.Context, end journal.End) error {
	select {
	case d.pod.ended <- end:
	default:
	}
	return nil
}

func (d *finishRole) Opened(agentrun.Orders) {}

func (d *finishRole) Changed(agentrun.State) { d.once.Do(func() { close(d.open) }) }

// finishHost starts the scripted agent in the place of the host program, and keeps the environment
// that the program gives the agent's tools.
type finishHost struct {
	pod  *finishPod
	mu   sync.Mutex
	ends []func() error
}

func (h *finishHost) Start(_ context.Context, command agentrun.Command) (agentrun.Process, error) {
	h.pod.mu.Lock()
	h.pod.tools = slices.Clone(command.Environment)
	h.pod.mu.Unlock()
	client, served := net.Pipe()
	over := make(chan struct{})
	go func() {
		defer close(over)
		_ = h.pod.agent.Serve(served)
		_ = served.Close()
	}()
	h.mu.Lock()
	h.ends = append(h.ends, served.Close)
	h.mu.Unlock()
	return &finishProcess{Conn: client, served: served, over: over}, nil
}

func (h *finishHost) Run(context.Context, agentrun.Command) error { return nil }

func (h *finishHost) end() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, end := range h.ends {
		_ = end()
	}
}

type finishProcess struct {
	net.Conn
	served net.Conn
	over   chan struct{}
}

func (p *finishProcess) Wait() error {
	<-p.over
	return nil
}

func (p *finishProcess) End(context.Context) error {
	_ = p.served.Close()
	<-p.over
	return nil
}

// finishLauncher sends what the agent saved as the pod's launcher does: with the login of the saved
// request's session and the pod's key, the same key and the same bytes, at the launcher's address.
type finishLauncher struct{ p *finishPod }

func (l finishLauncher) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	var method, path, body, session string
	switch saved := request.(type) {
	case launcherwire.SavedReport:
		method, path, body, session = saved.Method, saved.Path, saved.Body, saved.Session
	case launcherwire.SavedWait:
		method, path, body, session = saved.Method, saved.Path, saved.Body, saved.Session
	default:
		return 0, "", fmt.Errorf("the pod saved %T", request)
	}
	if session != l.p.session {
		return 0, "", agentrun.ErrNoLogin
	}
	l.p.sends.Add(1)
	status, answer, err := l.p.send(ctx, "launcher", l.p.token, method, path, key, []byte(body))
	if err != nil {
		return 0, "", err
	}
	if status >= 500 {
		return 0, "", fmt.Errorf("Dispatch answered %d %s: %w", status, answer, agentrun.ErrNotYet)
	}
	return status, string(answer), nil
}

// send makes one request with the pod's key and token at the address of sender.
func (p *finishPod) send(ctx context.Context, sender, token, method, path, key string, body []byte) (int, []byte, error) {
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(p.key, http.DefaultTransport)}
	request, err := http.NewRequestWithContext(ctx, method, p.r.front.addresses[sender]+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "DPoP "+token)
	request.Header.Set("Idempotency-Key", key)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

// turn lets the agent start a turn of its own, in which it runs the dispatch command once for each
// of calls, and gives those runs.
func (p *finishPod) turn(calls ...[]string) []finishRun {
	p.r.t.Helper()
	var runs []finishRun
	p.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
		p.turns.Add(1)
		for _, args := range calls {
			call := turn.Call("dispatch " + strings.Join(args, " "))
			runs = append(runs, p.run(nil, args...))
			turn.Answer(call)
		}
		turn.Say("Done.")
		return agentruntest.Outcome{}
	})
	p.mu.Lock()
	p.runs = append(p.runs, runs...)
	p.mu.Unlock()
	return runs
}

// run runs the dispatch command as the agent's tools run it. When kill is not nil, the command is
// killed as soon as kill returns.
func (p *finishPod) run(kill func(), args ...string) finishRun {
	t := p.r.t
	t.Helper()
	p.mu.Lock()
	env := slices.Clone(p.tools)
	p.mu.Unlock()
	if !slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, launcherwire.SocketVariable+"=") }) {
		t.Fatalf("the %s program gave its tools no launcher socket: %q", p.host, env)
	}
	env = append(env, "DISPATCH_URL="+p.r.front.addresses["command"], "DISPATCH_BROKER_TOKEN_FILE="+p.files[0],
		"DISPATCH_BROKER_DPOP_KEY_FILE="+p.files[1], "DISPATCH_STATE_DIR="+filepath.Join(p.dir, "home", "dispatch-state"))
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, p.r.bun, append([]string{p.r.command}, args...)...)
	cmd.WaitDelay = time.Second
	cmd.Dir = filepath.Join(p.dir, "work")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start dispatch %v: %v", args, err)
	}
	if kill != nil {
		kill()
		_ = cmd.Process.Kill()
	}
	err := cmd.Wait()
	run := finishRun{args: args, stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.code = exit.ExitCode()
	case err != nil:
		t.Fatalf("%s: %v (%v)", run, err, ctx.Err())
	}
	return run
}

// killedReport lets the agent run dispatch report in a turn of its own, and kills the command as soon as
// its send reaches Dispatch's address.
func (p *finishPod) killedReport(facts report.Facts) finishRun {
	t := p.r.t
	t.Helper()
	args := reportArgs(facts.Summary, facts.Commit, facts.Body)
	var run finishRun
	p.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
		p.turns.Add(1)
		call := turn.Call("dispatch " + strings.Join(args, " "))
		run = p.run(func() {
			testwait.Eventually(t, "the command's send to reach Dispatch's address", func() bool {
				return len(p.r.front.seen(reportsTo("command", p.issue, p.launch.Attempt))) > 0
			})
		}, args...)
		turn.Answer(call)
		return agentruntest.Outcome{}
	})
	p.mu.Lock()
	p.runs = append(p.runs, run)
	p.mu.Unlock()
	return run
}

// taskStart runs dispatch task start in a turn and requires the launch that the daemon bound.
func (p *finishPod) taskStart() {
	t := p.r.t
	t.Helper()
	runs := p.turn([]string{"task", "start"})
	if runs[0].code != 0 {
		t.Fatalf("%s %s: %s, want the task text", p.host, p.issue, runs[0])
	}
	task := p.taskFile()
	if task.Issue != p.issue || task.Attempt != p.launch.Attempt || task.Launch != p.launch.Launch || task.BindingID != p.launch.BindingID || task.Session != p.session {
		t.Fatalf("%s %s: dispatch task start wrote %+v, want launch %d of attempt %s bound as %s to session %s",
			p.host, p.issue, task, p.launch.Launch, p.launch.Attempt, p.launch.BindingID, p.session)
	}
}

func (p *finishPod) taskFile() launcherwire.TaskStarted {
	t := p.r.t
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, "saved", "task.json"))
	if err != nil {
		t.Fatalf("%s %s: read the task file: %v", p.host, p.issue, err)
	}
	var task launcherwire.TaskStarted
	if err := json.Unmarshal(data, &task); err != nil {
		t.Fatalf("%s %s: the task file %s: %v", p.host, p.issue, data, err)
	}
	return task
}

// reportArgs are the arguments of dispatch report for these facts.
func reportArgs(summary, commit, note string) []string {
	body, err := json.Marshal(map[string]string{"summary": summary, "commit": commit, "body": note})
	if err != nil {
		panic(err)
	}
	return []string{"report", "--body", string(body)}
}

// commandAnswer is what the dispatch command prints after a save.
type commandAnswer struct {
	Key    string `json:"key"`
	Saved  bool   `json:"saved"`
	Sent   bool   `json:"sent"`
	Status int    `json:"status"`
}

func (c finishRun) answer() commandAnswer {
	var answer commandAnswer
	for scanner := bufio.NewScanner(strings.NewReader(c.stdout)); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			_ = json.Unmarshal([]byte(line), &answer)
		}
	}
	return answer
}

// savedKeys gives the keys of the requests saved in the pod's directory.
func (p *finishPod) savedKeys() []string {
	entries, err := os.ReadDir(filepath.Join(p.dir, "saved"))
	if err != nil {
		p.r.t.Fatal(err)
	}
	var keys []string
	for _, entry := range entries {
		if key, ok := strings.CutSuffix(entry.Name(), launcherwire.SavedRequestSuffix); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// savedReport reads the file that the command saved under key, and its exact bytes.
func (p *finishPod) savedReport(key string) launcherwire.SavedReport {
	t := p.r.t
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, "saved", key+launcherwire.SavedRequestSuffix))
	if err != nil {
		t.Fatalf("%s %s: read the saved request %s: %v", p.host, p.issue, key, err)
	}
	var saved launcherwire.SavedReport
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("%s %s: the saved request %s: %v", p.host, p.issue, data, err)
	}
	return saved
}

// savedAnswer reads the answer file of key, or gives false while there is none.
func (p *finishPod) savedAnswer(key string) (launcherwire.SavedAnswer, bool) {
	data, err := os.ReadFile(filepath.Join(p.dir, "saved", key+launcherwire.SavedAnswerSuffix))
	if errors.Is(err, os.ErrNotExist) {
		return launcherwire.SavedAnswer{}, false
	}
	if err != nil {
		p.r.t.Fatal(err)
	}
	var answer launcherwire.SavedAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		p.r.t.Fatalf("%s %s: the answer file %s: %v", p.host, p.issue, data, err)
	}
	return answer, true
}
