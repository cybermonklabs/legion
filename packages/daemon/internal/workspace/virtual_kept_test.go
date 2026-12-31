package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

func TestAVirtualProvisionKeepsTheCheckoutTheVolumeHolds(t *testing.T) {
	t.Parallel()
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
				request.Source = r.checkoutSource()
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
			const work = "an hour of the agent's work"
			if data, err := os.ReadFile(edit); err != nil || string(data) != work+"\n" {
				t.Errorf("the checkout's work.txt reads %q (%v), want the agent's edit", data, err)
			}
			runSetup(t, next.Dir, "jj", "status", "-R", next.Dir)
			if got := jjOut(t, next.Dir, "file", "show", "-r", "@", "work.txt"); got != work {
				t.Errorf("the checkout's working copy holds work.txt as %q after its snapshot, want the agent's edit", got)
			}
		})
	}
}
