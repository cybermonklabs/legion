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

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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
	writer, proser, built := agentModels(env)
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
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		slog.Error("dispatch: the agent built no catalogue of the routes a plan calls", "error", err)
		return 1
	}
	var wire goingagent.Wire = agentwire.Client{Path: socket, Secret: secret}
	if wrapAgentWireForTest != nil {
		wire = wrapAgentWireForTest(wire)
	}
	agent := &goingagent.Agent{Wire: wire, Writer: writer, Proser: proser, Catalogue: &catalogue, Now: testHookAgentNow(env)}
	if shapeAgentForTest != nil {
		shapeAgentForTest(agent)
	}
	if err := agent.Run(ctx); err != nil {
		slog.Error("dispatch: the agent stopped", "error", err)
		return 1
	}
	if agent.Stuck() {
		return 1
	}
	return 0
}

func agentModels(env settingValues) (*changeplan.Writer, *going.Answerer, bool) {
	problems := settingProblems{logger: slog.Default(), firstOnly: true}
	writing := resolveWritingSettings(env, &problems)
	if err := problems.first(); err != nil {
		slog.Error("dispatch: the agent's model settings", "error", err)
		return nil, nil, false
	}
	group := writing.CommandBarModel
	pacer := modelpace.New(modelpace.Config{Quotas: barQuotas(writing.DeploymentQuotas, group, agentQuotaShare)})
	answerer, writer, err := newAnswerer(group, pacer)
	switch {
	case err != nil:
		slog.Error("dispatch: the agent's model", "error", err)
		return nil, nil, false
	case writer == nil || answerer == nil:
		slog.Error("dispatch: the agent has no model to plan with", "setting", commandBarModelSpec.prefix+"KIND")
		return nil, nil, false
	}
	return writer, answerer, true
}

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
