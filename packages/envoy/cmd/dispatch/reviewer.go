package main

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

func newRewriteDefine(cfg writingSettings, pacer *modelpace.Pacer) (*api.RewriteDefine, error) {
	group := cfg.RewriteDefineModel
	if group.Kind == "" {
		slog.Info("dispatch: Rewrite and Define are off: their model group is unset", "setting", rewriteDefineModelSpec.prefix+"KIND")
		return nil, nil
	}
	model, err := group.agentloopModel()
	if err != nil {
		return nil, fmt.Errorf("Rewrite and Define's model: %w", err)
	}
	pace, err := group.pace(pacer)
	if err != nil {
		return nil, fmt.Errorf("Rewrite and Define's model: %w", err)
	}
	slog.Info("dispatch: Rewrite and Define are on", "kind", group.Kind, "deployment", group.Deployment,
		"stand_in", group.StandIn, "rules", cfg.ReviewerRules)
	return api.NewRewriteDefine(api.RewriteDefineConfig{
		Model: reviewer.Model{Model: model, Pace: pace},
		Rules: cfg.ReviewerRules,
	}), nil
}

func newTestModels(cfg writingSettings, pacer *modelpace.Pacer) (map[string]reviewer.Model, error) {
	if len(cfg.TestModels) == 0 {
		return nil, nil
	}
	models := make(map[string]reviewer.Model, len(cfg.TestModels))
	for name, group := range cfg.TestModels {
		model, err := group.agentloopModel()
		if err != nil {
			return nil, fmt.Errorf("the test model %s: %w", name, err)
		}
		pace, err := group.pace(pacer)
		if err != nil {
			return nil, fmt.Errorf("the test model %s: %w", name, err)
		}
		models[name] = reviewer.Model{Model: model, Pace: pace}
	}
	slog.Info("dispatch: a test request may name a model of DISPATCH_TEST_MODELS", "models", len(models))
	return models, nil
}
