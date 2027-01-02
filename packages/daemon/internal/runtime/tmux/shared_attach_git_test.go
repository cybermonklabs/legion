package tmux

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// A tester or reviewer that attaches to the issue's shared working copy starts with no Git command: the
// launch checks out nothing, changes no branch and reads no Git status, even where the directory stays
// the same. A stub git first on PATH records every call.
//
//nolint:paralleltest // the stub git changes the process PATH with t.Setenv.
func TestASharedAttachRunsNoGitCommand(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "git-calls.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellprefix.Literal(calls) + "\n"
	if err := execfile.Write(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		f := newFakeServerRuntime(t, nil, nil)
		spec := f.spec(t, role)
		if spec.TaskWorktree != nil {
			t.Fatalf("the %s's spec names a task worktree %+v, want the issue's shared working copy", role, spec.TaskWorktree)
		}
		if _, err := f.Spawn(t.Context(), spec); err != nil {
			t.Fatalf("spawn the %s: %v", role, err)
		}
		ran, err := os.ReadFile(calls)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(ran) != 0 {
			t.Fatalf("the %s's attach to the shared working copy ran git %q, want no git call: an attach checks out nothing and reads no Git status", role, ran)
		}
	}
}
