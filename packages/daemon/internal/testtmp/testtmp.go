// Package testtmp is a temporary directory for a test or a test binary that binds a unix socket
// under it, short enough that the socket's path fits what the system holds. It is an ordinary
// package rather than a _test.go file because a command is package main and can import no other
// package's test helpers, the reason packages/envoy/internal/cmdtest gives for itself; cmd/legion's
// own tests bind sockets too.
//
// The envoy module keeps a copy of this file's Dir, Place, Socket and MaxSocketPath, and of what
// they are built on (maxSocketPath, prefix, fallbackBase, Placement, place, attempt, reject and
// outcome), at
// packages/envoy/internal/testtmp/testtmp.go. The two are copies, not one package imported twice,
// because Go's internal rule reads a path prefix: nothing outside packages/envoy may import
// github.com/sjawhar/envoy/internal/..., and nothing outside packages/daemon may import
// github.com/sjawhar/legion/daemon/internal/..., so neither module can reach the other's copy.
// Change that shared implementation in both copies, except the paragraph of Dir's comment naming
// the sites that keep a directory of their own, which each module writes for itself.
//
// Without, WithoutAccepting and their character-selection helpers exist only in the envoy copy.
// Only that module's tests need to omit characters their tools cannot take in a path, so this copy
// omits those helpers.
package testtmp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// maxSocketPath is the longest unix socket path this helper holds a test to on goos. A unix
// socket path must fit its sockaddr_un's sun_path less the terminating zero, or Go answers
// `invalid argument` at bind, listen or dial (SockaddrUnix.sockaddr in the syscall package's
// syscall_linux.go and syscall_bsd.go), and a tmux server socket `Filename too long`
// (docs/testing.md). Linux's sun_path holds 108 bytes (UNIX_PATH_MAX in the kernel's
// include/uapi/linux/un.h), so linux gets 107; macOS's holds 104 (xnu's bsd/sys/un.h), so macOS
// gets 103. Any other system also gets 103: a cap that is safe wherever sun_path holds at least
// 104 bytes, not that system's measured maximum. Place, and Dir through it, holds a path to
// runtime.GOOS's, as MaxSocketPath.
func maxSocketPath(goos string) int {
	if goos == "linux" {
		return 107
	}
	return 103
}

// MaxSocketPath is maxSocketPath of the system running this, for a test elsewhere in the module
// that holds a path of its own to the limit Dir holds its directories to.
var MaxSocketPath = maxSocketPath(runtime.GOOS)

// prefix names every directory this package makes. It is two bytes because each byte it spends is
// one the caller's own path under the directory cannot have, and nothing has to recognise the
// directory later: Dir removes its directory itself when the test ends, and Place's caller removes
// the one Place answered.
const prefix = "lg"

// fallbackBase is the shortest base a Linux machine has, where Place, and Dir through it, makes
// its directory when the machine's own temporary directory is too long for the caller's path or
// holds no directory at all.
const fallbackBase = "/tmp"

// Dir is a fresh directory of the test's own, removed when the test ends, with room under it for
// longest: the longest path the test or the code under test makes inside it, written relative to
// the directory, such as "g9/.s.PGSQL.5432". A test that binds a unix socket under a temporary
// directory takes it from here rather than from t.TempDir(), whose path spells the whole of the
// test's name under TMPDIR and so passes the socket bound on a machine whose temporary directory
// is itself long (docs/testing.md).
//
// Dir takes the directory from Place, logs the line saying it fell back to /tmp when it did, and
// removes the directory when the test ends. Place measures the directory it made rather than
// predicting one, so a caller gets one of four answers:
//
//   - a TMPDIR that fits and takes a directory gives a directory under TMPDIR;
//   - a TMPDIR that fits but takes none, being unwritable, gives one under /tmp;
//   - a TMPDIR too long for longest gives one under /tmp;
//   - neither base usable fails the test here, naming both bases and what each answered, where
//     code that predicted its base instead returns a path that fails later at bind with
//     `invalid argument`.
//
// Two kinds of site keep a directory of their own on purpose and do not come here:
//
//   - packages/daemon/internal/shim/socketpath_test.go's roleTempDir, which builds a deliberately
//     long directory, as long as the TMPDIR a Legion role is told, so that its test proves sockets
//     still bind where a role runs. A short directory would take the proof away.
//   - the once-per-binary directories a package's TestMain owns: the build directories of
//     packages/daemon/internal/daemon/idle_rig_listener_test.go,
//     packages/daemon/internal/stream/integration_test.go and
//     packages/daemon/internal/runtime/tmux/tmux_real_test.go, the jj configuration directory of
//     packages/daemon/cmd/legion/main_test.go and the home of
//     packages/daemon/internal/workspace/workspace_test.go. They bind no socket, so they need no
//     byte budget, and no *testing.T outlives them, so they keep os.MkdirTemp("", …) and a
//     removal of their own.
func Dir(t testing.TB, longest string) string {
	t.Helper()
	placed, err := Place(longest)
	if placed.Fallback != "" {
		t.Log(placed.Fallback)
	}
	if err != nil {
		t.Fatal(err)
	}
	dir := placed.Dir
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Socket is the path of a socket named name in a directory of the test's own, for a caller that
// wants the socket path rather than the directory holding it: Dir of room for name, with name
// under it.
func Socket(t testing.TB, name string) string {
	t.Helper()
	return filepath.Join(Dir(t, name), name)
}

// Placement is a directory Place made, with room under it for the caller's path, and why it stands
// where it does.
type Placement struct {
	// Dir is the directory made, which the caller of Place owns and removes.
	Dir string
	// Fallback is the line saying why Place went past the machine's temporary directory to /tmp:
	// that one made no directory, or made one too long for the caller's path. It is empty when Dir
	// is under the machine's temporary directory, and Place answers it beside an error from /tmp
	// too.
	Fallback string
}

// Place is a fresh directory with room under it for longest, as Dir is, for a caller with no
// *testing.T that lives as long as the directory, such as the once-per-binary directory a
// TestMain removes once the tests have ended. The caller owns the directory and removes it, and
// logs Fallback when it is not empty: Place logs nothing. It makes the directory under
// os.TempDir() and measures longest's path under it, falling back to /tmp where that path is past
// MaxSocketPath or os.TempDir() makes no directory. Each directory it made and does not answer is
// removed before it returns. Neither base usable is an error naming both bases and what each
// answered.
func Place(longest string) (Placement, error) {
	return place(os.TempDir(), fallbackBase, longest)
}

// place is Place with its two bases named, so this package's tests can name bases of their own:
// a directory under first, or under fallback where first makes none or one too long for longest.
// It answers Fallback whenever it fell back, beside an error from fallback too, so that Dir logs
// the line before it fails the test.
func place(first, fallback, longest string) (Placement, error) {
	dir, size, err := attempt(first, longest)
	if err == nil && size <= MaxSocketPath {
		return Placement{Dir: dir}, nil
	}
	var placed Placement
	if err == nil {
		if removeErr := reject(dir, longest); removeErr != nil {
			return Placement{}, removeErr
		}
		placed.Fallback = fmt.Sprintf("testtmp: %q under %s is %d bytes, past the %d a unix socket path holds; falling back to %s",
			longest, first, size, MaxSocketPath, fallback)
	} else {
		placed.Fallback = fmt.Sprintf("testtmp: %s holds no directory of this test's own (%v); falling back to %s",
			first, err, fallback)
	}
	fallbackDir, fallbackSize, fallbackErr := attempt(fallback, longest)
	if fallbackErr == nil && fallbackSize <= MaxSocketPath {
		placed.Dir = fallbackDir
		return placed, nil
	}
	failure := fmt.Errorf("testtmp: no base leaves room for %q within the %d bytes a unix socket path holds: %s; %s",
		longest, MaxSocketPath, outcome(first, size, err), outcome(fallback, fallbackSize, fallbackErr))
	if fallbackErr == nil {
		if removeErr := reject(fallbackDir, longest); removeErr != nil {
			failure = errors.Join(failure, removeErr)
		}
	}
	return placed, failure
}

// attempt makes a fresh directory under base, for its caller to keep or remove, and answers it
// with the length of longest's path under it. A base that holds no such directory gives the error
// instead.
func attempt(base, longest string) (string, int, error) {
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", 0, err
	}
	return dir, len(filepath.Join(dir, longest)), nil
}

// reject removes dir, a directory attempt made that leaves longest's path past MaxSocketPath.
func reject(dir, longest string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("testtmp: remove %s, too long for %q: %w", dir, longest, err)
	}
	return nil
}

// outcome is what a base answered, for the failure a person reads: the length of the caller's path
// under the directory it made, or why it made none.
func outcome(base string, size int, err error) string {
	if err != nil {
		return fmt.Sprintf("%s made no directory (%v)", base, err)
	}
	return fmt.Sprintf("%s made one leaving a path of %d bytes", base, size)
}
