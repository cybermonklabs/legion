package main

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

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
	"CIPHER_AIRLOCK_TLS_URL",
	"TEST_TOTAL_SHARDS",
	"TEST_SHARD_INDEX",
	"TEST_SHARD_STATUS_FILE",
	"ENVOY_AGENT_SOCKET",
	"ENVOY_AGENT_SOCKET_KIND",
	"ENVOY_SESSION_ID",
	"OMP_SESSION_ID",
	"AGENT_SESSION_OMP_ID",
	"CLAUDE_CODE_SESSION_ID",
	"CODEX_THREAD_ID",
	"DISPATCH_SESSION_ID",
}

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
