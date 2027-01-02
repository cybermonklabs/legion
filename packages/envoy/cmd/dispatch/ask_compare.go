package main

import (
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func newAskCompare(group modelGroup, pacer *modelpace.Pacer) (*core.AskCompare, error) {
	if group.Kind == "" {
		slog.Info("dispatch: new questions are not compared with answered ones: their model group is unset", "setting", askCompareModelSpec.prefix+"KIND")
		return nil, nil
	}
	model, err := group.agentloopModel()
	if err != nil {
		return nil, fmt.Errorf("the ask comparison's model: %w", err)
	}
	model.Effort = agentloop.EffortUnset
	pace, err := group.pace(pacer)
	if err != nil {
		return nil, fmt.Errorf("the ask comparison's model: %w", err)
	}
	slog.Info("dispatch: new questions are compared with answered ones", "kind", group.Kind, "deployment", group.Deployment, "stand_in", group.standInToken() != nil)
	return &core.AskCompare{Model: reviewer.Model{Model: model, Pace: pace}}, nil
}
