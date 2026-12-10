// Package holdnative hosts the writer hold on owned external processes on Linux.
// Only the external-process harness imports it; it is not a production host selector.
package holdnative

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/infra/writerhold"
)

// ErrNotRunning means this owner has no live generation of a process.
var ErrNotRunning = errors.New("owned process is not running")

// Run owns a new private subdirectory of the caller's directory and only the children
// it starts. Stop never removes files, signals a process group or adopts an existing PID.
// Lifecycle operations are serialized, including a Host's entire physical restart.
type Run struct {
	dir       string
	lifecycle chan struct{}
	mu        sync.Mutex
	processes []*Process
	closed    bool
	pins      map[string]*os.File
}

// NewRun creates a private directory under parent, which must already exist.
// The caller retains it for evidence and decides when to remove it.
func NewRun(parent string) (*Run, error) {
	if !filepath.IsAbs(parent) {
		return nil, errors.New("the run's parent directory must be absolute")
	}
	dir, err := os.MkdirTemp(parent, "holdnative-")
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"logs", "keys"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return nil, err
		}
	}
	return &Run{dir: dir, lifecycle: make(chan struct{}, 1)}, nil
}

func (r *Run) Dir() string { return r.dir }

// Command starts a binary directly, with exactly Env, not the driver's environment.
// Path and Dir are absolute; Dir must be inside Run.Dir(). Args excludes argv[0].
// Secrets belong in files or Env, never Args. Neither Args nor Env is logged here.
type Command struct {
	Name, Path, Dir string
	Args, Env       []string
}

// Process is one logical child across its generations. Its command is immutable.
// Each successful start has one waiter and a separate retained combined log.
type Process struct {
	run     *Run
	command Command
	mu      sync.Mutex
	next    uint64
	history []*generation
}

type generation struct {
	cmd  *exec.Cmd
	id   Identity
	done chan struct{}
	exit writerhold.Exit
	err  error
}

// Identity distinguishes PID reuse as well as restarts. StartTicks is Linux's
// /proc/<pid>/stat starttime, in clock ticks since boot, not a wall-clock estimate.
type Identity struct {
	Name       string
	PID        int
	StartTicks uint64
	Generation uint64
	StartedAt  time.Time
	LogPath    string
}

func (id Identity) String() string {
	return fmt.Sprintf("%s[pid=%d,start_ticks=%d,generation=%d]", id.Name, id.PID, id.StartTicks, id.Generation)
}

// ProcessState retains the identity and observed wait status of every generation.
// Reaped means cmd.Wait finished, not merely that a signal was sent.
type ProcessState struct {
	Identity Identity
	Reaped   bool
	Exit     writerhold.Exit
}

// ProcessFacts are kernel observations of a live owned child. Command includes argv[0].
// Environment can hold credentials; callers must not print it in proof output.
type ProcessFacts struct {
	Identity    Identity
	Executable  string
	Digest      string
	Directory   string
	Command     []string
	Environment []string
}

// NewProcess declares a child without starting it. A name is unique for the run.
func (r *Run) NewProcess(command Command) (*Process, error) {
	if !fileName(command.Name) || !filepath.IsAbs(command.Path) {
		return nil, errors.New("a child needs a file-name name and an absolute executable path")
	}
	path, err := filepath.EvalSymlinks(command.Path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return nil, errors.New("the child's executable is not an executable regular file")
	}
	dir, err := r.directory(command.Dir)
	if err != nil {
		return nil, err
	}
	if _, err := environment(command.Env); err != nil {
		return nil, err
	}
	command.Path, command.Dir = path, dir
	command.Args = slices.Clone(command.Args)
	command.Env = append([]string{}, command.Env...)
	p := &Process{run: r, command: command}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("the run has stopped")
	}
	for _, old := range r.processes {
		if old.command.Name == command.Name {
			return nil, fmt.Errorf("child %q is already declared", command.Name)
		}
	}
	r.processes = append(r.processes, p)
	return p, nil
}

func fileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
}

// pinDirectory keeps an observed store inode allocated until the run stops, so
// removing/recreating a directory cannot reuse its step-1 device/inode identity.
func (r *Run) pinDirectory(path string) (os.FileInfo, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	key := fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		_ = file.Close()
		return nil, errors.New("the run has stopped")
	}
	if r.pins == nil {
		r.pins = map[string]*os.File{}
	}
	if r.pins[key] == nil {
		r.pins[key] = file
	} else {
		_ = file.Close()
	}
	return info, nil
}

func (r *Run) directory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("an owned directory's path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(r.dir, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("the directory is outside this run")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("the owned path is not a directory")
	}
	return resolved, nil
}

func (r *Run) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case r.lifecycle <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Run) unlock() { <-r.lifecycle }

// Start starts a new generation, without tying its lifetime to ctx. The caller must
// Stop the run on every exit path. WaitListening can await a port after all peers start.
func (p *Process) Start(ctx context.Context) (Identity, error) {
	if err := p.run.lock(ctx); err != nil {
		return Identity{}, err
	}
	defer p.run.unlock()
	return p.start(ctx)
}

func (p *Process) start(ctx context.Context) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	p.run.mu.Lock()
	closed := p.run.closed
	p.run.mu.Unlock()
	if closed {
		return Identity{}, errors.New("the run has stopped")
	}
	if g := p.current(); g != nil && !finished(g) {
		return Identity{}, fmt.Errorf("%s is already running", g.id)
	}
	p.mu.Lock()
	p.next++
	number := p.next
	p.mu.Unlock()
	logPath := filepath.Join(p.run.dir, "logs", fmt.Sprintf("%s-%06d.log", p.command.Name, number))
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Identity{}, err
	}
	cmd := exec.Command(p.command.Path, p.command.Args...)
	cmd.Dir, cmd.Env = p.command.Dir, p.command.Env
	cmd.Stdout, cmd.Stderr = log, log
	started := time.Now()
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return Identity{}, fmt.Errorf("start child %s: %w", p.command.Name, err)
	}
	// Read starttime before starting the waiter: even an already-exited child
	// remains ours, unreaped, while this stat is read.
	stat, statErr := processStat(cmd.Process.Pid)
	g := &generation{cmd: cmd, done: make(chan struct{}), id: Identity{
		Name: p.command.Name, PID: cmd.Process.Pid, StartTicks: stat.start,
		Generation: number, StartedAt: started, LogPath: logPath,
	}}
	p.mu.Lock()
	p.history = append(p.history, g)
	p.mu.Unlock()
	go func() {
		err := cmd.Wait()
		_ = log.Close()
		p.mu.Lock()
		g.exit, g.err = waitExit(cmd.ProcessState), err
		close(g.done)
		p.mu.Unlock()
	}()
	if statErr != nil {
		_ = cmd.Process.Kill()
		return g.id, fmt.Errorf("read new child %s's identity: %w", p.command.Name, statErr)
	}
	return g.id, nil
}

func (p *Process) current() *generation {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.history) == 0 {
		return nil
	}
	return p.history[len(p.history)-1]
}

func finished(g *generation) bool {
	select {
	case <-g.done:
		return true
	default:
		return false
	}
}

// History returns copies, including old generations after a restart.
func (p *Process) History() []ProcessState {
	p.mu.Lock()
	defer p.mu.Unlock()
	states := make([]ProcessState, len(p.history))
	for i, g := range p.history {
		states[i] = ProcessState{Identity: g.id, Reaped: finished(g), Exit: g.exit}
	}
	return states
}

func waitExit(state *os.ProcessState) writerhold.Exit {
	if state == nil {
		return writerhold.Exit{}
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		return writerhold.Exit{}
	}
	exit := writerhold.Exit{Seen: true, Code: int32(state.ExitCode()), Reason: state.String()}
	if status.Signaled() {
		exit.Signal = int32(status.Signal())
		exit.Code = 128 + exit.Signal
	}
	return exit
}

// Stop sends this exact child's os.Process SIGTERM, then SIGKILL after grace.
// It returns its actual wait status. At ctx's bound it kills only that child and
// returns an error; the single waiter still reaps it and preserves the status.
func (p *Process) Stop(ctx context.Context, grace time.Duration) (writerhold.Exit, error) {
	if err := p.run.lock(ctx); err != nil {
		return writerhold.Exit{}, err
	}
	defer p.run.unlock()
	return p.stop(ctx, grace)
}

func (p *Process) stop(ctx context.Context, grace time.Duration) (writerhold.Exit, error) {
	g := p.current()
	if g == nil {
		return writerhold.Exit{}, ErrNotRunning
	}
	if finished(g) {
		return stopped(g)
	}
	if err := ctx.Err(); err != nil {
		return writerhold.Exit{}, err
	}
	if grace < 0 {
		return writerhold.Exit{}, errors.New("a stop's grace cannot be negative")
	}
	if err := g.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return writerhold.Exit{}, err
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-g.done:
		return stopped(g)
	case <-timer.C:
		if err := g.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return writerhold.Exit{}, err
		}
	case <-ctx.Done():
		_ = g.cmd.Process.Kill()
		return writerhold.Exit{}, ctx.Err()
	}
	select {
	case <-g.done:
		return stopped(g)
	case <-ctx.Done():
		return writerhold.Exit{}, ctx.Err()
	}
}

// Stop stops the run's children in reverse declaration order, retaining all files.
// It forbids further starts. A failed stop does not prevent signalling the others.
func (r *Run) Stop(ctx context.Context, grace time.Duration) error {
	if grace < 0 {
		return errors.New("a stop's grace cannot be negative")
	}
	if err := r.lock(ctx); err != nil {
		return err
	}
	defer r.unlock()
	r.mu.Lock()
	r.closed = true
	children := r.processes // closed prevents further declarations.
	r.mu.Unlock()
	var errs []error
	for _, p := range slices.Backward(children) {
		if p.current() == nil {
			continue
		}
		if ctx.Err() != nil {
			g := p.current()
			if !finished(g) {
				_ = g.cmd.Process.Kill()
			}
			errs = append(errs, ctx.Err())
			continue
		}
		if _, err := p.stop(ctx, grace); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", p.command.Name, err))
		}
	}
	r.mu.Lock()
	for key, file := range r.pins {
		if err := file.Close(); err != nil {
			errs = append(errs, err)
		}
		delete(r.pins, key)
	}
	r.mu.Unlock()
	return errors.Join(errs...)
}

func stopped(g *generation) (writerhold.Exit, error) {
	if !g.exit.Seen {
		return g.exit, errors.Join(errors.New("the owned child's wait status could not be observed"), g.err)
	}
	return g.exit, nil
}

type procStat struct {
	parent int
	start  uint64
	state  string
}

func processStat(pid int) (procStat, error) {
	text, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procStat{}, err
	}
	// comm may itself contain spaces and parentheses; fields after its last ')' are fixed.
	end := strings.LastIndexByte(string(text), ')')
	if end < 0 {
		return procStat{}, errors.New("the child's proc stat has no command terminator")
	}
	fields := strings.Fields(string(text[end+1:]))
	if len(fields) < 20 {
		return procStat{}, errors.New("the child's proc stat has no starttime")
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return procStat{}, err
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return procStat{}, err
	}
	return procStat{parent: parent, start: start, state: fields[0]}, nil
}

func live(g *generation) error {
	if g == nil || finished(g) {
		return ErrNotRunning
	}
	stat, err := processStat(g.id.PID)
	if err != nil {
		return err
	}
	if stat.parent != os.Getpid() || stat.start != g.id.StartTicks || stat.start == 0 || stat.state == "Z" || stat.state == "X" {
		return fmt.Errorf("%s is not the live child this run started", g.id)
	}
	return nil
}

// Inspect reads the executable bytes, argv, environment and cwd from /proc, with
// the child's ownership and starttime checked before and after those reads.
func (p *Process) Inspect(ctx context.Context) (ProcessFacts, error) {
	return inspect(ctx, p.current())
}

func inspect(ctx context.Context, g *generation) (ProcessFacts, error) {
	return processFacts(ctx, g, true)
}

func processFacts(ctx context.Context, g *generation, withDigest bool) (ProcessFacts, error) {
	if err := ctx.Err(); err != nil {
		return ProcessFacts{}, err
	}
	if err := live(g); err != nil {
		return ProcessFacts{}, err
	}
	base := fmt.Sprintf("/proc/%d/", g.id.PID)
	before, err := os.Stat(base + "exe")
	if err != nil {
		return ProcessFacts{}, err
	}
	executable, err := os.Readlink(base + "exe")
	if err != nil {
		return ProcessFacts{}, err
	}
	var digest string
	if withDigest {
		digest, err = digestFile(ctx, base+"exe")
		if err != nil {
			return ProcessFacts{}, err
		}
	}
	dir, err := os.Readlink(base + "cwd")
	if err != nil {
		return ProcessFacts{}, err
	}
	args, err := procStrings(base + "cmdline")
	if err != nil {
		return ProcessFacts{}, err
	}
	env, err := procStrings(base + "environ")
	if err != nil {
		return ProcessFacts{}, err
	}
	after, err := os.Stat(base + "exe")
	if err != nil {
		return ProcessFacts{}, err
	}
	if !os.SameFile(before, after) {
		return ProcessFacts{}, errors.New("the child's executable changed during its read")
	}
	if err := live(g); err != nil {
		return ProcessFacts{}, err
	}
	return ProcessFacts{Identity: g.id, Executable: executable, Digest: digest,
		Directory: dir, Command: args, Environment: env}, nil
}

func procStrings(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return []string{}, nil
	}
	if data[len(data)-1] != 0 {
		return nil, errors.New("a child's proc record is not NUL terminated")
	}
	return strings.Split(string(data[:len(data)-1]), "\x00"), nil
}

func environment(entries []string) (map[string]writerhold.EnvValue, error) {
	env := make(map[string]writerhold.EnvValue, len(entries))
	for _, entry := range entries {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" || strings.ContainsRune(entry, '\x00') {
			return nil, errors.New("a child's environment has an invalid entry (not echoed)")
		}
		if _, duplicate := env[name]; duplicate {
			return nil, errors.New("a child's environment declares a name twice (not echoed)")
		}
		env[name] = writerhold.EnvValue{Value: value, Known: true}
	}
	return env, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func digestFile(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, contextReader{ctx: ctx, r: file}); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil)), nil
}

func address(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// listening establishes that this generation, not a different process on a reused
// port, owns an IPv4 loopback LISTEN socket. No successful dial stands in for this.
func listening(ctx context.Context, g *generation, port int) error {
	if port < 1 || port > 65535 {
		return errors.New("the loopback port is outside 1..65535")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := live(g); err != nil {
		return err
	}
	base := fmt.Sprintf("/proc/%d/", g.id.PID)
	fds, err := os.ReadDir(base + "fd")
	if err != nil {
		return err
	}
	sockets := map[string]bool{}
	for _, fd := range fds {
		target, err := os.Readlink(base + "fd/" + fd.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue // A concurrent accept or close may remove an unrelated descriptor.
		}
		if err != nil {
			return err
		}
		if inode, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(inode, "]") {
			sockets[strings.TrimSuffix(inode, "]")] = true
		}
	}
	file, err := os.Open(base + "net/tcp")
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	want := fmt.Sprintf("0100007F:%04X", port)
	scan := bufio.NewScanner(file)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) >= 10 && fields[1] == want && fields[3] == "0A" && sockets[fields[9]] {
			return live(g)
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%s owns no listening socket at %s", g.id, address(port))
}

// WaitListening waits for an owned listening socket, not authentication or quorum.
// ctx must have a deadline. Higher-level readiness remains the driver's or core's.
// A generation that has exited is ErrNotRunning naming that generation and the wait
// status its waiter reaped; History keeps both, and Identity.LogPath its log.
func (p *Process) WaitListening(ctx context.Context, port int) error {
	if _, bounded := ctx.Deadline(); !bounded {
		return errors.New("waiting for a listener requires a context deadline")
	}
	if port < 1 || port > 65535 {
		return errors.New("the loopback port is outside 1..65535")
	}
	g := p.current()
	if g == nil {
		return ErrNotRunning
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := live(g); err != nil {
			// A child that has exited is a zombie only until its waiter reaps it: its wait
			// status is the finding, not the /proc record that no longer reads as live.
			if !finished(g) {
				select {
				case <-g.done:
				case <-ctx.Done():
					return err
				}
			}
			return exited(g, port)
		}
		if err := listening(ctx, g, port); err == nil {
			return nil
		}
		select {
		case <-g.done:
			return exited(g, port)
		case <-ctx.Done():
			if finished(g) {
				return exited(g, port)
			}
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// exited is WaitListening's finding for a reaped generation: ErrNotRunning with the
// generation's identity and its actual wait status, as os.ProcessState prints one
// ("exit status 1", "signal: killed").
func exited(g *generation, port int) error {
	status := "its wait status could not be observed"
	if g.exit.Seen {
		status = g.exit.Reason
	}
	return fmt.Errorf("%s exited, %s, and does not listen at %s: %w", g.id, status, address(port), ErrNotRunning)
}
