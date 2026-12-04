package main

import (
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func (state *startupState) connectMessageBus() (closeStream, closeNATS func()) {
	closeStream = func() {}
	closeNATS = func() {}
	returned := false
	defer func() {
		if !returned {
			defer closeNATS()
			defer closeStream()
		}
	}()

	boot, env, envoyConfig := state.boot, state.env, state.envoyConfig
	var natsClient *bus.Client
	if boot.NATSDisabled {
		slog.Info("dispatch: NATS publisher disabled")
	} else {
		var err error
		natsClient, err = bus.ConnectOwningStream(envoyConfig.Envoy.NatsURLs, serverClient(dispatchStreamOptions(boot, env)...)...)
		if err != nil {
			slog.Error("dispatch: connect NATS", "error", err)
			os.Exit(1)
		}
		closeNATS = natsClient.Close
	}

	var agentStream agentstream.Source
	if natsClient == nil {
		if boot.TestHooksEnabled {
			agentStream = agentstream.NewMemory()
			slog.Info("dispatch: agent conversation relay served from the test hook")
		} else {
			slog.Info("dispatch: agent conversation relay off: it needs NATS")
		}
	} else {
		streamConn, err := bus.Dial("dispatch-agent-stream", envoyConfig.Envoy.NatsURLs, env.lookup, serverBus()...)
		if err != nil {
			slog.Error("dispatch: connect the agent conversation relay", "error", err)
			os.Exit(1)
		}
		closeStream = streamConn.Close
		agentStream = agentstream.NewNATS(streamConn)
	}

	var agentPublisher api.AgentPublisher
	switch {
	case natsClient != nil:
		agentPublisher = natsClient
	case boot.TestHooksEnabled:
		agentPublisher = api.NewAgentPublishRecorder()
		slog.Info("dispatch: targeted messages for a session no store holds go to the test hook's recorder")
	default:
		slog.Info("dispatch: a targeted message to a session no store holds fails: queueing it needs NATS")
	}
	state.natsClient = natsClient
	state.agentStream = agentStream
	state.agentPublisher = agentPublisher
	returned = true
	return closeStream, closeNATS
}
