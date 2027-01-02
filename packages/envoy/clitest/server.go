package clitest

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// ServerCase declares a program that takes no commands, such as one whose main calls
// serverentry's Server.Run. Name is the program's name, which its --version prints first.
// Service is what its help says it serves, and SettingsCommand the command line that its help
// names for printing its settings. Env holds other settings. ValidOptions is one invocation of
// the server's declared options, with no positional word, on which the server starts. Endpoints
// are the settings that name what the server contacts when it starts; ServerConformance records
// each, and a contact counts as the server's start.
type ServerCase struct {
	Name            string
	Service         string
	SettingsCommand string
	Env             []string
	ValidOptions    []string
	Endpoints       []Endpoint
}

// ServerConformance runs the calls that ServerCase describes on bin.
//
// The harness supplies the calls: -h, --help and help print help on stdout that names Service
// and SettingsCommand, and --version prints Name first, each with exit 0; an unknown word,
// --nonsense, completion bash, a word after help, -h, --help or --version, an unknown word before
// ValidOptions and one after them are each refused with exit 2, nothing on stdout and no Go
// runtime panic. None of these calls contacts a recorder. ValidOptions alone starts the server:
// it contacts a recorder, and the harness then stops its process group.
func ServerConformance(t *testing.T, bin string, c ServerCase) {
	t.Helper()
	if err := c.validate(); err != nil {
		unknown(t, err)
	}
	path, err := resolveBinary(bin)
	if err != nil {
		unknown(t, err)
	}
	started, err := startEndpoints(t, c.Endpoints)
	if err != nil {
		unknown(t, err)
	}
	h := newRunner(t, path, filepath.Base(bin), append(slices.Clone(c.Env), endpointEnv(started)...), endpointCounters(started))
	t.Run("help", func(t *testing.T) {
		for _, word := range []string{"-h", "--help", "help"} {
			r := h.run(word)
			if r.wantExit(t, 0) {
				for _, want := range []string{c.Service, c.SettingsCommand} {
					if !strings.Contains(r.stdout, want) {
						t.Errorf("%s: its standard output does not name %q%s", r.argv, want, r.output())
					}
				}
			}
			r.wantNoContact(t)
		}
	})
	t.Run("version", func(t *testing.T) {
		r := h.run("--version")
		if r.wantExit(t, 0) && !strings.HasPrefix(r.stdout, c.Name+" ") {
			t.Errorf("%s: its standard output does not start with %q%s", r.argv, c.Name+" ", r.output())
		}
		r.wantNoContact(t)
	})
	t.Run("refused", func(t *testing.T) {
		for _, args := range [][]string{
			{positional},
			{"--nonsense"},
			{"completion", "bash"},
			{"help", positional},
			{"-h", positional},
			{"--help", positional},
			{"--version", positional},
			slices.Concat([]string{positional}, c.ValidOptions),
			slices.Concat(c.ValidOptions, []string{positional}),
		} {
			r := h.run(args...)
			if r.wantExit(t, 2) && r.crashed() {
				t.Errorf("%s: the Go runtime ended it, with a panic or a fatal error, which exits 2 as a usage refusal does%s", r.argv, r.output())
			}
			if r.stdout != "" {
				t.Errorf("%s: a refusal printed on standard output%s", r.argv, r.output())
			}
			r.wantNoContact(t)
		}
	})
	t.Run("start", func(t *testing.T) { h.start(t, c.ValidOptions) })
}

func (r result) wantNoContact(t *testing.T) {
	t.Helper()
	switch {
	case len(r.requests) > 0:
		t.Errorf("%s: made %d request(s), want none: %s%s", r.argv, len(r.requests), strings.Join(r.requests, ", "), r.output())
	case r.connections > 0:
		t.Errorf("%s: opened %d connection(s) to a recorder, want none%s", r.argv, r.connections, r.output())
	}
}

func (h *harness) start(t *testing.T, args []string) {
	t.Helper()
	argv := h.display(args)
	stdout, errStdout := h.newStreamFile()
	defer stdout.drop()
	stderr, errStderr := h.newStreamFile()
	defer stderr.drop()
	if err := errors.Join(errStdout, errStderr); err != nil {
		t.Fatalf("%s: no file for its output could be made: %v: UNKNOWN", argv, err)
	}
	marks := h.marks()
	ctx, stop := context.WithTimeout(context.Background(), runTimeout)
	defer stop()
	cmd := h.command(ctx, h.bin, args...)
	inOwnGroup(cmd)
	cmd.Stdout, cmd.Stderr = stdout.file, stderr.file
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s: did not start: %v", argv, err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	exited, contacted := false, false
	var err error
	tick := time.NewTicker(groupPoll)
	defer tick.Stop()
	for !exited && !contacted && ctx.Err() == nil {
		select {
		case err = <-waited:
			exited = true
		case <-ctx.Done():
		case <-tick.C:
		}
		contacted = h.contactedSince(marks)
	}
	timedOut := ctx.Err() != nil
	stop()
	if !exited {
		err = <-waited
	}
	ended, cancelEnd := context.WithTimeout(context.Background(), runTimeout)
	defer cancelEnd()
	groupEnded := waitGroup(ended, cmd)
	out, errOut := stdout.read()
	said, errSaid := stderr.read()
	r := result{argv: argv, stdout: out, stderr: said}
	if readErr := errors.Join(errOut, errSaid); readErr != nil {
		t.Fatalf("%s: its output could not be read: %v: UNKNOWN", argv, readErr)
	}
	r.requests, r.connections, _ = h.contactsSince(marks)
	var exit *exec.ExitError
	switch {
	case r.crashed():
		t.Errorf("%s: the Go runtime ended it, with a panic or a fatal error%s", argv, r.output())
	case !contacted && timedOut:
		t.Errorf("%s: contacted no recorder within %s, so it did not start%s", argv, runTimeout, r.output())
	case !contacted && errors.As(err, &exit):
		t.Errorf("%s: exit %d before it contacted a recorder, so it did not start%s", argv, exit.ExitCode(), r.output())
	case !contacted && err != nil:
		t.Errorf("%s: %v before it contacted a recorder, so it did not start%s", argv, err, r.output())
	case !contacted:
		t.Errorf("%s: exit 0 before it contacted a recorder, so it did not start%s", argv, r.output())
	case exited && err != nil:
		t.Errorf("%s: started, then ended with %v%s", argv, err, r.output())
	case !groupEnded:
		t.Errorf("%s: a process it started was still running %s after it was stopped", argv, runTimeout)
	default:
		t.Logf("%s: started and made %d connection(s) to the recorders (%s)", argv, r.connections, strings.Join(r.requests, ", "))
	}
}

func (h *harness) contactedSince(marks [][2]int) bool {
	for i, server := range h.servers {
		if _, connections := server.marks(); connections > marks[i][1] {
			return true
		}
	}
	return false
}

func (c ServerCase) validate() error {
	for field, value := range map[string]string{"Name": c.Name, "Service": c.Service, "SettingsCommand": c.SettingsCommand} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("ServerCase.%s is empty", field)
		}
	}
	switch {
	case strings.ContainsAny(c.Name, " \t\n/"):
		return fmt.Errorf("ServerCase.Name %q is not a program's name", c.Name)
	case len(c.ValidOptions) == 0:
		return errors.New("ServerCase.ValidOptions is empty, so no start on declared options is checked")
	case !strings.HasPrefix(c.ValidOptions[0], "-") || c.ValidOptions[0] == "--":
		return fmt.Errorf("ServerCase.ValidOptions starts with %q, which is not an option", c.ValidOptions[0])
	case slices.ContainsFunc(c.ValidOptions, func(arg string) bool {
		return slices.Contains([]string{"-h", "--help", "help", "--version", "--"}, arg)
	}):
		return errors.New("ServerCase.ValidOptions holds a help or version word or --, which the harness runs itself")
	case len(c.Endpoints) == 0:
		return errors.New("ServerCase.Endpoints is empty, so neither a contact nor the server's start can be observed")
	}
	return validateEndpoints(c.Endpoints, c.Env, "ServerCase.Env")
}
