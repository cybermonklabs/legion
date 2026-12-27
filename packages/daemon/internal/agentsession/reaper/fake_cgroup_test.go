package reaper

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeCgroup is a directory shaped like a cgroup. Production Pin refuses it, because it is not on
// a cgroup v2 filesystem and has no kernel cgroup handle; pinFake is the only way these tests
// reach it, so the fake never leaves the test binary. The kernel's own behaviour is covered by
// the guest test on a real delegated subtree.
func fakeCgroup(t *testing.T, populated string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated "+populated+"\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), nil, 0o200); err != nil {
		t.Fatal(err)
	}
	return dir
}

func pinFake(t *testing.T, path string) *Instance {
	t.Helper()
	i, err := pin(path, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = i.Close() })
	return i
}
