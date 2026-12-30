package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	agentQuotaShare  = 75
	answerQuotaShare = 25
)

func runAgent(ctx context.Context, _ []string, env settingValues, _, _ io.Writer) int {
	socket := strings.TrimSpace(env.get(agentwire.SocketSetting))
	if socket == "" {
		slog.Error("dispatch: the agent was started with no socket to its server", "setting", agentwire.SocketSetting)
		return 1
	}
	standardIn := bufio.NewReader(os.Stdin)
	line, err := standardIn.ReadString('\n')
	if err != nil {
		slog.Error("dispatch: the agent read no start line on its standard input")
		return 1
	}
	secret, err := agentwire.ReadStartLine(line)
	if err != nil {
		slog.Error("dispatch: the agent's start line carries no secret", "error", err)
		return 1
	}
	writer, built := agentModelWriter(env)
	if !built {
		return 1
	}
	ctx, stopOnSignal := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopOnSignal()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		defer stop()
		_, _ = io.Copy(io.Discard, standardIn)
	}()
	agent := &goingagent.Agent{Wire: agentwire.Client{Path: socket, Secret: secret}, Writer: writer}
	if err := agent.Run(ctx); err != nil {
		slog.Error("dispatch: the agent stopped", "error", err)
		return 1
	}
	if agent.Stuck() {
		return 1
	}
	return 0
}

func agentModelWriter(env settingValues) (*changeplan.Writer, bool) {
	problems := settingProblems{logger: slog.Default(), firstOnly: true}
	writing := resolveWritingSettings(env, env.get("DISPATCH_TEST_HOOKS") == "1", &problems)
	if err := problems.first(); err != nil {
		slog.Error("dispatch: the agent's model settings", "error", err)
		return nil, false
	}
	group := writing.CommandBarModel
	if group.Kind == "" && !group.StandIn {
		slog.Error("dispatch: the agent has no model to plan with", "setting", commandBarModelSpec.prefix+"KIND")
		return nil, false
	}
	model, err := group.agentloopModel()
	if err != nil {
		slog.Error("dispatch: the agent's model", "error", err)
		return nil, false
	}
	pace, err := group.pace(modelpace.New(modelpace.Config{
		Quotas: barQuotas(writing.DeploymentQuotas, group, agentQuotaShare)}))
	if err != nil {
		slog.Error("dispatch: the agent's model pace", "error", err)
		return nil, false
	}
	return &changeplan.Writer{Model: model, Pace: pace}, true
}

// barQuotas gives one process its share of the command bar's deployment quota, so that the server
// and its agent never both pace to the whole of it. Where no quota names the deployment, the
// group's own ceiling stands in for it, since that is what the pacer would otherwise take as the
// deployment's rate. No share falls under the charge of the smallest call the boot admits, so a
// tight ceiling still serves both processes.
func barQuotas(quotas map[string]int, group modelGroup, share int) map[string]int {
	whole := quotas[group.Deployment]
	if whole == 0 {
		whole = group.TokensPerMinute
	}
	if group.Deployment == "" || whole == 0 {
		return quotas
	}
	shared := maps.Clone(quotas)
	if shared == nil {
		shared = make(map[string]int, 1)
	}
	shared[group.Deployment] = min(whole, max(whole*share/100, barLeastCall))
	return shared
}

var barLeastCall, _ = commandBarModelSpec.leastCharge(reviewer.DefaultRules)
