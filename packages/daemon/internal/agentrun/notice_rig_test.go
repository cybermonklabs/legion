package agentrun_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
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

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	noticeRunnerVariable       = "AGENTRUN_NOTICE_RUNNER"
	noticeRunVariable          = "AGENTRUN_NOTICE_RUN"
	noticeConversationVariable = "AGENTRUN_NOTICE_CONVERSATION"
	noticeUnshownVariable      = "AGENTRUN_NOTICE_UNSHOWN"
	envoyAgentVariable         = "LEGION_TEST_ENVOY_AGENT"

	noticeConversationFile = "conversation"
	noticeTurnsFile        = "turns.jsonl"
	noticeEndingFile       = "ending"
	noticeHoldEndFile      = "hold-end"
	noticeClientsSocket    = "acp.sock"
	noticeProxySocket      = "acp-proxy.sock"
	noticeAgentSocket      = "agent.sock"

	noticeNotificationStream = "ENVOY_NOTIFICATIONS"
	noticeConsumerPrefix     = "s-"

	noticeStartBound    = 30 * time.Second
	noticeSettleBound   = 20 * time.Second
	noticeHandOverBound = 40 * time.Second
	noticeQuiet         = 2 * time.Second
	noticePoll          = 25 * time.Millisecond
)

func runNoticeRunner(dir string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	run := os.Getenv(noticeRunVariable)
	agent := &agentruntest.Agent{
		ConfigDir: filepath.Join(dir, "config"),
		Steering:  true,
		Unshown:   os.Getenv(noticeUnshownVariable) != "",
		Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.Contains(turn.Text(), agentruntest.Hold) {
				turn.Show()
				return turn.Hold()
			}
			return turn.Reply("OK")
		},
	}
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter:     []string{"claude-agent-acp"},
		Claude:      "/usr/bin/claude",
		Directory:   filepath.Join(dir, "work"),
		Environment: []string{"PATH=/usr/bin"},
		ConfigDir:   agent.ConfigDir,
		Temporary:   dir,
		Socket:      filepath.Join(dir, noticeAgentSocket),
		RoleText:    filepath.Join(dir, "role.md"),
	})
	if err != nil {
		log.Error("the program cannot be prepared", "error", err)
		return 1
	}
	seen := map[string]bool{}
	d := &daemon{onChange: func(state agentrun.State) {
		if state.Conversation != "" {
			if err := writeAtomically(filepath.Join(dir, noticeConversationFile), []byte(state.Conversation)); err != nil {
				log.Error("the conversation is not written down", "error", err)
			}
		}
		if state.Turn == "" || seen[state.Turn] {
			return
		}
		seen[state.Turn] = true
		line, err := json.Marshal(noticeTurn{Turn: state.Turn, Run: run})
		if err == nil {
			err = appendLine(filepath.Join(dir, noticeTurnsFile), line)
		}
		if err != nil {
			log.Error("a turn is not written down", "turn", state.Turn, "error", err)
		}
	}}
	settings := agentrun.Settings{
		Agent:        agentrun.Agent{Issue: "LEG-7", Role: "architect"},
		Run:          run,
		Conversation: os.Getenv(noticeConversationVariable),
		Directory:    filepath.Join(dir, "work"),
		Environment:  []string{"PATH=/usr/bin"},
		RoleType:     "implementer",
		NewTries:     3,
		LoginMade:    time.Now().Truncate(time.Millisecond),
		Socket:       filepath.Join(dir, noticeAgentSocket),
		Clients:      filepath.Join(dir, noticeClientsSocket),
		Journal:      filepath.Join(dir, "journal"),
		Saved:        filepath.Join(dir, "saved"),
		Log:          log,
	}
	if err := agentrun.Run(ctx, settings, answersAtOnce(program), heldHost{host: &host{agent: agent}, dir: dir}, d, d); err != nil {
		log.Error("the runner ended", "error", err)
		return 1
	}
	return 0
}

func writeAtomically(file string, data []byte) error {
	if err := os.WriteFile(file+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

func appendLine(file string, line []byte) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

type heldHost struct {
	*host
	dir string
}

func (h heldHost) Start(ctx context.Context, command agentrun.Command) (agentrun.Process, error) {
	p, err := h.host.Start(ctx, command)
	if err != nil {
		return nil, err
	}
	return heldEnd{Process: p, dir: h.dir}, nil
}

type heldEnd struct {
	agentrun.Process
	dir string
}

func (p heldEnd) End(ctx context.Context) error {
	if err := os.WriteFile(filepath.Join(p.dir, noticeEndingFile), nil, 0o600); err != nil {
		return err
	}
	for {
		if _, err := os.Stat(filepath.Join(p.dir, noticeHoldEndFile)); errors.Is(err, fs.ErrNotExist) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(noticePoll):
		}
	}
	return p.Process.End(ctx)
}

type noticeTurn struct {
	Turn string `json:"turn"`
	Run  string `json:"run"`
}

type noticeRig struct {
	t         *testing.T
	dir       string
	logs      string
	scratch   string
	natsURL   string
	hub       *testnatscallout.Hub
	listener  string
	broker    string
	mu        sync.Mutex
	keys      map[string]string
	sessions  map[string]string
	label     string
	tokenFile string
	agentHome string
	agentDir  string
	agentBin  string
	unshown   bool
	role      string
	session   string
	js        jetstream.JetStream
	proxy     *noticeProxy
	runs      int
	agents    int
	runner    *noticeChild
	agent     *noticeChild
}

type noticeChild struct {
	name string
	cmd  *exec.Cmd
	done chan struct{}
}

func newNoticeRig(t *testing.T, unshown bool) *noticeRig {
	t.Helper()
	return openNoticeRig(t, unshown, "")
}

func newRoleNoticeRig(t *testing.T, role string) *noticeRig {
	t.Helper()
	return openNoticeRig(t, false, role)
}

func openNoticeRig(t *testing.T, unshown bool, role string) *noticeRig {
	t.Helper()
	r := &noticeRig{t: t, logs: t.TempDir(), unshown: unshown, role: role}
	r.agentBin = envoyAgentBinary(t)
	r.startBroker()
	r.hub = testnatscallout.Start(t, "", refuseServiceTokens, func(_ testing.TB, deps *testnatscallout.Deps) { deps.Introspect = r.introspect })
	r.natsURL = r.hub.URL()
	testbuild.ProvisionFixtureBucketsAs(t, r.natsURL, r.hub.AdminSeedFile())
	r.startListener()
	js, err := jetstream.New(r.hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	r.js = js
	r.openSession()
	return r
}

func (r *noticeRig) neighbour(label string) *noticeRig {
	r.t.Helper()
	n := &noticeRig{
		t: r.t, logs: r.t.TempDir(), label: label, natsURL: r.natsURL, hub: r.hub, listener: r.listener, broker: r.broker,
		agentBin: r.agentBin, js: r.js,
	}
	n.openSession()
	return n
}

func (r *noticeRig) openSession() {
	r.t.Helper()
	r.dir, r.scratch, r.agentHome, r.agentDir = testtmp.Dir(r.t, noticeProxySocket), r.t.TempDir(), r.t.TempDir(), r.t.TempDir()
	for _, name := range []string{"config", "work"} {
		if err := os.Mkdir(filepath.Join(r.dir, name), 0o700); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.dir, "role.md"), []byte("You are the implementer."), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.tokenFile = filepath.Join(r.agentHome, "token")
	if err := os.WriteFile(r.tokenFile, []byte("notice-rig-machine"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.startRunner()
	r.proxy = startNoticeProxy(r.t, filepath.Join(r.dir, noticeProxySocket), filepath.Join(r.dir, noticeClientsSocket))
	r.startAgent()
}

func envoyAgentBinary(t *testing.T) string {
	t.Helper()
	if relative := os.Getenv(envoyAgentVariable); relative != "" {
		binary, err := testbuild.Runfile(os.Getenv("TEST_SRCDIR"), relative)
		if err != nil {
			t.Fatalf("the Bazel runfile of envoy-agent: %v", err)
		}
		return binary
	}
	return testbuild.EnvoyBinary(t, "./cmd/envoy-agent")
}

func (r *noticeRig) startListener() {
	r.t.Helper()
	binary := testbuild.EnvoyBinary(r.t, "./cmd/listener")
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		r.t.Fatal(err)
	}
	port := held.Addr().(*net.TCPAddr).Port
	socket, err := held.(*net.TCPListener).File()
	_ = held.Close()
	if err != nil {
		r.t.Fatal(err)
	}
	home := r.t.TempDir()
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "HOME="+home, "PORT="+strconv.Itoa(port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID=notice-rig", "NATS_URLS="+r.natsURL, natscred.NkeySeedFileEnvVar+"="+r.hub.AdminSeedFile(),
		"ENVOY_UNPLACEABLE_RETRY_WINDOW=10s")
	cmd.ExtraFiles = []*os.File{socket}
	r.start("listener", cmd)
	_ = socket.Close()
	r.listener = "http://127.0.0.1:" + strconv.Itoa(port)
	if !testwait.Holds(noticeStartBound, noticePoll, func() bool {
		var health struct {
			Status string `json:"status"`
		}
		return r.get("/healthz", &health) == http.StatusOK && health.Status == "healthy"
	}) {
		r.t.Fatalf("the Envoy listener did not answer healthy within %s", noticeStartBound)
	}
}

func (r *noticeRig) startBroker() {
	r.t.Helper()
	r.keys, r.sessions = map[string]string{}, map[string]string{}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/oauth/token" {
			http.NotFound(w, req)
			return
		}
		var claims map[string]any
		key, err := cipherfake.ReadSigned(req.Header.Get("DPoP"), "dpop+jwt", &claims)
		if err != nil {
			http.Error(w, `{"error":"invalid_dpop_proof"}`, http.StatusBadRequest)
			return
		}
		token := "notice-rig-" + uuid.NewString()
		session := req.PostFormValue("session")
		r.mu.Lock()
		r.keys[token], r.sessions[token] = key, session
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": token, "token_type": "DPoP", "expires_in": 3600,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	}))
	r.t.Cleanup(broker.Close)
	r.broker = broker.URL
}

func (r *noticeRig) introspect(_ context.Context, token string) (ciphertoken.Introspection, error) {
	r.mu.Lock()
	key, known := r.keys[token]
	session := cmp.Or(r.sessions[token], r.session)
	r.mu.Unlock()
	if !known {
		return ciphertoken.Introspection{}, nil
	}
	return ciphertoken.Introspection{
		Active: true, Session: session, Person: "person@example.com", ClientID: cipheroauth.ExchangeClientID,
		ProjectScope: cipheroauth.ProjectScopePerson, Thumbprint: key, ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ValidFor: new(int64(cipheroauth.MaxValidFor / time.Second)),
	}, nil
}

func refuseServiceTokens(context.Context, string) (string, bool, time.Time, time.Time, error) {
	return "", false, time.Time{}, time.Time{}, errors.New("the notice rig admits no service token")
}

func (r *noticeRig) start(name string, cmd *exec.Cmd) *noticeChild {
	r.t.Helper()
	log := filepath.Join(r.logs, name+".log")
	file, err := os.Create(log)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = file, file
	if err := cmd.Start(); err != nil {
		_ = file.Close()
		r.t.Fatalf("start %s: %v", name, err)
	}
	c := &noticeChild{name: name, cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		_ = file.Close()
		close(c.done)
	}()
	r.t.Cleanup(func() {
		if !r.t.Failed() {
			return
		}
		data, err := os.ReadFile(log)
		if err != nil {
			r.t.Logf("the log of %s cannot be read: %v", name, err)
			return
		}
		if len(data) > 64<<10 {
			data = data[len(data)-64<<10:]
		}
		r.t.Logf("the log of %s, its end:\n%s", name, data)
	})
	r.t.Cleanup(c.kill)
	return c
}

func (c *noticeChild) kill() {
	_ = c.cmd.Process.Kill()
	<-c.done
}

func (c *noticeChild) ended(within time.Duration) bool {
	select {
	case <-c.done:
		return true
	case <-time.After(within):
		return false
	}
}

func (r *noticeRig) startRunner() {
	r.t.Helper()
	r.runs++
	self, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	run := "g" + strconv.Itoa(r.runs)
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), noticeRunnerVariable+"="+r.dir, noticeRunVariable+"="+run, noticeConversationVariable+"="+r.session)
	if r.unshown {
		cmd.Env = append(cmd.Env, noticeUnshownVariable+"=1")
	}
	_ = os.Remove(filepath.Join(r.dir, noticeEndingFile))
	r.runner = r.start(r.label+"runner-"+run, cmd)
	if !testwait.Holds(noticeStartBound, noticePoll, func() bool {
		data, err := os.ReadFile(filepath.Join(r.dir, noticeConversationFile))
		if err != nil || len(data) == 0 || r.session != "" && string(data) != r.session {
			return false
		}
		conn, err := net.Dial("unix", filepath.Join(r.dir, noticeClientsSocket))
		if err != nil {
			return false
		}
		_ = conn.Close()
		r.mu.Lock()
		r.session = string(data)
		r.mu.Unlock()
		return true
	}) {
		r.t.Fatalf("the runner of run %s did not open its conversation and its sockets within %s", run, noticeStartBound)
	}
	kept := filepath.Join(r.dir, "config", "projects", "-scripted", r.session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(kept), 0o700); err != nil {
		r.t.Fatal(err)
	}
	file, err := os.OpenFile(kept, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = file.Close()
}

func (r *noticeRig) startAgent() {
	r.t.Helper()
	r.agents++
	cmd := exec.Command(r.agentBin)
	if r.role != "" {
		cmd.Args = append(cmd.Args, "-role", r.role)
	}
	cmd.Dir = filepath.Join(r.dir, "work")
	cmd.Env = []string{
		"HOME=" + r.agentHome, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir(),
		legionacp.SocketVariable + "=" + r.proxy.path, "ENVOY_URL=" + r.listener, "ENVOY_NATS_URL=" + r.natsURL,
		"AGENT_ACP_STATE_DIR=" + r.agentDir, "AGENT_SECRETS_URL=" + r.broker, "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + r.tokenFile,
	}
	r.agent = r.start(r.label+"envoy-agent-"+strconv.Itoa(r.agents), cmd)
	if !testwait.Holds(noticeStartBound, noticePoll, func() bool {
		var entry struct {
			State string `json:"state"`
		}
		return r.get("/v1/registry/"+r.session, &entry) == http.StatusOK && entry.State == "live"
	}) {
		r.t.Fatalf("envoy-agent %d did not register the session %s live within %s", r.agents, r.session, noticeStartBound)
	}
	if !testwait.Holds(noticeStartBound, noticePoll, func() bool {
		_, err := r.consumer()
		return err == nil
	}) {
		r.t.Fatalf("the broker holds no consumer for the session %s within %s", r.session, noticeStartBound)
	}
}

func (r *noticeRig) crash() {
	r.t.Helper()
	r.agent.kill()
	r.runner.kill()
	r.proxy.cut()
}

func (r *noticeRig) get(path string, into any) int {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.listener+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	if json.NewDecoder(response.Body).Decode(into) != nil {
		return 0
	}
	return response.StatusCode
}

func (r *noticeRig) send(text string) string {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{
		"target_session": r.session, "message": text, "source": "agent", "source_session": "notice-rig-sender",
		"idempotency_key": uuid.NewString(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.listener+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		r.t.Fatalf("send a notice to %s: %v", r.session, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		r.t.Fatal(err)
	}
	var answer struct {
		EventID string `json:"event_id"`
	}
	if response.StatusCode/100 != 2 || json.Unmarshal(read, &answer) != nil || answer.EventID == "" {
		r.t.Fatalf("the listener answered the send with %d %s, want an event id", response.StatusCode, read)
	}
	return answer.EventID
}

func (r *noticeRig) post(path string, fields map[string]any) (int, []byte) {
	r.t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.listener+path, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		r.t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		r.t.Fatal(err)
	}
	return response.StatusCode, read
}

func (r *noticeRig) publish(role, text string) string {
	r.t.Helper()
	status, read := r.post("/v1/messages/publish", map[string]any{
		"topic": "notifications.role." + role, "message": text, "source": "agent", "source_session": "notice-rig-sender",
		"idempotency_key": uuid.NewString(),
	})
	var answer struct {
		EventID string `json:"event_id"`
	}
	if status/100 != 2 || json.Unmarshal(read, &answer) != nil || answer.EventID == "" {
		r.t.Fatalf("the listener answered the publish to role %s with %d %s, want an event id", role, status, read)
	}
	return answer.EventID
}

func (r *noticeRig) holder(role string) string {
	r.t.Helper()
	var holder struct {
		Holder string `json:"holder"`
	}
	if r.get("/v1/roles/"+role, &holder) != http.StatusOK {
		return ""
	}
	return holder.Holder
}

func (r *noticeRig) claim(session, role string) {
	r.t.Helper()
	status, read := r.post("/v1/roles/set", map[string]any{"session_id": session, "role": role})
	if status != http.StatusOK {
		r.t.Fatalf("the listener answered the claim of role %s by %s with %d %s", role, session, status, read)
	}
}

type noticeCarried struct {
	notice string
	turns  []noticeTurn
	proven bool
}

func (r *noticeRig) carried(text string) []noticeCarried {
	r.t.Helper()
	var out []noticeCarried
	for _, notice := range r.proxy.carrying(text) {
		out = append(out, noticeCarried{notice: notice, turns: r.turnsOf(notice), proven: r.message(notice).State == journal.MessageStarted})
	}
	return out
}

func (r *noticeRig) ackState(seq uint64) (confirmed bool, state string) {
	r.t.Helper()
	info, err := r.consumer()
	if err != nil {
		r.t.Fatalf("the session's consumer: %v", err)
	}
	stored := "gone from the stream"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if stream, err := r.js.Stream(ctx, noticeNotificationStream); err == nil {
		if msg, err := stream.GetMsg(ctx, seq); err == nil {
			stored = "kept on " + msg.Subject
		}
	}
	state = fmt.Sprintf("ack floor %d, %d unacknowledged, %d redelivered, delivered through %d, message %d %s",
		info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered, info.Delivered.Stream, seq, stored)
	return r.confirmed(seq), state
}

func (r *noticeRig) copiesOf(text string, after uint64) []uint64 {
	r.t.Helper()
	info, err := r.consumer()
	if err != nil {
		r.t.Fatalf("the session's consumer: %v", err)
	}
	filters := slices.DeleteFunc(append([]string{info.Config.FilterSubject}, info.Config.FilterSubjects...), func(s string) bool { return s == "" })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := r.js.Stream(ctx, noticeNotificationStream)
	if err != nil {
		r.t.Fatalf("the notification stream: %v", err)
	}
	state, err := stream.Info(ctx)
	if err != nil {
		r.t.Fatalf("the notification stream: %v", err)
	}
	var copies []uint64
	for seq := after + 1; seq <= state.State.LastSeq; seq++ {
		msg, err := stream.GetMsg(ctx, seq)
		if err == nil && slices.ContainsFunc(filters, func(filter string) bool { return subjectFits(filter, msg.Subject) }) && bytes.Contains(msg.Data, []byte(text)) {
			copies = append(copies, seq)
		}
	}
	return copies
}

func subjectFits(filter, subject string) bool {
	want, got := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range want {
		switch {
		case token == ">":
			return len(got) > i
		case i >= len(got) || token != "*" && token != got[i]:
			return false
		}
	}
	return len(want) == len(got)
}

func (r *noticeRig) consumer() (*jetstream.ConsumerInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := r.js.Consumer(ctx, noticeNotificationStream, noticeConsumerPrefix+r.session)
	if err != nil {
		return nil, err
	}
	return c.Info(ctx)
}

func (r *noticeRig) delivered() uint64 {
	r.t.Helper()
	info, err := r.consumer()
	if err != nil {
		r.t.Fatalf("the session's consumer: %v", err)
	}
	return info.Delivered.Stream
}

func (r *noticeRig) confirmed(seq uint64) bool {
	r.t.Helper()
	info, err := r.consumer()
	if err != nil {
		r.t.Fatalf("the session's consumer: %v", err)
	}
	return info.AckFloor.Stream >= seq || info.NumAckPending == 0 && info.Delivered.Stream >= seq
}

func (r *noticeRig) journal(read func(*journal.Journal)) {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "journal", "state.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	dir, err := os.MkdirTemp(r.scratch, "journal")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if data != nil {
		if err := os.WriteFile(filepath.Join(dir, "state.json"), data, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	j, err := journal.Open(dir, time.Now)
	if err != nil {
		r.t.Fatalf("read the runner's journal: %v", err)
	}
	defer func() { _ = j.Close() }()
	read(j)
}

func (r *noticeRig) message(id string) (m journal.Message) {
	r.t.Helper()
	r.journal(func(j *journal.Journal) { m = j.Message(id) })
	return m
}

func (r *noticeRig) started() map[string]string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, noticeTurnsFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	turns := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		var turn noticeTurn
		if json.Unmarshal([]byte(line), &turn) == nil && turn.Turn != "" {
			turns[turn.Turn] = turn.Run
		}
	}
	return turns
}

func (r *noticeRig) turnsOf(id string) []noticeTurn {
	r.t.Helper()
	sent := r.message(id).Sent
	started := r.started()
	var turns []noticeTurn
	for _, each := range sent {
		if run, found := started[each]; found {
			turns = append(turns, noticeTurn{Turn: each, Run: run})
		}
	}
	return turns
}

func (r *noticeRig) settled(id string, seq uint64) (early bool) {
	r.t.Helper()
	testwait.Holds(noticeSettleBound, noticePoll, func() bool {
		acked := r.confirmed(seq)
		proven := r.message(id).State == journal.MessageStarted
		early = early || acked && !proven
		return acked && proven
	})
	return early
}

func (r *noticeRig) stopTurn(turn string) launcherwire.StopAnswer {
	r.t.Helper()
	conn, err := net.DialTimeout("unix", filepath.Join(r.dir, noticeAgentSocket), 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(noticeSettleBound)); err != nil {
		r.t.Fatal(err)
	}
	line, err := json.Marshal(launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.session, Turn: turn})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		r.t.Fatal(err)
	}
	read, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		r.t.Fatalf("the runner did not answer the stop of %s: %v", turn, err)
	}
	answer, err := launcherwire.DecodeStopAnswer(read)
	if err != nil {
		r.t.Fatalf("the answer %s to the stop: %v", read, err)
	}
	return answer
}

type noticeProxy struct {
	path, target string
	listener     net.Listener

	mu        sync.Mutex
	changed   chan struct{}
	links     map[*noticeLink]bool
	holdNext  bool
	held      string
	release   chan struct{}
	holdSaved bool
	savedHeld bool
	saving    chan struct{}
	offers    []noticeOffer
	answers   []noticeAnswer
	states    []noticeState
}

type noticeOffer struct {
	notice, method, line string
}

type noticeAnswer struct {
	notice, method, outcome, reason string
	failed                          bool
}

type noticeState struct {
	notice, state string
}

type noticeLink struct {
	client, runner net.Conn
	done           chan struct{}
	once           sync.Once
	mu             sync.Mutex
	asked          map[string]noticeOffer
}

type rpcLine struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Meta   map[string]json.RawMessage `json:"_meta"`
		Update struct {
			Kind    string `json:"sessionUpdate"`
			Message string `json:"messageId"`
			State   string `json:"state"`
		} `json:"update"`
	} `json:"params"`
	Result struct {
		Outcome string `json:"outcome"`
		Reason  string `json:"reason"`
	} `json:"result"`
	Error *struct {
		Data struct {
			Reason string `json:"reason"`
		} `json:"data"`
	} `json:"error"`
}

func startNoticeProxy(t *testing.T, path, target string) *noticeProxy {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	p := &noticeProxy{path: path, target: target, listener: listener, changed: make(chan struct{}), links: map[*noticeLink]bool{}, release: make(chan struct{}), saving: make(chan struct{})}
	close(p.release)
	close(p.saving)
	go p.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		p.cut()
	})
	return p
}

func (p *noticeProxy) serve() {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.join(conn)
	}
}

func (p *noticeProxy) join(client net.Conn) {
	runner, err := net.Dial("unix", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	l := &noticeLink{client: client, runner: runner, done: make(chan struct{}), asked: map[string]noticeOffer{}}
	p.mu.Lock()
	p.links[l] = true
	p.mu.Unlock()
	go p.up(l)
	go p.down(l)
}

func (l *noticeLink) close() {
	l.once.Do(func() {
		close(l.done)
		_ = l.client.Close()
		_ = l.runner.Close()
	})
}

func (p *noticeProxy) up(l *noticeLink) {
	defer l.close()
	lines := bufio.NewReaderSize(l.client, 1<<16)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 0 {
			var m rpcLine
			_ = json.Unmarshal(line, &m)
			if notice := deliveryOf(m); notice != "" {
				offer := noticeOffer{notice: notice, method: m.Method, line: string(line)}
				l.mu.Lock()
				l.asked[string(m.ID)] = offer
				l.mu.Unlock()
				if wait := p.offered(offer); wait != nil {
					select {
					case <-wait:
					case <-l.done:
						return
					}
				}
			}
			if _, err := l.runner.Write(line); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *noticeProxy) down(l *noticeLink) {
	defer l.close()
	lines := bufio.NewReaderSize(l.runner, 1<<16)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 0 {
			var m rpcLine
			_ = json.Unmarshal(line, &m)
			if m.Method == "" && len(m.ID) > 0 {
				l.mu.Lock()
				offer, found := l.asked[string(m.ID)]
				delete(l.asked, string(m.ID))
				l.mu.Unlock()
				if found {
					p.answered(offer, m)
				}
			}
			if wait := p.updated(m); wait != nil {
				select {
				case <-wait:
				case <-l.done:
					return
				}
			}
			if _, err := l.client.Write(line); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func deliveryOf(m rpcLine) string {
	raw := m.Params.Meta[legionacp.KeyDeliveryID]
	if raw == nil {
		return ""
	}
	var id string
	if json.Unmarshal(raw, &id) != nil {
		return ""
	}
	return id
}

func (p *noticeProxy) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *noticeProxy) offered(offer noticeOffer) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.offers = append(p.offers, offer)
	if p.holdNext && p.held == "" {
		p.held = offer.notice
	}
	p.notify()
	if p.held == offer.notice {
		return p.release
	}
	return nil
}

func (p *noticeProxy) answered(offer noticeOffer, m rpcLine) {
	p.mu.Lock()
	defer p.mu.Unlock()
	answer := noticeAnswer{notice: offer.notice, method: offer.method, outcome: m.Result.Outcome, reason: m.Result.Reason}
	if m.Error != nil {
		answer.failed, answer.reason = true, m.Error.Data.Reason
	}
	p.answers = append(p.answers, answer)
	p.notify()
}

func (p *noticeProxy) updated(m rpcLine) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if u := m.Params.Update; m.Method == "session/update" && u.Kind == legionacp.UpdateMessageState {
		p.states = append(p.states, noticeState{notice: u.Message, state: u.State})
		if p.holdSaved && u.State == legionacp.MessageSaved {
			p.savedHeld = true
		}
		p.notify()
	}
	if p.savedHeld {
		return p.saving
	}
	return nil
}

func (p *noticeProxy) holdNextNotice() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holdNext, p.held, p.release = true, "", make(chan struct{})
}

func (p *noticeProxy) letGo() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holdNext = false
	select {
	case <-p.release:
	default:
		close(p.release)
	}
}

func (p *noticeProxy) holdFromSaved() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holdSaved, p.savedHeld, p.saving = true, false, make(chan struct{})
}

func (p *noticeProxy) cut() {
	p.mu.Lock()
	links := p.links
	p.links = map[*noticeLink]bool{}
	p.holdNext, p.held, p.holdSaved, p.savedHeld = false, "", false, false
	for _, gate := range []chan struct{}{p.release, p.saving} {
		select {
		case <-gate:
		default:
			close(gate)
		}
	}
	p.notify()
	p.mu.Unlock()
	for l := range links {
		l.close()
	}
}

func (p *noticeProxy) await(within time.Duration, holds func() bool) bool {
	deadline := time.After(within)
	for {
		p.mu.Lock()
		ok, changed := holds(), p.changed
		p.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-changed:
		case <-deadline:
			return false
		}
	}
}

func (p *noticeProxy) heldNotice(within time.Duration) string {
	var notice string
	p.await(within, func() bool {
		notice = p.held
		return p.held != "" && p.holdNext
	})
	return notice
}

func (p *noticeProxy) answerTo(notice string, within time.Duration, fits func(noticeAnswer) bool) (noticeAnswer, bool) {
	var found noticeAnswer
	ok := p.await(within, func() bool {
		for _, answer := range p.answers {
			if answer.notice == notice && fits(answer) {
				found = answer
				return true
			}
		}
		return false
	})
	return found, ok
}

func (p *noticeProxy) stateOf(notice, state string, within time.Duration) bool {
	return p.await(within, func() bool {
		for _, each := range p.states {
			if each.notice == notice && each.state == state {
				return true
			}
		}
		return false
	})
}

func (p *noticeProxy) holdsSaved(within time.Duration) bool {
	return p.await(within, func() bool { return p.savedHeld })
}

func (p *noticeProxy) answersOf(notice string) []noticeAnswer {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []noticeAnswer
	for _, answer := range p.answers {
		if answer.notice == notice {
			out = append(out, answer)
		}
	}
	return out
}

func (p *noticeProxy) carrying(text string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, offer := range p.offers {
		if strings.Contains(offer.line, text) && !slices.Contains(out, offer.notice) {
			out = append(out, offer.notice)
		}
	}
	return out
}

func (a noticeAnswer) String() string {
	return fmt.Sprintf("%s: outcome %q reason %q failed %t", a.method, a.outcome, a.reason, a.failed)
}
