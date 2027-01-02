package answer

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
)

type process struct {
	args []string
	env  []string
	dir  string
}

var offFlags = []string{"--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp"}

var passed = []string{"PATH", "TMPDIR", "LANG", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy"}

func (e *Engine) process(req Request, work string) process {
	args := []string{"--mode", "rpc"}
	if req.Store.DSNFile != "" {
		args = append(args, "--resume="+req.Store.SessionFile)
	} else {
		args = append(args, "--resume", req.Agent.Session, "--session-dir", req.Store.SessionDir)
	}
	args = append(args, offFlags...)
	args = append(args, "--config="+settingsFile(work))
	env := []string{}
	for _, name := range passed {
		if value, ok := lookup(e.environ, name); ok && value != "" {
			env = append(env, name+"="+value)
		}
	}
	env = append(env,
		"HOME="+e.home,
		"PI_CODING_AGENT_DIR="+e.agentDir(),
		runtime.SessionExclusiveVariable+"="+runtime.SessionExclusiveValue,
		"OMP_MCP_STARTUP_TIMEOUT_MS=0",
		"OMP_MCP_TIMEOUT_MS=0",
		"AWS_EC2_METADATA_DISABLED=true",
	)
	if req.Store.DSNFile != "" {
		env = append(env,
			ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
			ompsessions.DSNFileVariable+"="+req.Store.DSNFile,
			"OMP_SESSION_SQL_CREATE_TABLE=0",
		)
	}
	slices.Sort(env)
	return process{args: args, env: env, dir: work}
}

func (e *Engine) workDir() (string, error) {
	return os.MkdirTemp(e.work, "answer-")
}

func settingsFile(work string) string { return work + ".yml" }

func (e *Engine) launch(p process) (string, []string) {
	return "/bin/sh", append([]string{"-c", "exec " + e.omp.Invocation + ` "$@"`, "omp"}, p.args...)
}

func lookup(environ []string, name string) (string, bool) {
	value, found := "", false
	for _, entry := range environ {
		if key, v, ok := strings.Cut(entry, "="); ok && key == name {
			value, found = v, true
		}
	}
	return value, found
}

const routesHeader = "# The Legion daemon's answer engine writes this file from answers.routes_file before every\n" +
	"# answer; a change made here is lost.\n" +
	"# Requests declare only current tools, not historical declarations restored from the session.\n" +
	"# Thinking-binding controls are unchanged; changed declarations can invalidate earlier signed\n" +
	"# thinking or lose declaration-prefix cache reuse.\n"

func (e *Engine) routes() ([]byte, error) {
	raw, err := os.ReadFile(e.answers.RoutesFile)
	if err != nil {
		return nil, fmt.Errorf("answer: read answers.routes_file: %w", err)
	}
	var file struct {
		Providers map[string]map[string]any `yaml:"providers"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("answer: answers.routes_file %s: %w", e.answers.RoutesFile, err)
	}
	kept := map[string]map[string]any{}
	for provider, endpoint := range e.answers.Providers {
		route, ok := file.Providers[string(provider)]
		if !ok || route == nil {
			return nil, fmt.Errorf("answer: answers.providers names %s, which answers.routes_file %s does not", provider, e.answers.RoutesFile)
		}
		command, err := e.keyCommand(endpoint.Credential)
		if err != nil {
			return nil, fmt.Errorf("answer: answers.providers %s: %w", provider, err)
		}
		original, _ := route["apiKey"].(string)
		route["baseUrl"] = endpoint.BaseURL
		route["apiKey"] = command
		if err := rekey(route["headers"], original, command); err != nil {
			return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: %w", e.answers.RoutesFile, provider, err)
		}
		if err := currentToolDeclarations(route); err != nil {
			return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: %w", e.answers.RoutesFile, provider, err)
		}
		listed := map[string]bool{}
		for _, model := range listOf(route["models"]) {
			fields, _ := model.(map[string]any)
			id, named := fields["id"].(string)
			if fields, ok := model.(map[any]any); ok {
				id, named = fields["id"].(string)
			}
			if err := e.bound(model, original, command); err != nil {
				return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: model %s: %w", e.answers.RoutesFile, provider, id, err)
			}
			if named {
				listed[id] = true
			}
		}
		overrideValues := route["modelOverrides"]
		overrides, ok := overrideValues.(map[string]any)
		if overrideValues != nil && !ok {
			return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: modelOverrides is not an object with string keys", e.answers.RoutesFile, provider)
		}
		for priced := range e.answers.Prices {
			name, id, _ := strings.Cut(priced, "/")
			if _, overridden := overrides[id]; name != string(provider) || listed[id] || overridden {
				continue
			}
			if overrides == nil {
				overrides = map[string]any{}
				route["modelOverrides"] = overrides
			}
			overrides[id] = map[string]any{}
		}
		for id, override := range overrides {
			if override == nil {
				override = map[string]any{}
				overrides[id] = override
			}
			if err := e.bound(override, original, command); err != nil {
				return nil, fmt.Errorf("answer: answers.routes_file %s: provider %s: model %s: %w", e.answers.RoutesFile, provider, id, err)
			}
		}
		kept[string(provider)] = route
	}
	encoded, err := yaml.Marshal(map[string]any{"providers": kept})
	if err != nil {
		return nil, fmt.Errorf("answer: write the routes: %w", err)
	}
	return append([]byte(routesHeader), encoded...), nil
}

func (e *Engine) keyCommand(credential config.AnswerCredential) (string, error) {
	var command string
	switch {
	case credential.Command != "":
		command = credential.Command
	case credential.File != "":
		command = "cat -- " + shellprefix.Literal(credential.File)
	default:
		return "", errors.New("names neither api_key_file nor api_key_command")
	}
	return "!cd -- " + shellprefix.Literal(e.keyDir) + " || exit 1; " + command, nil
}

func (e *Engine) bound(model any, original, command string) error {
	if _, ok := model.(map[any]any); ok {
		return errors.New("model mapping has a key that is not a string")
	}
	fields, ok := model.(map[string]any)
	if !ok {
		return nil
	}
	fields["maxTokens"] = e.answers.Bounds.OutputTokens
	delete(fields, "omitMaxOutputTokens")
	if err := rekey(fields["headers"], original, command); err != nil {
		return err
	}
	return currentToolDeclarations(fields)
}

func currentToolDeclarations(fields map[string]any) error {
	compat, present := fields["compat"]
	if !present {
		compat = map[string]any{}
		fields["compat"] = compat
	}
	values, ok := compat.(map[string]any)
	if !ok {
		return errors.New("compat is not an object with string keys")
	}
	values["supportsMidConversationToolChanges"] = false
	return nil
}

func rekey(headers any, original, command string) error {
	fields, ok := headers.(map[string]any)
	if headers != nil && !ok {
		return errors.New("headers is not an object with string keys")
	}
	if original == "" {
		return nil
	}
	for name, value := range fields {
		if value == original {
			fields[name] = command
		}
	}
	return nil
}

func listOf(value any) []any {
	items, _ := value.([]any)
	return items
}

const settingsHeader = "# The Legion daemon's answer engine writes this file before every answer; a change made here\n" +
	"# is lost.\n"

func settings(prices map[string]config.AnswerPrice, chains FallbackChains) ([]byte, error) {
	str := func(value string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value} }
	var document settingsDocument
	document.Context.ApplyToolChangesImmediately = true
	if err := yaml.Unmarshal([]byte(runtime.OMPWorkerSettingsYAML), &document.Shared); err != nil {
		return nil, fmt.Errorf("answer: read the settings of every agent: %w", err)
	}
	roles := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, 0, 2*(len(chains.roles)+1))}
	ordered := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, 0, 2*(len(chains.entries)+1))}
	for _, role := range chains.roles {
		if role.role != "judge" {
			roles.Content = append(roles.Content, quoted(role.role), role.value)
		}
	}
	for _, entry := range chains.entries {
		if entry.key == "judge" {
			continue
		}
		selectors := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: make([]*yaml.Node, 0, len(entry.selectors))}
		for _, selector := range entry.selectors {
			selectors.Content = append(selectors.Content, quoted(selector))
		}
		ordered.Content = append(ordered.Content, quoted(entry.key), selectors)
		document.Retry.ModelFallback = true
	}
	roles.Content = append(roles.Content, str("judge"), str(strings.Join(judgeModels(prices), ", ")))
	document.ModelRoles = roles
	ordered.Content = append(ordered.Content, str("judge"), &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"})
	document.Retry.FallbackChains = ordered
	body, err := yaml.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("answer: write the settings: %w", err)
	}
	return append([]byte(settingsHeader), body...), nil
}

type settingsDocument struct {
	MCP struct {
		EnableProjectConfig bool `yaml:"enableProjectConfig"`
	} `yaml:"mcp"`
	ModelRoles yaml.Node `yaml:"modelRoles"`
	Retry      struct {
		ModelFallback  bool      `yaml:"modelFallback,omitempty"`
		FallbackChains yaml.Node `yaml:"fallbackChains"`
	} `yaml:"retry"`
	ContextPromotion struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"contextPromotion"`
	Context struct {
		ApplyToolChangesImmediately bool `yaml:"applyToolChangesImmediately"`
	} `yaml:"context"`
	Shared map[string]any `yaml:",inline"`
}

func judgeModels(prices map[string]config.AnswerPrice) []string {
	ids := slices.Collect(maps.Keys(prices))
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(prices[a].Input+prices[a].Output, prices[b].Input+prices[b].Output), cmp.Compare(a, b))
	})
	return ids
}

func (e *Engine) writeConfiguration() error {
	e.configMu.Lock()
	defer e.configMu.Unlock()
	routes, err := e.routes()
	if err != nil {
		return err
	}
	shared, err := settings(e.answers.Prices, FallbackChains{})
	if err != nil {
		return err
	}
	if err := e.writeAgentFile("config.yml", shared); err != nil {
		return err
	}
	return e.writeAgentFile("models.yml", routes)
}

func (e *Engine) writeAnswerSettings(req Request, work string) error {
	content, err := settings(e.answers.Prices, req.FallbackChains)
	if err != nil {
		return err
	}
	if err := os.WriteFile(settingsFile(work), content, 0o600); err != nil {
		return fmt.Errorf("answer: write the answer's settings: %w", err)
	}
	return nil
}

func (e *Engine) writeAgentFile(name string, content []byte) error {
	path := filepath.Join(e.agentDir(), name)
	if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, content) {
		return nil
	}
	if err := (paneuser.Modes{}).WriteFile(path, 0o600, string(content)); err != nil {
		return fmt.Errorf("answer: write %s: %w", name, err)
	}
	return nil
}
