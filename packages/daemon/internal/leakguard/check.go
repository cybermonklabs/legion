package leakguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	StatusClean        = 0
	StatusSetupFailure = 2
	StatusRefused      = 3
)

const RoleStateBase = "/var/run/legion/state"

func promptsNothing(noAnswer string) []string {
	return []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=" + noAnswer,
		"SSH_ASKPASS=" + noAnswer,
		"SSH_ASKPASS_REQUIRE=force",
	}
}

func noAnswer(env []string) string {
	if path, ok := lookpath.On(value(env, "PATH"), "false"); ok {
		return path
	}
	return "/bin/false"
}

type child struct {
	argv    []string
	dir     string
	env     []string
	environ []string
	inherit func(base []string) func(name, value string) bool
	stdin   io.Reader
	stderr  io.Writer
	stdout  io.Writer
	output  func(stderr io.Writer) (io.Writer, func(status int))
}

func program(base []string, name string) string {
	if strings.ContainsRune(name, filepath.Separator) {
		return name
	}
	if path, ok := lookpath.On(value(base, "PATH"), name); ok {
		return path
	}
	return name
}

func (g *Guard) run(ctx context.Context, c child) (int, string, error) {
	cmd, killed := g.command(ctx, c)
	var printed bytes.Buffer
	cmd.Stdout, cmd.Stderr = &printed, &printed
	if c.stderr != nil {
		cmd.Stderr = c.stderr
	}
	if c.stdout != nil {
		cmd.Stdout = c.stdout
	}
	end := func(int) {}
	if c.output != nil {
		var through io.Writer
		through, end = c.output(cmd.Stderr)
		if c.stderr == nil && c.stdout == nil {
			cmd.Stdout = through
		}
		cmd.Stderr = through
	}
	if w := watchOf(ctx); w != nil {
		stdout := w.writer(cmd.Stdout)
		if c.stderr == nil && c.stdout == nil {
			cmd.Stderr = stdout
		}
		cmd.Stdout = stdout
	}
	started := time.Now()
	err := cmd.Start()
	if err == nil {
		left := joined(ctx, cmd.Process.Pid)
		err = cmd.Wait()
		left()
	}
	err = procgroup.Err(err)
	progressed(ctx)
	end(procgroup.ExitStatus(cmd.ProcessState))
	switch {
	case killed():
		return 0, printed.String(), stopped(ctx, c, started)
	case err != nil:
		return 0, printed.String(), err
	}
	return cmd.ProcessState.ExitCode(), printed.String(), nil
}

func (g *Guard) command(ctx context.Context, c child) (*exec.Cmd, func() bool) {
	base := g.base()
	cmd := exec.CommandContext(ctx, program(base, c.argv[0]), c.argv[1:]...)
	cmd.Dir = c.dir
	cmd.Env = c.environ
	if cmd.Env == nil {
		cmd.Env = g.env(base, c.inherit, c.env...)
	}
	cmd.Stdin = c.stdin
	killed := procgroup.Configure(cmd)
	cmd.WaitDelay = g.exitDelay()
	return cmd, killed
}

func (g *Guard) exitDelay() time.Duration {
	if g.waitDelay > 0 {
		return g.waitDelay
	}
	return procgroup.WaitDelay
}

func stopped(ctx context.Context, c child, started time.Time) *stoppedError {
	stop := &stoppedError{
		program:   filepath.Base(c.argv[0]),
		ran:       time.Since(started),
		cancelled: errors.Is(ctx.Err(), context.Canceled),
	}
	if deadline, ok := ctx.Deadline(); ok {
		stop.bound = deadline.Sub(started)
	}
	if stop.stalled = stalledBy(ctx); stop.stalled > 0 && stop.program == "git" {
		stop.program += " " + gitCommand(c.argv[1:])
		if last := c.argv[len(c.argv)-1]; commitid.Valid(last) {
			stop.program += " " + short(last)
		}
	}
	return stop
}

type stoppedError struct {
	program   string
	ran       time.Duration
	bound     time.Duration
	cancelled bool
	stalled   time.Duration
}

func (s *stoppedError) Error() string {
	return s.said(s.program)
}

func (s *stoppedError) said(name string) string {
	switch {
	case s.stalled > 0:
		return fmt.Sprintf("%s ran %s and was stopped after %s with no answer", name, spoken(s.ran), spoken(s.stalled))
	case s.cancelled || s.bound == 0:
		return fmt.Sprintf("%s ran %s and was stopped by a cancel", name, spoken(s.ran))
	}
	return fmt.Sprintf("%s ran %s and was stopped by its bound of %s", name, spoken(s.ran), spoken(s.bound))
}

func spoken(d time.Duration) string {
	if ms := d.Round(time.Millisecond); ms < time.Second {
		return fmt.Sprintf("%d ms", ms/time.Millisecond)
	}
	return fmt.Sprintf("%d s", wholeSeconds(d))
}

func wholeSeconds(d time.Duration) int64 {
	return int64(d.Round(time.Second) / time.Second)
}
