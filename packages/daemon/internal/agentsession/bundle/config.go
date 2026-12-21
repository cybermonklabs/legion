package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"gopkg.in/yaml.v3"
)

// Config is harness.extensions. Path is the real path of the file read at load time,
// not a YAML setting.
type Config struct {
	Path            string         `yaml:"-"`
	Hooks           map[string]any `yaml:"hooks"`
	MCPServers      map[string]any `yaml:"mcp_servers"`
	Bundles         []string       `yaml:"bundles"`
	ResumeAfter     time.Duration  `yaml:"resume_after"`
	BashInterceptor yaml.Node      `yaml:"bash_interceptor"`
}

// ResumeDelay is the idle interval that makes the next turn run SessionStart's resume hooks.
func (c Config) ResumeDelay() time.Duration {
	if c.ResumeAfter == 0 {
		return time.Hour
	}
	return c.ResumeAfter
}

// LoadConfig loads the extension sources the deployment names. Resolve checks them against each
// session's workspace, then selects the bundles that its root definition permits.
func LoadConfig(c Config, dataRoot string) ([]hooks.Spec, []mcpclient.ServerSpec, []Bundle, error) {
	h, s, problem := deployment(c)
	var bundles []Bundle
	seen := make(map[string]bool, len(c.Bundles))
	for _, dir := range c.Bundles {
		if !filepath.IsAbs(dir) {
			problem.add("harness.extensions.bundles", fmt.Sprintf("%q is not an absolute path", dir))
			continue
		}
		b, err := LoadBundle(dir, dataRoot)
		if err != nil {
			collectBundleError(problem, err)
			continue
		}
		if seen[b.Name] {
			problem.add(dir, "duplicate bundle "+b.Name)
			continue
		}
		seen[b.Name] = true
		bundles = append(bundles, b)
	}
	if len(problem.Parts) != 0 {
		return nil, nil, nil, problem
	}
	return h, s, bundles, nil
}

func deployment(c Config) ([]hooks.Spec, []mcpclient.ServerSpec, *LoadError) {
	path := c.Path
	if path == "" {
		path = "deployment configuration"
	}
	problem := &LoadError{Path: path}
	src := hooks.Source{Kind: hooks.SourceDeployment, Name: hooks.SourceDeployment}
	h := parseHooks(src, "harness.extensions.hooks", jsonObject(c.Hooks, "harness.extensions.hooks", problem), problem)
	s := parseServers(src, "harness.extensions.mcp_servers", jsonObject(c.MCPServers, "harness.extensions.mcp_servers", problem), false, problem)
	if c.ResumeAfter < 0 {
		problem.add("harness.extensions.resume_after", "expected a positive duration")
	}
	return h, s, problem
}

func collectBundleError(problem *LoadError, err error) {
	var bundleErr *LoadError
	if errors.As(err, &bundleErr) {
		for _, part := range bundleErr.Parts {
			problem.add(bundleErr.Path, part)
		}
	} else {
		problem.add("harness.extensions.bundles", err.Error())
	}
}

func jsonObject(m map[string]any, where string, problem *LoadError) json.RawMessage {
	if m == nil {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		problem.add(where, err.Error())
		return nil
	}
	return raw
}

func replacePluginPaths(src hooks.Source) *strings.Replacer {
	return strings.NewReplacer("${CLAUDE_PLUGIN_ROOT}", src.Root, "${CLAUDE_PLUGIN_DATA}", src.DataDir)
}

func parseHooks(src hooks.Source, where string, raw json.RawMessage, problem *LoadError) []hooks.Spec {
	if raw == nil {
		return nil
	}
	object := decodeObject(raw, where, problem)
	if object == nil {
		return nil
	}
	var rep *strings.Replacer
	if src.Kind == hooks.SourceBundle {
		rep = replacePluginPaths(src)
	}
	for _, event := range slices.Sorted(maps.Keys(object)) {
		groups, _ := object[event].([]any)
		for gi, group := range groups {
			matcher, _ := group.(map[string]any)
			handlers, _ := matcher["hooks"].([]any)
			for hi, handler := range handlers {
				h, _ := handler.(map[string]any)
				if rep != nil {
					expandCommand(h, rep.Replace)
					continue
				}
				at := fmt.Sprintf("%s[%d].hooks[%d]", event, gi, hi)
				command, _ := h["command"].(string)
				refuseHookPluginPath(command, at+".command", where, problem)
				args, _ := h["args"].([]any)
				for i, arg := range args {
					s, _ := arg.(string)
					refuseHookPluginPath(s, fmt.Sprintf("%s.args[%d]", at, i), where, problem)
				}
			}
		}
	}
	if rep != nil {
		raw = jsonObject(object, where, problem)
	}
	specs, err := hooks.ParseHooks(src, raw)
	var refused *hooks.RefusedError
	switch {
	case errors.As(err, &refused):
		for _, part := range refused.Parts {
			problem.add(where, part)
		}
	case err != nil:
		problem.add(where, err.Error())
	}
	return specs
}

func refuseHookPluginPath(s, field, where string, problem *LoadError) {
	for _, key := range []string{"${CLAUDE_PLUGIN_ROOT}", "${CLAUDE_PLUGIN_DATA}"} {
		if strings.Contains(s, key) {
			problem.add(where, fmt.Sprintf("%s: unsupported placeholder %s outside a bundle", field, key))
		}
	}
}

func expandCommand(object map[string]any, expand func(string) string) {
	if command, ok := object["command"].(string); ok {
		object["command"] = expand(command)
	}
	if args, ok := object["args"].([]any); ok {
		for i, arg := range args {
			if s, ok := arg.(string); ok {
				args[i] = expand(s)
			}
		}
	}
}

func decodeObject(raw json.RawMessage, where string, problem *LoadError) map[string]any {
	var object map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&object); err != nil || object == nil {
		problem.add(where, "expected an object")
		return nil
	}
	return object
}

var placeholder = regexp.MustCompile(`\$\{[^{}]*\}`)

func parseServers(src hooks.Source, where string, raw json.RawMessage, clientSupplied bool, problem *LoadError) []mcpclient.ServerSpec {
	if raw == nil {
		return nil
	}
	object := decodeObject(raw, where, problem)
	if object == nil {
		return nil
	}
	var pluginPaths *strings.Replacer
	if src.Kind == hooks.SourceBundle {
		pluginPaths = replacePluginPaths(src)
	}
	for _, name := range slices.Sorted(maps.Keys(object)) {
		server, _ := object[name].(map[string]any)
		if server == nil {
			problem.add(where, name+": expected a server object")
			continue
		}
		if pluginPaths != nil {
			expandCommand(server, pluginPaths.Replace)
			if env, ok := server["env"].(map[string]any); ok {
				for key, value := range env {
					if s, ok := value.(string); ok {
						env[key] = pluginPaths.Replace(s)
					}
				}
			}
		}
		refusePlaceholders(name, server, where, problem)
		if server["auth"] == "none" {
			server["auth"] = mcpclient.AuthNone
		}
	}
	specs, err := mcpclient.ParseServers(src, jsonObject(object, where, problem))
	var refused *mcpclient.RefusedError
	switch {
	case errors.As(err, &refused):
		for _, part := range refused.Parts {
			problem.add(where, part)
		}
	case err != nil:
		problem.add(where, err.Error())
	}
	if clientSupplied {
		for _, s := range specs {
			server, _ := object[s.Name].(map[string]any)
			if field := forbiddenClientField(s, server); field != "" {
				problem.add(where, s.Name+": "+field+" is not allowed in a client definition")
			}
		}
	}
	return specs
}

func refusePlaceholders(path string, value any, where string, problem *LoadError) {
	switch v := value.(type) {
	case string:
		for _, variable := range placeholder.FindAllString(v, -1) {
			problem.add(where, fmt.Sprintf("%s: unsupported placeholder %s", path, variable))
		}
	case []any:
		for i, item := range v {
			refusePlaceholders(fmt.Sprintf("%s[%d]", path, i), item, where, problem)
		}
	case map[string]any:
		for _, field := range slices.Sorted(maps.Keys(v)) {
			refusePlaceholders(path+"."+field, v[field], where, problem)
		}
	}
}

func forbiddenClientField(s mcpclient.ServerSpec, raw map[string]any) string {
	if s.Type == mcpclient.TypeStdio {
		return "stdio"
	}
	// A credential file is more specific than the auth mode that consumes it. Otherwise
	// check the parsed mode, which also catches OAuth inferred from an oauth object.
	if hasField(raw, "bearerTokenFile") {
		return "bearerTokenFile"
	}
	for key, value := range raw {
		if strings.EqualFold(key, "oauth") {
			oauth, _ := value.(map[string]any)
			if hasField(oauth, "clientSecretFile") {
				return "oauth.clientSecretFile"
			}
		}
	}
	if s.Auth != mcpclient.AuthNone {
		return "auth"
	}
	return ""
}

func hasField(m map[string]any, name string) bool {
	for k := range m {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}
