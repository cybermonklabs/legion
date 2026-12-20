package main

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// newRewriteDefine builds a person's Rewrite and Define (api.RewriteDefine), or
// nil where their model group (DISPATCH_REWRITE_DEFINE_MODEL_*) is unset, which it logs: their
// routes then answer that no model is set. They are on whenever the group is set, because a
// person chooses to use them. Their calls are charged to the group's share of its deployment on
// pacer, the process's one pacer, read the rule sets of DISPATCH_REVIEWER_RULES, and point at the
// stand-in under DISPATCH_TEST_MODEL_URL. defineBound is how long one Define may run, zero for the
// server's own (api.DefineBound), which the line it logs turns into the bound of a Define's model
// call (api.DefineCallBound). It is built from settings resolveWritingSettings has already
// checked, so an error here is a shape that check missed; it calls nothing and reads no file.
func newRewriteDefine(cfg writingSettings, defineBound time.Duration, pacer *modelpace.Pacer) (*api.RewriteDefine, error) {
	group := cfg.RewriteDefineModel
	if group.Kind == "" {
		slog.Info("dispatch: Rewrite and Define are off: their model group is unset", "setting", rewriteDefineModelSpec.prefix+"KIND")
		return nil, nil
	}
	model, err := group.reviewerModel(pacer)
	if err != nil {
		return nil, fmt.Errorf("Rewrite and Define's model: %w", err)
	}
	slog.Info("dispatch: Rewrite and Define are on", "kind", group.Kind, "deployment", group.Deployment,
		"stand_in", group.StandIn, "rules", cfg.ReviewerRules, "call_bound", model.Bound(),
		"define_call_bound", min(model.Bound(), api.DefineCallBound(defineBound)), "hold", model.Hold)
	return api.NewRewriteDefine(api.RewriteDefineConfig{
		Model: model,
		Rules: cfg.ReviewerRules,
	}), nil
}

// reviewerModel is the model Rewrite and Define call for the group, with its share of its
// deployment on pacer. An anthropic group is how a deployment reaches the operator's model
// gateway, which can hold a call through a rate limit's retry-after before it answers, so its
// calls have the gateway's bound and hold (reviewer.GatewayTimeout, reviewer.GatewayHold). An
// azure group's keep reviewer.DefaultTimeout and hold nothing.
func (g modelGroup) reviewerModel(pacer *modelpace.Pacer) (reviewer.Model, error) {
	model, err := g.agentloopModel()
	if err != nil {
		return reviewer.Model{}, err
	}
	pace, err := g.pace(pacer)
	if err != nil {
		return reviewer.Model{}, err
	}
	m := reviewer.Model{Model: model, Pace: pace}
	if g.Kind == modelKindAnthropic {
		m.Timeout, m.Hold = reviewer.GatewayTimeout, reviewer.GatewayHold
	}
	return m, nil
}

// newTestModels builds the models a test request may name in its Dispatch-Test-Model header
// (DISPATCH_TEST_MODELS, under the test hooks alone), by name: each one's model and its share of
// its deployment on pacer, the process's one pacer, at its kind's endpoint or the stand-in under
// DISPATCH_TEST_MODEL_URL. It is nil where the setting names none. Like Rewrite and Define's
// group, it is built from settings resolveWritingSettings has already checked; it calls nothing
// and reads no file.
func newTestModels(cfg writingSettings, pacer *modelpace.Pacer) (map[string]reviewer.Model, error) {
	if len(cfg.TestModels) == 0 {
		return nil, nil
	}
	models := make(map[string]reviewer.Model, len(cfg.TestModels))
	for name, group := range cfg.TestModels {
		model, err := group.reviewerModel(pacer)
		if err != nil {
			return nil, fmt.Errorf("the test model %s: %w", name, err)
		}
		models[name] = model
	}
	slog.Info("dispatch: a test request may name a model of DISPATCH_TEST_MODELS", "models", len(models))
	return models, nil
}
