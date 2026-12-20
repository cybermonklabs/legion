package workspace

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// A virtual provision on an issue volume that holds the issue's checkout keeps that checkout: the
// pod before it, a virtual-mode pod that fell back or a checkout pod, left an edit in it that no jj
// command snapshotted, which the checkout's own working copy alone holds. The checkout and the
// virtual workspace share the clone and the workspace's name, so going virtual would forget the
// checkout's workspace and leave the edit in no commit. The provision checks out instead, links
// the virtual workspace to the checkout, and the release's read finds the edit. The control is the
// same provision on a volume that holds no checkout, which goes virtual.
func TestAVirtualProvisionKeepsTheCheckoutTheVolumeHolds(t *testing.T) {
	t.Parallel()
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	for _, first := range []string{"a virtual-mode pod that fell back", "a checkout pod", ""} {
		name := "after " + first
		if first == "" {
			name = "control: a volume with no checkout"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVirtualRig(t)
			checkout, err := Location(r.request.StateDir, r.request.Repo, r.request.Issue)
			if err != nil {
				t.Fatal(err)
			}
			switch first {
			case "a virtual-mode pod that fell back":
				r.status = vwstest.Status(vwsv1.StatusResult_UNAVAILABLE, "vwsd not ready")
				r.provision()
			case "a checkout pod":
				request := r.request
				request.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), r.cache.serve(t), testCacheToken, testCacheCA(), newTestClock(), 0, nil, r.log)
				if _, err := Provision(testwait.Context(t), r.run, request); err != nil {
					t.Fatal(err)
				}
			}
			edit := filepath.Join(checkout.Dir, "work.txt")
			if first != "" {
				if err := os.WriteFile(edit, []byte("an hour of the agent's work\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The next pod: the same issue volume, a new /vws, and vwsd READY.
			r.mu.Lock()
			r.status, r.mounts, r.logged = nil, nil, nil
			r.mu.Unlock()
			r.request.WorkspaceRoot = filepath.Join(t.TempDir(), "vws", "workspaces")
			next := r.provision()
			if first == "" {
				if next.Dir != r.virtualDir() || len(r.mounted()) != 1 {
					t.Fatalf("control: the provision is at %s with %d mounts, want the virtual %s mounted once\n%s", next.Dir, len(r.mounted()), r.virtualDir(), strings.Join(r.lines(), "\n"))
				}
				return
			}
			if next.Dir != checkout.Dir || len(r.mounted()) != 0 {
				t.Fatalf("the provision is at %s with %d mounts, want the checkout %s the volume holds and no mount\n%s", next.Dir, len(r.mounted()), checkout.Dir, strings.Join(r.lines(), "\n"))
			}
			if target, err := os.Readlink(r.virtualDir()); err != nil || target != checkout.Dir {
				t.Errorf("the virtual workspace %s links to %q (%v), want the checkout %s", r.virtualDir(), target, err, checkout.Dir)
			}
			if want := "virtual workspace unavailable (the issue volume holds the issue's checkout " + checkout.Dir + "); checking out"; !slices.Contains(r.lines(), want) {
				t.Errorf("the provision logged %q, want %q", r.lines(), want)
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
			if err := SnapshotTaskWorkingCopies(runIn, jj, next.Dir, "WIDGETS-42", nil); err != nil {
				t.Fatal(err)
			}
			_, changed, work, err := ReadWork(func(args ...string) (string, error) { return runIn(next.Dir, args...) }, jj, next.Dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			holding := strings.TrimSpace(runSetup(t, next.Clone, "jj", "log", "-r", `all() & files("work.txt")`, "--no-graph", "-T", `commit_id ++ "\n"`, "-R", next.Clone, "--ignore-working-copy"))
			if holding == "" || (!changed && len(work) == 0) {
				t.Errorf("the read finds changed=%v work=%v and the commits holding work.txt are %q, want the checkout's edit kept and found", changed, work, holding)
			}
		})
	}
}
