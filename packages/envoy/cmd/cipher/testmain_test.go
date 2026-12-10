package main

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// inheritedSettings are unset by TestMain so tests do not take these settings from the
// caller's environment. Tests that need a setting set it themselves.
var inheritedSettings = []string{
	"AGENT_SECRETS_ENROLL_WAIT",
	cipherclient.IdentityVar,
	cipherclient.ProjectsVar,
	"AWS_ENDPOINT_URL",
	"AWS_ENDPOINT_URL_STS",
	"AWS_ENDPOINT_URL_SECRETS_MANAGER",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
	"AWS_CA_BUNDLE",
	"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS",
	"AWS_USE_FIPS_ENDPOINT",
	"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE",
	"CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE",
	"GOOGLE_CLOUD_UNIVERSE_DOMAIN",
	renewTestSecondVar,
}

// TestMain unsets inheritedSettings, including in self-exec helper copies, before any early
// build starts. It then prewarms shared builds for envoy-go's default selection after its CI
// skip, the cipher alone-job selection, and every cipher stress selection, including renewer
// rows and serial time-bound callers. Other isolated selections build on demand. It waits for
// early builds before cmdtest.Run removes the binaries, then removes the exec rows' overlay
// (removeBackoffOverlay). A command run in this process (runIn) starts no sign-in renewer:
// os.Executable is the test binary, not agent-secrets. The renewer's own tests run the built
// binary, which starts one (signin_renewer_linux_test.go).
func TestMain(m *testing.M) {
	for _, name := range inheritedSettings {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "unset %s: %v\n", name, err)
			os.Exit(1)
		}
	}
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
