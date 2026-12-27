package codexacp

import (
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
	Enabled     bool   `json:"enabled"`
	TrustStatus string `json:"trustStatus"`
}

func (n *nativeServer) installEnvoy(root *os.Root, home, marketplace, cwd string) error {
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
	if _, err := n.call("plugin/install", map[string]string{"marketplacePath": marketplace, "pluginName": "codex-envoy"}); err != nil {
		return err
	}
	hooks, err := n.envoyHooks(cwd)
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
		if _, err := n.call("config/batchWrite", map[string]any{"edits": edits}); err != nil {
			return err
		}
		if hooks, err = n.envoyHooks(cwd); err != nil {
			return err
		}
	}
	for _, hook := range hooks {
		if hook.TrustStatus != "trusted" {
			return errors.New("the packaged Envoy plugin has a hook that Codex does not trust")
		}
	}
	return nil
}

func (n *nativeServer) envoyHooks(cwd string) ([]pluginHook, error) {
	data, err := n.call("hooks/list", map[string][]string{"cwds": {cwd}})
	if err != nil {
		return nil, err
	}
	var listed struct {
		Data []struct {
			Hooks []pluginHook `json:"hooks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &listed); err != nil {
		return nil, errors.New("the answer to Codex hooks/list has malformed hook metadata")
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
			return nil, fmt.Errorf("the packaged Envoy plugin's %s hook is not loaded in Codex", name)
		}
	}
	return found, nil
}
