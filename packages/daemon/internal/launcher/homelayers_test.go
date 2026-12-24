//go:build linux

package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:paralleltest // it writes the package variable trimDeleteLaunch (useContainedDeleter), which parallel tests read.
func TestALaunchersStartRemovesWhatOtherPodsLeftInTheHomeLayersAndKeepsItsOwn(t *testing.T) {
	requireRoleNamespaces(t)
	useContainedDeleter(t)
	cover := coverUnder(t, namespaceScratch(t, ""))
	root := cover.homeLayersRoot()
	earlier := filepath.Join(root, "earlier-pod")
	own := filepath.Join(cover.homeLayerOf("tester"), "upper", "notes.md")
	for _, path := range []string{own, filepath.Join(earlier, "tester", "upper", ".cache", "big")} {
		mkdirFixture(t, filepath.Dir(path))
		if err := os.WriteFile(path, []byte("written"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// What a role and its overlay leave behind: a read-only directory, as Go's module cache makes,
	// and an overlay work directory of mode 0.
	lockedDirHolding(t, filepath.Join(earlier, "tester", "upper", "go", "pkg", "mod", "example.com", "m@v1.0.0"), "go.mod")
	work := filepath.Join(earlier, "tester", "work", "0000000001", "work")
	mkdirFixture(t, work)
	if err := os.Chmod(work, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(work, 0o700) })
	// A link where a pod's directory belongs is removed as a link: what it names stays.
	target := filepath.Join(namespaceScratch(t, ""), "kept")
	mkdirFixture(t, target)
	if err := os.WriteFile(filepath.Join(target, "notes.md"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "linked-pod")); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	clearOtherPodsHomeLayers(cover, false, &pidGuard{}, (&roleLog{stdout: log, stderr: log}).linef)
	for _, gone := range []string{earlier, filepath.Join(root, "linked-pod")} {
		if _, err := os.Lstat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s, which another pod left, is still there after the launcher's start (%v); its log:\n%s", gone, err, log.String())
		}
	}
	if body, err := os.ReadFile(own); err != nil || string(body) != "written" {
		t.Errorf("this pod's own home layer file %s reads %q, %v after the launcher's start, want it kept; its log:\n%s", own, body, err, log.String())
	}
	if body, err := os.ReadFile(filepath.Join(target, "notes.md")); err != nil || string(body) != "kept" {
		t.Errorf("the directory %s that a link in the home layers named reads %q, %v, want it untouched: the removal followed the link", target, body, err)
	}
	if want := "launcher: home layers: removed the directory " + earlier + " that another pod left"; !strings.Contains(log.String(), want) {
		t.Errorf("the launcher's log does not say %q; it reads:\n%s", want, log.String())
	}
}
