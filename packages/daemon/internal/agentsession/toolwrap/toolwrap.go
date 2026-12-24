// Package toolwrap supervises a harness tool and keeps the record it shares with the executor.
// The supervisor starts its own binary as a child held on fd 3 until the executor commits
// tool_started. The child then execs the tool or runs a built-in file tool in its own process.
// It imports no other harness package, so the program stays small enough to start for every call.
package toolwrap

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// Identity is the Unix user and groups a tool process runs as. Switching to it needs CAP_SETUID
// and CAP_SETGID, which toolwrap inherits from the executor that starts it.
type Identity struct {
	UID    uint32   `json:"uid"`
	GID    uint32   `json:"gid"`
	Groups []uint32 `json:"groups,omitempty"`
}

// Spec is what the executor hands `legion-toolwrap` as the first line of its standard input: the
// call, the files of its record and output, and exactly one of Argv and File to run.
type Spec struct {
	Session        uuid.UUID `json:"session"`
	Call           string    `json:"call"`
	Reply          int64     `json:"reply,omitempty"`
	Epoch          int64     `json:"epoch"`
	Record         string    `json:"record"`
	Output         string    `json:"output"`
	Stdin          string    `json:"stdin,omitempty"`
	Argv           []string  `json:"argv"`
	File           string    `json:"file,omitempty"`
	Env            []string  `json:"env"`
	SecretEnv      []string  `json:"secret_env,omitempty"`
	Dir            string    `json:"dir,omitempty"`
	User           *Identity `json:"user,omitempty"`
	Deadline       int64     `json:"deadline_ms,omitempty"`
	Grace          int64     `json:"grace_ms"`
	NamespacePID   int       `json:"namespace_pid,omitempty"`
	NamespaceStart uint64    `json:"namespace_start,omitempty"`
}

// Ready is a line of toolwrap's on its standard output: first the held tool's pid, which is also
// its process group, or why there is none; then, after the go line, Running once the record says
// running and the tool is released.
type Ready struct {
	PID     int    `json:"pid,omitempty"`
	Running bool   `json:"running,omitempty"`
	Error   string `json:"error,omitempty"`

	DirectoryFallback bool `json:"directory_fallback,omitempty"`
}

// GoLine is the line the executor sends toolwrap once tool_started has committed. Standard input
// ending before it is the abort: the tool never runs.
const GoLine = "go\n"

// Modes of the held child. FlagUnprivileged asks the child to refuse to run with capabilities.
const (
	ModeExec           = "exec"
	ModeFile           = "file"
	FlagUnprivileged   = "-u"
	ModeNamespace      = "pid-namespace"
	ModeProbeNamespace = "probe-pid-namespace"
)

// KillBound is how long a stop waits for the group to go after its SIGKILL.
const KillBound = 5 * time.Second

// Main is `legion-toolwrap`, the supervisor of one tool process. It reads its Spec from in, starts
// the tool held at the gate in a process group of its own, fills the record and answers the tool's
// pid on out; then it waits for the go line, makes the record running, releases the tool, says so
// on out, and records its exit. It kills the tool's group at the deadline, and on SIGTERM, which
// is how the executor's Kill reaches it. It writes nothing to out after the release: toolwrap
// outlives the executor that reads it. The answer is toolwrap's exit status.
func Main(in io.Reader, out io.Writer) int {
	// Catch and discard these signals rather than ignoring them across the child's exec.
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, syscall.SIGPIPE, syscall.SIGHUP, syscall.SIGINT)
	defer func() {
		signal.Stop(caught)
		close(caught)
	}()
	go func() {
		for range caught {
		}
	}()
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	defer signal.Stop(terms)
	lines := bufio.NewReader(in)
	answer := func(r Ready) {
		line, _ := json.Marshal(r)
		_, _ = out.Write(append(line, '\n'))
	}
	spec, err := readSpec(lines)
	if err != nil {
		answer(Ready{Error: err.Error()})
		return 2
	}
	w, err := startHeld(spec)
	if err != nil {
		answer(Ready{Error: err.Error()})
		return 2
	}
	answer(Ready{PID: w.rec.PID, DirectoryFallback: w.directoryFallback})
	if line, err := lines.ReadString('\n'); err != nil || line != GoLine {
		w.abort()
		return 3
	}
	if err := w.release(); err != nil {
		fmt.Fprintf(os.Stderr, "toolwrap: %v\n", err)
		w.abort()
		return 3
	}
	answer(Ready{PID: w.rec.PID, Running: true})
	if spec.NamespacePID > 0 {
		w.superviseNamespace(terms)
	} else {
		w.supervise(terms)
	}
	return 0
}

func readSpec(lines *bufio.Reader) (*Spec, error) {
	line, err := lines.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("toolwrap: read spec: %w", err)
	}
	var spec Spec
	if err := json.Unmarshal(line, &spec); err != nil {
		return nil, fmt.Errorf("toolwrap: spec: %w", err)
	}
	if (len(spec.Argv) == 0) == (spec.File == "") {
		return nil, errors.New("toolwrap: spec must name exactly one of argv or a file tool")
	}
	if spec.Record == "" || spec.Output == "" {
		return nil, errors.New("toolwrap: spec must name a record and output")
	}
	return &spec, nil
}

// wrapped is one tool process under toolwrap.
type wrapped struct {
	spec       *Spec
	cmd        *exec.Cmd
	gate       *os.File
	rec        Record
	releasedAt time.Time
	capture    *outputCapture

	directoryFallback bool
}

// startHeld starts the held child and writes the starting record that names its process group.
func startHeld(spec *Spec) (*wrapped, error) {
	if err := adoptToolChildren(); err != nil {
		return nil, fmt.Errorf("toolwrap: become the tool group's reaper: %w", err)
	}
	output, err := os.OpenFile(spec.Output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("toolwrap: output: %w", err)
	}
	defer func() {
		if output != nil {
			_ = output.Close()
		}
	}()
	var stdin *os.File
	if spec.Stdin != "" {
		if stdin, err = os.Open(spec.Stdin); err != nil {
			return nil, fmt.Errorf("toolwrap: stdin: %w", err)
		}
		defer stdin.Close()
	}
	held, gate, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("toolwrap: gate: %w", err)
	}
	defer held.Close()
	mode, argv := ModeExec, spec.Argv
	var state, stages *os.File
	if spec.File != "" {
		state, err = openFileState(spec.Record)
		if err != nil {
			_ = gate.Close()
			return nil, fmt.Errorf("toolwrap: session file state: %w", err)
		}
		defer state.Close()
		stages, err = openFileStages(spec.Record)
		if err != nil {
			_ = gate.Close()
			return nil, fmt.Errorf("toolwrap: executor staging state: %w", err)
		}
		defer stages.Close()
		mode, argv = ModeFile, []string{spec.File, fileReceipt(spec.Call), strconv.FormatInt(spec.Reply, 10)}
	}
	var capture *outputCapture
	var capturing bool // a started child holds the capture's write end
	if forms := maskForms(spec.Env, spec.SecretEnv); spec.NamespacePID > 0 || len(forms) != 0 {
		capture, err = captureOutput(output, forms)
		if err != nil {
			_ = gate.Close()
			return nil, fmt.Errorf("toolwrap: create masked output pipe: %w", err)
		}
	}
	endCapture := func() {
		if capturing {
			(&wrapped{capture: capture}).finishCapture()
		} else if capture != nil {
			capture.abort()
		}
	}
	fork := func(cwd string, report *os.File) (*exec.Cmd, error) {
		args := make([]string, 1, 3+len(argv))
		args[0] = mode
		if spec.User != nil {
			args = append(args, FlagUnprivileged)
		}
		dir := spec.Dir
		if cwd != "" {
			dir = inheritedToolDirectory
		}
		// Use the supervisor's running image even if its executable was replaced.
		cmd := exec.Command("/proc/self/exe", append(append(args, dir), argv...)...)
		cmd.Args[0] = "legion-toolwrap"
		cmd.Dir, cmd.Env = cwd, spec.Env
		if cwd != "" && cmd.Env == nil {
			// Keep the inherited environment, but not os/exec's synthetic PWD.
			cmd.Env = os.Environ()
		}
		cmd.Stdout, cmd.Stderr = output, output
		if capture != nil {
			cmd.Stdout, cmd.Stderr = capture.write, capture.write
		}
		if stdin != nil {
			cmd.Stdin = stdin
		}
		// The child reads the gate on fd 3, the directory report on fd 4 and a file tool's state
		// on fds 5 and 6 (RunHeld). A nil report leaves fd 4 closed.
		cmd.ExtraFiles = []*os.File{held}
		if report != nil || state != nil {
			cmd.ExtraFiles = append(cmd.ExtraFiles, report)
		}
		if state != nil {
			cmd.ExtraFiles = append(cmd.ExtraFiles, state, stages)
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if spec.User != nil {
			cmd.SysProcAttr.Credential = &syscall.Credential{Uid: spec.User.UID, Gid: spec.User.GID, Groups: spec.User.Groups}
		}
		if err := startDroppingAmbient(cmd); err != nil {
			return nil, err
		}
		if capture != nil {
			capture.start()
			capturing, output = true, nil // capture owns the spool until it finishes draining
		}
		return cmd, nil
	}
	var cmd *exec.Cmd
	var fallback bool
	if spec.User == nil && spec.Dir != "" {
		cmd, fallback, err = startInToolDirectory(spec.Dir, func(cwd string) (*exec.Cmd, error) {
			return fork(cwd, nil)
		})
		if err != nil {
			_ = gate.Close()
			endCapture()
			return nil, fmt.Errorf("toolwrap: enter directory %q: %w", spec.Dir, err)
		}
	}
	if cmd == nil {
		if cmd, err = startWithDirectoryHandshake(spec.Dir, fork, gate); err != nil {
			_ = gate.Close()
			endCapture()
			return nil, err
		}
	}
	w := &wrapped{spec: spec, cmd: cmd, gate: gate, capture: capture, directoryFallback: fallback}
	self, _ := StartTime(os.Getpid())
	start, _ := StartTime(cmd.Process.Pid)
	w.rec = Record{
		State: StateStarting, Session: spec.Session, Call: spec.Call, Epoch: spec.Epoch,
		File:       spec.File != "",
		Supervisor: os.Getpid(), SupervisorStart: self,
		PID: cmd.Process.Pid, PGID: cmd.Process.Pid, Start: start, Output: spec.Output,
	}
	if spec.NamespacePID > 0 {
		// The executor must never signal a namespace-local process number.
		w.rec.Namespace = true
		w.rec.Supervisor, w.rec.SupervisorStart = spec.NamespacePID, spec.NamespaceStart
		w.rec.PID, w.rec.Start, w.rec.PGID = spec.NamespacePID, spec.NamespaceStart, 0
	}
	if err := WriteRecord(spec.Record, &w.rec); err != nil {
		w.abort()
		return nil, err
	}
	return w, nil
}

// startWithDirectoryHandshake lets the child resolve the recorded name under
// its own credentials, without depending on a procfs descriptor path.
func startWithDirectoryHandshake(dir string, fork func(string, *os.File) (*exec.Cmd, error), gate *os.File) (*exec.Cmd, error) {
	ready, report, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("toolwrap: directory handshake: %w", err)
	}
	defer ready.Close()
	cmd, err := fork("", report)
	_ = report.Close()
	if err != nil {
		return nil, fmt.Errorf("toolwrap: start: %w", err)
	}
	answer, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil || answer != "\n" {
		_ = gate.Close()
		_ = cmd.Wait()
		if err != nil {
			return nil, fmt.Errorf("toolwrap: enter directory %q: %w", dir, err)
		}
		return nil, fmt.Errorf("toolwrap: enter directory %s", strings.TrimSuffix(answer, "\n"))
	}
	return cmd, nil
}

// abort ends a tool that never got the go line: closing the gate makes its read fail.
// The record stays, exited as not started, so a call some driver was told is live gets the
// outcome that its tool never ran; an executor whose own fenced write failed removes the record.
func (w *wrapped) abort() {
	_ = w.gate.Close()
	_ = w.cmd.Wait()
	w.finishCapture()
	w.rec.State, w.rec.Ended = StateExited, EndedNotStarted
	if err := WriteRecord(w.spec.Record, &w.rec); err != nil {
		fmt.Fprintf(os.Stderr, "toolwrap: %v\n", err)
	}
}

// release makes the record running, then opens the gate. In that order, a record still starting
// always means a tool that has not run; a record that cannot be written leaves the gate closed.
func (w *wrapped) release() error {
	w.rec.State = StateRunning
	if w.spec.Deadline > 0 {
		w.rec.DeadlineAt = time.Now().Add(time.Duration(w.spec.Deadline) * time.Millisecond).UTC()
	}
	if err := WriteRecord(w.spec.Record, &w.rec); err != nil {
		return err
	}
	w.releasedAt = time.Now()
	_, err := w.gate.WriteString("\n")
	_ = w.gate.Close()
	return err
}

// supervise waits for the leader, stops the process group before recording the result,
// and requests an early stop on cancel or deadline.
func (w *wrapped) supervise(terms <-chan os.Signal) {
	exited := make(chan error, 1)
	go func() { exited <- waitToolLeader(w.rec.PID) }()
	var deadline <-chan time.Time
	if !w.rec.DeadlineAt.IsZero() {
		timer := time.NewTimer(time.Until(w.rec.DeadlineAt))
		defer timer.Stop()
		deadline = timer.C
	}
	var grace <-chan time.Time
	var graceUntil time.Time
	var stopErr error
	signal := func(sig syscall.Signal) {
		if err := syscall.Kill(-w.rec.PGID, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			stopErr = fmt.Errorf("signal tool group %d with %s: %w", w.rec.PGID, sig, err)
		}
	}
	stop := func(why Ending) {
		if w.rec.Ended == "" {
			w.rec.Ended = why
			w.capture.stop()
			signal(syscall.SIGTERM)
			grace = time.After(time.Duration(w.spec.Grace) * time.Millisecond)
			graceUntil = time.Now().Add(time.Duration(w.spec.Grace) * time.Millisecond)
		}
	}
wait:
	for {
		select {
		case err := <-exited:
			if err != nil {
				stopErr = fmt.Errorf("wait for tool leader before reaping it: %w", err)
			} else if w.rec.Ended == "" {
				// The leader still reserves the group ID for this TERM. After
				// reaping it, any escalation must use verified process handles.
				signal(syscall.SIGTERM)
				graceUntil = time.Now().Add(time.Duration(w.spec.Grace) * time.Millisecond)
			}
			break wait
		case <-terms:
			stop(EndedCancelled)
		case <-deadline:
			stop(EndedTimeout)
		case <-grace:
			signal(syscall.SIGKILL)
			grace = nil
		}
	}
	w.rec.RunNS = time.Since(w.releasedAt).Nanoseconds()
	waitErr := w.cmd.Wait()
	if err := finishToolGroup(&w.rec, time.Until(graceUntil)); err != nil {
		stopErr = errors.Join(stopErr, err)
	}
	if stopErr != nil {
		fmt.Fprintf(os.Stderr, "toolwrap: %v\n", stopErr)
		w.rec.Ended = EndedLost
	}
	w.finishCapture()
	w.rec.State = StateExited
	if state := w.cmd.ProcessState; state != nil {
		code := state.ExitCode()
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
			w.rec.Signal = unix.SignalName(status.Signal())
		}
		w.rec.ExitCode = &code
	} else {
		fmt.Fprintf(os.Stderr, "toolwrap: wait: %v\n", waitErr)
		w.rec.Ended = EndedLost
	}
	if err := WriteRecord(w.spec.Record, &w.rec); err != nil {
		fmt.Fprintf(os.Stderr, "toolwrap: %v\n", err)
	}
}
