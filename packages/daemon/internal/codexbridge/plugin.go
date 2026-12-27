package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
)

const envoyPlugin = "codex-envoy@legion"

type pluginHook struct {
	Key         string `json:"key"`
	CurrentHash string `json:"currentHash"`
	PluginID    string `json:"pluginId"`
	EventName   string `json:"eventName"`
	SourcePath  string `json:"sourcePath"`
	Enabled     bool   `json:"enabled"`
	TrustStatus string `json:"trustStatus"`
}

func (b *bridge) installEnvoy(ctx context.Context, root *os.Root, home, marketplace, cwd string) error {
	rel, err := withinHome(home, marketplace)
	if err != nil {
		return fmt.Errorf("the packaged Codex marketplace: %w", err)
	}
	data, err := root.ReadFile(rel)
	if err != nil {
		return fmt.Errorf("read the packaged Codex marketplace: %w", err)
	}
	var staged struct {
		Name    string `json:"name"`
		Plugins []struct {
			Name   string `json:"name"`
			Source struct {
				Kind string `json:"source"`
				Path string `json:"path"`
			} `json:"source"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &staged); err != nil || staged.Name != "legion" || len(staged.Plugins) != 1 ||
		staged.Plugins[0].Name != "codex-envoy" || staged.Plugins[0].Source.Kind != "local" || staged.Plugins[0].Source.Path == "" {
		return errors.New("the packaged Codex marketplace must contain the local codex-envoy plugin")
	}
	if _, err := b.callStartup(ctx, "plugin/install", map[string]string{
		"marketplacePath": marketplace, "pluginName": "codex-envoy",
	}); err != nil {
		return err
	}
	hooks, err := b.envoyHooks(ctx, cwd)
	if err != nil {
		return err
	}
	var edits []map[string]string
	for _, hook := range hooks {
		if hook.TrustStatus != "trusted" {
			edits = append(edits, map[string]string{
				"keyPath": "hooks.state." + strconv.Quote(hook.Key) + ".trusted_hash",
				"value":   hook.CurrentHash, "mergeStrategy": "upsert",
			})
		}
	}
	if len(edits) != 0 {
		if _, err := b.callStartup(ctx, "config/batchWrite", map[string]any{"edits": edits, "reloadUserConfig": true}); err != nil {
			return err
		}
		hooks, err = b.envoyHooks(ctx, cwd)
		if err != nil {
			return err
		}
	}
	for _, hook := range hooks {
		if hook.TrustStatus != "trusted" {
			return errors.New("Codex did not load trusted hooks for the packaged Envoy plugin")
		}
		if hook.EventName == "postToolUse" {
			if hook.SourcePath == "" || (b.envoyHookSource != "" && b.envoyHookSource != hook.SourcePath) {
				return errors.New("Codex did not name one source for the packaged Envoy PostToolUse hook")
			}
			b.envoyHookSource = hook.SourcePath
		}
	}
	return nil
}

func (b *bridge) envoyHooks(ctx context.Context, cwd string) ([]pluginHook, error) {
	data, err := b.callStartup(ctx, "hooks/list", map[string][]string{"cwds": {cwd}})
	if err != nil {
		return nil, err
	}
	var listed struct {
		Data []struct {
			Hooks []pluginHook `json:"hooks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &listed); err != nil {
		return nil, errors.New("Codex hooks/list returned malformed hook metadata")
	}
	var found []pluginHook
	events := make(map[string]bool)
	for _, row := range listed.Data {
		for _, hook := range row.Hooks {
			if hook.PluginID == envoyPlugin && hook.Enabled && hook.Key != "" && hook.CurrentHash != "" {
				found = append(found, hook)
				events[hook.EventName] = true
			}
		}
	}
	for _, name := range []string{"sessionStart", "sessionEnd", "postToolUse", "stop"} {
		if !events[name] {
			return nil, fmt.Errorf("Codex did not load the packaged Envoy plugin's %s hook", name)
		}
	}
	return found, nil
}
