package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type stdioClient struct {
	*client
	stdin  *os.File
	stdout *os.File
	proc   *proc

	stock bool
	wmu   sync.Mutex
	fmu   sync.Mutex
	sent  []frame
	got   []frame
}

type frame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

const methodNotFoundReply = `{"jsonrpc":"2.0","id":null,"error":{"code":-32601,"message":"Method not found"}}`

func newStdioRig(t *testing.T, m mode) *rig {
	t.Helper()
	r := newRig(t, m)
	r.gatewayArgs = []string{"--stdio", "--stdio-actor", rigOwnerActor}
	return r
}

func (r *rig) attachStdio() *stdioClient {
	r.t.Helper()
	role := "gateway"
	if r.mode == together {
		role = "run"
	}
	r.mu.Lock()
	r.started++
	name := fmt.Sprintf("%s-stdio-%02d", role, r.started)
	r.mu.Unlock()
	s := r.spawnStdio(name, r.args(role), false)
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := init.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := s.conn.Initialize(r.ctx, init); err != nil {
		r.t.Fatalf("initialize %s: %v\n%s", name, err, tail(s.proc.log))
	}
	return s
}

func (r *rig) stockStdio(extra ...string) *stdioClient {
	r.t.Helper()
	r.mu.Lock()
	r.started++
	name := fmt.Sprintf("stock-stdio-%02d", r.started)
	r.mu.Unlock()
	records, output := r.mkdir(name+"-records"), r.mkdir(name+"-output")
	r.extraRecordDirs = append(r.extraRecordDirs, records)
	args := []string{"run", "--stdio", "--stdio-actor", rigOwnerActor, "--postgres-dsn-file", r.proxyDSNFile,
		"--executor-id", name, "--models-file", r.modelsFile, "--agents-dir", r.agentsDir}
	args = append(args, r.toolArgs(records, output)...)
	args = append(args, "--lease", lease.String(), "--renew", renew.String(), "--stop", stop.String())
	return r.spawnStdio(name, append(args, extra...), true)
}

func (r *rig) spawnStdio(name string, args []string, stock bool) *stdioClient {
	r.t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		r.t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		r.t.Fatal(err)
	}
	if deadline, ok := r.ctx.Deadline(); ok {
		if err := outR.SetReadDeadline(deadline); err != nil {
			r.t.Fatal(err)
		}
	}
	logPath := filepath.Join(r.dir, name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(binary(r.t, "legion-harness"), args...)
	cmd.Dir = r.workDir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMPDIR=" + os.TempDir()}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, logFile
	s := &stdioClient{client: &client{ctx: r.ctx}, stdin: inW, stdout: outR, stock: stock}
	s.proc = r.startProc(name, cmd, logPath, logFile, outW, inR)
	r.t.Cleanup(func() {
		_ = s.stdin.Close()
		_ = s.stdout.Close()
	})
	in, out := io.Pipe()
	s.conn = acp.NewClientSideConnection(s.client, s, in)
	s.conn.SetLogger(slog.New(slog.DiscardHandler))
	go s.pump(out)
	return s
}

func (s *stdioClient) Write(p []byte) (int, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.record(&s.sent, p)
	return s.stdin.Write(p)
}

func (s *stdioClient) raw(t *testing.T, line string) {
	t.Helper()
	if _, err := s.Write([]byte(line + "\n")); err != nil {
		t.Fatalf("write %s: %v", line, err)
	}
}

func (s *stdioClient) pump(out *io.PipeWriter) {
	lines := bufio.NewScanner(s.stdout)
	lines.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for lines.Scan() {
		line := lines.Bytes()
		f := s.record(&s.got, line)
		if _, err := out.Write(append(bytes.Clone(line), '\n')); err != nil {
			return
		}
		if s.stock && len(f.ID) == 0 && strings.HasPrefix(f.Method, "_") {
			_, _ = s.Write([]byte(methodNotFoundReply + "\n"))
		}
	}
	_ = out.CloseWithError(lines.Err())
}

func (s *stdioClient) record(into *[]frame, line []byte) frame {
	var f frame
	_ = json.Unmarshal(bytes.TrimSpace(line), &f)
	s.fmu.Lock()
	*into = append(*into, f)
	s.fmu.Unlock()
	return f
}

func (s *stdioClient) frames() (sent, got []frame) {
	s.fmu.Lock()
	defer s.fmu.Unlock()
	return append([]frame(nil), s.sent...), append([]frame(nil), s.got...)
}

func (s *stdioClient) initialize(t *testing.T, meta acp.Meta) acp.InitializeResponse {
	t.Helper()
	resp, err := s.conn.Initialize(s.ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, ClientCapabilities: acp.ClientCapabilities{Meta: meta}})
	if err != nil {
		t.Fatalf("initialize: %v\n%s", err, tail(s.proc.log))
	}
	return resp
}

func (s *stdioClient) newSession(t *testing.T, r *rig, cwd string, meta acp.Meta) uuid.UUID {
	t.Helper()
	resp, err := s.conn.NewSession(s.ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}, Meta: meta})
	if err != nil {
		t.Fatalf("session/new: %v\n%s", err, tail(s.proc.log))
	}
	sid := uuid.MustParse(string(resp.SessionId))
	r.mu.Lock()
	r.sessions = append(r.sessions, sid)
	r.mu.Unlock()
	return sid
}

func (s *stdioClient) promptID(t *testing.T, text string) string {
	t.Helper()
	sent, _ := s.frames()
	for _, f := range sent {
		if f.Method != acp.AgentMethodSessionPrompt {
			continue
		}
		var params acp.PromptRequest
		if json.Unmarshal(f.Params, &params) == nil && len(params.Prompt) == 1 && params.Prompt[0].Text != nil && params.Prompt[0].Text.Text == text {
			return string(f.ID)
		}
	}
	t.Fatalf("no session/prompt sent with the text %q", text)
	return ""
}

func (s *stdioClient) errorLines() []string {
	data, _ := os.ReadFile(s.proc.log)
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "level=ERROR") {
			out = append(out, line)
		}
	}
	return out
}

func refusalOf(t *testing.T, err error) (int, legionacp.ErrorData) {
	t.Helper()
	var re *acp.RequestError
	if !errors.As(err, &re) {
		t.Fatalf("got %v, want a JSON-RPC error", err)
	}
	var data legionacp.ErrorData
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("the error %v holds no legionacp data: %v", re, err)
	}
	return re.Code, data
}

func (s *stdioClient) leave(t *testing.T) {
	t.Helper()
	if err := s.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, s.proc.role+" to exit once its standard input closed", func() bool {
		select {
		case <-s.proc.exited:
			return true
		default:
			return false
		}
	})
}

type answer struct {
	load    legionacp.LoadResult
	err     error
	head    int64
	updates []acp.SessionNotification
}

type asked struct {
	done chan struct{}
	answer
}

func newAsked() *asked { return &asked{done: make(chan struct{})} }

func (c *client) ask(a *asked, head func() int64, call func() (legionacp.LoadResult, error)) {
	sending := make(chan struct{})
	go func() {
		defer close(a.done)
		close(sending)
		a.load, a.err = call()
		a.head = head()
		a.updates = c.received()
	}()
	<-sending
}

func (a *asked) wait(t *testing.T, what string) answer {
	t.Helper()
	testwait.Receive(t, what, (<-chan struct{})(a.done))
	if a.err != nil {
		t.Fatalf("%s: %v", what, a.err)
	}
	return a.answer
}

func (c *client) loadFrom(sid uuid.UUID, dir string, after *int64) (legionacp.LoadResult, error) {
	req := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: dir, McpServers: []acp.McpServer{}}
	if after != nil {
		if err := req.Meta.Set(legionacp.KeyAfterSeq, *after); err != nil {
			return legionacp.LoadResult{}, err
		}
	}
	resp, err := c.conn.LoadSession(c.ctx, req)
	if err != nil {
		return legionacp.LoadResult{}, fmt.Errorf("session/load: %w", err)
	}
	var res legionacp.LoadResult
	if err := resp.Meta.Get(legionacp.KeyLoad, &res); err != nil {
		return res, fmt.Errorf("session/load's answer holds no %s: %w", legionacp.KeyLoad, err)
	}
	return res, nil
}

func (c *client) resume(sid uuid.UUID, dir string) (legionacp.LoadResult, error) {
	_, err := c.conn.ResumeSession(c.ctx, acp.ResumeSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		return legionacp.LoadResult{}, fmt.Errorf("session/resume (plan Task E3): %w", err)
	}
	return legionacp.LoadResult{}, nil
}

func (c *client) received() []acp.SessionNotification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]acp.SessionNotification(nil), c.updates...)
}
