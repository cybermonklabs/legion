package cmdtest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testcheckout"
)

// offlineWrapper runs a command in a user and a network namespace of its own: unshare maps the
// caller to root there (-r), which an unprivileged user needs to make the network namespace (-n).
// The new network namespace has no interface but a loopback of its own, so no address outside it
// can be reached from it.
var offlineWrapper = []string{"unshare", "-r", "-n"}

// offlineDialRefused is the status testdata/offlinedial exits with when a network error refused
// its dial.
const offlineDialRefused = 3

// Offline returns the command that runs name with args through offlineWrapper, where it can reach
// no network address. Before it returns, it proves that wrapper: it builds testdata/offlinedial,
// runs it through the same wrapper to dial a loopback listener this process holds outside the
// namespace, and fails t unless a network error refused that dial. A wrapper that left the network
// reachable fails t, and so does a host that refuses to make the namespace: nothing is skipped. A
// count of the connections that listener takes would prove nothing, since the namespace hides the
// listener from the command. The dial is a command of its own, not a copy of the test binary, so
// no test binary that imports this package starts itself.
func Offline(t testing.TB, name string, args ...string) *exec.Cmd {
	t.Helper()
	// Under Bazel the target declares offlinedial (ENVOY_TEST_BINARIES), which stands for it
	// wherever its source is; only the host go's build needs the module's directory.
	dialCommand := Command{Name: "offlinedial"}
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		module, err := moduleDir()
		if err != nil {
			t.Fatal(err)
		}
		dialCommand.Dir = filepath.Join(module, "internal", "cmdtest", "testdata", "offlinedial")
	}
	dial := BuildCommand(t, dialCommand)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	control := exec.CommandContext(t.Context(), offlineWrapper[0], slices.Concat(offlineWrapper[1:], []string{dial, address})...)
	out, err := control.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == offlineDialRefused:
	case err == nil:
		t.Fatalf("%q let a dial of %s, an address outside it, through:\n%s", offlineWrapper, address, out)
	default:
		t.Fatalf("%q could not run a dial of %s, an address outside it, refused by a network error: %v\n%s", offlineWrapper, address, err, out)
	}
	return exec.CommandContext(t.Context(), offlineWrapper[0], slices.Concat(offlineWrapper[1:], []string{name}, args)...)
}

// moduleDir is the checkout's directory of the module this test belongs to: the nearest directory
// at or above the test's own package (testcheckout.Find) that holds a go.mod.
func moduleDir() (string, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return "", err
	}
	for start := dir; ; {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod at or above %s", start)
		}
		dir = parent
	}
}
