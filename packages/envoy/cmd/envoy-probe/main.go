// Command envoy-probe is the probe of Envoy's delivery: it holds a test session of its own on the
// listener its settings name, sends that session a direct message and a role message every
// interval as a second session of its own, and, where its settings name a third session, a direct
// message to that one on whichever mail path it is. It serves on /metrics how long each took to arrive
// and which never did, on its own clock. Where its settings name NATS servers for it, it also tries a
// new login at each of them every 30 seconds and serves what became of it. README.md has its
// settings, its standard output, its series and the observation build's control; package probe is its
// logic.
//
// The probe takes no command-line argument: every setting is a variable of its environment. It
// exits 2 for settings parsing or refused observation settings, 1 for runtime setup or run failures
// (token-file reads, socket binds and NATS setup among them), and 0 at SIGTERM or an interrupt.
//
// envoy-probe role-send is a command of its own: it makes one role send through the role service as
// the session that its environment signs in, prints the answer and ends (envoy-probe role-send --help).
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
)

const (
	exitStopped = 0
	exitFailed  = 1
	exitRefused = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.LookupEnv, os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, lookup func(string) (string, bool), getenv func(string) string, stdout, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	refused := func(err error) int {
		fmt.Fprintf(stderr, "envoy-probe: %v\n", err)
		return exitRefused
	}
	if len(args) > 0 {
		if args[0] == roleSendCommand {
			return roleSend(clock.Real(), args[1:], lookup, stdout, stderr)
		}
		return refused(fmt.Errorf("%q: the probe starts with no argument, and its one command is %s", args[0], roleSendCommand))
	}
	clk, control, err := observation(lookup)
	if err != nil {
		return refused(err)
	}
	settings, err := probe.LoadSettings(getenv)
	if err != nil {
		return refused(err)
	}
	p, err := probe.New(settings, probe.Deps{Clock: clk, Getenv: getenv, Lookup: lookup, Stdout: stdout, Log: log})
	if err != nil {
		fmt.Fprintf(stderr, "envoy-probe: %v\n", err)
		return exitFailed
	}
	if control != nil {
		if err := control(p); err != nil {
			return refused(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := p.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "envoy-probe: %v\n", err)
		return exitFailed
	}
	return exitStopped
}
