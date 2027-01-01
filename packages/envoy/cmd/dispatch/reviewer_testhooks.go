//go:build testhooks

package main

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
)

func testHookModels(built *routes.AppContextOptions, cfg writingSettings, pacer *modelpace.Pacer, exitBoot func()) {
	models, err := newTestModels(cfg, pacer)
	if err != nil {
		slog.Error("dispatch: build the test models", "error", err)
		exitBoot()
	}
	built.TestHooks.Models = models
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
