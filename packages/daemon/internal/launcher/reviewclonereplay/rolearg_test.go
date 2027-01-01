package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
)

// The flags of role-init's help in a binary built before the roles' temporary directory and the
// pods' home layers directory joined the cover: `legion launcher role-init --help` of legion built
// at 2d78242650983.
const helpBeforeTheirCoverFlags = `Flags:
      --admin-dir string     the directory vwsd serves its admin socket in, in a virtual-mode pod: every namespace built from the cover is given an empty read-only filesystem over it; empty in a pod with no vwsd
      --fixed-root string    the root the role's own directories are bound back under (default "/var/run/legion")
      --generation uint      the generation this role-init runs, which names its own overlay work directory
  -h, --help                 help for role-init
      --home string          the home directory a role's own layer covers, and which the deleter covers before it removes anything (default "/home/legion")
      --home-mounts string   where the container mounts every volume that belongs under the home, at the same relative path (default "/var/run/legion/home")
      --microvm              the pod runs in a GKE Sandbox microVM rather than under gVisor
      --role string          the role whose namespaces this process is the init of
      --roles-dir string     the container-level per-slot root: each slot's launcher token, gh bundle and private, state and agent-secrets directories under <dir>/<slot>, a slot being named for the agent that runs in it
      --status-fd int        the descriptor to report the shim's own wait status on
`

func fakeLegion(t *testing.T, help string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "help"), []byte(help), 0o644); err != nil {
		t.Fatal(err)
	}
	legion := filepath.Join(dir, "legion")
	script := "#!/bin/sh\n[ \"$*\" = 'launcher role-init --help' ] || exit 64\nexec cat " + filepath.Join(dir, "help") + "\n"
	if err := execfile.Write(legion, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return legion
}

func replayArgv(t *testing.T, shim ...string) ([]string, launcher.RoleCover) {
	t.Helper()
	cover, err := launcher.LayOutRole(filepath.Join(t.TempDir(), "layout"), role)
	if err != nil {
		t.Fatal(err)
	}
	argv, err := launcher.RoleInitArgv(launcher.RoleInitConfig{RoleCover: cover, Role: role, Generation: 1, StatusFD: statusFD, Argv: shim})
	if err != nil {
		t.Fatal(err)
	}
	return argv, cover
}

func TestABinaryWhoseRoleInitLacksACoverFlagIsGivenNoneOfIt(t *testing.T) {
	t.Parallel()
	argv, cover := replayArgv(t, "/bin/true")
	known, err := roleInitFlagsOf(fakeLegion(t, helpBeforeTheirCoverFlags))
	if err != nil {
		t.Fatal(err)
	}
	kept, left := roleInitArgvFor(argv, known)
	if want := []string{"home-layers", "temp-dir"}; !slices.Equal(left, want) {
		t.Errorf("the flags left out for the older binary are %v, want %v", left, want)
	}
	for _, gone := range []string{"--temp-dir", cover.TempDir, "--home-layers", cover.HomeLayers} {
		if slices.Contains(kept, gone) {
			t.Errorf("the older binary's argv %q still holds %q", kept, gone)
		}
	}
	for _, flag := range []string{"--roles-dir", "--home", "--home-mounts", "--fixed-root", "--role", "--generation", "--status-fd"} {
		if !slices.Contains(kept, flag) {
			t.Errorf("the older binary's argv %q lost %s, which it parses", kept, flag)
		}
	}
	if tail := kept[len(kept)-2:]; !slices.Equal(tail, []string{"--", "/bin/true"}) {
		t.Errorf("the older binary's argv ends %q, want the shim after --", tail)
	}
}

func TestABinaryWhoseRoleInitParsesEveryCoverFlagIsGivenTheWholeArgv(t *testing.T) {
	t.Parallel()
	argv, _ := replayArgv(t, "/bin/true")
	var help strings.Builder
	help.WriteString("Flags:\n")
	for _, arg := range argv {
		if name, ok := strings.CutPrefix(arg, "--"); ok && name != "" {
			help.WriteString("      --" + name + " string   a flag\n")
		}
	}
	known, err := roleInitFlagsOf(fakeLegion(t, help.String()))
	if err != nil {
		t.Fatal(err)
	}
	if kept, left := roleInitArgvFor(argv, known); len(left) != 0 || !slices.Equal(kept, argv) {
		t.Errorf("the current binary is given %q with %v left out, want the whole argv %q", kept, left, argv)
	}
}

func TestAHelpThatNamesNoRolesDirIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := roleInitFlagsOf(fakeLegion(t, "usage: legion\n")); err == nil || !strings.Contains(err.Error(), "names no --roles-dir flag") {
		t.Errorf("a help with no flag lines was read as %v, want it refused", err)
	}
}

// TestEachNamedBinaryReachesTheReplayShim runs role-init of each binary that
// LEGION_REPLAY_TEST_BINARIES names (separated by colons) with the argv the replay gives it, and
// wants its shim to run. It runs only where that variable is set and role namespaces can be made.
func TestEachNamedBinaryReachesTheReplayShim(t *testing.T) {
	named := os.Getenv("LEGION_REPLAY_TEST_BINARIES")
	if named == "" {
		t.Skip("LEGION_REPLAY_TEST_BINARIES names no legion binaries to run")
	}
	for _, legion := range strings.Split(named, ":") {
		t.Run(filepath.Base(filepath.Dir(legion)), func(t *testing.T) {
			argv, cover := replayArgv(t, "/bin/sh", "-c", "echo replay-shim-reached")
			known, err := roleInitFlagsOf(legion)
			if err != nil {
				t.Fatal(err)
			}
			argv[0] = legion
			argv, left := roleInitArgvFor(argv, known)
			attr, err := launcher.RoleNamespaceAttr()
			if err != nil {
				t.Fatal(err)
			}
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Env = []string{"HOME=" + cover.Home, "PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir()}
			cmd.Stdout, cmd.Stderr = &out, &out
			cmd.ExtraFiles = []*os.File{write}
			cmd.SysProcAttr = attr
			err = cmd.Start()
			_ = write.Close()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(read)
			_ = read.Close()
			waited := cmd.Wait()
			t.Logf("%s: left out %v; role-init exited %v; it said:\n%s", legion, left, waited, out.String())
			if !strings.Contains(out.String(), "replay-shim-reached") {
				t.Errorf("%s's role-init did not run the shim (exit %v); it said:\n%s", legion, waited, out.String())
			}
		})
	}
}
