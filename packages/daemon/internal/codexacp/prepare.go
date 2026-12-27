package codexacp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	prepareTimeout  = 90 * time.Second
	nativeStopGrace = 3 * time.Second
	maxNativeFrame  = 16 << 20
)

// Config is one launch of a Codex agent: its executable, its private home, and the thread it continues.
type Config struct {
	Codex            string
	Env              []string
	Dir              string
	ThreadFile       string
	ResumeMarker     string
	ResumeThreadID   string
	ResumeTranscript string
	Marketplace      string
	Title            string

	start func(ctx context.Context) (io.ReadWriteCloser, error)

	nativeOrigin    string
	recoveredThread threadMarker
}

// Prepared is a Codex home that is ready for the ACP adapter: its plugin is installed and trusted, and its thread
// exists on disk. The adapter resumes ThreadID in Dir and never opens a session of its own. Dir is where the
// conversation's last turn ran, or the launch's own directory for a new conversation and for a checkout that is gone.
type Prepared struct {
	ThreadID   string
	Transcript string
	Dir        string
	lock       *os.File
}

// Lock is the claim's launch lock, for the adapter to inherit. It is nil for a launch outside a claim.
func (p *Prepared) Lock() *os.File { return p.lock }

// Close lets another launch take the claim. The caller closes it after the adapter and Codex have ended.
func (p *Prepared) Close() error {
	if p.lock == nil {
		return nil
	}
	return p.lock.Close()
}

// Prepare runs a short Codex app-server before the adapter starts. It opens and names a new thread, or checks the
// recorded one, writes the marker that a later launch resumes from, and installs and trusts the packaged plugin.
// The thread opens before the plugin is installed, so the short run starts none of the worker's own processes or hooks.
func Prepare(ctx context.Context, cfg Config) (prepared *Prepared, err error) {
	if !filepath.IsAbs(cfg.Codex) || !filepath.IsAbs(cfg.Dir) {
		return nil, errors.New("a Codex launch needs an absolute executable and an absolute working directory")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	home := shimwire.EnvValue(cfg.Env, "CODEX_HOME")
	if !filepath.IsAbs(home) || !filepath.IsAbs(cfg.ThreadFile) {
		return nil, errors.New("CODEX_HOME and LEGION_CODEX_THREAD_FILE must both be absolute")
	}
	lock, err := prepareNativeLaunch(&cfg)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil && lock != nil {
			_ = lock.Close()
		}
	}()
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, fmt.Errorf("open the private Codex home: %w", err)
	}
	defer func() { _ = root.Close() }()
	markerPath, err := withinHome(home, cfg.ThreadFile)
	if err != nil {
		return nil, fmt.Errorf("the Codex thread marker: %w", err)
	}
	kept, err := resumeThread(cfg, root, markerPath, home)
	if err != nil {
		return nil, err
	}
	if cfg.recoveredThread.ThreadID != "" {
		kept = cfg.recoveredThread
	}
	if err := enterCheckout(home, cfg.Dir); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	native, err := startNative(ctx, cfg)
	if err != nil {
		return nil, err
	}
	thread, dir, err := native.prepare(cfg, root, home, markerPath, kept)
	if err := errors.Join(err, native.stop()); err != nil {
		return nil, errors.Join(context.Cause(ctx), err)
	}
	return &Prepared{ThreadID: thread.ThreadID, Transcript: thread.TranscriptPath, Dir: dir, lock: lock}, nil
}

func (n *nativeServer) prepare(cfg Config, root *os.Root, home, markerPath string, kept threadMarker) (threadMarker, string, error) {
	if _, err := n.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "legion", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}); err != nil {
		return threadMarker{}, "", err
	}
	if err := n.send("initialized", 0, nil); err != nil {
		return threadMarker{}, "", err
	}
	marker, dir := kept, cfg.Dir
	if marker.ThreadID == "" {
		opened, err := n.openThread(cfg, root, home)
		if err != nil {
			return threadMarker{}, "", err
		}
		marker = opened
	} else {
		last, err := n.lastDirectory(marker.ThreadID)
		if err != nil {
			return threadMarker{}, "", err
		}
		if info, err := os.Stat(last); err == nil && info.IsDir() && last != dir {
			dir = last
			if err := enterCheckout(home, dir); err != nil {
				return threadMarker{}, "", err
			}
		}
	}
	if err := bindThread(cfg, root, home, markerPath, marker); err != nil {
		return threadMarker{}, "", err
	}
	if cfg.Marketplace != "" {
		if err := n.installEnvoy(root, home, cfg.Marketplace, dir); err != nil {
			return threadMarker{}, "", err
		}
	}
	return marker, dir, nil
}

func (n *nativeServer) lastDirectory(thread string) (string, error) {
	data, err := n.call("thread/read", map[string]any{"threadId": thread, "includeTurns": false})
	if err != nil {
		return "", err
	}
	var read struct {
		Thread struct {
			Cwd string `json:"cwd"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(data, &read); err != nil || !filepath.IsAbs(read.Thread.Cwd) {
		return "", errors.New("the answer to Codex thread/read names no directory of the conversation")
	}
	return read.Thread.Cwd, nil
}

type nativeServer struct {
	stream io.ReadWriteCloser
	lines  *bufio.Scanner
	nextID int
	close  func() error
}

type nativeMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error,omitempty"`
}

func startNative(ctx context.Context, cfg Config) (*nativeServer, error) {
	start := cfg.start
	if start == nil {
		start = cfg.startAppServer
	}
	stream, err := start(ctx)
	if err != nil {
		return nil, fmt.Errorf("start Codex app-server: %w", err)
	}
	lines := bufio.NewScanner(stream)
	lines.Buffer(make([]byte, 64<<10), maxNativeFrame)
	end := sync.OnceValue(stream.Close)
	context.AfterFunc(ctx, func() { _ = end() })
	return &nativeServer{stream: stream, lines: lines, close: end}, nil
}

func (n *nativeServer) stop() error {
	if err := n.close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("end Codex app-server: %w", err)
	}
	return nil
}

func (n *nativeServer) send(method string, id int, params any) error {
	message := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id,omitempty"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{"2.0", id, method, params}
	if err := json.NewEncoder(n.stream).Encode(message); err != nil {
		return fmt.Errorf("send Codex %s: %w", method, err)
	}
	return nil
}

func (n *nativeServer) call(method string, params any) (json.RawMessage, error) {
	n.nextID++
	if err := n.send(method, n.nextID, params); err != nil {
		return nil, err
	}
	for n.lines.Scan() {
		var m nativeMessage
		if err := json.Unmarshal(n.lines.Bytes(), &m); err != nil {
			return nil, fmt.Errorf("the answer to Codex %s is a malformed frame", method)
		}
		if m.Method != "" {
			if len(m.ID) != 0 {
				if err := json.NewEncoder(n.stream).Encode(map[string]any{
					"jsonrpc": "2.0", "id": m.ID,
					"error": map[string]any{"code": -32601, "message": "Legion's Codex preparation cannot answer this request"},
				}); err != nil {
					return nil, fmt.Errorf("refuse a Codex request: %w", err)
				}
			}
			continue
		}
		var id int
		if json.Unmarshal(m.ID, &id) != nil || id != n.nextID {
			continue
		}
		if m.Error != nil {
			return nil, fmt.Errorf("the Codex request %s was refused with error code %d", method, m.Error.Code)
		}
		if len(m.Result) == 0 || string(m.Result) == "null" {
			return nil, fmt.Errorf("the answer to Codex %s has no result", method)
		}
		return bytes.Clone(m.Result), nil
	}
	err := n.lines.Err()
	if err == nil {
		err = io.EOF
	}
	return nil, fmt.Errorf("read Codex app-server's answer to %s: %w", method, err)
}

type appServerProcess struct {
	io.Reader
	io.WriteCloser
	command *exec.Cmd
}

func (cfg Config) startAppServer(ctx context.Context) (io.ReadWriteCloser, error) {
	command := exec.CommandContext(ctx, cfg.Codex, "app-server")
	command.Env = shimwire.WithoutEnv(cfg.Env, launchLockFDEnv)
	command.Dir = cfg.Dir
	command.Cancel = func() error { return command.Process.Signal(os.Interrupt) }
	command.WaitDelay = nativeStopGrace
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	return &appServerProcess{Reader: stdout, WriteCloser: stdin, command: command}, nil
}

func (p *appServerProcess) Close() error {
	err := p.WriteCloser.Close()
	kill := time.AfterFunc(nativeStopGrace, func() { _ = p.command.Process.Kill() })
	defer kill.Stop()
	return errors.Join(err, p.command.Wait())
}
