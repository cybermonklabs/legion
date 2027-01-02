//go:build actorjobs

package actorjobs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type proc struct {
	t      *testing.T
	name   string
	cmd    *exec.Cmd
	output *lockedBuffer
	exited chan struct{}
	err    error
}

func startProc(t *testing.T, name string, cmd *exec.Cmd) *proc {
	t.Helper()
	p := &proc{t: t, name: name, cmd: cmd, output: &lockedBuffer{}, exited: make(chan struct{})}
	if cmd.Stdout == nil {
		cmd.Stdout = p.output
	}
	if cmd.Stderr == nil {
		cmd.Stderr = p.output
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s (%s): %v", name, strings.Join(cmd.Args, " "), err)
	}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	t.Logf("%s runs as PID %d: %s", name, cmd.Process.Pid, strings.Join(cmd.Args, " "))
	t.Cleanup(func() {
		p.stop(syscall.SIGTERM, 20*time.Second)
		if t.Failed() {
			t.Logf("%s (PID %d) output:\n%s", name, cmd.Process.Pid, p.output.String())
		}
	})
	return p
}

func (p *proc) pid() int { return p.cmd.Process.Pid }

func (p *proc) running() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (p *proc) signal(sig syscall.Signal) error {
	if !p.running() {
		return fmt.Errorf("%s (PID %d) has exited: %v", p.name, p.pid(), p.err)
	}
	return p.cmd.Process.Signal(sig)
}

func (p *proc) stop(sig syscall.Signal, grace time.Duration) error {
	if !p.running() {
		return p.err
	}
	_ = p.cmd.Process.Signal(sig)
	select {
	case <-p.exited:
		return p.err
	case <-time.After(grace):
	}
	_ = syscall.Kill(-p.pid(), syscall.SIGKILL)
	<-p.exited
	return fmt.Errorf("%s (PID %d) did not exit within %s of %s and was killed", p.name, p.pid(), grace, sig)
}

func (p *proc) wait(within time.Duration) (bool, error) {
	select {
	case <-p.exited:
		return true, p.err
	case <-time.After(within):
		return false, nil
	}
}

func (p *proc) exitCode() int {
	var exit *exec.ExitError
	if errors.As(p.err, &exit) {
		return exit.ExitCode()
	}
	if p.err == nil && !p.running() {
		return 0
	}
	return -1
}

func (p *proc) requireRunning() {
	p.t.Helper()
	if !p.running() {
		p.t.Fatalf("%s (PID %d) exited: %v\n%s", p.name, p.pid(), p.err, p.output.String())
	}
}

func (p *proc) waitOutput(within time.Duration, text string) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(p.output.String(), text) {
			return true
		}
		if !p.running() {
			return strings.Contains(p.output.String(), text)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func hostEnv(keep ...string) []string {
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		for _, k := range keep {
			if name == k {
				env = append(env, entry)
			}
		}
	}
	return env
}
