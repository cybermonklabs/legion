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
	writer, built := agentWriter(env)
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

func agentWriter(env settingValues) (*changeplan.Writer, bool) {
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
		Quotas: quotaShare(writing.DeploymentQuotas, group.Deployment, agentQuotaShare)}))
	if err != nil {
		slog.Error("dispatch: the agent's model pace", "error", err)
		return nil, false
	}
	return &changeplan.Writer{Model: model, Pace: pace}, true
}

func quotaShare(quotas map[string]int, deployment string, share int) map[string]int {
	if quotas[deployment] == 0 {
		return quotas
	}
	taken := maps.Clone(quotas)
	taken[deployment] = max(1, quotas[deployment]*share/100)
	return taken
}
