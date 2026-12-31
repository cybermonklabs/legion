package main

import (
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

func newAnswerer(group modelGroup, pacer *modelpace.Pacer, wrap func(agentloop.Model) agentloop.Model) (*going.Answerer, *changeplan.Writer, error) {
	if group.Kind == "" {
		slog.Warn("dispatch: no text model configured, so this server cannot answer questions", "setting", commandBarModelSpec.prefix+"KIND")
		return nil, nil, nil
	}
	model, err := group.agentloopModel()
	if err != nil {
		return nil, nil, fmt.Errorf("the command bar's model: %w", err)
	}
	if wrap != nil {
		model = wrap(model)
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
