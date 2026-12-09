package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A conflicting by-name quota warns once, but both chat forms listen and terminate cleanly.
// The credential files are absent: boot needs no external model or identity service.
func TestTheServerWarnsAboutAChatDeploymentQuotaMismatchAndListens(t *testing.T) {
	t.Parallel()
	for name, form := range map[string]struct {
		env               func(map[string]string) map[string]string
		quota, deployment string
		credential        string
	}{
		"azure":    {azureChatEnvironment, "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", "chat-deployment", "DISPATCH_AZURE_FEDERATED_TOKEN_FILE"},
		"endpoint": {endpointChatEnvironment, "DISPATCH_CHAT_TOKENS_PER_MINUTE", "chat-model", "DISPATCH_CHAT_TOKEN_FILE"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, quota := range []int{240000, 240001} {
				t.Run(strconv.Itoa(quota), func(t *testing.T) {
					databaseURL := databaseURLOf(t, storetest.Open(t))
					env := quotaBootEnvironment(databaseURL, form.env(map[string]string{
						form.quota: "240000", deploymentQuotasSetting: fmt.Sprintf("%s=%d", form.deployment, quota),
						form.credential: filepath.Join(t.TempDir(), "absent-token"), "DISPATCH_TEST_EMBEDDER_OFF": "1",
					}))
					boot := resolveWith(t, env)
					process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Env: env})
					process.waitHealthy(t)
					requireQuotaBootCapability(t, process, boot.AgentUnavailable)
					process.WaitForOutput(t, "dispatch: started the agent process")
					requireQuotaBootExit(t, process, boot)
				})
			}
		})
	}
}

func TestTheServerKeepsAnEndpointAnswererWithoutAValidQuotaButStartsNoAgent(t *testing.T) {
	t.Parallel()
	for name, quota := range map[string]string{"missing": "", "invalid": "120k"} {
		t.Run(name, func(t *testing.T) {
			databaseURL := databaseURLOf(t, storetest.Open(t))
			env := quotaBootEnvironment(databaseURL, endpointChatEnvironment(map[string]string{
				"DISPATCH_CHAT_TOKENS_PER_MINUTE": quota,
				"DISPATCH_CHAT_ENDPOINT":          "http://127.0.0.1:1/v1",
				"DISPATCH_CHAT_TOKEN_FILE":        filepath.Join(t.TempDir(), "absent-token"),
				"DISPATCH_TEST_EMBEDDER_OFF":      "1",
			}))
			boot := resolveWith(t, env)
			requireChatAgentAvailability(t, boot, false, 0)
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Env: env})
			process.waitHealthy(t)
			requireQuotaBootCapability(t, process, boot.AgentUnavailable)
			requireQuotaBootExit(t, process, boot)
		})
	}
}

func TestTheServerKeepsTheWholeChatQuotaWhenItsQuarterCannotServeACall(t *testing.T) {
	t.Parallel()
	groupLeast, _ := leastCharged(t)
	for caller, least := range map[string]int{"answerer": answererLeastCharge, "same-key group": groupLeast, "same-key test model": groupLeast} {
		t.Run(caller, func(t *testing.T) {
			for name, quota := range map[string]int{
				"twice the least":        2 * least,
				"last unavailable quota": 4*least + 3,
				"first available quota":  4 * (least + 1),
			} {
				t.Run(name, func(t *testing.T) {
					databaseURL := databaseURLOf(t, storetest.Open(t))
					env := quotaBootEnvironment(databaseURL, azureChatEnvironment(map[string]string{
						"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": strconv.Itoa(quota),
						"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":   filepath.Join(t.TempDir(), "absent-token"),
						"DISPATCH_TEST_EMBEDDER_OFF":            "1",
					}))
					switch caller {
					case "same-key group":
						env = withOverrides(env, azureGroup(rewriteDefineModel, map[string]string{
							rewriteDefineModel + "ENDPOINT":   "https://chat.example/group",
							rewriteDefineModel + "DEPLOYMENT": "chat-deployment",
						}))
					case "same-key test model":
						env["DISPATCH_TEST_MODELS"] = "chat-deployment=azure"
						env["DISPATCH_TEST_MODELS_AZURE_ENDPOINT"] = "https://chat.example/test-model"
						env["DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE"] = "1000000"
					}
					boot := resolveWith(t, env)
					configured, server := quota >= 4*(least+1), quota
					if configured {
						server = quota / 4
					}
					requireChatAgentAvailability(t, boot, configured, server)
					process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Env: env})
					process.waitHealthy(t)
					requireQuotaBootCapability(t, process, boot.AgentUnavailable)
					if configured {
						process.WaitForOutput(t, "dispatch: started the agent process")
					}
					requireQuotaBootExit(t, process, boot)
				})
			}
		})
	}
}

// quotaBootEnvironment gives resolution and the subprocess the same trusted header identity,
// database and test hooks, without the chat fixtures' cookie sign-in settings.
func quotaBootEnvironment(databaseURL string, chat map[string]string) map[string]string {
	return withOverrides(chat, headerIdentityEnvironment(map[string]string{
		"DATABASE_URL":                  databaseURL,
		"DISPATCH_AGENT_TOKEN":          dispatchTestAgentToken,
		"DISPATCH_TEST_HOOKS":           "1",
		"DISPATCH_SIGNIN_ISSUER":        "",
		"DISPATCH_SIGNIN_CLIENT_ID":     "",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "",
		"DISPATCH_SIGNIN_GROUP":         "",
	}))
}

func requireQuotaBootCapability(t *testing.T, process *dispatchProcess, reason string) {
	t.Helper()
	body := process.call(t, http.MethodGet, "/api/v1/going/capability", "", http.StatusOK)
	var capability struct {
		ModelConfigured  bool    `json:"model_configured"`
		AgentUnavailable *string `json:"agent_unavailable"`
	}
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatal(err)
	}
	if !capability.ModelConfigured || (capability.AgentUnavailable != nil) != (reason != "") {
		t.Fatalf("capability = %s, want a configured short answer and availability reason %q", body, reason)
	}
	if capability.AgentUnavailable != nil && *capability.AgentUnavailable != reason {
		t.Errorf("capability = %s, want agent_unavailable %q", body, reason)
	}
}

// The whole process lifetime witnesses that no unavailable agent started, without a quiet wait.
func requireQuotaBootExit(t *testing.T, process *dispatchProcess, boot bootConfig) {
	t.Helper()
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	output := process.Output.String()
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("server exited %d, want 0:\n%s", code, output)
	}
	if !strings.Contains(output, process.listeningLine()) {
		t.Errorf("server never listened:\n%s", output)
	}
	for _, warning := range boot.chatQuotaWarnings() {
		if count := strings.Count(output, "level=WARN msg="+strconv.Quote(warning)); count != 1 {
			t.Errorf("warning %q appeared %d times, want once:\n%s", warning, count, output)
		}
	}
	if boot.AgentUnavailable != "" && strings.Contains(output, "dispatch: started the agent process") {
		t.Errorf("an unavailable agent started:\n%s", output)
	}
}
