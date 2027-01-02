package omprpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const DefaultGrace = 5 * time.Second

// DefaultExitGrace is how long Close waits after SIGTERM before it kills the process group: Oh My Pi's own cleanup pass on SIGTERM runs for up to 10s, and its last session writes land within it.
const DefaultExitGrace = 12 * time.Second

const abortWait = 2 * time.Second

const maxLine = 4 << 20

const (
	maxReassembled = 64 << 20
	chunkPayload   = 256 << 10
	maxChunkID     = 128
)

const stderrKept = 16 << 10

var ErrExited = errors.New("omprpc: Oh My Pi's output ended")

var ErrWrite = errors.New("omprpc: write to Oh My Pi")

type Spec struct {
	Path  string
	Args  []string
	Env   []string
	Dir   string
	Start procgroup.Starter
	Grace time.Duration
	Log   *slog.Logger

	RelayContext context.Context
}

type Client struct {
	cmd    *exec.Cmd
	log    *slog.Logger
	grace  time.Duration
	stdin  io.WriteCloser
	stdout *os.File
	stderr *tail

	writeMu sync.Mutex
	nextID  uint64

	mu       sync.Mutex
	pending  map[string]chan Response
	queue    []Frame
	readDone bool
	notify   chan struct{}
	waitErr  error

	events    chan Frame
	ready     chan struct{}
	readyOnce sync.Once
	readyAt   Ready
	readEnd   chan struct{}
	exited    chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
	aborted   atomic.Bool
	chunks    *chunkedFrame
}

type chunkedFrame struct {
	id         string
	count      int
	byteLength int
	read       int
	data       []byte
}

func Start(spec Spec) (*Client, error) {
	if spec.Start == nil {
		return nil, errors.New("omprpc: the spec names no start")
	}
	c := &Client{
		log: spec.Log, grace: spec.Grace, stderr: &tail{limit: stderrKept},
		pending: map[string]chan Response{}, notify: make(chan struct{}, 1),
		events: make(chan Frame), ready: make(chan struct{}), readEnd: make(chan struct{}), exited: make(chan struct{}),
		closed: make(chan struct{}),
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	if c.grace <= 0 {
		c.grace = DefaultGrace
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Env, cmd.Dir = spec.Env, spec.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = c.stderr
	cmd.WaitDelay = procgroup.WaitDelayNow()
	stdout, writeEnd, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("omprpc: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdout.Close()
		_ = writeEnd.Close()
		return nil, fmt.Errorf("omprpc: %w", err)
	}
	cmd.Stdout = writeEnd
	done, err := spec.Start(cmd)
	_ = writeEnd.Close()
	if err != nil {
		_ = stdout.Close()
		return nil, fmt.Errorf("omprpc: start %s: %w", spec.Path, err)
	}
	c.cmd, c.stdin, c.stdout = cmd, stdin, stdout
	if pipe, ok := stdin.(*os.File); ok && spec.RelayContext != nil {
		stop := context.AfterFunc(spec.RelayContext, func() {
			_ = pipe.SetWriteDeadline(time.Now().Add(abortWait))
		})
		localDone := done
		done = func() { stop(); localDone() }
	}
	go c.read()
	go c.pump()
	go c.wait(done)
	return c, nil
}

func (c *Client) Ready(ctx context.Context) (Ready, error) {
	select {
	case <-c.ready:
		return c.readyAt, nil
	case <-c.readEnd:
		select {
		case <-c.ready:
			return c.readyAt, nil
		default:
		}
		return Ready{}, c.exitError()
	case <-ctx.Done():
		return Ready{}, ctx.Err()
	}
}

func (c *Client) Call(ctx context.Context, typ string, args any) (Response, error) {
	id, frame, err := c.command(typ, args)
	if err != nil {
		return Response{}, err
	}
	answer := make(chan Response, 1)
	c.mu.Lock()
	if c.readDone {
		c.mu.Unlock()
		return Response{}, c.exitError()
	}
	c.pending[id] = answer
	c.mu.Unlock()
	if err := c.write(frame); err != nil {
		c.forget(id)
		return Response{}, err
	}
	select {
	case resp, ok := <-answer:
		if !ok {
			return Response{}, c.exitError()
		}
		if !resp.Success {
			if resp.Code != "" {
				return resp, fmt.Errorf("omprpc: %s failed (%s): %s", typ, resp.Code, resp.Error)
			}
			return resp, fmt.Errorf("omprpc: %s failed: %s", typ, resp.Error)
		}
		return resp, nil
	case <-ctx.Done():
		c.forget(id)
		return Response{}, ctx.Err()
	}
}

func (c *Client) command(typ string, args any) (string, []byte, error) {
	members := map[string]json.RawMessage{}
	if args != nil {
		encoded, err := json.Marshal(args)
		if err != nil {
			return "", nil, fmt.Errorf("omprpc: %s: %w", typ, err)
		}
		if err := json.Unmarshal(encoded, &members); err != nil {
			return "", nil, fmt.Errorf("omprpc: %s's arguments are no JSON object: %w", typ, err)
		}
	}
	c.mu.Lock()
	c.nextID++
	id := "legion-" + strconv.FormatUint(c.nextID, 10)
	c.mu.Unlock()
	members["id"], _ = json.Marshal(id)
	members["type"], _ = json.Marshal(typ)
	frame, err := json.Marshal(members)
	if err != nil {
		return "", nil, fmt.Errorf("omprpc: %s: %w", typ, err)
	}
	return id, frame, nil
}

func (c *Client) forget(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) Send(frame any) error {
	encoded, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("omprpc: %w", err)
	}
	return c.write(encoded)
}

func (c *Client) write(frame []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(append(frame, '\n')); err != nil {
		return fmt.Errorf("%w: %w", ErrWrite, err)
	}
	return nil
}

func (c *Client) Events() <-chan Frame { return c.events }

func (c *Client) Exited() <-chan struct{} { return c.exited }

func (c *Client) ExitErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waitErr
}

func (c *Client) Stderr() string { return c.stderr.String() }

const exclusiveStop = "OMP_SESSION_EXCLUSIVE=1 keeps it from moving to another id"

func (c *Client) SessionHeld() bool {
	select {
	case <-c.exited:
		return strings.Contains(c.stderr.String(), exclusiveStop)
	default:
		return false
	}
}

func (c *Client) Pid() int { return c.cmd.Process.Pid }

func (c *Client) Close() {
	c.closeWithin(context.Background(), false, false)
}

// CloseRelay stops and reaps the local relay, giving it until ctx's deadline to carry back
// the remote exit frame. The answer already tried RPC abort. On cancellation stop the relay
// explicitly rather than only closing the child's stdin.
func (c *Client) CloseRelay(ctx context.Context, canceled bool) {
	c.closeWithin(ctx, true, canceled)
}

func (c *Client) closeWithin(ctx context.Context, relay, canceled bool) {
	c.closeOnce.Do(func() {
		c.end(ctx, relay, canceled)
		<-c.exited
		close(c.closed)
	})
}

func (c *Client) end(ctx context.Context, relay, canceled bool) {
	grace := c.grace
	select {
	case <-c.exited:
		_ = c.stdin.Close()
		return
	default:
		select {
		case <-c.ready:
			if !relay && !c.aborted.Load() {
				ctx, cancel := context.WithTimeout(ctx, abortWait)
				if err := c.Abort(ctx); err != nil && !errors.Is(err, ErrExited) {
					c.log.Debug("omprpc: abort before close", "pid", c.Pid(), "err", err)
				}
				cancel()
			}
		default:
			grace = 0
		}
	}
	_ = c.stdin.Close()
	if grace > 0 && !canceled {
		select {
		case <-c.exited:
			return
		case <-time.After(grace):
		case <-ctx.Done():
		}
	}
	c.signal(syscall.SIGTERM)
	if relay {
		// The runner owns remote escalation. Keep the relay alive to receive its result.
		select {
		case <-c.exited:
			return
		case <-ctx.Done():
		}
		c.signal(syscall.SIGKILL)
		return
	}
	select {
	case <-c.exited:
		return
	case <-time.After(DefaultExitGrace):
	}
	c.signal(syscall.SIGKILL)
}

func (c *Client) signal(sig syscall.Signal) {
	if f := fault.ProcKillError(syscall.Kill(-c.cmd.Process.Pid, sig)); f != nil && f.Class != fault.Gone {
		c.log.Warn("omprpc: signal Oh My Pi's process group", "pid", c.cmd.Process.Pid, "signal", sig.String(), "err", f.Err)
	}
}

func (c *Client) wait(done func()) {
	err := c.cmd.Wait()
	done()
	c.mu.Lock()
	c.waitErr = err
	c.mu.Unlock()
	c.signal(syscall.SIGKILL)
	close(c.exited)
	select {
	case <-c.readEnd:
	case <-time.After(procgroup.WaitDelayNow()):
		_ = c.stdout.Close()
	}
}

func (c *Client) exitError() error {
	select {
	case <-c.exited:
		if err := c.ExitErr(); err != nil {
			return fmt.Errorf("%w (%v): %s", ErrExited, err, c.stderr.String())
		}
	case <-time.After(procgroup.WaitDelayNow()):
	}
	if stderr := c.stderr.String(); stderr != "" {
		return fmt.Errorf("%w: %s", ErrExited, stderr)
	}
	return ErrExited
}

func (c *Client) read() {
	reader := bufio.NewReaderSize(c.stdout, 64<<10)
	for {
		line, tooLong, err := readLine(reader, maxLine)
		switch {
		case tooLong:
			c.log.Warn("omprpc: Oh My Pi wrote a line longer than any frame; dropped", "limit", maxLine)
		case len(line) > 0:
			c.dispatch(line)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				c.log.Warn("omprpc: read Oh My Pi's output", "err", err)
			}
			break
		}
	}
	_ = c.stdout.Close()
	c.mu.Lock()
	c.readDone = true
	pending := c.pending
	c.pending = map[string]chan Response{}
	c.mu.Unlock()
	for _, answer := range pending {
		close(answer)
	}
	close(c.readEnd)
	c.wake()
}

func readLine(reader *bufio.Reader, limit int) (line []byte, tooLong bool, err error) {
	for {
		chunk, err := reader.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > limit {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSuffix(line, []byte{'\n'}), tooLong, err
	}
}

func (c *Client) dispatch(line []byte) {
	var head struct {
		Type string `json:"type"`
	}
	if len(line) == 0 {
		return
	}
	if err := json.Unmarshal(line, &head); err != nil || head.Type == "" {
		c.log.Warn("omprpc: Oh My Pi wrote a line that is no frame", "line", clip(line))
		return
	}
	if head.Type == typeChunk {
		c.reassemble(line)
		return
	}
	if c.chunks != nil {
		c.log.Warn("omprpc: Oh My Pi wrote a frame inside a chunked one; the chunked frame is dropped", "chunk", c.chunks.id, "type", head.Type)
		c.chunks = nil
	}
	switch head.Type {
	case typeResponse:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			c.log.Warn("omprpc: Oh My Pi wrote a response that does not decode", "err", err, "line", clip(line))
			return
		}
		c.mu.Lock()
		answer, ok := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		fenced := ok && resp.Command == "abort"
		if fenced {
			c.queue = append(c.queue, Frame{Type: TypeAbortAnswered})
		}
		c.mu.Unlock()
		if !ok {
			c.log.Warn("omprpc: a response no call waits for", "id", resp.ID, "command", resp.Command, "success", resp.Success, "error", resp.Error)
			return
		}
		if fenced {
			c.wake()
		}
		answer <- resp
	case typeReady:
		c.readyOnce.Do(func() {
			if err := json.Unmarshal(line, &c.readyAt); err != nil {
				c.log.Warn("omprpc: Oh My Pi wrote a ready frame that does not decode", "err", err)
			}
			close(c.ready)
		})
	default:
		if !known[head.Type] {
			c.log.Warn("omprpc: Oh My Pi wrote a frame of a type the client does not know", "type", head.Type, "line", clip(line))
			return
		}
		c.mu.Lock()
		c.queue = append(c.queue, Frame{Type: head.Type, Raw: line})
		c.mu.Unlock()
		c.wake()
	}
}

func (c *Client) reassemble(line []byte) {
	var chunk struct {
		ChunkID    string `json:"chunkId"`
		Index      int    `json:"index"`
		Count      int    `json:"count"`
		ByteLength int    `json:"byteLength"`
		Data       string `json:"data"`
	}
	drop := func(why string) {
		c.log.Warn("omprpc: Oh My Pi wrote an rpc_chunk line that breaks its frame; the chunked frame is dropped", "why", why, "chunk", chunk.ChunkID, "index", chunk.Index)
		c.chunks = nil
	}
	if err := json.Unmarshal(line, &chunk); err != nil {
		drop(err.Error())
		return
	}
	if chunk.ChunkID == "" || len(chunk.ChunkID) > maxChunkID || chunk.Count < 1 || chunk.Index < 0 || chunk.Index >= chunk.Count ||
		chunk.ByteLength < 1 || chunk.ByteLength > maxReassembled || chunk.Count > (maxReassembled+chunkPayload-1)/chunkPayload {
		drop("its metadata is out of bounds")
		return
	}
	data, err := base64.StdEncoding.DecodeString(chunk.Data)
	if err != nil || len(data) > chunkPayload {
		drop("its data is no base64 of at most 256 KiB")
		return
	}
	switch {
	case chunk.Index == 0:
		if c.chunks != nil {
			drop(fmt.Sprintf("it opens a frame while frame %q, %d of its %d lines read, is not whole", c.chunks.id, c.chunks.read, c.chunks.count))
		}
		c.chunks = &chunkedFrame{id: chunk.ChunkID, count: chunk.Count, byteLength: chunk.ByteLength, data: make([]byte, 0, chunk.ByteLength)}
	case c.chunks == nil || c.chunks.id != chunk.ChunkID || c.chunks.count != chunk.Count || c.chunks.byteLength != chunk.ByteLength || c.chunks.read != chunk.Index:
		drop("it is not the next line of the frame being reassembled")
		return
	}
	frame := c.chunks
	frame.data = append(frame.data, data...)
	frame.read++
	if len(frame.data) > frame.byteLength {
		drop("its frame runs past its byteLength")
		return
	}
	if frame.read < frame.count {
		return
	}
	c.chunks = nil
	if len(frame.data) != frame.byteLength {
		drop("its frame is shorter than its byteLength")
		return
	}
	c.dispatch(frame.data)
}

func (c *Client) wake() {
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *Client) pump() {
	defer close(c.events)
	for {
		c.mu.Lock()
		if len(c.queue) == 0 {
			done := c.readDone
			c.mu.Unlock()
			if done {
				return
			}
			select {
			case <-c.notify:
			case <-c.closed:
				return
			}
			continue
		}
		next := c.queue[0]
		c.queue[0] = Frame{}
		c.queue = c.queue[1:]
		c.mu.Unlock()
		select {
		case c.events <- next:
		case <-c.closed:
			return
		}
	}
}

func clip(line []byte) string {
	const shown = 512
	if len(line) > shown {
		return string(line[:shown]) + "…"
	}
	return string(line)
}

type tail struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(p) >= t.limit {
		t.data = append(t.data[:0], p[len(p)-t.limit:]...)
		return len(p), nil
	}
	if over := len(t.data) + len(p) - t.limit; over > 0 {
		t.data = append(t.data[:0], t.data[over:]...)
	}
	t.data = append(t.data, p...)
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.data)
}
