package main

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestMain prewarms shared builds for envoy-go's default selection after its CI skip, the cipher
// alone-job selection, and every cipher stress selection, including renewer rows and serial
// time-bound callers. Other isolated selections build on demand. It waits for early builds before
// cmdtest.Run removes the binaries, then removes the exec rows' overlay (removeBackoffOverlay).
// A command run in this process (runIn) starts no sign-in renewer: os.Executable is the test binary,
// not agent-secrets. The renewer's own tests run the built binary, which starts one
// (signin_renewer_linux_test.go).
func TestMain(m *testing.M) {
	launchRenewer = func(keptSignIn) error { return nil }
	flag.Parse()
	code := cmdtest.Run(func() int {
		wait := startCipherEarlyBuilds()
		defer wait()
		return m.Run()
	})
	if err := removeBackoffOverlay(); err != nil {
		fmt.Fprintf(os.Stderr, "remove the backoff hook's overlay: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
