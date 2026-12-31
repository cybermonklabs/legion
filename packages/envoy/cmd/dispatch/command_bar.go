package main

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/changeplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
)

func newAnswerer(group modelGroup, pacer *modelpace.Pacer) (*going.Answerer, *changeplan.Writer, error) {
	if group.Kind == "" {
		slog.Warn("dispatch: no text model configured, so this server cannot answer questions", "setting", commandBarModelSpec.prefix+"KIND")
		return nil, nil, nil
	}
	model, err := group.agentloopModel()
	if err != nil {
		return nil, nil, fmt.Errorf("the command bar's model: %w", err)
	}
	pace, err := group.pace(pacer)
	if err != nil {
		return nil, nil, fmt.Errorf("the command bar's model: %w", err)
	}
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: model, Pace: pace})
	if err != nil {
		return nil, nil, err
	}
	slog.Info("dispatch: answers questions with the command bar's model group", "kind", group.Kind, "deployment", group.Deployment, "stand_in", group.standInToken() != nil)
	return answerer, &changeplan.Writer{Model: model, Pace: pace}, nil
}
