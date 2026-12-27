// Package reaper is the independent process supervisor of one executor generation. It owns every
// tool process of its generation, outlives the executor that started it, and answers one captured
// socket. A fork right is claimed once; an abort is irreversible; a started child is tracked by
// pid and start time, so a pid the kernel reused is never taken for it.
package reaper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/procreap"
)

var (
	// ErrGeneration is a client of another generation reaching this reaper.
	ErrGeneration = errors.New("reaper: the socket belongs to another generation")
	// ErrClaimed is a second claim of one attempt's fork right.
	ErrClaimed = errors.New("reaper: the attempt's fork right is already claimed")
	// ErrNoClaim is a start of an attempt whose fork right was never claimed.
	ErrNoClaim = errors.New("reaper: the attempt has no claimed fork right")
	// ErrAborted is a start of an attempt whose fork right was irrevocably aborted.
	ErrAborted = errors.New("reaper: the attempt was aborted and can never start a process")
	// ErrStarted is a second start of one attempt: its child is already tracked.
	ErrStarted = errors.New("reaper: the attempt already started its process")
)

// state is where one attempt's fork right stands. The transitions are claimed → aborted and
// claimed → started, and both ends are final.
type state int

const (
	claimed state = iota + 1
	aborted
	started
)

// Child is a tracked tool process: its pid and the start time that tells it from a later process
// the kernel gave the same pid.
type Child struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

type attempt struct {
	state state
	child Child
}

// Supervisor owns one generation's attempts and children.
type Supervisor struct {
	generation int64
	listener   net.Listener

	mu       sync.Mutex
	attempts map[uuid.UUID]*attempt
}

// Listen captures a socket for generation and owns it until Close.
func Listen(socket string, generation int64) (*Supervisor, error) {
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("reaper: listen: %w", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("reaper: socket mode: %w", err)
	}
	return &Supervisor{generation: generation, listener: l, attempts: map[uuid.UUID]*attempt{}}, nil
}

// Close stops answering. It kills nothing: the children outlive the socket, and the next
// executor of this generation reattaches to them.
func (s *Supervisor) Close() error { return s.listener.Close() }

// Serve answers connections until Close.
func (s *Supervisor) Serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.answer(conn)
	}
}

type request struct {
	Op         string    `json:"op"`
	Generation int64     `json:"generation"`
	Attempt    uuid.UUID `json:"attempt,omitzero"`
	Argv       []string  `json:"argv,omitempty"`
	Dir        string    `json:"dir,omitempty"`
}

type response struct {
	Error string `json:"error,omitempty"`
	Child Child  `json:"child,omitzero"`
	Live  bool   `json:"live,omitempty"`
}

func (s *Supervisor) answer(conn net.Conn) {
	defer conn.Close()
	lines := bufio.NewReader(conn)
	enc := json.NewEncoder(conn)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(response{Error: err.Error()})
			return
		}
		if req.Generation != s.generation {
			_ = enc.Encode(response{Error: ErrGeneration.Error()})
			return
		}
		if err := enc.Encode(s.do(req)); err != nil {
			return
		}
	}
}

func (s *Supervisor) do(req request) response {
	switch req.Op {
	case "hello":
		return response{}
	case "claim":
		return fail(s.Claim(req.Attempt))
	case "abort":
		return fail(s.Abort(req.Attempt))
	case "start":
		child, err := s.Start(req.Attempt, req.Argv, req.Dir)
		if err != nil {
			return fail(err)
		}
		return response{Child: child}
	case "live":
		return response{Live: s.Live()}
	}
	return response{Error: fmt.Sprintf("reaper: unknown operation %q", req.Op)}
}

func fail(err error) response {
	if err != nil {
		return response{Error: err.Error()}
	}
	return response{}
}

// Claim takes the attempt's one fork right. A second claim is refused, so no retry and no
// replacement launcher can fork again.
func (s *Supervisor) Claim(id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.attempts[id]; held {
		return ErrClaimed
	}
	s.attempts[id] = &attempt{state: claimed}
	return nil
}

// Abort gives up the attempt's fork right for good. It is idempotent, and it refuses to undo a
// start: a tracked child is evidence of a process, not a right to abandon.
func (s *Supervisor) Abort(id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, held := s.attempts[id]
	if !held {
		return ErrNoClaim
	}
	switch at.state {
	case started:
		return ErrStarted
	default:
		at.state = aborted
		return nil
	}
}

// Start forks the attempt's process and tracks it. It refuses an unclaimed attempt, an aborted
// one, and a second start.
func (s *Supervisor) Start(id uuid.UUID, argv []string, dir string) (Child, error) {
	s.mu.Lock()
	at, held := s.attempts[id]
	switch {
	case !held:
		s.mu.Unlock()
		return Child{}, ErrNoClaim
	case at.state == aborted:
		s.mu.Unlock()
		return Child{}, ErrAborted
	case at.state == started:
		s.mu.Unlock()
		return Child{}, ErrStarted
	}
	s.mu.Unlock()
	if len(argv) == 0 {
		return Child{}, errors.New("reaper: the attempt names no program")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return Child{}, fmt.Errorf("reaper: start: %w", err)
	}
	start, _ := procreap.StartTime(cmd.Process.Pid)
	child := Child{PID: cmd.Process.Pid, Start: start}
	go func() { _ = cmd.Wait() }()
	s.mu.Lock()
	defer s.mu.Unlock()
	at.state, at.child = started, child
	return child, nil
}

// Live reports whether any child of this generation is still running.
func (s *Supervisor) Live() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, at := range s.attempts {
		if at.state == started && procreap.Alive(at.child.PID, at.child.Start) {
			return true
		}
	}
	return false
}

// Client talks to one generation's captured socket.
type Client struct {
	generation int64
	conn       net.Conn
	lines      *bufio.Reader
	enc        *json.Encoder
	mu         sync.Mutex
}

// Dial reaches the reaper of generation on socket, and refuses a reaper of another generation.
func Dial(socket string, generation int64) (*Client, error) {
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("reaper: dial: %w", err)
	}
	c := &Client{generation: generation, conn: conn, lines: bufio.NewReader(conn), enc: json.NewEncoder(conn)}
	if _, err := c.ask(request{Op: "hello"}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) ask(req request) (response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	req.Generation = c.generation
	if err := c.enc.Encode(req); err != nil {
		return response{}, fmt.Errorf("reaper: send %s: %w", req.Op, err)
	}
	line, err := c.lines.ReadBytes('\n')
	if err != nil {
		return response{}, fmt.Errorf("reaper: read %s: %w", req.Op, err)
	}
	var res response
	if err := json.Unmarshal(line, &res); err != nil {
		return response{}, fmt.Errorf("reaper: decode %s: %w", req.Op, err)
	}
	return res, named(res.Error)
}

// named turns the reaper's answer back into this package's sentinels, so a caller can tell an
// aborted attempt from a claimed one across the socket.
func named(text string) error {
	switch text {
	case "":
		return nil
	case ErrGeneration.Error():
		return ErrGeneration
	case ErrClaimed.Error():
		return ErrClaimed
	case ErrNoClaim.Error():
		return ErrNoClaim
	case ErrAborted.Error():
		return ErrAborted
	case ErrStarted.Error():
		return ErrStarted
	}
	return errors.New(text)
}

func (c *Client) Claim(id uuid.UUID) error {
	_, err := c.ask(request{Op: "claim", Attempt: id})
	return err
}

func (c *Client) Abort(id uuid.UUID) error {
	_, err := c.ask(request{Op: "abort", Attempt: id})
	return err
}

func (c *Client) Start(id uuid.UUID, argv []string, dir string) (Child, error) {
	res, err := c.ask(request{Op: "start", Attempt: id, Argv: argv, Dir: dir})
	return res.Child, err
}

func (c *Client) Live() (bool, error) {
	res, err := c.ask(request{Op: "live"})
	return res.Live, err
}
