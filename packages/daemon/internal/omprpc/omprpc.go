// Package omprpc is a client of the pinned Oh My Pi's RPC mode, `omp --mode rpc`, over the child's
// stdin and stdout: it starts and owns one Oh My Pi process (Start, with the argv, environment and
// working directory its caller gives), writes commands to its stdin, one JSON object a line, reads
// the frames it writes to its stdout, one JSON object a line of at most 1 MiB (MAX_RPC_FRAME_BYTES,
// modes/rpc/rpc-frame.ts at v18.18.6-sami.20261201-121057), and, once the caller has negotiated
// protocol 2 (NegotiateProtocol), reassembles a frame Oh My Pi writes as rpc_chunk lines, up to
// 64 MiB (MAX_RPC_REASSEMBLED_BYTES); it hands each command's response to the call that sent it by
// the command's id (Call), delivers every other frame Oh My Pi writes as an event, in the order it
// wrote them (Events), and ends the process (Close). A frame of a type the pin does not write is
// logged and dropped, and so is a line that is no JSON object: neither ends the client.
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

// DefaultGrace is how long Close waits for Oh My Pi to exit on its own once its stdin is closed,
// before it signals the process group: Oh My Pi drains the work it accepted, disposes of its
// session and exits (runRpcMode's end, rpc-mode.ts).
const DefaultGrace = 5 * time.Second

const abortWait = 2 * time.Second

const maxLine = 4 << 20

const (
	maxReassembled = 64 << 20
	chunkPayload   = 256 << 10
	maxChunkID     = 128
)

const stderrKept = 16 << 10

// ErrExited is the error of a call whose answer never came because Oh My Pi's output ended: the
// process exited, or was ended.
var ErrExited = errors.New("omprpc: Oh My Pi's output ended")

// ErrWrite is the error of a command or frame that could not be written to Oh My Pi's stdin: once
// the process has closed its stdin, as it does when it exits, a write fails.
var ErrWrite = errors.New("omprpc: write to Oh My Pi")

// Spec is the Oh My Pi process to start: the program and its arguments, its whole environment and
// its working directory, the start the caller runs under (procgroup.Starter: procgroup.NoReaper
// for a process that reaps no child it did not start), how long Close waits for it to exit on its
// own (DefaultGrace when zero), and the logger dropped frames are logged on (slog.Default() when
// nil).
type Spec struct {
	Path  string
	Args  []string
	Env   []string
	Dir   string
	Start procgroup.Starter
	Grace time.Duration
	Log   *slog.Logger
}

// Client is one Oh My Pi process in RPC mode. Its methods are safe for concurrent use.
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

// Start starts the process spec names, in a process group of its own, and the client's reading of
// its output. It does not wait for Oh My Pi to be ready (Ready).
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
	go c.read()
	go c.pump()
	go c.wait(done)
	return c, nil
}

// Ready waits for Oh My Pi's ready frame. It answers ErrExited, with what the process wrote on
// stderr, when the process's output ends first, and ctx's error when ctx ends first.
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

// Call sends the command typ, with args's members (a struct or map that marshals to a JSON object,
// or nil for none), under an id of its own, and waits for its response. A response that is no
// success is an error naming the command, its error and its code. A call whose response never
// comes answers ErrExited once the process's output ends, and ctx's error when ctx ends first.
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

// Send writes frame, a frame no response answers (host_tool_result, extension_ui_response), as
// one line.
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

// Events are the frames Oh My Pi writes that answer no command, in the order it wrote them, every
// one of a type the pin writes (known). The channel is closed once the process's output has ended
// and every frame before the end was delivered. Frames wait, unbounded, for a reader: reading them
// is never what holds up Oh My Pi or a call's response.
func (c *Client) Events() <-chan Frame { return c.events }

// Exited is closed once the process has exited and been reaped.
func (c *Client) Exited() <-chan struct{} { return c.exited }

// ExitErr is how the process ended, as its Wait answered (nil for an exit 0), once Exited is
// closed.
func (c *Client) ExitErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waitErr
}

// Stderr is the end of what the process wrote on its stderr so far.
func (c *Client) Stderr() string { return c.stderr.String() }

const exclusiveStop = "OMP_SESSION_EXCLUSIVE=1 keeps it from moving to another id"

// SessionHeld says whether the process has exited because another process writes the session it
// resumed (exclusiveStop on its stderr).
func (c *Client) SessionHeld() bool {
	select {
	case <-c.exited:
		return strings.Contains(c.stderr.String(), exclusiveStop)
	default:
		return false
	}
}

// Pid is the process's id, which is also its process group's.
func (c *Client) Pid() int { return c.cmd.Process.Pid }

// Close ends the process: unless it has already exited, or an abort already succeeded (Abort), it
// sends abort, which stops a running turn and withdraws every host tool call still pending (abort
// in rpc-mode.ts), and waits up to abortWait for its answer; it closes stdin, on which Oh My Pi
// drains the work it accepted and exits; once the grace has passed with the process still there,
// it sends SIGTERM to the process group, and SIGKILL after procgroup.StopGraceNow; and it waits
// until the process has been reaped. A process that has not written its ready frame yet reads no
// command and holds no turn to drain, so it gets SIGTERM at once instead; before its RPC mode has
// registered its own teardown, the store that holds the session's lease gives the lease back as the
// process ends (rpc-mode.ts at the pin). Every signal goes to the group whose id is the started
// process's own. Close is safe to call more than once; each call returns once the process is
// reaped.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.end()
		<-c.exited
		close(c.closed)
	})
}

func (c *Client) end() {
	grace := c.grace
	select {
	case <-c.exited:
	default:
		select {
		case <-c.ready:
			if !c.aborted.Load() {
				ctx, cancel := context.WithTimeout(context.Background(), abortWait)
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
	if grace > 0 {
		select {
		case <-c.exited:
			return
		case <-time.After(grace):
		}
	}
	c.signal(syscall.SIGTERM)
	select {
	case <-c.exited:
		return
	case <-time.After(procgroup.StopGraceNow()):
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
