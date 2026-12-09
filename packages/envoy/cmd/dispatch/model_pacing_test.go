package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// requireChatDeploymentQuotaSplit drives the boot-built answerer and a boot-built model group
// against one real HTTP model. The fake clock advances only when modelpace holds a call. The
// measured draws, not a logged rate, must fit the server's quarter, including its initial burst.
func requireChatDeploymentQuotaSplit(t *testing.T, quota int) {
	t.Helper()
	// Not parallel: serveHostsLocally replaces http.DefaultTransport for the model and Entra.
	assertion := writeFile(t, "federation-token", "federated-assertion\n")
	authority := httptest.NewServer(&signInRecorder{})
	t.Cleanup(authority.Close)
	model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: "Dispatch holds no answer to that question."}})
	serveHostsLocally(t, map[string]string{entraAuthorityHost: authority.URL, azureChatEndpointHost: model.URL})
	boot := resolveWith(t, azureChatEnvironment(map[string]string{
		"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE":           fmt.Sprint(quota),
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE":             assertion,
		"DISPATCH_TEST_HOOKS":                             "1",
		"DISPATCH_TEST_MODELS":                            "chat-deployment=azure",
		"DISPATCH_TEST_MODELS_AZURE_ENDPOINT":             "https://chat.example/another-path",
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE":    fmt.Sprint(10 * quota),
		"DISPATCH_REWRITE_DEFINE_MODEL_KIND":              "azure",
		"DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT":          "https://chat.example/group",
		"DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT":        "chat-deployment",
		"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": fmt.Sprint(10 * quota),
	}))
	cfg, err := boot.modelPacingConfig()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Hour)
	now := start
	cfg.Now = func() time.Time { return now }
	cfg.Sleep = func(ctx context.Context, wait time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		now = now.Add(wait)
		return nil
	}
	pacer := modelpace.New(cfg)
	answerer, err := newAnswerer(boot.Answerer, pacer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newRewriteDefine(boot.Writing, pacer); err != nil {
		t.Fatal(err)
	}
	models, err := newTestModels(boot.Writing, pacer)
	if err != nil {
		t.Fatal(err)
	}
	group := models["chat-deployment"]
	answerTokens, groupTokens, answers, groups := 0, 0, 0, 0
	for range 16 {
		before := model.Calls()
		ending := ""
		err := answerer.Run(t.Context(), going.Request{
			Words:  "port",
			Search: func(context.Context, string) ([]going.Hit, error) { return nil, nil },
			Bodies: func(context.Context, []going.Hit) (map[string]string, error) { return nil, nil },
		}, func(event going.Event) error {
			if event.Terminal() {
				ending = event.Name
			}
			return nil
		})
		if err != nil || ending != contracts.GoingEventEnd || model.Calls() != before+1 {
			t.Fatalf("short answer: %v, ending %s, calls %d -> %d", err, ending, before, model.Calls())
		}
		answerTokens += pacingRequestTokens(t, model.Requests()[before])
		answers++
		// A model group's own call path reserves the prompt and the entire reply bound. Drive
		// that same reservation and a real call with its boot-built model and shared Caller.
		const prompt = "Read this prompt."
		const output = 32_768
		const input = "port"
		charge := modelpace.Charge(len(prompt)+len(input), output)
		if err := group.Pace.WaitFor(t.Context(), len(prompt)+len(input), output); err != nil {
			t.Fatal(err)
		}
		result, err := agentloop.Run(t.Context(), agentloop.Request{
			Model: group.Model, System: prompt,
			Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}},
			Bounds: agentloop.Bounds{Time: time.Minute, Calls: 1, OutputTokens: output},
		})
		if err != nil || result.Fault != "" || model.Calls() != before+2 {
			t.Fatalf("model group: %v, fault %s, calls %d -> %d", err, result.Fault, before+1, model.Calls())
		}
		groupTokens += charge
		groups++
	}
	elapsed := now.Sub(start)
	serverRate := quota / 4
	allowed := serverRate + int(float64(serverRate)*elapsed.Minutes())
	spent := answerTokens + groupTokens
	if answers == 0 || groups == 0 || elapsed < time.Minute || spent > allowed+1 || spent < allowed-serverRate {
		t.Fatalf("%d answers drew %d and %d group calls drew %d in %s; server allowance is %d (rate %d plus initial burst)", answers, answerTokens, groups, groupTokens, elapsed, allowed, serverRate)
	}
	// Same name on another host or kind, and another name on this host, keep their full rate.
	chat, err := boot.Answerer.share()
	if err != nil {
		t.Fatal(err)
	}
	for name, deployment := range map[string]modelpace.Deployment{
		"another host": {Kind: chat.Deployment.Kind, Host: "other.example", Name: chat.Deployment.Name},
		"another kind": {Kind: "anthropic", Host: chat.Deployment.Host, Name: chat.Deployment.Name},
		"another name": {Kind: chat.Deployment.Kind, Host: chat.Deployment.Host, Name: "other-chat"},
	} {
		caller := pacer.Join(modelpace.Share{Deployment: deployment, TokensPerMinute: quota, StatesQuota: true})
		before := now
		if err := caller.Wait(t.Context(), quota); err != nil || now != before {
			t.Errorf("%s spent the chat reservation: wait %s, error %v", name, now.Sub(before), err)
		}
	}
	// The separately running agent uses the very same split calculation. Spend its burst,
	// then ask for another token with less time than its refill needs: it must be refused.
	agentNow := time.Now().Add(time.Hour)
	agent := going.NewPacer(going.AgentTokensPerMinute(quota), func() time.Time { return agentNow })
	draw := going.AgentTokensPerMinute(quota)
	paced := agent.Paced(agentloop.Model{Endpoint: agentloop.Endpoint{Token: func(context.Context) (string, error) { return "token", nil }}}, func() int { return draw }, func(going.Charge) {})
	if _, err := paced.Endpoint.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	draw = 1
	short, cancel := context.WithDeadline(t.Context(), agentNow.Add(time.Nanosecond))
	defer cancel()
	if _, err := paced.Endpoint.Token(short); err == nil {
		t.Fatal("the agent spent past its 75% burst before a refill")
	}
}

func TestChatDeploymentSharesOnlyTheServersQuarter(t *testing.T) {
	// Not parallel: the behavioral fixture replaces http.DefaultTransport.
	requireChatDeploymentQuotaSplit(t, 240_000)
}

func TestChatDeploymentLeavesTheIndivisibleQuotaRemainderUnused(t *testing.T) {
	// Not parallel: the behavioral fixture replaces http.DefaultTransport.
	requireChatDeploymentQuotaSplit(t, 240_001)
}

func TestChatQuotaSharesRoundDownAndKeepPositiveMinima(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		quota, agent, server int
	}{
		{quota: 0, agent: 0, server: 0},
		{quota: 1, agent: 1, server: 1},
		{quota: 2, agent: 1, server: 1},
		{quota: 3, agent: 2, server: 1},
		{quota: 4, agent: 3, server: 1},
		{quota: 5, agent: 3, server: 1},
		{quota: 6, agent: 4, server: 1},
		{quota: 7, agent: 5, server: 1},
		{quota: 240_000, agent: 180_000, server: 60_000},
		{quota: 240_001, agent: 180_000, server: 60_000},
		{quota: 240_002, agent: 180_001, server: 60_000},
		{quota: 240_003, agent: 180_002, server: 60_000},
	} {
		t.Run(fmt.Sprint(row.quota), func(t *testing.T) {
			if got := going.AgentTokensPerMinute(row.quota); got != row.agent {
				t.Errorf("agent share = %d, want %d", got, row.agent)
			}
			boot := bootConfig{Answerer: answererConfig{
				Place: placeAnswererEndpoint, Endpoint: "https://chat.example", Model: "chat", TokensPerMinute: row.quota,
			}}
			if got := boot.serverTokensPerMinute(); got != row.server {
				t.Errorf("server share = %d, want %d", got, row.server)
			}
			cfg, err := boot.modelPacingConfig()
			if err != nil {
				t.Fatal(err)
			}
			share, err := boot.Answerer.share()
			if err != nil {
				t.Fatal(err)
			}
			if got, want := cfg.ExternalReservations[share.Deployment], row.quota-row.server; got != want {
				t.Errorf("external reservation = %d, want Q minus the server share, %d", got, want)
			}
			if got := modelpace.New(cfg).Join(share).PerMinute(); got != row.server {
				t.Errorf("shared limiter rate = %d, want %d", got, row.server)
			}
		})
	}
}

// pacingRequestTokens reads the exact messages and compact tool schemas the real provider sent,
// using the same byte-count estimate as going.PromptChars, including the mandatory search schema.
func pacingRequestTokens(t *testing.T, request goingtest.ReceivedRequest) int {
	t.Helper()
	chars := 0
	for _, message := range request.Messages {
		chars += len(message.Content)
	}
	for _, tool := range request.Tools {
		schema, err := json.Marshal(tool.Parameters)
		if err != nil {
			t.Fatal(err)
		}
		chars += len(tool.Name) + len(tool.Description) + len(schema)
	}
	return modelpace.Charge(chars, 0)
}

func TestChatDeploymentQuotaMismatchWarnsAndKeepsTheChatQuota(t *testing.T) {
	t.Parallel()
	for name, form := range map[string]struct {
		env                 func(map[string]string) map[string]string
		setting, deployment string
	}{
		"azure":    {azureChatEnvironment, "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE", "chat-deployment"},
		"endpoint": {endpointChatEnvironment, "DISPATCH_CHAT_TOKENS_PER_MINUTE", "chat-model"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, other := range []int{1, 239_999, 240_001} {
				t.Run(fmt.Sprint(other), func(t *testing.T) {
					boot := resolveWith(t, form.env(map[string]string{
						form.setting: "240000", deploymentQuotasSetting: fmt.Sprintf("%s=%d", form.deployment, other),
					}))
					warnings := boot.chatQuotaWarnings()
					if len(warnings) != 1 {
						t.Fatalf("warnings = %q, want one mismatch warning", warnings)
					}
					for _, text := range []string{deploymentQuotasSetting, fmt.Sprint(other), form.setting, "240000", "governs", "Remove", "set it to 240000"} {
						if !strings.Contains(warnings[0], text) {
							t.Errorf("warning %q omits %q", warnings[0], text)
						}
					}
					requireChatAgentAvailability(t, boot, true, 60_000)
					cfg, err := boot.modelPacingConfig()
					if err != nil {
						t.Fatal(err)
					}
					chat, err := boot.Answerer.share()
					if err != nil {
						t.Fatal(err)
					}
					pacer := modelpace.New(cfg)
					if got := pacer.Join(chat).PerMinute(); got != 60_000 {
						t.Fatalf("chat rate = %d, want 60000", got)
					}
					for _, key := range []modelpace.Deployment{
						{Kind: chat.Deployment.Kind, Host: "other.example", Name: chat.Deployment.Name},
						{Kind: "another-kind", Host: chat.Deployment.Host, Name: chat.Deployment.Name},
					} {
						if got := pacer.Join(modelpace.Share{Deployment: key}).PerMinute(); got != other {
							t.Errorf("another key %+v has rate %d, want the named quota %d", key, got, other)
						}
					}
				})
			}
			equal := resolveWith(t, form.env(map[string]string{form.setting: "240000", deploymentQuotasSetting: form.deployment + "=240000"}))
			if warnings := equal.chatQuotaWarnings(); len(warnings) != 0 {
				t.Errorf("equal quotas warn: %q", warnings)
			}
		})
	}
}

func TestWithoutAConfiguredAgentTheServerKeepsTheWholeQuota(t *testing.T) {
	t.Parallel()
	const quota = 240_000
	boot := resolveWith(t, map[string]string{deploymentQuotasSetting: "chat=" + fmt.Sprint(quota)})
	cfg, err := boot.modelPacingConfig()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cfg.Now = func() time.Time { return now }
	var held time.Duration
	cfg.Sleep = func(_ context.Context, wait time.Duration) error { held += wait; return nil }
	caller := modelpace.New(cfg).Join(modelpace.Share{Deployment: modelpace.Deployment{Kind: "azure", Host: "models.example", Name: "chat"}, TokensPerMinute: 10 * quota})
	if err := caller.Wait(t.Context(), quota); err != nil || held != 0 {
		t.Fatalf("without a configured agent, the full quota was not available: %v, held %s", err, held)
	}
}

// requireChatAgentAvailability checks the one boot decision at its environment and limiter
// consumers. Process tests separately prove that an unavailable agent never starts.
func requireChatAgentAvailability(t *testing.T, boot bootConfig, configured bool, server int) {
	t.Helper()
	if got := boot.agentConfigured(); got != configured {
		t.Errorf("agent configured = %t, want %t, reason %q", got, configured, boot.AgentUnavailable)
	}
	if (boot.AgentUnavailable == "") != configured {
		t.Errorf("agent reason = %q, configured = %t", boot.AgentUnavailable, configured)
	}
	env := agentEnvironment(boot, "agent.sock", agentLimits(0), "", agentTestHooks{})
	if got := slices.Contains(env, "DISPATCH_ANSWERER="+boot.Answerer.Place); got != configured {
		t.Errorf("agent environment = %v, want model configured %t", env, configured)
	}
	if !configured && slices.ContainsFunc(env, func(value string) bool {
		return strings.HasPrefix(value, "DISPATCH_CHAT_") || strings.HasPrefix(value, "DISPATCH_AZURE_")
	}) {
		t.Errorf("unavailable agent receives chat settings: %v", env)
	}
	if got := boot.serverTokensPerMinute(); got != server {
		t.Errorf("server allowance = %d, want %d", got, server)
	}
	cfg, err := boot.modelPacingConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !configured && len(cfg.ExternalReservations) != 0 {
		t.Errorf("unavailable agent reserves tokens: %v", cfg.ExternalReservations)
	}
	share, err := boot.Answerer.share()
	if err != nil {
		t.Fatal(err)
	}
	caller := modelpace.New(cfg).Join(share)
	if got := caller.PerMinute(); got != server {
		t.Errorf("chat limiter = %d, want %d", got, server)
	}
	if err := caller.Wait(t.Context(), answererLeastCharge+1); err != nil {
		t.Errorf("the least answerer call and one question token: %v, want served", err)
	}
}

func TestEndpointWithoutAValidQuotaKeepsTheShortAnswerAvailable(t *testing.T) {
	t.Parallel()
	for _, quota := range []string{"", "0", "-1", "1.5", "120k", strings.Repeat("9", 40)} {
		t.Run(fmt.Sprintf("quota=%q", quota), func(t *testing.T) {
			boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": quota}))
			requireChatAgentAvailability(t, boot, false, 0)
			warnings := boot.chatQuotaWarnings()
			if len(warnings) != 1 || !strings.Contains(warnings[0], "Set DISPATCH_CHAT_TOKENS_PER_MINUTE to the chat model's tokens a minute") {
				t.Fatalf("warnings = %q, want one warning naming the setting and fix", warnings)
			}
			for name, row := range map[string]struct {
				named, ceiling, want int
			}{
				"the named quota":     {named: 120_000, ceiling: 240_000, want: 120_000},
				"the largest ceiling": {ceiling: 240_000, want: 240_000},
				"no pacing":           {},
			} {
				t.Run(name, func(t *testing.T) {
					cfg, err := boot.modelPacingConfig()
					if err != nil {
						t.Fatal(err)
					}
					cfg.Quotas = map[string]int{boot.Answerer.Model: row.named}
					pacer := modelpace.New(cfg)
					share, err := boot.Answerer.share()
					if err != nil {
						t.Fatal(err)
					}
					answer := pacer.Join(share)
					pacer.Join(modelpace.Share{Deployment: share.Deployment, TokensPerMinute: row.ceiling})
					if got := answer.PerMinute(); got != row.want {
						t.Errorf("short answer rate = %d, want %d", got, row.want)
					}
				})
			}
		})
	}
}
