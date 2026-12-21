package main

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks/bashintercept"
)

func configureHarnessInterceptor(node yaml.Node) error {
	var config struct {
		Rules []bashintercept.Rule `yaml:"rules"`
	}
	if err := node.Decode(&config); err != nil {
		return fmt.Errorf("harness.extensions.bash_interceptor: %w", err)
	}
	if err := bashintercept.Configure(config.Rules); err != nil {
		return fmt.Errorf("harness.extensions.bash_interceptor: %w", err)
	}
	return nil
}
