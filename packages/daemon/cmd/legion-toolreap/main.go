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

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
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
	toolIdentity := flags.String("tool-identity", "", "the executor's tool user as uid:gid:group,group, mapped into each tool namespace")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *socket == "" {
		return errors.New("--socket names no path")
	}
	if *generation <= 0 {
		return errors.New("--generation needs a positive number")
	}
	var tool *toolwrap.Identity
	if *toolIdentity != "" {
		var err error
		if tool, err = toolwrap.ParseIdentityFlag(*toolIdentity); err != nil {
			return fmt.Errorf("--tool-identity: %w", err)
		}
		// The tool runs as another user inside a namespace where this reaper's user is mapped,
		// so it must gain nothing from a set-user-ID file or from file capabilities. Every
		// process this reaper forks inherits the flag.
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			return fmt.Errorf("set no_new_privs: %w", err)
		}
	}

	supervisor, err := reaper.Listen(*socket, *generation)
	if err != nil {
		return err
	}
	defer supervisor.Close()
	if tool != nil {
		if err := supervisor.MapToolUser(tool); err != nil {
			return err
		}
	}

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
