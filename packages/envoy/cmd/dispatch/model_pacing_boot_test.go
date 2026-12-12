package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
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

// queuedRunEndsWithin is how long the test watches a run queued before the restart, under a
// server whose agent is unavailable, before it fails the row: a Fast run's whole working time
// (90 s) and the sweep's tick, so the row passes whether the run ends at the boot, at a read, at
// a sweep or once its level's time is spent. It bounds only this test's observation, and is no
// bound of the server's.
const queuedRunEndsWithin = 2 * time.Minute

// A run that a build with its agent left queued - one no agent took yet, or one whose agent the
// build stopped at its shutdown (AgentExited, which queueGoingRuns makes ready again) - must not
// stay queued once the next server's agent is unavailable for its chat quota. That server starts
// no agent and no hand-off reaches the run, so it fails with the capability's reason and its
// terminal frame, as a run handed off there fails (TestEveryAgentWorkerHandoffEndsUnavailableWorkAtomically).
// A server with no chat model at all is not a row: it starts an agent, which fails the run itself.
func TestARunQueuedBeforeARestartWithAnUnavailableAgentEnds(t *testing.T) {
	t.Parallel()
	for name, chat := range map[string]map[string]string{
		"quota missing": endpointChatEnvironment(map[string]string{
			"DISPATCH_CHAT_TOKENS_PER_MINUTE": "",
			"DISPATCH_CHAT_ENDPOINT":          "http://127.0.0.1:1/v1",
			"DISPATCH_CHAT_TOKEN_FILE":        filepath.Join(t.TempDir(), "absent-token"),
		}),
		"server quarter too small": endpointChatEnvironment(map[string]string{
			"DISPATCH_CHAT_TOKENS_PER_MINUTE": strconv.Itoa(2 * answererLeastCharge),
			"DISPATCH_CHAT_ENDPOINT":          "http://127.0.0.1:1/v1",
			"DISPATCH_CHAT_TOKEN_FILE":        filepath.Join(t.TempDir(), "absent-token"),
		}),
	} {
		t.Run(name, func(t *testing.T) {
			database := storetest.Open(t)
			databaseURL := databaseURLOf(t, database)
			// The row the run's route writes on a server whose agent is available.
			run := agentServer{database: database}.begin(t, agentRun{login: dispatchTestLogin, words: "What changed?", level: "fast"})[0]
			chat["DISPATCH_TEST_EMBEDDER_OFF"] = "1"
			chat["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = "1s"
			process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Env: quotaBootEnvironment(databaseURL, chat)})
			process.waitHealthy(t)
			var capability struct {
				ModelConfigured  bool   `json:"model_configured"`
				AgentUnavailable string `json:"agent_unavailable"`
			}
			if err := json.Unmarshal(process.call(t, http.MethodGet, "/api/v1/going/capability", "", http.StatusOK), &capability); err != nil {
				t.Fatal(err)
			}
			reason := capability.AgentUnavailable
			if !capability.ModelConfigured || reason == "" {
				t.Fatalf("capability = %+v, want a configured model whose agent is unavailable", capability)
			}
			var stored struct {
				State      string     `json:"state"`
				StopReason *string    `json:"stop_reason"`
				FinishedAt *time.Time `json:"finished_at"`
			}
			for deadline := time.Now().Add(queuedRunEndsWithin); ; time.Sleep(time.Second) {
				if err := json.Unmarshal(process.call(t, http.MethodGet, "/api/v1/going/runs/"+run, "", http.StatusOK), &stored); err != nil {
					t.Fatal(err)
				}
				if stored.State != "queued" && stored.State != "working" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("run %s is still %s %s after a server whose agent is unavailable (%s) started; want it failed with that reason and its end frame",
						run, stored.State, queuedRunEndsWithin, reason)
				}
			}
			if stored.State != agentwire.StateFailed || stored.StopReason == nil || *stored.StopReason != reason || stored.FinishedAt == nil {
				got := "none"
				if stored.StopReason != nil {
					got = *stored.StopReason
				}
				t.Fatalf("run %s ended %s with reason %q (finished at %v), want failed with %q and a finish time", run, stored.State, got, stored.FinishedAt, reason)
			}
			stream := string(process.call(t, http.MethodGet, "/api/v1/going/runs/"+run+"/events", "", http.StatusOK))
			want, err := json.Marshal(agentwire.EndFrame{State: agentwire.StateFailed, Reason: reason, Offers: []string{}})
			if err != nil {
				t.Fatal(err)
			}
			var end agentwire.EndFrame
			at := strings.LastIndex(stream, "event: "+agentwire.FrameEnd+"\ndata: ")
			if at < 0 || json.Unmarshal([]byte(strings.TrimSpace(stream[at+len("event: "+agentwire.FrameEnd+"\ndata: "):])), &end) != nil ||
				end.State != agentwire.StateFailed || end.Reason != reason {
				t.Fatalf("run %s streamed %q, want its end frame %s", run, stream, want)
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
