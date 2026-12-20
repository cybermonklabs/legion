// Package acptap records an ACP connection over stdio. It runs an agent's command, passes each line
// the client writes to the agent's stdin and each line the agent writes to its stdout on to the
// client, unchanged, and writes every line to a JSONL log with its direction and time. It can also
// hand the client frames the agent never wrote (an Inject), to show how a client takes an update
// that no agent under test sends yet.
package acptap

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
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// The directions of a Record, and the exit's.
const (
	dirClientToAgent = "c2a"
	dirAgentToClient = "a2c"
	dirInjected      = "inj"
	dirExit          = "exit"
)

// stopDelay is how long the agent has to exit after the tap's context ends and it is sent SIGTERM,
// before it is killed; and how long the agent's stdout may stay open once the agent has exited, held
// by a process it started, before the tap stops reading it.
const stopDelay = 5 * time.Second

// Inject is a set of frames the tap writes to the client as if the agent had written them. A
// client shows an update only for a session it knows, and an injection is written before anyone
// knows the session's id, so each SessionPlaceholder in a frame is replaced with the sessionId of
// the request the injection follows.
type Inject struct {
	AfterResponseTo string   // ACP method; fires once, after the agent's response to the first request of that method is forwarded
	Frames          [][]byte // agent-to-client JSON-RPC frames, one per line
}

// SessionPlaceholder stands, inside a JSON string of an injected frame, for the session of the
// request the injection follows.
const SessionPlaceholder = "${sessionId}"

// Config is what Run taps.
type Config struct {
	Log     string   // JSONL file, created 0600 with O_EXCL
	Command []string // the agent's argv
	Injects []Inject
}

// Record is one line of the log. A blank line has neither Frame nor Bad.
type Record struct {
	TNs   int64           `json:"t_ns"`            // nanoseconds since the tap started, monotonic, when the tap had read the whole line
	Dir   string          `json:"dir"`             // "c2a", "a2c" or "inj"; "exit" on the last record
	Frame json.RawMessage `json:"frame,omitempty"` // a line that is valid JSON
	Bad   []byte          `json:"bad,omitempty"`   // a line that is not valid JSON or not UTF-8
	Exit  *int            `json:"exit,omitempty"`  // last record: the agent's exit code
}

// ParseInject reads the form "after-response:<method>=<file.jsonl>": the frames are the file's lines
// that are not blank, each of which must be JSON.
func ParseInject(spec string) (Inject, error) {
	rest, ok := strings.CutPrefix(spec, "after-response:")
	method, file, found := strings.Cut(rest, "=")
	if !ok || !found || method == "" || file == "" {
		return Inject{}, fmt.Errorf("inject %q is not after-response:<method>=<file.jsonl>", spec)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return Inject{}, fmt.Errorf("inject %q: %w", spec, err)
	}
	inject := Inject{AfterResponseTo: method}
	n := 0
	for line := range bytes.Lines(data) {
		n++
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			return Inject{}, fmt.Errorf("inject %q: line %d of %s is not JSON", spec, n, file)
		}
		inject.Frames = append(inject.Frames, line)
	}
	if len(inject.Frames) == 0 {
		return Inject{}, fmt.Errorf("inject %q: %s holds no frame", spec, file)
	}
	return inject, nil
}

// Run starts the agent and taps it until it exits: what clientIn carries goes to the agent's stdin,
// which closes when clientIn ends, the agent's stdout goes to clientOut and its stderr to stderr.
// Each line is forwarded first, then logged. When ctx ends the agent is sent SIGTERM, and killed if
// it has not exited stopDelay later. The log's last record is the agent's exit, written once the
// agent has exited and its stdout has ended; nothing the client sends after it is logged. Run
// answers the agent's exit code (128 plus the signal's number for an agent a signal ended), and an
// error when the tap could not start it or could not write its log.
func Run(ctx context.Context, cfg Config, clientIn io.Reader, clientOut, stderr io.Writer) (exitCode int, err error) {
	if len(cfg.Command) == 0 {
		return 1, errors.New("no agent command")
	}
	log, err := os.OpenFile(cfg.Log, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 1, fmt.Errorf("create the log: %w", err)
	}
	defer log.Close()
	t := &tap{log: log, start: time.Now()}
	for _, inject := range cfg.Injects {
		t.injects = append(t.injects, &pendingInject{Inject: inject})
	}

	cmd := exec.CommandContext(ctx, cfg.Command[0], cfg.Command[1:]...)
	cmd.Stderr = stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopDelay
	agentIn, err := cmd.StdinPipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Command[0], err)
	}
	// The agent's stdout is a pipe of the tap's own rather than StdoutPipe's, so the tap can wait for
	// the agent and read its stdout at once, and stop reading a stdout a child of the agent holds.
	agentOut, agentOutW, err := os.Pipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Command[0], err)
	}
	defer agentOut.Close()
	cmd.Stdout = agentOutW
	err = cmd.Start()
	agentOutW.Close()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Command[0], err)
	}

	go t.clientToAgent(clientIn, agentIn)
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		t.agentToClient(agentOut, clientOut)
	}()
	_ = cmd.Wait()
	select {
	case <-outDone:
	case <-time.After(stopDelay):
		agentOut.Close()
		<-outDone
	}
	code := exitStatus(cmd.ProcessState)
	t.write(Record{TNs: t.now(), Dir: dirExit, Exit: &code}, true)
	return code, t.logErr
}

// exitStatus is the code a shell would report for a process that ended in state.
func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

// tap is one Run's log and injections.
type tap struct {
	start time.Time

	mu     sync.Mutex // guards the fields below
	log    *os.File
	buf    bytes.Buffer
	closed bool
	logErr error

	injMu   sync.Mutex // guards each pendingInject's id and fired
	injects []*pendingInject
}

// pendingInject is an Inject and how far it has got: id is the JSON-RPC id of the first request of
// its method, compacted, nil until the client sends one, and session is that request's sessionId.
type pendingInject struct {
	Inject
	id      []byte
	session string
	fired   bool
}

// clientToAgent passes the client's lines to the agent until the client's input ends, then closes the
// agent's stdin. A line the agent can no longer take is still logged.
func (t *tap) clientToAgent(clientIn io.Reader, agentIn io.WriteCloser) {
	defer agentIn.Close()
	r := bufio.NewReader(clientIn)
	var buf []byte
	for {
		line, err := readLine(r, buf)
		buf = line
		if len(line) > 0 {
			at := t.now()
			frame := bytes.TrimSuffix(line, []byte("\n"))
			// The request is noted before the agent can see it, so its answer always finds it.
			t.noteRequest(frame)
			_, _ = agentIn.Write(line)
			t.logLine(at, dirClientToAgent, frame)
		}
		if err != nil {
			return
		}
	}
}

// agentToClient passes the agent's lines to the client until the agent's stdout ends, and writes an
// injection's frames right after the answer it waits for. A line the client can no longer take is
// still logged.
func (t *tap) agentToClient(agentOut io.Reader, clientOut io.Writer) {
	r := bufio.NewReader(agentOut)
	var buf []byte
	for {
		line, err := readLine(r, buf)
		buf = line
		if len(line) > 0 {
			at := t.now()
			frame := bytes.TrimSuffix(line, []byte("\n"))
			_, _ = clientOut.Write(line)
			t.logLine(at, dirAgentToClient, frame)
			for _, f := range t.firedBy(frame) {
				at := t.now()
				_, _ = clientOut.Write(append(f[:len(f):len(f)], '\n'))
				t.write(Record{TNs: at, Dir: dirInjected, Frame: f}, false)
			}
		}
		if err != nil {
			return
		}
	}
}

// readLine reads one line into buf's array, its newline included, however long it is. At the end of
// r it answers what is left, with no newline, and the reader's error.
func readLine(r *bufio.Reader, buf []byte) ([]byte, error) {
	buf = buf[:0]
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

func (t *tap) now() int64 { return time.Since(t.start).Nanoseconds() }

// logLine logs line as a frame when it is UTF-8 JSON, and as bad bytes otherwise.
func (t *tap) logLine(at int64, dir string, line []byte) {
	r := Record{TNs: at, Dir: dir}
	if utf8.Valid(line) && json.Valid(line) {
		r.Frame = line
	} else {
		r.Bad = line
	}
	t.write(r, false)
}

// write appends r to the log, unless the exit is already there; last marks the exit, after which
// the log takes nothing more. The first failure to write is Run's error.
func (t *tap) write(r Record, last bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = last
	t.buf.Reset()
	enc := json.NewEncoder(&t.buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(r)
	if err == nil {
		_, err = t.log.Write(t.buf.Bytes())
	}
	if err != nil && t.logErr == nil {
		t.logErr = fmt.Errorf("write the log: %w", err)
	}
}

// rpc is what the tap reads of a JSON-RPC frame.
type rpc struct {
	ID     json.RawMessage `json:"id"`
	Method *string         `json:"method"`
	Params json.RawMessage `json:"params"`
}

// noteRequest gives each injection that has seen no request of its method yet the id and session
// of frame, when frame is such a request.
func (t *tap) noteRequest(frame []byte) {
	t.injMu.Lock()
	defer t.injMu.Unlock()
	var msg *rpc
	for _, inject := range t.injects {
		if inject.id != nil {
			continue
		}
		if msg == nil {
			msg = &rpc{}
			if json.Unmarshal(frame, msg) != nil {
				return
			}
		}
		if msg.Method != nil && *msg.Method == inject.AfterResponseTo && msg.ID != nil {
			var params struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(msg.Params, &params)
			inject.id, inject.session = compact(msg.ID), params.SessionID
		}
	}
}

// firedBy marks fired each injection whose awaited response frame is, and answers their frames,
// each SessionPlaceholder in them replaced.
func (t *tap) firedBy(frame []byte) [][]byte {
	t.injMu.Lock()
	defer t.injMu.Unlock()
	var msg *rpc
	var frames [][]byte
	for _, inject := range t.injects {
		if inject.id == nil || inject.fired {
			continue
		}
		if msg == nil {
			msg = &rpc{}
			if json.Unmarshal(frame, msg) != nil || msg.Method != nil || msg.ID == nil {
				return nil
			}
		}
		if !bytes.Equal(compact(msg.ID), inject.id) {
			continue
		}
		inject.fired = true
		quoted, _ := json.Marshal(inject.session)
		session := quoted[1 : len(quoted)-1]
		for _, f := range inject.Frames {
			frames = append(frames, bytes.ReplaceAll(f, []byte(SessionPlaceholder), session))
		}
	}
	return frames
}

func compact(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}
	return b.Bytes()
}
