package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// latticeWorkspaceAddHelp is the part of `jj workspace add --help` that lattice's jj, which
// registers the vws working copy, prints and the fork release's jj does not: the --working-copy
// option among the others.
const latticeWorkspaceAddHelp = `Add a workspace

Usage: jj workspace add [OPTIONS] <DESTINATION>

Options:
      --name <NAME>                        Name of the workspace (default: basename of the destination)
  -r, --revision <REVSETS>                 A list of parent revisions for the working-copy commit of the newly created workspace
      --sparse-patterns <SPARSE_PATTERNS>  How to handle sparse patterns when creating a new workspace
      --working-copy <WORKING_COPY>        The working-copy type of the new workspace
`

// forkWorkspaceAddHelp is the fork release's: no --working-copy, and a description that names the
// working copy, which is not the option.
const forkWorkspaceAddHelp = `Add a workspace

Usage: jj workspace add [OPTIONS] <DESTINATION>

Options:
      --name <NAME>                        Name of the workspace (default: basename of the destination)
  -r, --revision <REVSETS>                 A list of parent revisions for the working-copy commit of the newly created workspace
      --sparse-patterns <SPARSE_PATTERNS>  How to handle sparse patterns when creating a new workspace
`

// jjHelpRunner is a jj that answers `jj workspace add --help` with help and exit, and records each
// command it is asked to run; it runs nothing else.
type jjHelpRunner struct {
	help string
	exit int

	mu       sync.Mutex
	commands []workspace.Command
}

func (r *jjHelpRunner) Timeout() time.Duration { return time.Minute }

func (r *jjHelpRunner) Run(_ context.Context, command workspace.Command) (workspace.Result, error) {
	r.mu.Lock()
	r.commands = append(r.commands, command)
	r.mu.Unlock()
	if !slices.Equal(command.Argv, []string{"jj", "workspace", "add", "--help"}) {
		return workspace.Result{}, errors.New("the stand-in jj answers only `jj workspace add --help`")
	}
	return workspace.Result{Stdout: r.help, ExitCode: r.exit}, nil
}

// `legion probe-image --virtual-workspace`, which the daemon's probe Sandbox passes for a
// deployment that runs virtual-mode pods, refuses an image whose jj cannot register a virtual
// workspace: workspace-init runs `jj workspace add --working-copy vws`, which lattice's jj takes.
// The check reads `jj workspace add --help` in the probe's working directory and passes an image
// whose jj lists --working-copy. The controls are the fork release's jj, which Legion's own worker
// image carries and which lists no such option, and a jj whose help fails: each is refused, naming
// what it lacks.
func TestTheImageProbeHoldsAVirtualPodsJJToTheVwsWorkingCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lattice := &jjHelpRunner{help: latticeWorkspaceAddHelp}
	if err := checkVirtualWorkingCopy(t.Context(), lattice, dir); err != nil {
		t.Fatalf("lattice's jj: %v, want it passed", err)
	}
	if len(lattice.commands) != 1 || lattice.commands[0].Dir != dir {
		t.Fatalf("the check ran %+v, want `jj workspace add --help` once, in %s", lattice.commands, dir)
	}

	for _, tc := range []struct {
		name string
		jj   *jjHelpRunner
		want string
	}{
		{"the fork release's jj", &jjHelpRunner{help: forkWorkspaceAddHelp}, "lists no --working-copy"},
		{"a jj whose help fails", &jjHelpRunner{exit: 2}, "(exit 2): jj workspace add --help"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkVirtualWorkingCopy(t.Context(), tc.jj, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("checkVirtualWorkingCopy = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// Through the runner workspace-init runs jj with (noReaperRunner), the check runs the image's jj
// on PATH: a stand-in that prints lattice's help passes, and one that prints the fork release's is
// refused.
func TestTheImageProbeReadsTheJJItsRunnerFinds(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the runner hands jj the git it resolved, which CI installs: %v", err)
	}
	for _, tc := range []struct {
		name, help string
		passes     bool
	}{
		{"lattice's jj", latticeWorkspaceAddHelp, true},
		{"control: the fork release's jj", forkWorkspaceAddHelp, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			jj := filepath.Join(t.TempDir(), "jj")
			if err := execfile.Write(jj, []byte("#!/bin/sh\ncat <<'HELP'\n"+tc.help+"HELP\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			run := noReaperRunner(os.Environ(), time.Minute, map[string]string{"jj": jj, "git": git})
			if err := checkVirtualWorkingCopy(t.Context(), run, t.TempDir()); (err == nil) != tc.passes {
				t.Fatalf("checkVirtualWorkingCopy = %v, want passed %t", err, tc.passes)
			}
		})
	}
}

// With --virtual-workspace the probe also refuses an image whose Oh My Pi takes no --session-id,
// which the worker shim names each fresh session of a virtual-mode pod with: a help that lists no
// such flag, and one the probe could not read. The controls are an Oh My Pi that takes it, and a
// read the probe's deadline cut, which has no verdict.
func TestTheImageProbeHoldsAVirtualPodsOhMyPiToSessionID(t *testing.T) {
	t.Parallel()
	for mark, refused := range map[string]bool{
		bootprobe.OmpFlagAbsent: true,
		bootprobe.OmpFlagUnread: true,
		bootprobe.OmpFlagTaken:  false,
		"":                      false,
	} {
		if err := virtualSessionRefusal(mark); (err != nil) != refused || refused && !strings.Contains(err.Error(), "omp-session-id="+mark) {
			t.Errorf("virtualSessionRefusal(%q) = %v, want refused %t, naming the mark", mark, err, refused)
		}
	}
}
