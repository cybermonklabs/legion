package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The real server must refuse both conflicting quota forms before it listens. The equal-value
// control boots on the same settings and database, even though the credential file is absent:
// neither boot nor this test should need an external model or identity service.
func TestTheServerRefusesAChatDeploymentQuotaMismatchBeforeListening(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		place, quota, deployment string
		env                      map[string]string
	}{
		{"azure", "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", "chat", map[string]string{
			"DISPATCH_AZURE_CHAT_ENDPOINT":   "https://models.example/models",
			"DISPATCH_AZURE_CHAT_DEPLOYMENT": "chat",
			"DISPATCH_AZURE_TENANT_ID":       "tenant-id",
			"DISPATCH_AZURE_CLIENT_ID":       "client-id",
		}},
		{"endpoint", "DISPATCH_CHAT_TOKENS_PER_MINUTE", "chat", map[string]string{
			"DISPATCH_CHAT_ENDPOINT": "http://127.0.0.1:1/v1",
			"DISPATCH_CHAT_MODEL":    "chat",
		}},
	} {
		t.Run(form.place, func(t *testing.T) {
			database := storetest.Open(t)
			env := form.env
			env["DISPATCH_ANSWERER"] = form.place
			env[form.quota] = "240000"
			env["DISPATCH_TEST_EMBEDDER_OFF"] = "1"
			credential := filepath.Join(t.TempDir(), "absent-token")
			if form.place == "azure" {
				env["DISPATCH_AZURE_FEDERATED_TOKEN_FILE"] = credential
			} else {
				env["DISPATCH_CHAT_TOKEN_FILE"] = credential
			}
			for _, quota := range []int{240000, 240001} {
				t.Run(fmt.Sprint(quota), func(t *testing.T) {
					env[deploymentQuotasSetting] = fmt.Sprintf("%s=%d", form.deployment, quota)
					process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env})
					if quota == 240000 {
						process.waitHealthy(t)
						process.Terminate(t)
						return
					}
					testwait.Eventually(t, "the mismatched-quota server to refuse boot", func() bool {
						if process.logged(process.listeningLine()) {
							t.Fatalf("a server with two chat quotas listened:\n%s", process.Output.String())
						}
						select {
						case <-process.Exited:
							return true
						default:
							return false
						}
					})
					output := process.Output.String()
					if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
						t.Errorf("server exited %d, want 1:\n%s", code, output)
					}
					for _, text := range []string{deploymentQuotasSetting, form.quota, "240000", "240001"} {
						if !strings.Contains(output, text) {
							t.Errorf("server refusal omits %q:\n%s", text, output)
						}
					}
				})
			}
		})
	}
}
