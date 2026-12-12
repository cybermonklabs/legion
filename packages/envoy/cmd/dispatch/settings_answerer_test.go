package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/testtmp"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ANSWERER": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.Answerer.Place != "" {
			t.Errorf("unset: Answerer.Place = %q, want no model configured", boot.Answerer.Place)
		}
		if boot := resolveWith(t, azureChatEnvironment(nil)); boot.Answerer.Place != "azure" {
			t.Errorf("azure: Answerer.Place = %q", boot.Answerer.Place)
		}
		if boot := resolveWith(t, endpointChatEnvironment(nil)); boot.Answerer.Place != "endpoint" {
			t.Errorf("endpoint: Answerer.Place = %q", boot.Answerer.Place)
		}
		refusedWith(t, map[string]string{"DISPATCH_ANSWERER": "openai"}, `DISPATCH_ANSWERER="openai" (expected azure or endpoint)`)
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_ANSWERER": "Azure"}), `DISPATCH_ANSWERER="Azure" (expected azure or endpoint)`)
	},
	"DISPATCH_AZURE_CHAT_ENDPOINT": func(t *testing.T) {
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": " https://Chat.Example/models "})); boot.Answerer.Endpoint != "https://Chat.Example/models" {
			t.Errorf("Endpoint = %q, want the trimmed URL", boot.Answerer.Endpoint)
		}
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": ""}), "DISPATCH_AZURE_CHAT_ENDPOINT is required")
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "http://chat.example/models"}), "DISPATCH_AZURE_CHAT_ENDPOINT=")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "https://chat.example/models"}, "DISPATCH_AZURE_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is unset")
		refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "https://chat.example/models"}), "DISPATCH_AZURE_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is endpoint")
	},
	"DISPATCH_AZURE_CHAT_DEPLOYMENT": func(t *testing.T) {
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": " gpt-5-chat "})); boot.Answerer.Model != "gpt-5-chat" {
			t.Errorf("Model = %q, want the trimmed deployment", boot.Answerer.Model)
		}
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": ""}), "DISPATCH_AZURE_CHAT_DEPLOYMENT is required")
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": "gpt-5-chat"}, "DISPATCH_AZURE_CHAT_DEPLOYMENT set, but DISPATCH_ANSWERER is unset")
	},
	"DISPATCH_AZURE_CHAT_API_VERSION": func(t *testing.T) {
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_API_VERSION": " 2024-05-01-preview "})); boot.Answerer.APIVersion != "2024-05-01-preview" {
			t.Errorf("APIVersion = %q, want the trimmed value", boot.Answerer.APIVersion)
		}
		if boot := resolveWith(t, azureChatEnvironment(nil)); boot.Answerer.APIVersion != "" {
			t.Errorf("unset: APIVersion = %q, want no api-version sent", boot.Answerer.APIVersion)
		}
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_API_VERSION": "2024-05-01-preview"}, "DISPATCH_AZURE_CHAT_API_VERSION set, but DISPATCH_ANSWERER is unset")
	},
	"DISPATCH_AZURE_CHAT_SCOPE": func(t *testing.T) {
		if boot := resolveWith(t, azureChatEnvironment(nil)); boot.Answerer.Scope != embed.DefaultEntraScope {
			t.Errorf("unset: Scope = %q, want the embedder's %q", boot.Answerer.Scope, embed.DefaultEntraScope)
		}
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_SCOPE": " https://ai.azure.com/.default "})); boot.Answerer.Scope != "https://ai.azure.com/.default" {
			t.Errorf("Scope = %q, want the trimmed scope", boot.Answerer.Scope)
		}
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_SCOPE": "https://ai.azure.com/.default"}, "DISPATCH_AZURE_CHAT_SCOPE set, but DISPATCH_ANSWERER is unset")
	},
	"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": func(t *testing.T) {
		if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": " 90000 "})); boot.Answerer.TokensPerMinute != 90_000 {
			t.Errorf("TokensPerMinute = %d, want 90,000", boot.Answerer.TokensPerMinute)
		}
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": ""}), "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE is required")
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "0"}), `DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE="0"`)
		refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "90000"}, "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is unset")
	},
	"DISPATCH_CHAT_ENDPOINT": func(t *testing.T) {
		if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": " https://Chat.Example/v1 "})); boot.Answerer.Endpoint != "https://Chat.Example/v1" {
			t.Errorf("Endpoint = %q, want the trimmed URL", boot.Answerer.Endpoint)
		}
		if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": " http://chat.models.svc.cluster.local:4000 "})); boot.Answerer.Endpoint != "http://chat.models.svc.cluster.local:4000" {
			t.Errorf("Endpoint = %q, want the trimmed http URL on its cluster-local host", boot.Answerer.Endpoint)
		}
		refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": ""}), "DISPATCH_CHAT_ENDPOINT is required")
		refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": "http://chat.example/v1"}), `DISPATCH_CHAT_ENDPOINT="http://chat.example/v1" (an http URL is taken only on a cluster-local host`)
		refusedWith(t, map[string]string{"DISPATCH_CHAT_ENDPOINT": "https://chat.example/v1"}, "DISPATCH_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is unset")
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": "https://chat.example/v1"}), "DISPATCH_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is azure")
	},
	"DISPATCH_CHAT_TOKEN_FILE": func(t *testing.T) {
		// A path, read on each call, not at boot: a file that is not there yet boots.
		missing := filepath.Join(t.TempDir(), "chat-token")
		if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKEN_FILE": " " + missing + " "})); boot.Answerer.TokenFile != missing {
			t.Errorf("TokenFile = %q, want %q", boot.Answerer.TokenFile, missing)
		}
		refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKEN_FILE": ""}), "DISPATCH_CHAT_TOKEN_FILE is required")
		refusedWith(t, map[string]string{"DISPATCH_CHAT_TOKEN_FILE": missing}, "DISPATCH_CHAT_TOKEN_FILE set, but DISPATCH_ANSWERER is unset")
	},
	"DISPATCH_CHAT_MODEL": func(t *testing.T) {
		if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_MODEL": " llama-3-70b "})); boot.Answerer.Model != "llama-3-70b" {
			t.Errorf("Model = %q, want the trimmed model", boot.Answerer.Model)
		}
		refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_MODEL": ""}), "DISPATCH_CHAT_MODEL is required")
		refusedWith(t, map[string]string{"DISPATCH_CHAT_MODEL": "llama-3-70b"}, "DISPATCH_CHAT_MODEL set, but DISPATCH_ANSWERER is unset")
	},
	"DISPATCH_CHAT_TOKENS_PER_MINUTE": func(t *testing.T) {
		if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": " 90000 "})); boot.Answerer.TokensPerMinute != 90_000 {
			t.Errorf("TokensPerMinute = %d, want 90,000", boot.Answerer.TokensPerMinute)
		}
		for _, quota := range []string{"", "0", "-1", "not-a-quota"} {
			boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": quota}))
			if boot.Answerer.TokensPerMinute != 0 || boot.agentConfigured() || !strings.Contains(boot.AgentUnavailable, "DISPATCH_CHAT_TOKENS_PER_MINUTE") {
				t.Errorf("quota %q: Q=%d, agent configured=%t, reason=%q", quota, boot.Answerer.TokensPerMinute, boot.agentConfigured(), boot.AgentUnavailable)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": "90000"}, "DISPATCH_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is unset")
		refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": "90000"}), "DISPATCH_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is azure")
	},
	"DISPATCH_GOING_RUN_WINDOW": func(t *testing.T) {
		// Unset or empty, the window is contracts.GoingRunWindow; a Go duration, trimmed, is
		// the window the API's Deps carry, which every short answer's record keeps as its
		// ends_at (api's goingQuickTime).
		for _, unset := range []string{"", " "} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_GOING_RUN_WINDOW": unset}); boot.GoingRunWindow != contracts.GoingRunWindow {
				t.Errorf("DISPATCH_GOING_RUN_WINDOW=%q: GoingRunWindow = %v, want %v", unset, boot.GoingRunWindow, contracts.GoingRunWindow)
			}
		}
		const short = 3 * time.Second
		boot := resolveWith(t, map[string]string{"DISPATCH_GOING_RUN_WINDOW": " 3s "})
		if boot.GoingRunWindow != short {
			t.Errorf("DISPATCH_GOING_RUN_WINDOW=3s: GoingRunWindow = %v, want %v", boot.GoingRunWindow, short)
		}
		appCtx, err := appContextFor(t, boot, routes.AppContextOptions{})
		if err != nil {
			t.Fatalf("build the router: %v", err)
		}
		if got := appCtx.APIDeps().GoingRunWindow; got != short {
			t.Errorf("DISPATCH_GOING_RUN_WINDOW=3s: the API is handed GoingRunWindow = %v, want %v", got, short)
		}
		// A value that is no Go duration, a duration with no unit among them, one at or below
		// zero and one above contracts.GoingRunWindow refuse the boot, naming the setting.
		for _, invalid := range []string{"three seconds", "3", "0s", "-1s", (contracts.GoingRunWindow + time.Second).String()} {
			refusedWith(t, map[string]string{"DISPATCH_GOING_RUN_WINDOW": invalid},
				fmt.Sprintf("DISPATCH_GOING_RUN_WINDOW=%q (expected a positive Go duration", invalid))
		}
	},
	"DISPATCH_AGENT_SOCKET": func(t *testing.T) {
		// The agent process calls its server at the socket the setting names, under the secret its
		// standard input carries, and exits 0 once that input closes; unset, it refuses to start.
		var stderr bytes.Buffer
		if code := runAgent(context.Background(), envGetter(nil), strings.NewReader(""), &stderr); code != 2 || !strings.Contains(stderr.String(), "DISPATCH_AGENT_SOCKET is unset") {
			t.Errorf("unset: exit %d, stderr %q; want 2, naming DISPATCH_AGENT_SOCKET", code, stderr.String())
		}
		socket := testtmp.Socket(t, "agent.sock")
		hellos := serveAgentHellos(t, socket)
		secret := bytes.Repeat([]byte{7}, agentwire.SecretSize)
		stdin, server := io.Pipe()
		exited := make(chan int, 1)
		go func() {
			exited <- runAgent(context.Background(), envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": " " + socket + " "}), stdin, io.Discard)
		}()
		if _, err := server.Write(secret); err != nil {
			t.Fatalf("write the secret to the agent: %v", err)
		}
		select {
		case got := <-hellos:
			if !bytes.Equal(got, secret) {
				t.Errorf("the agent's hello carried the secret %x, want %x, which its standard input carried", got, secret)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the agent said no hello at the socket DISPATCH_AGENT_SOCKET names within 30 s")
		}
		_ = server.Close()
		select {
		case code := <-exited:
			if code != 0 {
				t.Errorf("the agent exited %d when its standard input closed, want 0", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the agent still ran 5 s after its standard input closed")
		}
	},
	"DISPATCH_AGENT_SLOTS": func(t *testing.T) {
		// The server names the agent's slots in its environment, and the agent refuses a count
		// that is no whole number from 1 to 64 before it calls anything.
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentMemory{Slots: 5}, "", agentTestHooks{}); !slices.Contains(env, "DISPATCH_AGENT_SLOTS=5") {
			t.Errorf("the agent's environment is %v, want DISPATCH_AGENT_SLOTS=5", env)
		}
		for _, invalid := range []string{"0", "65"} {
			var stderr bytes.Buffer
			values := envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "agent.sock", "DISPATCH_AGENT_SLOTS": invalid})
			if code := runAgent(context.Background(), values, bytes.NewReader(make([]byte, agentwire.SecretSize)), &stderr); code != 1 ||
				!strings.Contains(stderr.String(), fmt.Sprintf("DISPATCH_AGENT_SLOTS=%q", invalid)) {
				t.Errorf("DISPATCH_AGENT_SLOTS=%s: exit %d, stderr %q; want 1, naming it", invalid, code, stderr.String())
			}
		}
	},
	"SSL_CERT_FILE": func(t *testing.T) {
		// The trust the server reads its model service's certificate by is handed on to the
		// agent process, which calls the same service.
		bundle := filepath.Join(t.TempDir(), "roots.pem")
		if boot := resolveWith(t, map[string]string{"SSL_CERT_FILE": " " + bundle + " "}); boot.TrustFile != bundle {
			t.Errorf("TrustFile = %q, want %q", boot.TrustFile, bundle)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), bundle, agentTestHooks{}); !slices.Contains(env, "SSL_CERT_FILE="+bundle) {
			t.Errorf("the agent's environment is %v, want SSL_CERT_FILE=%s", env, bundle)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{}); slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "SSL_CERT_FILE=") }) {
			t.Errorf("unset: the agent's environment is %v, want no SSL_CERT_FILE", env)
		}
	},
	"DISPATCH_DECISION_MODEL": func(t *testing.T) {
		if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL": " jev-latest "})); boot.Decision.Model != "jev-latest" {
			t.Errorf("Model = %q, want the trimmed model", boot.Decision.Model)
		}
		if boot := resolveWith(t, nil); boot.Decision.Model != "" {
			t.Errorf("unset: Model = %q, want no decision model", boot.Decision.Model)
		}
	},
	"DISPATCH_DECISION_MODEL_ENDPOINT": func(t *testing.T) {
		if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": " https://Decide.Example/base "})); boot.Decision.Endpoint != "https://Decide.Example/base" {
			t.Errorf("Endpoint = %q, want the trimmed URL", boot.Decision.Endpoint)
		}
		refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "http://decide.example"}), "DISPATCH_DECISION_MODEL_ENDPOINT=")
		refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": ""}), "DISPATCH_DECISION_MODEL_ENDPOINT is required")
	},
	"DISPATCH_DECISION_MODEL_TOKEN_FILE": func(t *testing.T) {
		// A path, read on each call, not at boot: a file that is not there yet boots.
		missing := filepath.Join(t.TempDir(), "decision-token")
		if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": " " + missing + " "})); boot.Decision.TokenFile != missing {
			t.Errorf("TokenFile = %q, want %q", boot.Decision.TokenFile, missing)
		}
		refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": ""}), "DISPATCH_DECISION_MODEL_TOKEN_FILE is required")
	},
})
