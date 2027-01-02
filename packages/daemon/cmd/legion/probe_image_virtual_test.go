package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const latticeWorkspaceAddHelp = `Add a workspace

Usage: jj workspace add [OPTIONS] <DESTINATION>

Options:
      --name <NAME>                        Name of the workspace (default: basename of the destination)
  -r, --revision <REVSETS>                 A list of parent revisions for the working-copy commit of the newly created workspace
      --sparse-patterns <SPARSE_PATTERNS>  How to handle sparse patterns when creating a new workspace
      --working-copy <WORKING_COPY>        The working-copy type of the new workspace
`

const forkWorkspaceAddHelp = `Add a workspace

Usage: jj workspace add [OPTIONS] <DESTINATION>

Options:
      --name <NAME>                        Name of the workspace (default: basename of the destination)
  -r, --revision <REVSETS>                 A list of parent revisions for the working-copy commit of the newly created workspace
      --sparse-patterns <SPARSE_PATTERNS>  How to handle sparse patterns when creating a new workspace
`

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

func TestProbeImageRequiresVwsdForVirtualWorkspaces(t *testing.T) {
	for _, tc := range []struct {
		name     string
		virtual  bool
		mode     os.FileMode
		script   string
		budget   string
		wantCode int
		want     string
	}{
		{name: "absent", virtual: true, wantCode: 1, want: "no such file or directory"},
		{name: "directory", virtual: true, mode: os.ModeDir | 0o755, wantCode: 1, want: "is not a regular file"},
		{name: "non-executable", virtual: true, mode: 0o644, script: "exit 0", wantCode: 1, want: "is not executable"},
		{name: "fails to run", virtual: true, mode: 0o755, script: "exit 23", wantCode: 1, want: "exit status 23"},
		{name: "times out without a budget", virtual: true, mode: 0o755, script: "exec sleep 7", wantCode: 1, want: "context deadline exceeded"},
		{name: "runs out of budget", virtual: true, mode: 0o755, script: "exec sleep 30", budget: "8s", wantCode: bootprobe.NoVerdictExit, want: "context deadline exceeded"},
		{name: "runs slowly within budget", virtual: true, mode: 0o755, script: "exec sleep 6", budget: "20s"},
		{name: "runs", virtual: true, mode: 0o755, script: "[ \"$*\" = 'git-credential --token-file=unused erase' ]"},
		{name: "absent without flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(bootprobe.ImageProbeRunVariable, bootprobe.ImageProbeRunBoot)
			img := inImage(t, thisBinarysContract, imageOmp(t))
			img.install(t, "jj", "#!/bin/sh\nprintf '%s\\n' '--working-copy <WORKING_COPY>'\n")
			img.install(t, "git", "#!/bin/sh\nexit 97\n")

			path := filepath.Join(t.TempDir(), "vwsd")
			switch {
			case tc.mode.IsDir():
				if err := os.Mkdir(path, tc.mode.Perm()); err != nil {
					t.Fatal(err)
				}
			case tc.mode != 0:
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), tc.mode); err != nil {
					t.Fatal(err)
				}
			}

			args := img.flags()
			if tc.virtual {
				args = append(args, "--virtual-workspace")
			}
			if tc.budget != "" {
				args = append(args, "--probe-budget", tc.budget)
			}
			var stdout, stderr bytes.Buffer
			cmd := newProbeImageCommand(&stdout, &stderr, path)
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			code := clicmd.Execute(t.Context(), cmd, args)
			if code != tc.wantCode {
				t.Fatalf("probe-image = %d, stdout %q, stderr %q, want exit %d", code, stdout.String(), stderr.String(), tc.wantCode)
			}
			if tc.wantCode == 0 {
				if !strings.Contains(stdout.String(), "probe-image: OK") {
					t.Fatalf("probe-image stdout %q, want a success line", stdout.String())
				}
				if marked := strings.Contains(stdout.String(), " vwsd=runnable daemon-api-version="); marked != tc.virtual {
					t.Fatalf("probe-image stdout %q, want vwsd=runnable on the success line: %t", stdout.String(), tc.virtual)
				}
				return
			}
			if strings.Contains(stdout.String(), "probe-image: OK") || strings.Contains(stdout.String(), "vwsd=runnable") {
				t.Fatalf("probe-image stdout %q, emitted success evidence for a failed check", stdout.String())
			}
			diagnostic := stderr.String()
			if tc.wantCode == bootprobe.NoVerdictExit {
				var ok bool
				diagnostic, ok = bootprobe.NoVerdict(diagnostic)
				if !ok {
					t.Fatalf("probe-image stderr %q, want a no-verdict line", stderr.String())
				}
			}
			if !strings.Contains(diagnostic, "--virtual-workspace:") || !strings.Contains(diagnostic, path) || !strings.Contains(diagnostic, tc.want) {
				t.Fatalf("probe-image stderr %q, want a virtual-workspace diagnostic naming %s and %q", stderr.String(), path, tc.want)
			}
		})
	}
}

func TestVwsdProbeNamesThePermissionsThatPreventExec(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	interpreter := filepath.Join(dir, "interpreter")
	if err := os.WriteFile(interpreter, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "vwsd")
	if err := os.WriteFile(path, []byte("#!"+interpreter+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := checkVwsd(t.Context(), path)
	if !errors.Is(err, syscall.EACCES) {
		t.Fatalf("checkVwsd = %v, want permission denied at exec", err)
	}
	for _, want := range []string{
		path,
		fmt.Sprintf("is not executable by the probe user (uid %d", os.Geteuid()),
		"mode 0755",
		fmt.Sprintf("owner %d:", os.Geteuid()),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("checkVwsd = %v, want permission diagnostic containing %q", err, want)
		}
	}
}
