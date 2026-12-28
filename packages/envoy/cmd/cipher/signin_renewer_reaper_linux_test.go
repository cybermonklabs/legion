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
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testwait"
)

const renewalReaperVar = "AGENT_SECRETS_RENEWAL_REAPER"

const renewerStandInVar = "AGENT_SECRETS_RENEWER_STAND_IN"

func init() {
	renewalReaperMain = func() {
		if os.Getenv(renewalReaperVar) != "" {
			os.Exit(runRenewalReaper())
		}
		if os.Getenv(renewerStandInVar) != "" {
			signal.Ignore(syscall.SIGTERM)
			fmt.Fprintln(os.Stdout, "ignoring SIGTERM")
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		}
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

type reapedChildren struct {
	mu      sync.Mutex
	stops   map[int]int
	exits   map[int]int
	failure string
}

func (c *reapedChildren) record(line string) (started int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stops == nil {
		c.stops, c.exits = map[int]int{}, map[int]int{}
	}
	var pid, code int
	if _, err := fmt.Sscanf(line, "started %d", &pid); err == nil {
		c.stops[pid] = 0
		delete(c.exits, pid)
		return pid
	} else if _, err := fmt.Sscanf(line, "stopped %d", &pid); err == nil {
		c.stops[pid]++
	} else if _, err := fmt.Sscanf(line, "exited %d %d", &pid, &code); err == nil {
		c.exits[pid] = code
	} else {
		c.failure = line
	}
	return 0
}

func (c *reapedChildren) of(pid int) (stops int, exited bool, code int, failure string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	code, exited = c.exits[pid]
	return c.stops[pid], exited, code, c.failure
}

func (c *reapedChildren) live() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var pids []int
	for pid := range c.stops {
		if _, exited := c.exits[pid]; !exited {
			pids = append(pids, pid)
		}
	}
	return pids
}

type renewalReaper struct {
	cmd          *exec.Cmd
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
	go func() { defer close(reaper.exited); _ = cmd.Wait() }()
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
		if err := lines.Err(); err != nil {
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
		_, exited, exitCode, failure := r.reaped.of(pid)
		if failure != "" {
			r.t.Fatalf("the rig's reaper %s", failure)
		}
		code = exitCode
		return pid != 0 && exited
	})
	testwait.Receive(r.t, fmt.Sprintf("agent-secrets %v stdout and stderr to close", args), reaper.outputEnded)
	return code, string(output[0]), string(output[1])
}
