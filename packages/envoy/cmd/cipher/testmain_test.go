package main

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

var childTests = map[string]string{
	"TestAgentSecretsResolvedHelper":                 resolvedHostsVar,
	"TestAirlockTLSGoClientChild":                    tlsClientURLVar,
	"TestCreateSignalHelper":                         "AGENT_SECRETS_CREATE_HELPER",
	"TestGcloudSignInSignalHelper":                   "AGENT_SECRETS_GCLOUD_SIGNAL_HELPER",
	"TestGrantSessionHelper":                         "AGENT_SECRETS_GRANT_HELPER",
	"TestPromptJobHelper":                            "AGENT_SECRETS_JOB_HELPER",
	"TestPromptSignalHelper":                         "AGENT_SECRETS_PROMPT_HELPER",
	"TestProxyTrustStoreVarsChild":                   "AGENT_SECRETS_STORE_VARS_CHILD_INPUT",
	"TestRegisterAcceptsARootAboveTheLauncherHelper": "AGENT_SECRETS_ROOT_ABOVE_HELPER",
	"TestRegisterLauncherHelper":                     "AGENT_SECRETS_LAUNCHER_HELPER",
}

func TestMain(m *testing.M) {
	var children []string
	for name, variable := range childTests {
		if os.Getenv(variable) == "" {
			children = append(children, name)
		}
	}
	if len(children) > 0 {
		slices.Sort(children)
		testwait.SkipChildTests(children...)
	}
	for _, name := range inheritedSettings {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "unset %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	launchRenewer = func(keptSignIn) error { return nil }
	os.Exit(cmdtest.Main(m))
}
