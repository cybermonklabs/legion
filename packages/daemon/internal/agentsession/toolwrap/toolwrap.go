// Package toolwrap is the supervisor of one harness tool process, the program
// `legion-toolwrap` (cmd/legion-toolwrap), and the record it shares with the executor. It imports
// no other package of the harness, so the binary an executor starts for every tool call is small
// and starts fast.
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
	"runtime"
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
// call, the files of its record and output, and the process to run.
type Spec struct {
	Session  uuid.UUID `json:"session"`
	Call     string    `json:"call"`
	Epoch    int64     `json:"epoch"`
	Record   string    `json:"record"`
	Output   string    `json:"output"`
	Stdin    string    `json:"stdin,omitempty"`
	Argv     []string  `json:"argv"`
	Env      []string  `json:"env"`
	Dir      string    `json:"dir,omitempty"`
	User     *Identity `json:"user,omitempty"`
	Deadline int64     `json:"deadline_ms,omitempty"`
	Grace    int64     `json:"grace_ms"`
}

// Ready is a line of toolwrap's on its standard output: first the held tool's pid, which is also
// its process group, or why there is none; then, after the go line, Running once the record says
// running and the tool is released.
type Ready struct {
	PID     int    `json:"pid,omitempty"`
	Running bool   `json:"running,omitempty"`
	Error   string `json:"error,omitempty"`
}

// GoLine is the line the executor sends toolwrap once tool_started has committed. Standard input
// ending before it is the abort: the tool never runs.
const GoLine = "go\n"

// gateScript holds the tool's process before its exec, so its pid and process group exist before
// the fenced tool_started is written and the tool itself runs only after that write commits. It
// reads one line from fd 3, which toolwrap writes once the executor says go; toolwrap's death
// closes fd 3 first, and read then fails, so the tool cannot run without its supervisor. The exec
// keeps the pid, the process group and the start time the record holds.
const gateScript = `read -r go <&3 || exit 125; exec 3<&-; exec "$@"`

// KillBound is how long a stop waits for the group to go after its SIGKILL.
const KillBound = 5 * time.Second

// Main is `legion-toolwrap`, the supervisor of one tool process. It reads its Spec from in, starts
// the tool held at the gate in a process group of its own, fills the record and answers the tool's
// pid on out; then it waits for the go line, makes the record running, releases the tool, says so
// on out, and records its exit. It kills the tool's group at the deadline, and on SIGTERM, which
// is how the executor's Kill reaches it. It writes nothing to out after the release: toolwrap
// outlives the executor that reads it. The answer is toolwrap's exit status.
func Main(in io.Reader, out io.Writer) int {
	signal.Ignore(syscall.SIGPIPE, syscall.SIGHUP, syscall.SIGINT)
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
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
	answer(Ready{PID: w.cmd.Process.Pid})
	if line, err := lines.ReadString('\n'); err != nil || line != GoLine {
		w.abort()
		return 3
	}
	if err := w.release(); err != nil {
		fmt.Fprintf(os.Stderr, "toolwrap: %v\n", err)
		w.abort()
		return 3
	}
	answer(Ready{PID: w.cmd.Process.Pid, Running: true})
	w.supervise(terms)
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
	if len(spec.Argv) == 0 || spec.Record == "" || spec.Output == "" {
		return nil, errors.New("toolwrap: spec names no argv, record or output")
	}
	return &spec, nil
}

// wrapped is one tool process under toolwrap.
type wrapped struct {
	spec *Spec
	cmd  *exec.Cmd
	gate *os.File
	rec  Record
}

// startHeld starts the tool held at the gate (gateScript), with its output file on stdout and
// stderr, and writes the starting record that names it.
func startHeld(spec *Spec) (*wrapped, error) {
	output, err := os.OpenFile(spec.Output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("toolwrap: output: %w", err)
	}
	defer output.Close()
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
	cmd := exec.Command("/bin/sh", append([]string{"-c", gateScript, "toolwrap-gate"}, spec.Argv...)...)
	cmd.Env, cmd.Dir = spec.Env, spec.Dir
	cmd.Stdout, cmd.Stderr = output, output
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.ExtraFiles = []*os.File{held}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if spec.User != nil {
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: spec.User.UID, Gid: spec.User.GID, Groups: spec.User.Groups}
	}
	if err := startDroppingAmbient(cmd); err != nil {
		_ = gate.Close()
		return nil, fmt.Errorf("toolwrap: start: %w", err)
	}
	w := &wrapped{spec: spec, cmd: cmd, gate: gate}
	self, _ := StartTime(os.Getpid())
	start, _ := StartTime(cmd.Process.Pid)
	w.rec = Record{
		State: StateStarting, Session: spec.Session, Call: spec.Call, Epoch: spec.Epoch,
		Supervisor: os.Getpid(), SupervisorStart: self,
		PID: cmd.Process.Pid, PGID: cmd.Process.Pid, Start: start, Output: spec.Output,
	}
	if err := WriteRecord(spec.Record, &w.rec); err != nil {
		w.abort()
		return nil, err
	}
	return w, nil
}

// startDroppingAmbient starts cmd from a thread with no ambient capabilities. A tool switched to
// another user from a nonzero user keeps its ambient capabilities across exec, CAP_SETUID among
// them where the executor holds it, and could switch back to the executor's user; permitted and
// effective capabilities that are not ambient end at the exec of the tool, which holds no file
// capabilities. The ambient set is per thread, so the clear and the fork share one locked thread.
func startDroppingAmbient(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("clear ambient capabilities: %w", err)
	}
	return cmd.Start()
}

// abort ends a tool that never got the go line: closing the gate makes its read fail before any
// exec. The record stays, exited as not started, so a call some driver was told is live gets the
// outcome that its tool never ran; an executor whose own fenced write failed removes the record.
func (w *wrapped) abort() {
	_ = w.gate.Close()
	_ = w.cmd.Wait()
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
	_, err := w.gate.WriteString("\n")
	_ = w.gate.Close()
	return err
}

// supervise waits for the tool's leader to end, stopping its group on SIGTERM (a cancel) or at
// the deadline, and records the exit once a stop it began has ended.
func (w *wrapped) supervise(terms <-chan os.Signal) {
	exited := make(chan error, 1)
	go func() { exited <- w.cmd.Wait() }()
	var deadline <-chan time.Time
	if !w.rec.DeadlineAt.IsZero() {
		timer := time.NewTimer(time.Until(w.rec.DeadlineAt))
		defer timer.Stop()
		deadline = timer.C
	}
	var stopped chan struct{}
	stop := func(why Ending) {
		if stopped != nil {
			return
		}
		w.rec.Ended = why
		stopped = make(chan struct{})
		go func() {
			StopGroup(w.rec.PGID, time.Duration(w.spec.Grace)*time.Millisecond, KillBound)
			close(stopped)
		}()
	}
	var waitErr error
	for done := false; !done; {
		select {
		case waitErr = <-exited:
			done = true
		case <-terms:
			stop(EndedCancelled)
		case <-deadline:
			stop(EndedTimeout)
		}
	}
	if stopped != nil {
		<-stopped
	}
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
