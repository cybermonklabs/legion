package checker

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Server is a checker process that serves other checkers until it is stopped, as an Apalache
// server serves `quint compile`. It runs in a process group of its own, like a captured checker,
// and no context ends it: Stop does.
type Server struct {
	pid    int
	cmd    *exec.Cmd
	output *os.File
	done   chan struct{}
	err    error
}

// Start starts command and returns once the process exists. Its standard output and error go to
// one file, whose last line Tail reads. The command's Timeout is not used.
func Start(command Command) (*Server, error) {
	path := command.Args[0]
	if !strings.ContainsRune(path, filepath.Separator) {
		var err error
		if path, err = command.Env.LookPath(path); err != nil {
			return nil, err
		}
	}
	output, err := outputFile()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, command.Args[1:]...)
	cmd.Args[0], cmd.Dir = command.Args[0], command.Dir
	if command.Env != nil {
		cmd.Env = make([]string, 0, len(command.Env))
		for key, value := range command.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		output.Close()
		return nil, err
	}
	s := &Server{pid: cmd.Process.Pid, cmd: cmd, output: output, done: make(chan struct{})}
	go func() {
		s.err = cmd.Wait()
		close(s.done)
	}()
	return s, nil
}

func (s *Server) Pid() int { return s.pid }

// Done is closed once the process has exited.
func (s *Server) Done() <-chan struct{} { return s.done }

// Exited reports whether the process has exited.
func (s *Server) Exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Exit says how the process ended, such as "exit status 1" or "signal: killed", once Done is
// closed.
func (s *Server) Exit() string {
	var exit *exec.ExitError
	if s.err == nil || errors.As(s.err, &exit) {
		return s.cmd.ProcessState.String()
	}
	return s.err.Error()
}

// Tail returns the last line the process wrote, or "no output".
func (s *Server) Tail() string {
	text, err := readOutput(s.output)
	if err != nil {
		return err.Error()
	}
	lines := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return "no output"
}

// Stop kills the process group, waits for the process, and returns the process's CPU time, with
// that of each child it waited for; nil where the wait failed, which leaves no process state, and
// Exit then gives the wait's error. On a process that has exited it only reads that time.
func (s *Server) Stop() *time.Duration {
	select {
	case <-s.done:
	default:
		_ = syscall.Kill(-s.pid, syscall.SIGKILL)
		<-s.done
	}
	state := s.cmd.ProcessState
	if state == nil {
		return nil
	}
	cpu := state.UserTime() + state.SystemTime()
	return &cpu
}
