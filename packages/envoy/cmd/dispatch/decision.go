package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/redact"
)

type decisionConfig struct {
	Model            string
	Endpoint         string
	TokenFile        string
	ReviewConfidence float64
}

func resolveDecisionModel(env settingValues, problems *settingProblems) decisionConfig {
	cfg := decisionConfig{
		Model:     strings.TrimSpace(env.get("DISPATCH_DECISION_MODEL")),
		Endpoint:  strings.TrimSpace(env.get("DISPATCH_DECISION_MODEL_ENDPOINT")),
		TokenFile: strings.TrimSpace(env.get("DISPATCH_DECISION_MODEL_TOKEN_FILE")),
	}
	if threshold, err := commandConfidence(strings.TrimSpace(env.get(workerPlanConfidence))); err != nil {
		problems.invalid(workerPlanConfidence, err)
	} else {
		cfg.ReviewConfidence = threshold
	}
	const endpoint = "DISPATCH_DECISION_MODEL_ENDPOINT"
	const tokenFile = "DISPATCH_DECISION_MODEL_TOKEN_FILE"
	switch {
	case cfg.Endpoint != "" && cfg.TokenFile == "":
		problems.add(tokenFile, "required", errors.New("DISPATCH_DECISION_MODEL_TOKEN_FILE is required when DISPATCH_DECISION_MODEL_ENDPOINT is set: the file holding the bearer token every decision call presents"))
	case cfg.Endpoint == "" && cfg.TokenFile != "":
		problems.add(endpoint, "required", errors.New("DISPATCH_DECISION_MODEL_ENDPOINT is required when DISPATCH_DECISION_MODEL_TOKEN_FILE is set: the base URL of the System One endpoint the token file's bearer is presented to"))
	}
	if cfg.Endpoint == "" || problems.stop() {
		return cfg
	}
	if err := credentialURLRefusal(endpoint, "an endpoint's URL", cfg.Endpoint); err != nil {
		problems.invalid(endpoint, err)
		return cfg
	}
	parsed, err := url.Parse(cfg.Endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		problems.invalid(endpoint, fmt.Errorf("%s=%q (expected an absolute https URL with a host and no query or fragment, the base URL the System One route is appended to)", endpoint, redact.URL(cfg.Endpoint)))
	}
	return cfg
}

func newDecider(cfg decisionConfig) *api.Decider {
	switch {
	case cfg.Endpoint == "" && cfg.Model == "":
		slog.Warn("dispatch: no decision model configured, so the command bar decides nothing", "setting", "DISPATCH_DECISION_MODEL")
		return nil
	case cfg.Endpoint == "":
		slog.Warn("dispatch: a decision model is named but no endpoint is configured, so the command bar decides nothing", "model", cfg.Model, "setting", "DISPATCH_DECISION_MODEL_ENDPOINT")
		return nil
	case cfg.Model == "":
		slog.Warn("dispatch: a decision endpoint is configured but no model is named, so the command bar decides nothing", "setting", "DISPATCH_DECISION_MODEL")
		return nil
	}
	decider, measured := api.NewDecider(agentloop.Model{
		Endpoint: agentloop.Endpoint{
			Kind:    agentloop.SystemOne,
			BaseURL: cfg.Endpoint,
			Token:   going.FileTokenSource{Path: cfg.TokenFile}.Token,
		},
		ID: cfg.Model,
	})
	if !measured {
		slog.Warn("dispatch: the decision model is not one the committed measurement holds, so the command bar decides nothing", "model", cfg.Model, "record", "packages/envoy/going/decision_models.json")
		return nil
	}
	decider.ReviewConfidence = cfg.ReviewConfidence
	host := cfg.Endpoint
	if parsed, err := url.Parse(cfg.Endpoint); err == nil {
		host = strings.ToLower(parsed.Host)
	}
	slog.Info("dispatch: decides with a measured decision model", "model", cfg.Model, "host", host,
		"chosen", decider.Record().Chosen)
	return decider
}
