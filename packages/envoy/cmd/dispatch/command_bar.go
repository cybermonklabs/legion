package main

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
)

func newAnswerer(group modelGroup, pacer *modelpace.Pacer) (*going.Answerer, error) {
	if group.Kind == "" {
		slog.Warn("dispatch: no text model configured, so this server cannot answer questions", "setting", commandBarModelSpec.prefix+"KIND")
		return nil, nil
	}
	model, err := group.agentloopModel()
	if err != nil {
		return nil, fmt.Errorf("the command bar's model: %w", err)
	}
	pace, err := group.pace(pacer)
	if err != nil {
		return nil, fmt.Errorf("the command bar's model: %w", err)
	}
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: model, Pace: pace})
	if err != nil {
		return nil, err
	}
	slog.Info("dispatch: answers questions with the command bar's model group", "kind", group.Kind, "deployment", group.Deployment, "stand_in", group.StandIn)
	return answerer, nil
}
