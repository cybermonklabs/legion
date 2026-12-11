package cmdtest

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

// offlineWrapper runs a command in a user and a network namespace of its own: unshare maps the
// caller to root there (-r), which an unprivileged user needs to make the network namespace (-n).
// The new network namespace has no interface but a loopback of its own, so no address outside it
// can be reached from it.
var offlineWrapper = []string{"unshare", "-r", "-n"}

// offlineDialEnv names, in the copy of the test binary that Offline starts through
// offlineWrapper, the address that copy dials instead of running the tests (Run calls
// offlineDial).
const offlineDialEnv = "CMDTEST_OFFLINE_DIAL"

// offlineDialRefused is the status the copy exits with when a network error refused its dial, and
// offlineDialLine begins the one line the copy writes about its dial.
const (
	offlineDialRefused = 3
	offlineDialLine    = "cmdtest offline dial: "
)

// Offline returns the command that runs name with args through offlineWrapper, where it can reach
// no network address. Before it returns, it proves that wrapper: it starts a copy of this test
// binary through the same wrapper, the copy dials a loopback listener this process holds outside
// the namespace, and Offline fails t unless a network error refused that dial. A wrapper that left
// the network reachable fails t, and so does a host that refuses to make the namespace: nothing is
// skipped. A count of the connections that listener takes would prove nothing, since the
// namespace hides the listener from the command. The package's TestMain must run its tests through
// Run, or Main, which turns the copy into the dial.
func Offline(t testing.TB, name string, args ...string) *exec.Cmd {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	// -test.run=^$ makes a test binary whose TestMain does not run Run exit 0 having run no test,
	// so that copy writes no dial line and the check below names the missing TestMain.
	control := exec.CommandContext(t.Context(), offlineWrapper[0], slices.Concat(offlineWrapper[1:], []string{os.Args[0], "-test.run=^$"})...)
	control.Env = append(os.Environ(), offlineDialEnv+"="+address)
	out, err := control.CombinedOutput()
	dialed := strings.Contains(string(out), offlineDialLine)
	var exit *exec.ExitError
	switch {
	case dialed && errors.As(err, &exit) && exit.ExitCode() == offlineDialRefused:
	case dialed && err == nil:
		t.Fatalf("%q let a dial of %s, an address outside it, through:\n%s", offlineWrapper, address, out)
	case err == nil:
		t.Fatalf("the copy of the test binary that %q ran dialed nothing: the package's TestMain does not run cmdtest.Run:\n%s", offlineWrapper, out)
	default:
		t.Fatalf("%q could not run a dial of %s, an address outside it, refused by a network error: %v\n%s", offlineWrapper, address, err, out)
	}
	return exec.CommandContext(t.Context(), offlineWrapper[0], slices.Concat(offlineWrapper[1:], []string{name}, args)...)
}

// offlineDial is the copy of the test binary that Offline starts: it dials address and answers the
// status Offline reads, offlineDialRefused when a network error refused the dial.
func offlineDial(address string) int {
	conn, err := net.DialTimeout("tcp", address, 10*time.Second)
	if err == nil {
		conn.Close()
		fmt.Printf("%sconnected to %s\n", offlineDialLine, address)
		return 0
	}
	fmt.Printf("%s%v\n", offlineDialLine, err)
	var network *net.OpError
	if errors.As(err, &network) {
		return offlineDialRefused
	}
	return 1
}
