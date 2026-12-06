package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	outputStateFDVariable   = "LEGION_OUTPUT_STATE_FD"
	outputControlFDVariable = "LEGION_OUTPUT_CONTROL_FD"
	outputStateDescriptor   = 3
	outputControlDescriptor = 4
	outputPipeDescriptors   = 2
)

const (
	outputRelease byte = iota
	outputHold
	outputReadAck
)

// outputRead is deliberately not dispatch.Privacy: repository sets, response bodies and errors
// never enter this always-readable protocol. RouteNotServed is explicit because its API type
// deliberately omits it from JSON. A failed/cancelled read is never a deciding read.
type outputRead struct {
	At             time.Time             `json:"at,omitzero"`
	State          dispatch.PrivacyState `json:"state,omitempty"`
	ClosingSince   *time.Time            `json:"closing_since,omitempty"`
	PublicSince    *time.Time            `json:"public_since,omitempty"`
	Success        bool                  `json:"success,omitempty"`
	Code           string                `json:"code,omitempty"`
	RouteNotServed bool                  `json:"route_not_served,omitempty"`
	Stopping       bool                  `json:"stopping,omitempty"`
}

// start is the existing foreground command, not a second daemon command. The parent owns the
// host registry until output is durable/drained, so stop/restart cannot race its final inserts.
// Only the child runs key commands, takes the project hold, migrates and serves the daemon.
func start(ctx context.Context, configPath string, stderr io.Writer) int {
	inherited, socket, err := adoptListenFD()
	if err != nil {
		printRefusal(stderr, "legion start", err)
		return 1
	}
	if inherited != nil {
		defer inherited.Close()
	}
	cfg, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		// No state has been read and an invalid configuration cannot prove no dispatch_url.
		privacy.NewOutputGate(privacy.OutputOptions{Output: stderr}).Diagnostic(slog.LevelError, "legion start refused", "code", "CONFIG_INVALID")
		return 1
	}
	refuse := func(err error) int {
		if cfg.DispatchURL == "" {
			printRefusal(stderr, "legion start", err)
		} else {
			privacy.NewOutputGate(privacy.OutputOptions{Output: stderr, Project: cfg.Project}).Diagnostic(slog.LevelError, "legion start refused", "project", cfg.Project, "code", "START_REFUSED")
		}
		return 1
	}
	if cfg.DispatchURL == "" {
		log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(nil)))
		for _, warning := range cfg.Warnings {
			log.Warn("legion configuration warning", "detail", warning)
		}
	}
	if inherited != nil {
		if err := socket.CheckAgainst(listenfd.Setting{Name: "bind", Value: cfg.Bind, Set: true}, listenfd.Setting{Name: "port", Value: strconv.Itoa(cfg.Port), Set: true}); err != nil {
			return refuse(err)
		}
	}
	absoluteConfig, err := filepath.Abs(configPath)
	if err != nil {
		return refuse(err)
	}
	legions, err := registryPath()
	if err != nil {
		return refuse(err)
	}
	held, claimed, err := registry.Claim(legions, registry.Entry{Team: cfg.Project, ConfigPath: absoluteConfig, PID: os.Getpid(), Port: cfg.Port, Bind: cfg.Bind, StateDir: cfg.StateDir, StartedAt: time.Now().UTC()})
	if err != nil {
		return refuse(err)
	}
	if !claimed {
		if cfg.DispatchURL != "" {
			privacy.NewOutputGate(privacy.OutputOptions{Output: stderr}).Diagnostic(slog.LevelError, "legion start refused", "project", cfg.Project, "code", "ALREADY_RUNNING", "pid", held.PID)
			return 1
		}
		return refuse(fmt.Errorf("%s is already running (pid %d)", cfg.Project, held.PID))
	}
	defer func() {
		if err := registry.RemoveIf(legions, cfg.Project, os.Getpid()); err != nil {
			privacy.NewOutputGate(privacy.OutputOptions{Output: stderr}).Diagnostic(slog.LevelError, "legion registry release failed", "project", cfg.Project, "pid", os.Getpid())
		}
	}()
	var heldStore *store.HeldOutputStore
	if cfg.DispatchURL != "" {
		heldStore, err = store.OpenHeldOutput(cfg.PostgresDSN)
		if err != nil {
			return refuse(err)
		}
		defer heldStore.Close()
	}
	binary, err := os.Executable()
	if err != nil {
		return refuse(err)
	}
	stateRead, stateWrite, err := os.Pipe()
	if err != nil {
		return refuse(err)
	}
	defer stateRead.Close()
	defer stateWrite.Close()
	controlRead, controlWrite, err := os.Pipe()
	if err != nil {
		return refuse(err)
	}
	defer controlRead.Close()
	defer controlWrite.Close()
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		return refuse(err)
	}
	defer stderrRead.Close()
	defer stderrWrite.Close()
	child := exec.Command(binary, "start", "--config", absoluteConfig, "--output-child")
	child.Stdin = os.Stdin
	// Manual pipes, not Cmd.StderrPipe: no Wait can close a reader with unconsumed crash bytes.
	child.Stdout, child.Stderr = stderrWrite, stderrWrite
	child.ExtraFiles = []*os.File{stateWrite, controlRead}
	child.Env = append(os.Environ(), outputStateFDVariable+"="+strconv.Itoa(outputStateDescriptor),
		outputControlFDVariable+"="+strconv.Itoa(outputControlDescriptor))
	if inherited != nil {
		file, err := listenerFile(inherited)
		if err != nil {
			return refuse(err)
		}
		defer file.Close()
		child.ExtraFiles = append(child.ExtraFiles, file)
		child.Env = append(child.Env, listenFDVariable+"="+strconv.Itoa(outputStateDescriptor+len(child.ExtraFiles)-1))
	}
	// Arm before Start, including SIGINT sent to the parent's PID rather than its terminal.
	forwarded := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	// Do not undo nohup or another inherited ignore. SIGKILL/SIGSTOP cannot be caught;
	// SIGCHLD belongs to this parent's child observer, and SIGURG/SIGPROF to Go's runtime.
	for _, sig := range []syscall.Signal{
		syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGILL, syscall.SIGTRAP, syscall.SIGABRT,
		syscall.SIGBUS, syscall.SIGFPE, syscall.SIGSEGV, syscall.SIGPIPE, syscall.SIGALRM,
		syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGCONT, syscall.SIGTSTP, syscall.SIGTTIN,
		syscall.SIGTTOU, syscall.SIGXCPU, syscall.SIGXFSZ, syscall.SIGVTALRM,
		syscall.SIGWINCH, syscall.SIGIO, syscall.SIGSYS,
	} {
		if !signal.Ignored(sig) {
			forwarded = append(forwarded, sig)
		}
	}
	signals := make(chan os.Signal, 32)
	signal.Notify(signals, forwarded...)
	defer signal.Stop(signals)
	if ctx.Err() != nil {
		if status, ok := signalled(ctx); ok {
			return status
		}
		return refuse(context.Cause(ctx))
	}
	if err := child.Start(); err != nil {
		return refuse(err)
	}
	_ = stateWrite.Close()
	_ = controlRead.Close()
	_ = stderrWrite.Close()
	if inherited != nil {
		_ = inherited.Close()
	}
	for _, file := range child.ExtraFiles[outputPipeDescriptors:] {
		_ = file.Close()
	}
	var holding atomic.Bool
	controlChanged := make(chan struct{}, 1)
	controlDone := make(chan struct{})
	controlStop := make(chan struct{})
	readAcknowledged := make(chan struct{}, 1)
	go func() {
		defer close(controlDone)
		for {
			value := outputRelease
			select {
			case <-controlStop:
				return
			case <-readAcknowledged:
				value = outputReadAck
			case <-controlChanged:
				if holding.Load() {
					value = outputHold
				}
			}
			if _, err := controlWrite.Write([]byte{value}); err != nil {
				return
			}
		}
	}()
	gate := privacy.NewOutputGate(privacy.OutputOptions{Store: heldStore, Output: stderr, Input: stderrRead, Project: cfg.Project, Disabled: cfg.DispatchURL == "", Hold: func(value bool) {
		holding.Store(value)
		select {
		case controlChanged <- struct{}{}:
		default:
		}
	}})
	stateDone := make(chan struct{})
	go func() {
		defer close(stateDone)
		readOutputStates(stateRead, gate, cfg.Project, func() {
			select {
			case readAcknowledged <- struct{}{}:
			case <-controlDone:
			}
		})
	}()
	forwardDone, stopForward := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(forwardDone)
		ctxDone := ctx.Done()
		for {
			select {
			case sig := <-signals:
				if sig == syscall.SIGINT || sig == syscall.SIGTERM {
					gate.Stop()
				}
				_ = child.Process.Signal(sig)
			case <-ctxDone:
				gate.Stop()
				// NotifyContext's signal also reaches signals. Plain in-process cancellation
				// has no such delivery, so it still asks the child to stop gracefully.
				if _, ok := signalled(ctx); !ok {
					_ = child.Process.Signal(syscall.SIGTERM)
				}
				ctxDone = nil
			case <-stopForward:
				return
			}
		}
	}()
	// Observe an exited child without reaping it or closing its pipes. In particular an exit
	// during a failed insert starts the same bounded flush as SIGTERM, even before pipe EOF.
	exitObserved := make(chan struct{})
	go func() {
		if err := observeOutputChildExit(child.Process); err != nil {
			gate.Diagnostic(slog.LevelError, "legion child exit observation failed", "project", cfg.Project, "code", "CHILD_OBSERVATION_FAILED")
			// A failed observation primitive is a controlled stop, never a decision to
			// publish before a read while the child is still running.
			_ = child.Process.Signal(syscall.SIGTERM)
		}
		gate.Stop()
		close(exitObserved)
	}()
	copyErr := gate.Copy(outputEOFReader{Reader: stderrRead, stateDone: stateDone})
	if copyErr != nil {
		gate.Diagnostic(slog.LevelError, "legion output drain failed", "project", cfg.Project, "code", "OUTPUT_DRAIN_FAILED")
		_ = child.Process.Signal(syscall.SIGTERM)
	}
	// All pipe bytes are persisted or decided before Wait. The state reader drains to EOF too,
	// retaining the final read or stop frame even when stderr closed just before it arrived.
	<-exitObserved
	<-stateDone
	err = child.Wait()
	close(stopForward)
	<-forwardDone
	close(controlStop)
	_ = controlWrite.Close()
	<-controlDone
	if err == nil {
		if copyErr != nil {
			return 1
		}
		return 0
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return procgroup.ExitStatus(exited.ProcessState)
	}
	gate.Diagnostic(slog.LevelError, "legion child wait failed", "project", cfg.Project, "code", "CHILD_WAIT_FAILED")
	return 1
}

func listenerFile(listener net.Listener) (*os.File, error) {
	if file, ok := listener.(interface{ File() (*os.File, error) }); ok {
		return file.File()
	}
	return nil, errors.New("inherited listener cannot hand its descriptor to the daemon child")
}

func readOutputStates(input io.Reader, gate *privacy.OutputGate, project string, acknowledge func()) {
	decoder := json.NewDecoder(input)
	oldServerLogged := false
	var previous privacy.Read
	for {
		var frame outputRead
		if err := decoder.Decode(&frame); err != nil {
			return
		}
		if frame.Stopping {
			gate.Stop()
			continue
		}
		current := privacy.Read{At: frame.At, Privacy: dispatch.Privacy{
			Project: project, State: frame.State, ClosingSince: frame.ClosingSince,
			PublicSince: frame.PublicSince, RouteNotServed: frame.RouteNotServed,
		}}
		if !frame.Success {
			current.Err = &dispatch.Error{Code: frame.Code}
			previous = current
			gate.Diagnostic(slog.LevelWarn, "privacy: the state read failed; project work is held", "project", project, "code", frame.Code)
			continue
		}
		gate.Observe(current)
		// Establish the pipe-byte cutoff before the child can log anything produced
		// after this read. An acknowledgement never waits for a held-store operation.
		acknowledge()
		if frame.RouteNotServed && !oldServerLogged {
			oldServerLogged = true
			gate.Diagnostic(slog.LevelInfo, "privacy: Dispatch does not serve the privacy route; the project is public", "project", project, "state", dispatch.PrivacyPublic, "code", "NO_ROUTE")
		}
		if privacy.StateChanged(previous, current) {
			gate.Diagnostic(slog.LevelInfo, "privacy: the project state was read", "project", project, "state", frame.State, "closing_since", frame.ClosingSince)
		}
		previous = current
	}
}

// outputChildContext consumes and unsets private descriptors before config.Load can run a key
// command. Closing them is this process's alone; workers inherit neither them nor their variables.
func outputChildContext(ctx context.Context) (context.Context, func(), error) {
	state, err := outputPipe(outputStateFDVariable)
	if err != nil {
		return ctx, func() {}, err
	}
	control, err := outputPipe(outputControlFDVariable)
	if err != nil {
		_ = state.Close()
		return ctx, func() {}, err
	}
	if state.Fd() == control.Fd() {
		_ = state.Close()
		_ = control.Close()
		return ctx, func() {}, errors.New("output state and control descriptors must differ")
	}
	ctx, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	encoder := json.NewEncoder(state)
	send := func(frame outputRead) {
		mu.Lock()
		defer mu.Unlock()
		if err := encoder.Encode(frame); err != nil {
			cancel()
		}
	}
	acknowledged := make(chan struct{}, 1)
	controlLost := make(chan struct{})
	observe := func(r privacy.Read) {
		send(outputFrame(r))
		if r.Err == nil {
			// Only the independent control reader satisfies this. In particular neither
			// a stopped stderr consumer nor a store query is on the acknowledgement path.
			select {
			case <-acknowledged:
			case <-controlLost:
			}
		}
	}
	ctx = privacy.ObserveReads(ctx, observe)
	hold := &privacy.OutputControl{}
	ctx = privacy.WithOutputControl(ctx, hold)
	go func() {
		defer close(controlLost)
		defer cancel()
		var one [1]byte
		for {
			if _, err := io.ReadFull(control, one[:]); err != nil {
				return
			}
			switch one[0] {
			case outputRelease:
				hold.Set(false)
			case outputHold:
				hold.Set(true)
			case outputReadAck:
				select {
				case acknowledged <- struct{}{}:
				default:
				}
			default:
				return
			}
		}
	}()
	stopWatch := context.AfterFunc(ctx, func() { send(outputRead{Stopping: true}) })
	return ctx, func() { stopWatch(); cancel(); _ = control.Close(); _ = state.Close() }, nil
}

func outputFrame(r privacy.Read) outputRead {
	frame := outputRead{At: r.At, State: r.Privacy.State, ClosingSince: r.Privacy.ClosingSince,
		PublicSince: r.Privacy.PublicSince, Success: r.Err == nil, RouteNotServed: r.Privacy.RouteNotServed,
		Code: privacy.ReadCode(r.Err)}
	return frame
}
func outputPipe(variable string) (*os.File, error) {
	value := os.Getenv(variable)
	_ = os.Unsetenv(variable)
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("%s names no inherited output pipe", variable)
	}
	syscall.CloseOnExec(fd)
	file := os.NewFile(uintptr(fd), variable)
	if file == nil {
		return nil, fmt.Errorf("%s names no inherited output pipe", variable)
	}
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		_ = file.Close()
		return nil, fmt.Errorf("%s names no inherited output pipe", variable)
	}
	return file, nil
}

// Before reporting stderr EOF, finish the independent state stream so a final successful read
// cannot arrive after Copy has returned. The parent's state reader never waits for pipe drain.
type outputEOFReader struct {
	io.Reader
	stateDone <-chan struct{}
}

func (r outputEOFReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		<-r.stateDone
	}
	return n, err
}
