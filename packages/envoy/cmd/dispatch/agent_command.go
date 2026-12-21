package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// runAgent takes the socket secret from stdin and stops when its supervisor closes
// that pipe. A termination signal to the process group must not cut the HTTP drain.
func runAgent(ctx context.Context, env settingValues, stdin io.Reader, stderr io.Writer) int {
	socket := strings.TrimSpace(env.get("DISPATCH_AGENT_SOCKET"))
	if socket == "" {
		fmt.Fprintln(stderr, "agent: DISPATCH_AGENT_SOCKET is unset")
		return 2
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(signals)
	secret := make([]byte, agentwire.SecretSize)
	if _, err := io.ReadFull(stdin, secret); err != nil {
		fmt.Fprintln(stderr, "agent: could not read the socket secret from stdin")
		return 1
	}
	cfg, err := resolveAnswerer(env, "")
	if err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	model, err := chatModel(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "agent: cannot configure its prose model: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _, _ = io.Copy(io.Discard, stdin); cancel() }()
	slots, _ := strconv.Atoi(env.get("DISPATCH_AGENT_SLOTS"))
	config := agent.Config{Model: model, Slots: slots, TokensPerMinute: cfg.TokensPerMinute}
	if env.get("DISPATCH_TEST_AGENT_HOOKS") == "1" {
		config.Hooks = true
		config.Watchdog, _ = time.ParseDuration(env.get("DISPATCH_TEST_AGENT_WATCHDOG"))
	}
	if err := agent.Run(ctx, agentwire.Client{Path: socket, Secret: secret}, config); err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	return 0
}

func (state *startupState) startPanelAgent(background api.Background) agentShutdown {
	if state.panelServerShare() == nil {
		return nil
	}
	listening, err := background.ListenAgent(strings.TrimSpace(state.env.get("XDG_RUNTIME_DIR")))
	if err != nil {
		slog.Warn("dispatch: cannot listen for the command bar worker", "error", err)
		return nil
	}
	executable, err := agentExecutable()
	if err != nil {
		slog.Warn("dispatch: cannot start the command bar worker", "error", err)
		return listening
	}
	limits := agentLimits(memorybudget.Limit())
	hooks := agentTestHooks{}
	if state.boot.TestHooksEnabled && state.env.get("DISPATCH_TEST_AGENT_HOOKS") == "1" {
		hooks.Loop = true
		hooks.Watchdog, _ = time.ParseDuration(state.env.get("DISPATCH_TEST_AGENT_WATCHDOG"))
	}
	env := agentEnvironment(state.boot.Answerer, listening.Path(), limits, os.Getenv("SSL_CERT_FILE"), hooks)
	return startAgentSupervisor(listening, []string{executable, "agent"}, env, limits)
}

// Reserve the worker's share only when the remaining quarter can serve each
// server caller of the exact deployment. Other deployments are unchanged.
func (state *startupState) panelServerShare() map[modelpace.Deployment]int {
	cfg := state.boot.Answerer
	if cfg.Place == "" || cfg.TokensPerMinute <= 0 {
		return nil
	}
	chat, err := cfg.share()
	if err != nil {
		return nil
	}
	quota := cfg.TokensPerMinute
	// The child gets the same quota from cfg. A smaller by-name quota cannot
	// safely be shared with the child until the settings agree.
	if named := state.boot.Writing.DeploymentQuotas[chat.Deployment.Name]; named > 0 && named < quota {
		return nil
	}
	quarter := going.ServerTokensPerMinute(quota)
	if quarter <= answererLeastCharge {
		return nil
	}
	fits := func(spec modelGroupSpec, group modelGroup) bool {
		if group.Kind == "" {
			return true
		}
		share, err := group.share()
		if err != nil {
			return false
		}
		if share.Deployment != chat.Deployment {
			return true
		}
		least, err := spec.leastCharge(state.boot.Writing.ReviewerRules)
		return err == nil && quarter > least
	}
	if !fits(rewriteDefineModelSpec, state.boot.Writing.RewriteDefineModel) {
		return nil
	}
	for _, model := range state.boot.Writing.TestModels {
		if !fits(testModelSpec(model.Kind), model) {
			return nil
		}
	}
	return map[modelpace.Deployment]int{chat.Deployment: quarter}
}

var _ = declareSettingGroup(settingGroup{
	Order: 111,
	Settings: []setting{
		{Name: "DISPATCH_AGENT_SOCKET", Required: "for the worker", Description: "Private Unix socket set by the Dispatch supervisor."},
		{Name: "DISPATCH_AGENT_SLOTS", Required: "no", Description: "Number of active runs the supervisor gives its worker."},
		{Name: "DISPATCH_CHAT_TOKENS_PER_MINUTE", Required: "to run the worker with an endpoint model", Description: "Endpoint model quota. The worker uses three quarters; server callers share the remaining quarter."},
		{Name: "XDG_RUNTIME_DIR", Required: "no", Description: "Parent directory for the private command bar socket."},
		{Name: "DISPATCH_TEST_AGENT_HOOKS", Required: "no", Description: "Enable command bar worker fault hooks in a test server only."},
		{Name: "DISPATCH_TEST_AGENT_WATCHDOG", Required: "no", Description: "Replace the worker watchdog time for a process test only."},
	},
})
