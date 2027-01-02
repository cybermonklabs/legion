package main

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/modelpace"
	"github.com/cybermonklabs/legion/dispatch/internal/reviewer"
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
		"rules", cfg.ReviewerRules)
	return requestkit.NewRewriteDefine(core.RewriteDefineConfig{
		Model: reviewer.Model{Model: model, Pace: pace},
		Rules: cfg.ReviewerRules,
	}), nil
}
