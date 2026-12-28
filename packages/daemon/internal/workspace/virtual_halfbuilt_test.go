package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

type failUnshallow struct{ Runner }

func (r failUnshallow) Run(ctx context.Context, command Command) (Result, error) {
	if len(command.Argv) > 1 && command.Argv[0] == "git" && slices.Contains(command.Argv, "--unshallow") {
		return Result{ExitCode: 128, Stderr: "fatal: unable to access: The requested URL returned error: 502"}, nil
	}
	return r.Runner.Run(ctx, command)
}

func requireOriginAlone(t *testing.T, clone, when string) {
	t.Helper()
	if remotes := strings.Fields(runSetup(t, clone, "git", "remote")); !slices.Equal(remotes, []string{"origin"}) {
		t.Errorf("%s the clone names the remotes %q, want origin alone: legion gh refuses a remote with no URL", when, remotes)
	}
}

func TestACheckoutOnAVirtualCloneLeftShallowMakesItWhole(t *testing.T) {
	t.Parallel()
	for _, interrupted := range []bool{true, false} {
		name := "commit-history failed in the provision before"
		if !interrupted {
			name = "control: the provision before ended whole"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			r.history.git("--git-dir="+r.run.remote, "config", "uploadpack.allowFilter", "true")
			base := r.history.git("rev-parse", "HEAD")
			r.history.write(map[string]*string{"m1.txt": new("m1\n")}, "m1")
			tip := r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
			r.history.push("main")
			checkout, err := Location(r.request.StateDir, r.request.Repo, r.request.Issue)
			if err != nil {
				t.Fatal(err)
			}
			if interrupted {
				if _, err := r.tryWith(failUnshallow{r.run}); err == nil || !strings.Contains(err.Error(), "502") {
					t.Fatalf("the first provision = %v, want the commit-history failure", err)
				}
				if _, err := os.Lstat(filepath.Join(checkout.Clone, ".git", "shallow")); err != nil {
					t.Fatalf("the first provision left no shallow clone on the volume: %v", err)
				}
			} else {
				r.provision()
			}
			requireOriginAlone(t, checkout.Clone, "after the first provision")
			between := r.history.write(map[string]*string{"moved.txt": new("main moved on again\n")}, "main moved on again")
			passed := r.history.git("rev-parse", between+":moved.txt")
			tip = r.history.write(map[string]*string{"moved.txt": new("main moved on once more\n")}, "main moved on once more")
			r.history.push("main")
			r.mu.Lock()
			r.status, r.mounts = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "vwsd not ready"), nil
			r.mu.Unlock()
			r.run.vws.Lock()
			r.run.adds = nil
			r.run.vws.Unlock()
			r.request.WorkspaceRoot = filepath.Join(t.TempDir(), "vws", "workspaces")
			next := r.provision()
			requireFallback(t, r, next, "vwsd not ready")
			if _, err := os.Lstat(filepath.Join(next.Clone, ".git", "shallow")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the checkout's clone still has a .git/shallow (%v), want its history whole", err)
			}
			requireOriginAlone(t, next.Clone, "after the checkout")
			if held := strings.TrimSpace(runSetup(t, next.Clone, "git", "rev-parse", "refs/remotes/origin/main~1")); held != between {
				t.Fatalf("the commit before the clone's main is %s after the checkout, want %s", held, between)
			}
			probe := exec.Command("git", "cat-file", "-e", passed)
			probe.Dir, probe.Env = next.Clone, append(setupEnvironment(), "GIT_NO_LAZY_FETCH=1")
			if err := probe.Run(); probe.ProcessState == nil || probe.ProcessState.ExitCode() != 1 {
				t.Errorf("the read of the content %s, which no checkout needs, ended with %v, want exit 1: the partial clone's fetch leaves contents out", passed, err)
			}
			if parent := commitOf(t, next.Dir, "parents(@)"); parent != tip {
				t.Errorf("the checkout starts at %s, want the default branch's tip %s", parent, tip)
			}
			ancestor := strings.TrimSpace(runSetupWith(t, next.Clone, []string{"GIT_NO_LAZY_FETCH=1"}, "git", "merge-base", base, tip))
			if ancestor != base {
				t.Errorf("the checkout's clone has merge base %s for %s and %s, want %s", ancestor, base, tip, base)
			}
		})
	}
}
