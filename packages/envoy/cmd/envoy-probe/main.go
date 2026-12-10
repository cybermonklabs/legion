// Command envoy-probe is the probe of Envoy's delivery: it holds a test session of its own on the
// listener its settings name, sends that session a direct message and a role message every
// interval as a second session of its own, and serves on /metrics how long each took to arrive and
// which never did, on its own clock. README.md has its settings, its standard output, its series
// and the observation build's control; package probe is its logic.
//
// It takes no command-line argument: every setting is a variable of its environment. It exits 2
// for settings parsing or refused observation settings, 1 for runtime setup or run failures
// (token-file reads, socket binds and NATS setup among them), and 0 at SIGTERM or an interrupt.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
)

const (
	exitStopped = 0
	exitFailed  = 1
	exitRefused = 2
)

func main() {
	os.Exit(run(os.LookupEnv, os.Getenv, os.Stdout, os.Stderr))
}

// run runs the probe over the environment lookup and getenv read, writing its lines to stdout and
// its log to stderr, until SIGTERM or an interrupt.
func run(lookup func(string) (string, bool), getenv func(string) string, stdout, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	refused := func(err error) int {
		fmt.Fprintf(stderr, "envoy-probe: %v\n", err)
		return exitRefused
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
