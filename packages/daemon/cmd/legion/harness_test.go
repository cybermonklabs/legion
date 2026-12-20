package main

import (
	"strings"
	"testing"
)

// `legion harness run` and `legion harness gateway` serve clients on a loopback address only:
// any other --listen is refused before the log is opened, and a loopback one passes on to the
// DSN file.
func TestHarnessListensOnLoopbackOnly(t *testing.T) {
	t.Parallel()
	missing := writeFile(t, "dsn", "") + ".missing"
	for _, command := range []string{"run", "gateway"} {
		for _, listen := range []string{"0.0.0.0:0", "[::]:0", "192.0.2.1:7000", "localhost:7000"} {
			code, stdout, stderr := legionRun(t, "harness", command, "--listen", listen, "--postgres-dsn-file", missing)
			if code != 1 || stdout != "" || !strings.Contains(stderr, "--listen") {
				t.Errorf("harness %s --listen %s = %d, stdout %q, stderr %q; want 1 refusing the address", command, listen, code, stdout, stderr)
			}
		}
		code, _, stderr := legionRun(t, "harness", command, "--listen", "127.0.0.1:0", "--postgres-dsn-file", missing)
		if code != 1 || !strings.Contains(stderr, "read the DSN") {
			t.Errorf("harness %s --listen 127.0.0.1:0 = %d, stderr %q; want it past the address, failing on the missing DSN file", command, code, stderr)
		}
	}
}
