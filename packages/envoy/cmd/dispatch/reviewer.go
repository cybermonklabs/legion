package main

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

func newRewriteDefine(cfg writingSettings, pacer *modelpace.Pacer) (*core.RewriteDefine, error) {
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
		"stand_in", group.standInToken() != nil, "rules", cfg.ReviewerRules)
	return requestkit.NewRewriteDefine(core.RewriteDefineConfig{
		Model: reviewer.Model{Model: model, Pace: pace},
		Rules: cfg.ReviewerRules,
	}), nil
}
