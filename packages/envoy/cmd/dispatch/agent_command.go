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

// runAgent normally runs as its own workload and stops on its own termination signal.
// The supervised Unix worker is available only to the local process fixtures.
func runAgent(ctx context.Context, env settingValues, stdin io.Reader, stderr io.Writer) int {
	applyGoLimit(workerGoLimit)
	if env.get("DISPATCH_TEST_HOOKS") == "1" && env.get("DISPATCH_TEST_AGENT_HOOKS") == "1" {
		if socket := strings.TrimSpace(env.get("DISPATCH_AGENT_SOCKET")); socket != "" {
			return runAgentFixture(ctx, env, stdin, stderr, socket)
		}
	}
	if env.get("DISPATCH_AGENT_SOCKET") != "" {
		fmt.Fprintln(stderr, "agent: the Unix socket is only for local test fixtures")
		return 2
	}
	client, config, err := resolvePrivateWorker(env)
	if err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()
	return runAgentLoop(ctx, client, config, stderr)
}

// The fixture stops when its supervisor closes stdin, after the HTTP drain.
func runAgentFixture(ctx context.Context, env settingValues, stdin io.Reader, stderr io.Writer, socket string) int {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(signals)
	secret := make([]byte, agentwire.SecretSize)
	if _, err := io.ReadFull(stdin, secret); err != nil {
		fmt.Fprintln(stderr, "agent: could not read the socket secret from stdin")
		return 1
	}
	problems := settingProblems{firstOnly: true}
	cfg := resolveCommandBarModel(env, standInModel{URL: env.get("DISPATCH_TEST_MODEL_URL")}, &problems)
	if err := problems.first(); err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	model, err := cfg.agentloopModel()
	if err != nil {
		fmt.Fprintf(stderr, "agent: cannot configure its prose model: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { _, _ = io.Copy(io.Discard, stdin); cancel() }()
	slots, _ := strconv.Atoi(env.get("DISPATCH_AGENT_SLOTS"))
	hooks := agentFixtureHooks(env)
	config := agent.Config{Model: model, Slots: slots, TokensPerMinute: cfg.TokensPerMinute, Hooks: hooks.Loop, Watchdog: hooks.Watchdog}
	return runAgentLoop(ctx, agentwire.Client{Path: socket, Secret: secret}, config, stderr)
}

func runAgentLoop(ctx context.Context, client agentwire.Client, config agent.Config, stderr io.Writer) int {
	if err := agent.Run(ctx, client, config); err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	return 0
}

func (state *startupState) startPanelAgentFixture(background api.Background) agentShutdown {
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
	hooks := agentFixtureHooks(state.env)
	env := agentEnvironment(state.boot.Writing.CommandBarModel, listening.Path(), limits, os.Getenv("SSL_CERT_FILE"), hooks)
	return startAgentSupervisor(listening, []string{executable, "agent"}, env, limits)
}

func agentFixtureHooks(env settingValues) agentTestHooks {
	watchdog, _ := time.ParseDuration(env.get("DISPATCH_TEST_AGENT_WATCHDOG"))
	return agentTestHooks{Loop: true, Watchdog: watchdog}
}

// The Unix process fixture shares a model and quota with its server. Production
// workers use a separately configured gateway caller.
func (state *startupState) panelServerShare() map[modelpace.Deployment]int {
	if state.boot.WorkerListener.address != "" || !state.boot.TestHooksEnabled || state.env.get("DISPATCH_TEST_AGENT_HOOKS") != "1" {
		return nil
	}
	cfg := state.boot.Writing.CommandBarModel
	if cfg.Kind == "" || cfg.TokensPerMinute <= 0 {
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
	if !fits(commandBarModelSpec, cfg) || !fits(rewriteDefineModelSpec, state.boot.Writing.RewriteDefineModel) {
		return nil
	}
	for _, model := range state.boot.Writing.TestModels {
		if !fits(testModelSpec(model.Kind), model) {
			return nil
		}
	}
	return map[modelpace.Deployment]int{chat.Deployment: quarter}
}
