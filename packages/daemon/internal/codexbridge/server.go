// Package codexbridge translates worker-shim frames to the native Codex app-server protocol.
package codexbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	queueRemoteEnv = "LEGION_CODEX_QUEUE_REMOTE"
	claimFileEnv   = "LEGION_CODEX_CLAIM_FILE"
)

// Config is a single launch's native command, private thread binding, and registration callback.
type Config struct {
	Argv             []string
	Env              []string
	Dir              string
	ThreadFile       string
	ResumeMarker     string
	ResumeThreadID   string
	ResumeTranscript string
	Marketplace      string
	ShellArgs        func(privateDir, dispatchDir string) ([]string, error)
	Register         func(context.Context, []string) error
	Warn             func(string)

	RequireDispatchPolicy bool

	// Lifecycle owns the role event input. Writes must be bounded or interrupted by Close.
	// A subprocess input also exposes Done, which closes when the subprocess exits.
	Lifecycle func(context.Context, []string) (io.WriteCloser, error)

	nativeOrigin    string
	recoveredThread threadMarker
	dispatch        *workerDispatchPolicy
}

// Run owns the native app server and bridges its private Unix socket to worker-shim.
func Run(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	if len(cfg.Argv) < 2 || !filepath.IsAbs(cfg.Argv[0]) {
		return errors.New("the Codex app-server command needs an absolute executable path")
	}
	if !filepath.IsAbs(cfg.Dir) {
		return errors.New("the Codex launch directory must be absolute")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := prepareNativeLaunch(&cfg)
	if err != nil {
		return err
	}
	if lock != nil {
		defer lock.Close()
	}
	socketBase := os.TempDir()
	if len(filepath.Join(socketBase, "legion-codex-0123456789", "queue.sock")) >= len(syscall.RawSockaddrUnix{}.Path) {
		socketBase = "/tmp"
	}
	dir, err := os.MkdirTemp(socketBase, "legion-codex-")
	if err != nil {
		return fmt.Errorf("create the private Codex queue directory: %w", err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "queue.sock")
	remote := "unix://" + socket
	args := append(slices.Clone(cfg.Argv[1:]), "--listen", remote)
	cfg.Env = append(shimwire.WithoutEnv(cfg.Env, queueRemoteEnv, claimFileEnv, launchLockFDEnv, workerProofEnv, "AGENT_SESSION_OMP_ID"),
		queueRemoteEnv+"="+remote, claimFileEnv+"="+filepath.Join(dir, "claim.json"))
	var dispatchDir string
	if cfg.RequireDispatchPolicy {
		if cfg.ShellArgs == nil {
			return errors.New("a managed Codex app server needs a protected worker shell")
		}
		cfg.dispatch, err = prepareWorkerDispatch(cfg)
		if err != nil {
			return err
		}
		dispatchDir = filepath.Dir(cfg.dispatch.proof)
	}
	if cfg.ShellArgs != nil {
		shellArgs, err := cfg.ShellArgs(dir, dispatchDir)
		if err != nil {
			return fmt.Errorf("protect the Codex worker shell: %w", err)
		}
		args = append(args, shellArgs...)
	}
	if cfg.dispatch != nil {
		startup, endStartup := context.WithTimeout(ctx, startupTimeout)
		err := cfg.dispatch.loadCatalog(startup, cfg)
		endStartup()
		if err != nil {
			return err
		}
		cfg.Env = append(cfg.Env, workerProofEnv+"="+cfg.dispatch.proof)
		args = append(args, cfg.dispatch.configArgs()...)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.Argv[0], args...)
	cmd.Env = cfg.Env
	cmd.Dir = cfg.Dir
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 3 * time.Second
	if lock != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, lock)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Codex app-server: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	defer func() {
		cancel()
		<-exited
	}()
	stream, err := connectNative(ctx, socket, exited)
	if err != nil {
		return err
	}
	defer stream.conn.Close()
	if cfg.dispatch != nil {
		cfg.dispatch.peer, err = authenticateWorkerPeer(stream.conn.UnderlyingConn(), cmd.Process.Pid, cfg.Argv[0])
		if err != nil {
			return fmt.Errorf("prove the private Codex socket peer: %w", err)
		}
	}
	unwatch := context.AfterFunc(ctx, func() { _ = stream.conn.Close() })
	defer unwatch()
	return serve(ctx, cfg, in, out, stream, stream)
}

func connectNative(ctx context.Context, path string, exited <-chan struct{}) (*socketStream, error) {
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	var network net.Dialer
	dialer := websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return network.DialContext(ctx, "unix", path)
		},
		HandshakeTimeout: 5 * time.Second,
	}
	retry := time.NewTicker(25 * time.Millisecond)
	defer retry.Stop()
	for {
		conn, reply, err := dialer.DialContext(ctx, "ws://localhost/", nil)
		if err == nil {
			conn.SetReadLimit(16 << 20)
			return &socketStream{conn: conn}, nil
		}
		if reply != nil {
			_ = reply.Body.Close()
			return nil, fmt.Errorf("Codex app-server refused the Unix socket handshake (HTTP %d)", reply.StatusCode)
		}
		select {
		case <-exited:
			return nil, errors.New("Codex app-server exited before opening its Unix socket")
		case <-ctx.Done():
			return nil, fmt.Errorf("connect to the private Codex app-server socket: %w", ctx.Err())
		case <-retry.C:
		}
	}
}

type socketStream struct {
	conn *websocket.Conn
	rest []byte
}

func (s *socketStream) Read(p []byte) (int, error) {
	if len(s.rest) == 0 {
		kind, data, err := s.conn.ReadMessage()
		if err != nil {
			return 0, err
		}
		if kind != websocket.TextMessage {
			return 0, errors.New("Codex app-server sent a non-text websocket frame")
		}
		s.rest = append(data, '\n')
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

func (s *socketStream) Write(p []byte) (int, error) {
	if err := s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return 0, err
	}
	if err := s.conn.WriteMessage(websocket.TextMessage, bytes.TrimSpace(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

type nativeMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *nativeRPCError `json:"error,omitempty"`
}

type nativeRPCError struct {
	Code int `json:"code"`
}

type nativeTurn struct {
	ID     string           `json:"id"`
	Status string           `json:"status"`
	Error  *nativeTurnError `json:"error"`
}

type nativeTurnError struct {
	Info json.RawMessage `json:"codexErrorInfo"`
}

type turnNotification struct {
	ThreadID string     `json:"threadId"`
	Turn     nativeTurn `json:"turn"`
}

type nativeHookNotification struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	Run      struct {
		EventName     string `json:"eventName"`
		HandlerType   string `json:"handlerType"`
		ExecutionMode string `json:"executionMode"`
		Scope         string `json:"scope"`
		Source        string `json:"source"`
		SourcePath    string `json:"sourcePath"`
		Status        string `json:"status"`
		Entries       []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"entries"`
	} `json:"run"`
}

type nativeItemNotification struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Item     struct {
		ID             string `json:"id"`
		Type           string `json:"type"`
		Tool           string `json:"tool"`
		Status         string `json:"status"`
		SenderThreadID string `json:"senderThreadId"`
		ClientID       string `json:"clientId"`
		Text           string `json:"text"`
		Content        []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"item"`
}

type nativeErrorNotification struct {
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	WillRetry bool            `json:"willRetry"`
	Error     nativeTurnError `json:"error"`
}

type wireRead[T any] struct {
	value T
	err   error
}

func receive[T any](ctx context.Context, read func() (T, error)) <-chan wireRead[T] {
	messages := make(chan wireRead[T])
	go func() {
		defer close(messages)
		for ctx.Err() == nil {
			value, err := read()
			select {
			case messages <- wireRead[T]{value, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return messages
}

func nativeReader(ctx context.Context, stdout io.Reader) <-chan wireRead[nativeMessage] {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	return receive(ctx, func() (nativeMessage, error) {
		var m nativeMessage
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return m, err
			}
			return m, io.EOF
		}
		if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
			return m, errors.New("malformed Codex app-server frame")
		}
		return m, nil
	})
}

func shimReader(ctx context.Context, in io.Reader) <-chan wireRead[shimwire.Frame] {
	reader := shimwire.NewReader(in)
	return receive(ctx, func() (shimwire.Frame, error) {
		line, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return nil, errors.New("malformed worker-shim frame")
		}
		return frame, nil
	})
}

func readNative(message wireRead[nativeMessage], ok bool) (nativeMessage, error) {
	if !ok || message.err != nil {
		err := message.err
		if err == nil {
			err = io.EOF
		}
		return nativeMessage{}, fmt.Errorf("read Codex app-server: %w", err)
	}
	return message.value, nil
}

func (b *bridge) sendNative(method string, id int, params any) error {
	msg := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id,omitempty"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{"2.0", id, method, params}
	if err := b.native.Encode(msg); err != nil {
		return fmt.Errorf("send Codex %s: %w", method, err)
	}
	return nil
}

func (b *bridge) nextRequest(method string, params any) (int, error) {
	b.nextID++
	return b.nextID, b.sendNative(method, b.nextID, params)
}

func rpcID(m nativeMessage) (int, bool) {
	var id int
	err := json.Unmarshal(m.ID, &id)
	return id, err == nil && id > 0
}

func (b *bridge) refuseNativeRequest(m nativeMessage) error {
	if len(m.ID) == 0 {
		return nil
	}
	return b.native.Encode(map[string]any{
		"jsonrpc": "2.0", "id": m.ID,
		"error": map[string]any{"code": -32601, "message": "The Legion bridge cannot answer this Codex request"},
	})
}

func (b *bridge) callStartup(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id, err := b.nextRequest(method, params)
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case read, ok := <-b.nativeMessages:
			m, err := readNative(read, ok)
			if err != nil {
				return nil, err
			}
			if m.Method != "" {
				if err := b.refuseNativeRequest(m); err != nil {
					return nil, err
				}
				continue
			}
			if reply, ok := rpcID(m); !ok || reply != id {
				continue
			}
			if m.Error != nil {
				return nil, fmt.Errorf("Codex %s refused with error code %d", method, m.Error.Code)
			}
			if len(m.Result) == 0 || string(m.Result) == "null" {
				return nil, fmt.Errorf("Codex %s returned no result", method)
			}
			return m.Result, nil
		}
	}
}
