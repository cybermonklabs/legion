package main

import (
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
	"CIPHER_POLICY_STALE_RETRY_BUDGET",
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
	// The generated Bazel main has already selected this shard. A subprocess
	// that runs a named helper must be able to see tests assigned to any shard.
	"TEST_TOTAL_SHARDS",
	"TEST_SHARD_INDEX",
	"TEST_SHARD_STATUS_FILE",
}

// TestMain unsets inheritedSettings, including in self-exec helper copies. Commands run in
// this process (runIn) start no sign-in renewer: os.Executable names the test binary, not
// agent-secrets. The renewer's tests run the built binary, which starts one
// (signin_renewer_linux_test.go). After tests, cmdtest.Main removes built binaries.
func TestMain(m *testing.M) {
	for _, name := range inheritedSettings {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "unset %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	launchRenewer = func(keptSignIn) error { return nil }
	os.Exit(cmdtest.Main(m))
}
