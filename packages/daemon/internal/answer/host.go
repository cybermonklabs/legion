package answer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// versionTimeout bounds the host check's one `--version` run.
const versionTimeout = 30 * time.Second

// HostOMP is the Oh My Pi on the daemon's own host that every answer runs: Invocation, the launch
// fragment omplaunch.ResolveInvocation answered, which a POSIX shell runs (a pane's launch runs the
// same), and Release, what its `--version` printed first, in the form the image probe's omp-version
// mark carries (bootprobe.OKLine: each run of white space one underscore), so it compares with
// bootprobe.OmpVersion's answer as it is.
type HostOMP struct {
	Invocation string
	Release    string
}

// ReadHostOMP finds the host's Oh My Pi as a pane's launch does (omplaunch.ResolveInvocation over
// invocation, the configured omp_invocation, and getenv, the daemon's environment: LEGION_OMP_PATH,
// else omp_invocation's mise tool) and reads its release from `--version`, run under start with the
// daemon's PATH, HOME, TMPDIR and LANG alone. It refuses, with the reason, an Oh My Pi it cannot
// find, one whose `--version` fails, and one that prints no version. Under tmux, whose panes run
// this same resolved Oh My Pi, this is the whole check.
func ReadHostOMP(ctx context.Context, invocation string, getenv func(string) string, start procgroup.Starter) (HostOMP, error) {
	if start == nil {
		return HostOMP{}, errors.New("answer: the host check names no start")
	}
	fragment, err := omplaunch.ResolveInvocation(invocation, getenv)
	if err != nil {
		return HostOMP{}, fmt.Errorf("answer: the daemon's host has no Oh My Pi to answer with: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exec "+fragment+" --version")
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "LANG"} {
		if value := getenv(name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	procgroup.Configure(cmd)
	if err := procgroup.Run(cmd, start); err != nil {
		return HostOMP{}, fmt.Errorf("answer: %s --version failed: %w: %s", fragment, err, strings.TrimSpace(stdout.String()+stderr.String()))
	}
	first, _, _ := strings.Cut(strings.TrimSpace(stdout.String()), "\n")
	release := strings.Join(strings.Fields(first), "_")
	if release == "" {
		return HostOMP{}, fmt.Errorf("answer: %s --version printed no version: %s", fragment, strings.TrimSpace(stderr.String()))
	}
	return HostOMP{Invocation: fragment, Release: release}, nil
}

// CheckHost is ReadHostOMP, then a refusal, naming both, of an Oh My Pi whose release is not
// agents, the release the deployment's agents run: on Kubernetes, the omp-version mark the daemon's
// boot probe read from the worker image (bootprobe.OmpVersion), compared in the same form. An
// unknown agents' release (empty, or bootprobe.OmpVersionUnread) is refused too: nothing then says
// the host's Oh My Pi reads the agents' sessions as they wrote them.
func CheckHost(ctx context.Context, invocation string, getenv func(string) string, start procgroup.Starter, agents string) (HostOMP, error) {
	agents = strings.Join(strings.Fields(agents), "_")
	if agents == "" || agents == bootprobe.OmpVersionUnread {
		return HostOMP{}, errors.New("answer: the agents' Oh My Pi release is unknown, so the daemon's host cannot be held to it")
	}
	host, err := ReadHostOMP(ctx, invocation, getenv, start)
	if err != nil {
		return HostOMP{}, err
	}
	if host.Release != agents {
		return HostOMP{}, fmt.Errorf("answer: the daemon's host runs Oh My Pi %s (%s), and the agents run %s", host.Release, host.Invocation, agents)
	}
	return host, nil
}
