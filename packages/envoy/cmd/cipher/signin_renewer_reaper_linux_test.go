package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testwait"
)

const renewalReaperVar = "AGENT_SECRETS_RENEWAL_REAPER"

const standInVar = "AGENT_SECRETS_STAND_IN"

func init() {
	if os.Getenv(renewalReaperVar) != "" {
		os.Exit(runRenewalReaper())
	}
	if os.Getenv(standInVar) != "" {
		signal.Ignore(syscall.SIGTERM)
		fmt.Fprintln(os.Stdout, "ignoring SIGTERM")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

func runRenewalReaper() int {
	syscall.CloseOnExec(3)
	reports := os.NewFile(3, "reports")
	failed := func(format string, args ...any) int {
		fmt.Fprintf(reports, "failed "+format+"\n", args...)
		return 1
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return failed("to set the child subreaper: %v", err)
	}
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, renewalReaperVar+"=") })
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return failed("to start %s: %v", os.Args[1], err)
	}
	fmt.Fprintf(reports, "started %d\n", cmd.Process.Pid)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return failed("to open %s: %v", os.DevNull, err)
	}
	for _, fd := range []int{1, 2} {
		if err := unix.Dup2(int(null.Fd()), fd); err != nil {
			return failed("to close its copy of file descriptor %d: %v", fd, err)
		}
	}
	null.Close()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WUNTRACED, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case errors.Is(err, syscall.ECHILD):
			_ = reports.Close()
			select {}
		case err != nil:
			return failed("to wait for a child: %v", err)
		case status.Stopped():
			fmt.Fprintf(reports, "stopped %d\n", pid)
		case status.Exited():
			fmt.Fprintf(reports, "exited %d %d\n", pid, status.ExitStatus())
		case status.Signaled():
			fmt.Fprintf(reports, "exited %d -1\n", pid)
		}
	}
}

func startStandIn(t *testing.T, home string, args ...string) (standIn *exec.Cmd, exited <-chan struct{}) {
	t.Helper()
	ready, readyWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	standIn = &exec.Cmd{Path: os.Args[0], Args: args, Env: []string{"HOME=" + home, standInVar + "=1"}, Stdout: readyWrite}
	hold, err := standIn.StdinPipe()
	if err != nil {
		readyWrite.Close()
		t.Fatal(err)
	}
	err = standIn.Start()
	readyWrite.Close()
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { defer close(waited); _ = standIn.Wait() }()
	t.Cleanup(func() {
		_ = standIn.Process.Kill()
		_ = hold.Close()
		testwait.ReceiveInCleanup(t, "the stand-in to exit", waited)
	})
	if end, bounded := testwait.GiveUpAt(t); bounded {
		if err := ready.SetReadDeadline(end); err != nil {
			t.Fatal(err)
		}
	}
	if line, err := bufio.NewReader(ready).ReadString('\n'); err != nil || line != "ignoring SIGTERM\n" {
		t.Fatalf("the stand-in wrote %q (%v); want it to say that it ignores SIGTERM", line, err)
	}
	return standIn, waited
}

type reapedChild struct {
	stops  int
	exited bool
	code   int
}

type reapedChildren struct {
	mu       sync.Mutex
	children map[int]reapedChild
	failures []string
}

func (c *reapedChildren) record(line string) (started int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.children == nil {
		c.children = map[int]reapedChild{}
	}
	var pid, code int
	if _, err := fmt.Sscanf(line, "started %d", &pid); err == nil {
		c.children[pid] = reapedChild{}
		return pid
	} else if _, err := fmt.Sscanf(line, "stopped %d", &pid); err == nil {
		child := c.children[pid]
		child.stops++
		c.children[pid] = child
	} else if _, err := fmt.Sscanf(line, "exited %d %d", &pid, &code); err == nil {
		child := c.children[pid]
		child.exited, child.code = true, code
		c.children[pid] = child
	} else {
		c.failures = append(c.failures, line)
	}
	return 0
}

func (c *reapedChildren) forget(pid int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.children, pid)
}

func (c *reapedChildren) of(pid int) reapedChild {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.children[pid]
}

func (c *reapedChildren) failed() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.failures, "; ")
}

func (c *reapedChildren) live() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var pids []int
	for pid, child := range c.children {
		if !child.exited {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (r *renewalRig) requireReapersSound() {
	r.t.Helper()
	if failure := r.reaped.failed(); failure != "" {
		r.t.Fatalf("the rig's reaper %s", failure)
	}
}

func (r *renewalRig) reapedOf(pid int) reapedChild {
	r.t.Helper()
	r.requireReapersSound()
	return r.reaped.of(pid)
}

type renewalReaper struct {
	cmd          *exec.Cmd
	killed       atomic.Bool
	control      io.Closer
	exited       chan struct{}
	reportsEnded chan struct{}
	outputEnded  chan struct{}
	reads        [3]*os.File
}

func (r *renewalRig) closeReapers() {
	r.t.Helper()
	end := time.Now().Add(testwait.CleanupShare())
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for _, reaper := range r.reapers {
			_ = reaper.control.Close()
		}
		for _, reaper := range r.reapers {
			<-reaper.exited
			<-reaper.reportsEnded
			<-reaper.outputEnded
		}
	}()
	if _, ended := testwait.Within(closed, testwait.CleanupShare()/2); ended {
		return
	}
	for _, reaper := range r.reapers {
		reaper.killed.Store(true)
		_ = reaper.cmd.Process.Kill()
		for _, read := range reaper.reads {
			_ = read.Close()
		}
	}
	if _, ended := testwait.Within(closed, time.Until(end)); !ended {
		r.t.Errorf("the rig's reapers and pipe readers did not end within %s of cleanup", testwait.CleanupShare())
		return
	}
	r.t.Error("a rig reaper did not exit after its control pipe closed and had to be killed")
}

func (r *renewalRig) runReaped(args ...string) (code int, stdout, stderr string) {
	r.t.Helper()
	command := r.machine.command(args...)
	cmd := exec.Command(os.Args[0], append([]string{command.Path}, command.Args[1:]...)...)
	cmd.Env = append(command.Env, renewalReaperVar+"=1")
	var reads, writes [3]*os.File
	owned := false
	defer func() {
		if !owned {
			for i := range reads {
				if reads[i] != nil {
					_ = reads[i].Close()
					_ = writes[i].Close()
				}
			}
		}
	}()
	var err error
	for i := range reads {
		if reads[i], writes[i], err = os.Pipe(); err != nil {
			r.t.Fatal(err)
		}
	}
	cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = writes[0], writes[1], []*os.File{writes[2]}
	control, err := cmd.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	err = cmd.Start()
	for _, write := range writes {
		write.Close()
	}
	if err != nil {
		r.t.Fatal(err)
	}
	reaper := &renewalReaper{
		cmd: cmd, control: control, reads: reads,
		exited: make(chan struct{}), reportsEnded: make(chan struct{}), outputEnded: make(chan struct{}),
	}
	go func() {
		defer close(reaper.exited)
		if err := cmd.Wait(); err != nil && !reaper.killed.Load() {
			r.reaped.record(fmt.Sprintf("ended with %v", err))
		}
	}()
	r.reapers = append(r.reapers, reaper)
	owned = true
	started := make(chan int, 1)
	go func() {
		defer close(reaper.reportsEnded)
		defer reads[2].Close()
		lines := bufio.NewScanner(reads[2])
		for lines.Scan() {
			if pid := r.reaped.record(lines.Text()); pid != 0 {
				started <- pid
			}
		}
		if err := lines.Err(); err != nil && !reaper.killed.Load() {
			r.reaped.record(fmt.Sprintf("failed to read reaper reports: %v", err))
		}
	}()
	var output [2][]byte
	var reading sync.WaitGroup
	for i := range output {
		reading.Go(func() {
			defer reads[i].Close()
			output[i], _ = io.ReadAll(reads[i])
		})
	}
	go func() { defer close(reaper.outputEnded); reading.Wait() }()
	pid := 0
	r.waitFor(fmt.Sprintf("the reaper's report that agent-secrets %v ended", args), func() bool {
		if pid == 0 {
			select {
			case pid = <-started:
			default:
			}
		}
		child := r.reapedOf(pid)
		code = child.code
		return pid != 0 && child.exited
	})
	testwait.Receive(r.t, fmt.Sprintf("agent-secrets %v stdout and stderr to close", args), reaper.outputEnded)
	return code, string(output[0]), string(output[1])
}
