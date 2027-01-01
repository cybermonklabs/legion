//go:build linux

// Command legion-toolreap is the independent supervisor of one executor generation's tool
// processes. The executor starts it, drives it over a unix socket, and may die and come back: the
// reaper keeps every child it started and tells a reconnecting executor what it still owns.
//
// It exits once its last client has gone and no child of its generation is still alive, so a
// finished session leaves no program behind.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "legion-toolreap: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("legion-toolreap", flag.ContinueOnError)
	socket := flags.String("socket", "", "the unix socket to capture for this generation")
	generation := flags.Int64("generation", 0, "the executor generation this reaper serves")
	idle := flags.Duration("idle", 2*time.Second, "how long to stay with no client and no live child")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *socket == "" {
		return errors.New("--socket names no path")
	}
	if *generation <= 0 {
		return errors.New("--generation needs a positive number")
	}

	supervisor, err := reaper.Listen(*socket, *generation)
	if err != nil {
		return err
	}
	defer supervisor.Close()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)

	go supervisor.Serve()

	ticks := time.NewTicker(*idle / 4)
	defer ticks.Stop()
	for {
		select {
		case <-stop:
			return nil
		case <-ticks.C:
			if supervisor.Clients() == 0 && !supervisor.Live() && supervisor.Idle() > *idle {
				return nil
			}
		}
	}
}
