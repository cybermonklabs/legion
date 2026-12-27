package config

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	claudeAPIKeyVariable  = "ANTHROPIC_API_KEY"
	claudeAPIKeyHelperTTL = 5 * time.Minute
)

// ClaudeSettings is what the deployment sets in the Claude Code settings file of each role on Claude Code.
func (c Config) ClaudeSettings() claudelaunch.Settings {
	if c.ClaudeAPIKeyCommand == "" {
		return claudelaunch.Settings{}
	}
	return claudelaunch.Settings{APIKeyCommand: c.ClaudeAPIKeyCommand, APIKeyHelperTTL: claudeAPIKeyHelperTTL}
}

// CheckClaude refuses a deployment that puts a role on Claude Code and gives Claude Code no credential.
func (c Config) CheckClaude() error {
	roles := c.RolesOn(runtime.BackendClaude)
	if len(roles) == 0 || c.ClaudeAPIKeyCommand != "" ||
		slices.ContainsFunc(c.ProviderKeys, func(key ProviderKey) bool { return key.Env == claudeAPIKeyVariable }) {
		return nil
	}
	return fmt.Errorf("%s: Claude Code has no credential: set claude_api_key_command to the command that prints one, or name %s in provider_keys",
		workerBackendKeys(roles), claudeAPIKeyVariable)
}
