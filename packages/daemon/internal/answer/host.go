package answer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/omplaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

const versionTimeout = 30 * time.Second

type HostOMP struct {
	Invocation string
	Release    string
}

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
