package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/config"
)

func collectConfigJudged(env settingValues, names []string) (bootConfig, *config.EnvoyConfig, *settingProblems) {
	return collectConfigJudgedLogged(env, names, slog.New(slog.DiscardHandler))
}

func (s *settingJudgments) check(name, class string, check func(*judgmentView) error) {
	view := &judgmentView{set: s}
	err := check(view)
	s.checks = append(s.checks, settingJudgment{
		name: name, class: class, err: err, reads: view.reads,
		dependencies: view.dependencies, facts: view.facts,
	})
}
