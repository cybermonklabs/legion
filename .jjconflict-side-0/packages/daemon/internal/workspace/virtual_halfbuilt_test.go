package workspace

import (
	"bytes"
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

// failUnshallow is a runner whose every `git fetch --unshallow` fails as a GitHub 502 does: the
// commit-history step of a virtual provision stopped after jj-init put its clone in place.
type failUnshallow struct{ Runner }

func (r failUnshallow) Run(ctx context.Context, command Command) (Result, error) {
	if len(command.Argv) > 1 && command.Argv[0] == "git" && slices.Contains(command.Argv, "--unshallow") {
		return Result{ExitCode: 128, Stderr: "fatal: unable to access: The requested URL returned error: 502"}, nil
	}
	return r.Runner.Run(ctx, command)
}

// A checkout made instead of a virtual workspace on a clone whose virtual provision stopped at
// commit-history makes that clone's history whole: the provision put the clone in place with a
// shallow boundary, and the release's read of the checkout's work, which walks every commit
// origin's refs reach (historyWhole), would otherwise fail on every commit of work it finds, and
// the pod would be kept for good. The next provision, in the same pod once vwsd went unready or
// in the next pod on the volume, checks out on that clone; its read of an unpushed change answers.
// The control is the same checkout after a virtual provision that ended whole.
func TestACheckoutOnAVirtualCloneLeftShallowMakesItWhole(t *testing.T) {
	t.Parallel()
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	for _, interrupted := range []bool{true, false} {
		name := "commit-history failed in the provision before"
		if !interrupted {
			name = "control: the provision before ended whole"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			r.history.git("--git-dir="+r.run.remote, "config", "uploadpack.allowFilter", "true")
			r.history.write(map[string]*string{"m1.txt": new("m1\n")}, "m1")
			r.history.write(map[string]*string{"moved.txt": new("main moved on\n")}, "main moved on")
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
			runIn := func(at string, args ...string) (string, error) {
				command := exec.Command(args[0], args[1:]...)
				command.Dir = at
				command.Env = setupEnvironment()
				var stderr bytes.Buffer
				command.Stderr = &stderr
				out, err := command.Output()
				if err != nil {
					return "", errors.New(stderr.String())
				}
				return strings.TrimSpace(string(out)), nil
			}
			runSetup(t, next.Dir, "jj", "describe", "-m", "work not pushed", "-R", next.Dir)
			at := commitOf(t, next.Dir, "@")
			if err := SnapshotTaskWorkingCopies(runIn, jj, next.Dir, "WIDGETS-42", nil); err != nil {
				t.Fatal(err)
			}
			head, _, work, err := ReadWork(func(args ...string) (string, error) { return runIn(next.Dir, args...) }, jj, next.Dir, t.TempDir(), nil)
			if err != nil {
				t.Fatalf("the release's read of the checkout's work: %v", err)
			}
			if head != at || !slices.Contains(work, at) {
				t.Errorf("the read found head %s and work %v, want %s, the checkout's unpushed change", head, work, at)
			}
		})
	}
}
