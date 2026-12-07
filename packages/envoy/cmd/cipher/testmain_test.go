package main

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// inheritedSettings are the variables of the environment `go test` starts in that changed a
// verdict of this package when set: each but the last in a sweep of the whole package at
// df18d9bedd, one variable at a time with every other variable unset (#5274), and the last in its
// own rows, which came after that sweep. So TestMain unsets them before any test runs. A test
// that needs one sets it itself (t.Setenv, or the environment of the process it starts), as the
// tests of each already do.
var inheritedSettings = []string{
	// A value that is no duration makes the command refuse before it makes any call
	// (enrollWait): 74 tests with AGENT_SECRETS_ENROLL_WAIT=soon.
	"AGENT_SECRETS_ENROLL_WAIT",
	// The settings file test required the variable it does not set to come from the file.
	cipherclient.IdentityVar,
	// A session names its projects; the real helper and broker the register, enroll and grant
	// tests run cannot check them with Dispatch (503 PROJECTS_UNCHECKED).
	cipherclient.ProjectsVar,
	// The AWS SDK reads these, and the store forms name each one that is set in a failure.
	"AWS_ENDPOINT_URL",
	"AWS_ENDPOINT_URL_STS",
	"AWS_ENDPOINT_URL_SECRETS_MANAGER",
	"AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
	"AWS_CA_BUNDLE",
	// The AWS SDK reads these too: one sets aside the endpoint stand-ins the AWS rows set, and the
	// other asks for a FIPS endpoint the stand-ins are not.
	"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS",
	"AWS_USE_FIPS_ENDPOINT",
	// gcloud reads these as auth properties, so the principal a refusal names is unknown.
	"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE",
	"CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE",
	// The Google client libraries take it as the client's universe domain and compare it with the
	// credentials' own (cloud.google.com/go/auth grpctransport), so a GCP row's call to its
	// stand-in fails on the mismatch.
	"GOOGLE_CLOUD_UNIVERSE_DOMAIN",
	// An ordinary build of agent-secrets refuses renewTestSecondVar before anything else `renew`
	// does (renewModel), so the in-process `renew` rows that do not set it get that refusal.
	renewTestSecondVar,
}

// TestMain unsets inheritedSettings, then removes the binaries the package's tests built
// (cmdtest.Main), and then the directory of the overlay the exec rows build agent-secrets with
// (removeBackoffOverlay). A test binary this package's tests start again as a helper unsets them
// too. It unsets nothing else: TMPDIR, the trust bundle variables and the rest of what the code
// under test reads, which the sweep found to change no verdict, stay as the caller set them. A
// command a test runs in this process (runIn) starts no sign-in renewer: os.Executable is the test
// binary here, not agent-secrets. The renewer's own tests run the built binary, which starts one
// (signin_renewer_linux_test.go).
func TestMain(m *testing.M) {
	for _, name := range inheritedSettings {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "unset %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	launchRenewer = func(keptSignIn) error { return nil }
	code := cmdtest.Main(m)
	if err := removeBackoffOverlay(); err != nil {
		fmt.Fprintf(os.Stderr, "remove the backoff hook's overlay: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
