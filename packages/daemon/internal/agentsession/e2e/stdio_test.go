package e2e

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type stdioClient struct {
	*client
	stdin *os.File
	wire  *wire
	proc  *proc
}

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
	inR, inW, err := os.Pipe()
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		_ = inR.Close()
		_ = inW.Close()
	})
	outR, outW, err := os.Pipe()
	if err != nil {
		r.t.Fatal(err)
	}
	w := newWire(outR)
	r.t.Cleanup(func() {
		w.free()
		_ = outR.Close()
		_ = outW.Close()
	})
	r.mu.Lock()
	r.started++
	name := fmt.Sprintf("%s-stdio-%02d", role, r.started)
	r.mu.Unlock()
	logPath := filepath.Join(r.dir, name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(binary(r.t, "legion-harness"), r.args(role)...)
	cmd.Dir = r.workDir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMPDIR=" + os.TempDir()}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, logFile
	s := &stdioClient{client: &client{ctx: r.ctx}, stdin: inW, wire: w}
	s.proc = r.startProc(name, cmd, logPath, logFile, outW, inR)
	s.conn = acp.NewClientSideConnection(s.client, inW, w)
	s.conn.SetLogger(slog.New(slog.DiscardHandler))
	init := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := init.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := s.conn.Initialize(r.ctx, init); err != nil {
		r.t.Fatalf("initialize %s: %v\n%s", name, err, tail(logPath))
	}
	return s
}

func (s *stdioClient) reach(t *testing.T, who string, last int64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%s to show seq %d", who, last), func() bool {
		return highestSeq(shownOf(s.received())) >= last
	})
}

func (s *stdioClient) leave(t *testing.T) []shownUpdate {
	t.Helper()
	if err := s.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, s.proc.role+" to exit once its standard input closed", (<-chan struct{})(s.proc.exited))
	testwait.Receive(t, s.proc.role+"'s standard output to end", (<-chan struct{})(s.wire.ended))
	return s.wire.shown()
}

type asked struct {
	done chan struct{}
	load legionacp.LoadResult
	err  error
}

func newAsked() *asked { return &asked{done: make(chan struct{})} }

func (a *asked) send(call func() (legionacp.LoadResult, error)) {
	go func() {
		defer close(a.done)
		a.load, a.err = call()
	}()
}

func (a *asked) wait(t *testing.T, what string) legionacp.LoadResult {
	t.Helper()
	testwait.Receive(t, what, (<-chan struct{})(a.done))
	if a.err != nil {
		t.Fatalf("%s: %v", what, a.err)
	}
	return a.load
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
