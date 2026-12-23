// Package hosttool names the program a test hands a child it starts under a HOME of its own, or
// with none: the program itself, never a mise shim of it. A mise shim finds its tool's version
// through its caller's HOME and the directories above its working directory, so under another
// HOME it exits before the program runs ("No version is set for shim"), whether it is started by
// name or by its own path. It is the Go form of hostTool in
// packages/test-fixtures/src/host-tools.ts, so a Go test and a Bun test run the same program. It
// sits at this module's root, not under internal/, because the daemon module's tests take it too,
// and the daemon, another Go module, cannot import internal/ (packages/envoy/ARCHITECTURE.md,
// "Invariants").
package hosttool

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Path is name's program on the process's PATH: the first absolute PATH entry that holds a
// regular file of that name with an execute bit, a link followed, as hostTool takes it. Where that
// file is a link to mise, Path is what `mise which <name>` prints in this process's environment
// when that is an absolute path to a file that exists, and otherwise the next such entry, the one
// the shim falls back to. A relative entry is passed over, where hostTool resolves it against the
// working directory: Go's exec refuses a program found through one (exec.ErrDot), and the file it
// names depends on the directory each child starts in. Call it before the process's own HOME is
// replaced. A name with no such program is an error naming it.
func Path(name string) (string, error) {
	path := os.Getenv("PATH")
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", fmt.Errorf("hosttool: resolve %s: %w", candidate, err)
		}
		if filepath.Base(target) != "mise" {
			return candidate, nil
		}
		out, err := exec.Command(target, "which", name).Output()
		if program := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(program) {
			if _, err := os.Stat(program); err == nil {
				return program, nil
			}
		}
	}
	return "", fmt.Errorf("hosttool: no %s on PATH that is not a mise shim naming none: %s", name, path)
}

// LinkDir is a directory of t's own whose one entry is name, a link to the program Path names,
// and that program. It is for the PATH of a child started under a HOME of its own, ahead of any
// entry that holds a mise shim of name, where the child finds name on its PATH and is handed no
// path to it. A script that runs name by name is such a child, and so is a daemon: it looks tmux
// up on its PATH past its launcher directory where LEGION_TMUX_PATH is unset, and an older build
// reads no LEGION_TMUX_PATH. Call it before the process's own HOME is replaced; a name Path cannot
// name fails t.
func LinkDir(t testing.TB, name string) (dir, program string) {
	t.Helper()
	program, err := Path(name)
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if err := os.Symlink(program, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	return dir, program
}
