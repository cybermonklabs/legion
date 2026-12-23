package shim_test

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func roleTempDir(t *testing.T) string {
	t.Helper()
	const want = len("/legion/scratch/implementer/tmp")
	base := os.TempDir()
	size := want - len(base) - 1
	if size < 8 {
		size = 8
	}
	name := make([]byte, (size+1)/2)
	if _, err := rand.Read(name); err != nil {
		t.Fatalf("name a temporary directory: %v", err)
	}
	dir := filepath.Join(base, hex.EncodeToString(name)[:size])
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make a temporary directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Every test in this package that listens on its socket must still bind where a Legion role runs.
// A role's TMPDIR is the issue's scratch on its volume since INFRA-31
// (`/legion/scratch/tmp`, 19 bytes, which roleTempDir's 31-byte fixture deliberately overshoots),
// where a role was told none before and every tool fell back to `/tmp` (4); Linux's sun_path
// holds 107 bytes, and a socket under t.TempDir() spells the whole test's name under TMPDIR, so
// the longest-named test here lands past the limit and `net.Listen` answers `bind: invalid
// argument` before the test does anything. Measured on 2026-10-20 in this issue's own pod,
// against a 31-byte TMPDIR: `go test ./internal/shim/` failed 16 times that way, where a short
// directory passes. This package and cmd/legion both answer that break with internal/testtmp,
// which makes a directory of the test's own with room for the socket's path under it, placed by
// TMPDIR and falling back to /tmp for that length alone (socketPath, shim_test.go;
// testtmp.Socket, worker_shim_test.go); this subtest is what keeps that from being reverted. The
// subtest carries the name of the longest test that listens here, since what overflows is the
// test's own name.
func TestASocketPathBindsWhereTMPDIRIsARoleContainersScratch(t *testing.T) {
	t.Setenv("TMPDIR", roleTempDir(t))
	t.Run("ADeliverySentAgainDuringAChunkedAgentEndIsAnsweredBeforeTheEnd", func(t *testing.T) {
		path := socketPath(t)
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatalf("listen on %s (%d bytes): %v", path, len(path), err)
		}
		t.Cleanup(func() { _ = listener.Close() })
	})
}
