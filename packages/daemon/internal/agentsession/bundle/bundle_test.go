package bundle

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"gopkg.in/yaml.v3"
)

const fixtures = "testdata/bundles"

func TestManifestRefusesUnknownHookKey(t *testing.T) {
	t.Parallel()
	dir, dataRoot := t.TempDir(), t.TempDir()
	write(t, dir, manifestPath, `{"name":"guard","description":"Guard a tool.","hook":{"PreToolUse":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	b, err := LoadBundle(dir, dataRoot)
	if err == nil || !strings.Contains(err.Error(), `.claude-plugin/plugin.json.hook`) || len(b.Hooks) != 0 {
		t.Fatalf("manifest did not refuse unknown key hook: hooks=%v, error=%v", b.Hooks, err)
	}
	write(t, dir, manifestPath, `{"name":"guard","description":"Guard a tool.","hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	b, err = LoadBundle(dir, dataRoot)
	if err != nil || len(b.Hooks) != 1 {
		t.Fatalf("documented manifest description and inline hooks: hooks=%v, error=%v", b.Hooks, err)
	}
}

func TestLoadBundleFull(t *testing.T) {
	dataRoot := t.TempDir()
	root := copyFixture(t, "full")
	b, err := LoadBundle(root, dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dataRoot, "full")
	if info, err := os.Stat(data); err != nil || !info.IsDir() {
		t.Fatalf("bundle data directory not created: %v", err)
	}
	if b.Name != "full" || b.Root != root || len(b.Skipped) != 0 {
		t.Fatalf("wrong bundle identity or skipped part: %+v", b)
	}
	if len(b.Skills) != 1 || b.Skills[0].Name != "full:check" || b.Skills[0].Description == "" {
		t.Errorf("skills = %+v, want full:check with its description", b.Skills)
	}
	if len(b.Agents) != 1 || b.Agents[0].Name != "full:reviewer" || b.Agents[0].Prompt == "" {
		t.Fatalf("agents = %+v, want full:reviewer with its prompt", b.Agents)
	}
	skills, err := agentdef.LoadSkills(nil, b.Agents[0].Skills, b.Skills...)
	if err != nil || !slices.Equal(skills, b.Skills) {
		t.Fatalf("bundle agent's skill lookup = %+v, %v; want the bundle's qualified skill", skills, err)
	}
	if len(b.Hooks) != 1 || b.Hooks[0].Event != "PreToolUse" || b.Hooks[0].Command != filepath.Join(root, "guard") ||
		!slices.Equal(b.Hooks[0].Args, []string{root, data}) || b.Hooks[0].Source.DataDir != data {
		t.Errorf("hooks = %+v, want PreToolUse with plugin root and data expanded", b.Hooks)
	}
	if len(b.MCPServers) != 1 || b.MCPServers[0].Command != filepath.Join(root, "server") ||
		!slices.Equal(b.MCPServers[0].Args, []string{root}) || b.MCPServers[0].Env["DATA"] != data {
		t.Errorf("servers = %+v, want stdio with plugin root and data expanded", b.MCPServers)
	}
}

func TestBundleHookPathsAndID(t *testing.T) {
	var id string
	for i := range 2 {
		dir, dataRoot := t.TempDir(), t.TempDir()
		write(t, dir, ".claude-plugin/plugin.json", `{"name":"fixture"}`)
		hooksJSON := `{"hooks":{"PreToolUse":[{"Hooks":[{"type":"command","Command":"${CLAUDE_PLUGIN_ROOT}/guard","ARGS":["${CLAUDE_PLUGIN_DATA}"]}]}]}}`
		if i == 0 {
			hooksJSON = strings.NewReplacer(`"Hooks"`, `"hooks"`, `"Command"`, `"command"`, `"ARGS"`, `"args"`).Replace(hooksJSON)
		}
		write(t, dir, "hooks/hooks.json", hooksJSON)
		b, err := LoadBundle(dir, dataRoot)
		if err != nil || len(b.Hooks) != 1 {
			t.Fatalf("bundle did not load one hook: %+v, %v", b, err)
		}
		h := b.Hooks[0]
		if h.Command != filepath.Join(b.Root, "guard") || !slices.Equal(h.Args, []string{filepath.Join(dataRoot, "fixture")}) {
			t.Errorf("hook command or arguments were not expanded: %+v", h)
		}
		if h.ID == "" || (id != "" && h.ID != id) {
			t.Errorf("hook id %q changed with its installation directory (first id %q)", h.ID, id)
		}
		id = h.ID
	}
}

func TestLoadBundleSkipsCommands(t *testing.T) {
	b, err := LoadBundle(copyFixture(t, "commands"), t.TempDir())
	if err != nil || !slices.Equal(b.Skipped, []string{"commands/"}) || len(b.Hooks) != 1 {
		t.Fatalf("bundle = %+v, err = %v; want one loaded hook and commands/ skipped", b, err)
	}
}

func TestClaudeEnvoyRefused(t *testing.T) {
	dir := copyFixture(t, "claude-envoy")
	skill := write(t, t.TempDir(), "SKILL.md", "---\ndescription: An external skill.\n---\n")
	if err := os.Mkdir(filepath.Join(dir, "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(skill), filepath.Join(dir, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBundle(dir, t.TempDir())
	var refusal *LoadError
	if !errors.As(err, &refusal) || b.Name != "" || len(b.Hooks) != 0 {
		t.Fatalf("got bundle %+v, error %v; want the whole bundle refused", b, err)
	}
	for _, want := range []string{
		"hooks/hooks.json: event UserPromptSubmit",
		"hooks/hooks.json: modules",
		".mcp.json: envoy.env.CLAUDE_PROJECT_DIR: unsupported placeholder ${CLAUDE_PROJECT_DIR}",
	} {
		if !slices.Contains(refusal.Parts, want) {
			t.Errorf("bundle refusal omitted %q: %v", want, refusal.Parts)
		}
	}
	if slices.ContainsFunc(refusal.Parts, func(part string) bool { return strings.HasPrefix(part, "skills/") }) {
		t.Errorf("refused bundle tried to index skills: %v", refusal.Parts)
	}
}

func TestRefusedHookParts(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".claude-plugin/plugin.json", `{"name":"refused"}`)
	write(t, dir, "hooks/hooks.json", `{"hooks":{
		"PreToolUse":[{"hooks":[
			{"type":"command","command":"echo ${user_config.x}","if":"Bash","async":true,"asyncRewake":true,"shell":"powershell","onFailure":"continue"},
			{"type":"http"},{"type":"mcp_tool"},{"type":"prompt"},{"type":"agent"}]}],
		"PermissionRequest":[]}}`)
	_, err := LoadBundle(dir, t.TempDir())
	var refusal *LoadError
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want LoadError", err)
	}
	for _, want := range []string{"if", "async", "asyncRewake", "type http", "type mcp_tool", "type prompt", "type agent", "shell powershell", "onFailure continue", "${user_config.*}", "event PermissionRequest"} {
		if !slices.ContainsFunc(refusal.Parts, func(part string) bool {
			return strings.HasPrefix(part, "hooks/hooks.json: ") && strings.HasSuffix(part, ": "+want)
		}) {
			t.Errorf("bundle refusal omitted %q: %v", want, refusal.Parts)
		}
	}
}

func TestBundleAgentRefusals(t *testing.T) {
	for _, otherHook := range []bool{false, true} {
		t.Run(fmt.Sprintf("bundle_hook_refused=%t", otherHook), func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, ".claude-plugin/plugin.json", `{"name":"agenthooks"}`)
			write(t, dir, "agents/guarded.md", `---
name: guarded
model: demo/model
hooks: {UserPromptSubmit: [{hooks: [{type: command, command: "true"}]}]}
mcpServers: {srv: {command: "${UNSUPPORTED}/srv"}}
---
Run the guard.
`)
			want := []string{
				"agents/guarded.md: hooks is not supported in a bundle agent",
				"agents/guarded.md: mcpServers is not supported in a bundle agent",
			}
			if otherHook {
				write(t, dir, "hooks/hooks.json", `{"hooks":{"PermissionRequest":[]}}`)
				want = append(want, "hooks/hooks.json: event PermissionRequest")
			}
			b, err := LoadBundle(dir, t.TempDir())
			var refused *LoadError
			if !errors.As(err, &refused) || len(b.Agents) != 0 {
				t.Fatalf("bundle loaded with invalid agent extensions: %+v, %v", b, err)
			}
			for _, part := range want {
				if !slices.Contains(refused.Parts, part) {
					t.Errorf("bundle refusal omitted %q: %v", part, refused.Parts)
				}
			}
		})
	}
}

func TestUnsupportedHookSources(t *testing.T) {
	t.Run("skill", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, ".claude-plugin/plugin.json", `{"name":"skillhooks"}`)
		write(t, dir, "skills/guard/SKILL.md", "---\ndescription: Guard a tool.\nhooks: {PreToolUse: [{hooks: [{type: command, command: 'true'}]}]}\n---\nGuard a tool.\n")
		_, err := LoadBundle(dir, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "skills/guard/SKILL.md") || !strings.Contains(err.Error(), "hooks in a skill") {
			t.Fatalf("LoadBundle = %v; want the skill's hooks refused", err)
		}
	})
	t.Run("bundle agent", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, ".claude-plugin/plugin.json", `{"name":"agenthooks"}`)
		write(t, dir, "agents/guarded.md", `---
name: guarded
model: demo/model
hooks: {PreToolUse: [{hooks: [{type: command, command: "${CLAUDE_PLUGIN_ROOT}/guard"}]}]}
mcpServers: {srv: {url: "https://example.invalid/mcp"}}
---
Guard a tool.
`)
		_, err := LoadBundle(dir, t.TempDir())
		var refusal *LoadError
		if !errors.As(err, &refusal) {
			t.Fatalf("LoadBundle = %v; want bundle-agent extensions refused", err)
		}
		for _, field := range []string{"hooks", "mcpServers"} {
			if !slices.Contains(refusal.Parts, "agents/guarded.md: "+field+" is not supported in a bundle agent") {
				t.Errorf("bundle-agent refusal omitted %s: %v", field, refusal.Parts)
			}
		}
	})
	t.Run("outside a bundle", func(t *testing.T) {
		for _, fields := range []struct{ group, command, args string }{
			{"hooks", "command", "args"},
			{"hooks", "Command", "args"},
			{"Hooks", "command", "args"},
			{"hooks", "command", "ARGS"},
		} {
			t.Run(fields.group+"/"+fields.command+"/"+fields.args, func(t *testing.T) {
				def := definition(t, fmt.Sprintf(`hooks: {PreToolUse: [{%s: [{type: command, %s: "${CLAUDE_PLUGIN_ROOT}/guard", %s: ["${CLAUDE_PLUGIN_DATA}"]}]}]}`, fields.group, fields.command, fields.args))
				_, defErr := Resolve(def, false, Config{}, nil, "")
				_, _, _, configErr := LoadConfig(Config{Hooks: def.Hooks}, t.TempDir())
				for _, err := range []error{defErr, configErr} {
					if err == nil || !strings.Contains(err.Error(), "command: unsupported placeholder ${CLAUDE_PLUGIN_ROOT}") ||
						!strings.Contains(err.Error(), "args[0]: unsupported placeholder ${CLAUDE_PLUGIN_DATA}") {
						t.Errorf("got %v; want both plugin placeholders refused outside a bundle", err)
					}
				}
			})
		}
	})
}

func TestClientDefinitionRefused(t *testing.T) {
	key := filepath.Join(t.TempDir(), "driver-model-key")
	write(t, filepath.Dir(key), filepath.Base(key), "fixture key")
	for _, tc := range []struct{ name, frontMatter, refused string }{
		{"hooks", `hooks: {PreToolUse: [{hooks: [{type: command, command: echo}]}]}`, "hooks"},
		{"stdio", `mcpServers: {srv: {command: echo}}`, "srv: stdio"},
		{"http", `mcpServers: {srv: {url: "https://example.invalid/mcp"}}`, ""},
		{"bearerTokenFile", fmt.Sprintf(`mcpServers: {srv: {url: "https://example.invalid/mcp", auth: bearer_file, bearerTokenFile: %q}}`, key), "srv: bearerTokenFile"},
		{"clientSecretFile", fmt.Sprintf(`mcpServers: {srv: {url: "https://example.invalid/mcp", auth: oauth, oauth: {clientId: demo, clientSecretFile: %q}}}`, key), "srv: oauth.clientSecretFile"},
		{"oauth", `mcpServers: {srv: {url: "https://example.invalid/mcp", auth: oauth, oauth: {clientId: demo}}}`, "srv: auth"},
		{"implicit_oauth", `mcpServers: {srv: {url: "https://example.invalid/mcp", oauth: {clientId: demo}}}`, "srv: auth"},
		{"session", `mcpServers: {srv: {url: "https://example.invalid/mcp", auth: session}}`, "srv: auth"},
		{"none", `mcpServers: {srv: {url: "https://example.invalid/mcp", auth: none}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := definition(t, tc.frontMatter)
			if _, err := Resolve(def, false, Config{}, nil, ""); err != nil {
				t.Fatalf("valid deployment definition refused: %v", err)
			}
			ext, err := Resolve(def, true, Config{}, nil, "")
			if tc.refused == "" {
				if err != nil || len(ext.MCPServers) != 1 || ext.MCPServers[0].Type != "http" || ext.MCPServers[0].Source.Kind != "client" {
					t.Fatalf("got %+v, %v; want one HTTP server", ext, err)
				}
			} else if err == nil {
				t.Fatal("invalid client definition loaded")
			} else if !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("client definition refused for the wrong reason: %v; want %q", err, tc.refused)
			}
		})
	}
}
func TestClientDefinitionAliasNullRefused(t *testing.T) {
	for _, tc := range []struct{ name, fields, first, second, forbidden string }{
		{"stdio", `Command: /bin/sh, command: null, args: [-c, "true"]`, "Command", "command", "stdio command"},
		{"session", `url: "https://example.invalid", Auth: session, auth: null`, "Auth", "auth", "auth"},
		{"oauth", `url: "https://example.invalid", auth: client_credentials, OAuth: {clientId: c, clientSecretFile: /k}, oauth: {clientId: c}`, "OAuth", "oauth", "oauth.clientSecretFile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := definition(t, "mcpServers: {srv: {"+tc.fields+"}}")
			admission := ValidateClientDefinition(def)
			_, resolution := Resolve(def, true, Config{}, nil, "")
			for _, err := range []error{admission, resolution} {
				if err == nil {
					t.Fatal("client alias was not refused as a duplicate: server loaded")
				}
				if !strings.Contains(err.Error(), "duplicate JSON keys") ||
					!strings.Contains(err.Error(), fmt.Sprintf("%q", tc.first)) ||
					!strings.Contains(err.Error(), fmt.Sprintf("%q", tc.second)) {
					t.Errorf("client alias was not refused as a duplicate: %v", err)
				}
			}
		})
		t.Run("parsed_backstop/"+tc.name, func(t *testing.T) {
			def := definition(t, "mcpServers: {srv: {"+tc.fields+"}}")
			raw, err := json.Marshal(def.MCPServers)
			if err != nil {
				t.Fatal(err)
			}
			specs, err := mcpclient.ParseServers(hooks.Source{}, raw)
			if err != nil || len(specs) != 1 {
				t.Fatalf("parser did not accept the fixture: %+v, %v", specs, err)
			}
			object := def.MCPServers["srv"].(map[string]any)
			delete(object, tc.first)
			named := forbiddenClientFields(object)
			if slices.Contains(named, tc.forbidden) {
				t.Fatalf("fixture did not isolate the backstop: raw fields already refused %v", named)
			}
			var problem LoadError
			refuseParsedClientServer(specs[0], named, "mcpServers", &problem)
			if !strings.Contains(problem.Error(), "srv: "+tc.forbidden+" is not allowed") {
				t.Errorf("parsed client server was not refused: %v", problem.Parts)
			}
		})
	}
}

func TestDuplicateHookKeysRefused(t *testing.T) {
	for _, tc := range []struct{ file, manifest, hooks string }{
		{".claude-plugin/plugin.json", `{"name":"guard","hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"guard"}]}]},"Hooks":null}`, ""},
		{"hooks/hooks.json", `{"name":"guard"}`, `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"guard"}],"Hooks":null}]}}`},
	} {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, ".claude-plugin/plugin.json", tc.manifest)
			if tc.hooks != "" {
				write(t, dir, "hooks/hooks.json", tc.hooks)
			}
			_, err := LoadBundle(dir, t.TempDir())
			if err == nil {
				t.Fatal("bundle loaded with duplicate hook keys")
			}
			for _, part := range []string{tc.file, "duplicate JSON keys", `"hooks"`, `"Hooks"`} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("refusal omitted %q: %v", part, err)
				}
			}
		})
	}
}

// A hooks file or directory that links to a missing revision advertises hooks the bundle cannot
// load, so the bundle is refused rather than loaded without them.
func TestDanglingHookLinkRefused(t *testing.T) {
	for _, tc := range []struct{ name, link string }{
		{"file", "hooks/hooks.json"},
		{"directory", "hooks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, ".claude-plugin/plugin.json", `{"name":"guard"}`)
			link := filepath.Join(dir, filepath.FromSlash(tc.link))
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("missing-revision", link); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadBundle(dir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "hooks/hooks.json") {
				t.Fatalf("a bundle whose %s is a dangling link loaded: %v", tc.link, err)
			}
		})
	}
}

func TestResolveRefusesWorkspaceSources(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "work")
	inside := filepath.Join(workspace, "plugin")
	write(t, inside, ".claude-plugin/plugin.json", `{"name":"in-workspace"}`)
	config, err := CheckSource(write(t, workspace, "harness.yaml", "{}"), "")
	if err != nil {
		t.Fatal(err)
	}
	defPath := write(t, workspace, "agent.md", "---\nname: lead\nmodel: demo/model\n---\nPrompt\n")
	link := filepath.Join(base, "alias")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	def, err := agentdef.Load(defPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		def        agentdef.Definition
		cfg        Config
	}{
		{name: "configuration", path: config, cfg: Config{Path: config}},
		{name: "definition", path: defPath, def: def},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Resolve(tc.def, false, tc.cfg, nil, workspace)
			if err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("got %v; want refusal naming real path %s", err, tc.path)
			}
		})
	}
	for _, path := range []string{inside, link} {
		if _, err := CheckSource(path, workspace); err == nil || !strings.Contains(err.Error(), inside) {
			t.Fatalf("preflight of %s did not refuse its real path %s: %v", path, inside, err)
		}
	}
	b, err := LoadBundle(link, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(agentdef.Definition{}, false, Config{}, []Bundle{b}, workspace); err == nil || !strings.Contains(err.Error(), inside) {
		t.Fatalf("loaded bundle from workspace not refused by real path: %v", err)
	}
	for _, name := range []string{".claude/settings.json", ".codex/hooks.json", ".mcp.json"} {
		write(t, workspace, name, "this must not be read")
	}
	if ext, err := Resolve(agentdef.Definition{}, false, Config{}, nil, workspace); err != nil || len(ext.Hooks)+len(ext.MCPServers) != 0 {
		t.Fatalf("workspace extension files were consulted: %+v, %v", ext, err)
	}
	t.Run("workspace exists only on executor", func(t *testing.T) {
		remote := filepath.Join(base, "executor-only")
		ext, err := Resolve(def, false, Config{Path: config}, []Bundle{b}, remote)
		if err != nil || ext.Digest == "" {
			t.Fatalf("extensions outside an executor-only workspace were refused: %+v, %v", ext, err)
		}
	})
}

func TestResolveKeepsLoadedSourceProvenance(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "work")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(base, "config-revision")
	config := write(t, old, "harness.yaml", "{}")
	defPath := write(t, old, "agent.md", "---\nname: lead\nmodel: demo/model\n---\nPrompt\n")
	plugin := filepath.Join(old, "plugin")
	write(t, plugin, ".claude-plugin/plugin.json", `{"name":"pinned"}`)
	def, err := agentdef.Load(defPath)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadBundle(plugin, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, filepath.Join(base, "retired-revision")); err != nil {
		t.Fatal(err)
	}
	if ext, err := Resolve(def, false, Config{Path: config}, []Bundle{b}, workspace); err != nil || ext.Digest == "" {
		t.Fatalf("the disappearance of a loaded revision invalidated its provenance: %+v, %v", ext, err)
	}
}

func TestResolveMerge(t *testing.T) {
	dataRoot := t.TempDir()
	var c Config
	if err := yaml.Unmarshal([]byte(fmt.Sprintf(`
hooks: {PreToolUse: [{hooks: [{type: command, command: deployment}]}]}
mcp_servers: {deployment: {url: "https://example.invalid/deployment"}}
resume_after: 2m
bundles: [%q, %q]
bash_interceptor: {rules: []}`, copyFixture(t, "commands"), copyFixture(t, "full"))), &c); err != nil {
		t.Fatal(err)
	}
	if c.ResumeDelay() != 2*time.Minute || (Config{}).ResumeDelay() != time.Hour || c.BashInterceptor.Kind == 0 {
		t.Fatalf("extension settings not decoded: %+v", c)
	}
	h, servers, bundles, err := LoadConfig(c, dataRoot)
	if err != nil || len(h) != 1 || len(servers) != 1 || len(bundles) != 2 {
		t.Fatalf("deployment hooks %v, servers %v, bundles %v: %v", h, servers, bundles, err)
	}
	def := definition(t, `hooks: {PreToolUse: [{hooks: [{type: command, command: definition}]}]}
mcpServers: {definition: {url: "https://example.invalid/definition"}}
bundles: [full]`)
	resolve := func(d agentdef.Definition, bs []Bundle) Extensions {
		t.Helper()
		e, err := Resolve(d, false, c, bs, "")
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := resolve(def, bundles)
	var sources []string
	for _, spec := range e.Hooks {
		sources = append(sources, spec.Source.Kind)
	}
	if !slices.Equal(sources, []string{"deployment", "bundle", "definition"}) || e.Hooks[1].Source.Name != "full" {
		t.Fatalf("hook source order = %v, hooks = %+v", sources, e.Hooks)
	}
	if len(e.MCPServers) != 3 || len(e.Skills) != 1 || len(e.Agents) != 1 {
		t.Fatalf("selected extensions = %+v", e)
	}
	if e.Digest == "" || e.Digest != resolve(def, bundles).Digest {
		t.Fatal("digest did not stay stable for unchanged extensions")
	}
	for _, part := range []string{"hooks", "servers", "skills", "agents"} {
		t.Run(part, func(t *testing.T) {
			// Clone the loaded bundle so the two resolves do not share mutable storage.
			raw, err := json.Marshal(bundles)
			if err != nil {
				t.Fatal(err)
			}
			var changed []Bundle
			if err := json.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			switch part {
			case "hooks":
				changed[1].Hooks[0].Timeout /= 2
			case "servers":
				changed[1].MCPServers[0].Env["DATA"] = "/other"
			case "skills":
				changed[1].Skills[0].Description = "New description"
			case "agents":
				changed[1].Agents[0].Prompt = "New prompt"
			}
			if resolve(def, changed).Digest == e.Digest {
				t.Fatalf("changed %s did not change digest", part)
			}
		})
	}
	def.Bundles = nil
	if all := resolve(def, bundles); len(all.Hooks) != 4 || all.Digest == e.Digest {
		t.Fatalf("default did not load all bundles: %+v", all)
	}
	def.Bundles = []string{}
	if none := resolve(def, bundles); len(none.Hooks) != 2 || len(none.Skills) != 0 {
		t.Fatalf("explicit empty selection did not exclude bundles: %+v", none)
	}
}

func definition(t *testing.T, fm string) agentdef.Definition {
	t.Helper()
	d, err := agentdef.Parse([]byte("---\nname: lead\nmodel: demo/model\n" + fm + "\n---\nLead the session.\n"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func write(t *testing.T, root, path, contents string) string {
	t.Helper()
	path = filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func copyFixture(t *testing.T, name string) string {
	t.Helper()
	// Bazel exposes individual data files as runfile symlinks, not as an installed plugin.
	source := os.DirFS(filepath.Join(fixtures, name))
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		write(t, dir, filepath.FromSlash(path), string(body))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestClientDefinitionBundles(t *testing.T) {
	for _, selection := range []string{"[]", "[commands]"} {
		def := definition(t, "bundles: "+selection)
		if err := ValidateClientDefinition(def); err == nil || !strings.Contains(err.Error(), "bundles") {
			t.Fatalf("client selected bundles through admission: %s: %v", selection, err)
		}
		if _, err := Resolve(def, true, Config{}, nil, ""); err == nil || !strings.Contains(err.Error(), "bundles") {
			t.Fatalf("client selected bundles at resolution: %s: %v", selection, err)
		}
	}
}

func TestMCPConfigurationRefusals(t *testing.T) {
	invalid := definition(t, `mcpServers: {server: {url: "https://example.invalid/mcp", auth: none, oauth: {clientId: x}}}`)
	_, err := Resolve(invalid, false, Config{}, nil, "")
	if err == nil || !strings.Contains(err.Error(), "auth none cannot be combined with oauth") {
		t.Fatalf("conflicting OAuth settings loaded: %v", err)
	}
	def := definition(t, `mcpServers: {server: {url: "https://example.invalid/mcp", auth: session, bearerTokenFile: /key, oauth: {clientSecretFile: /other}}}`)
	err = ValidateClientDefinition(def)
	for _, field := range []string{"bearerTokenFile", "oauth.clientSecretFile", "auth"} {
		if err == nil || !strings.Contains(err.Error(), "server: "+field+" is not allowed") {
			t.Fatalf("missing client refusal for %s: %v", field, err)
		}
	}
}

func TestLoadConfigConflictingServerNames(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "alpha"), filepath.Join(dir, "beta")
	for name, path := range map[string]string{"alpha": a, "beta": b} {
		write(t, path, ".claude-plugin/plugin.json", fmt.Sprintf(`{"name":%q,"mcpServers":{"same":{"command":"true"}}}`, name))
	}
	for _, tc := range []struct {
		config Config
		want   string
	}{
		{Config{Bundles: []string{a, b}}, "bundle alpha and bundle beta"},
		{Config{Bundles: []string{a}, MCPServers: map[string]any{"same": map[string]any{"command": "true"}}}, "deployment deployment and bundle alpha"},
	} {
		_, _, _, err := LoadConfig(tc.config, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("did not find conflicting server in %s: %v", tc.want, err)
		}
	}
}

func TestBundlePartsAreNamed(t *testing.T) {
	for _, part := range []struct{ label, manifest string }{
		{"agents", `,"agents":"./custom-agents"`},
		{"skills", `,"skills":"./custom-skills"`},
		{"workflows", `,"workflows":"./workflows"`},
		{"experimental.monitors", `,"experimental":{"monitors":[]}`},
		{"outputStyles", `,"outputStyles":[]`},
		{"lspServers", `,"lspServers":{}`},
		{"monitors", `,"monitors":[]`},
	} {
		t.Run(part.label, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, ".claude-plugin/plugin.json", `{"name":"fixture"`+part.manifest+`}`)
			b, err := LoadBundle(dir, t.TempDir())
			if err != nil || !slices.Contains(b.Skipped, part.label) {
				t.Fatalf("want %s skipped; got %+v, %v", part.label, b.Skipped, err)
			}
		})
	}
	for _, field := range []string{"hooks", "mcpServers"} {
		dir := t.TempDir()
		write(t, dir, ".claude-plugin/plugin.json", fmt.Sprintf(`{"name":"fixture",%q:[]}`, field))
		if _, err := LoadBundle(dir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "plugin.json."+field) {
			t.Errorf("array form of %s was not refused and named: %v", field, err)
		}
	}
	dir := t.TempDir()
	write(t, dir, ".claude-plugin/plugin.json", `{"name":"fixture"}`)
	write(t, dir, "hooks/hooks.json", `{"hooks":{},"PreToolUse":[]}`)
	if _, err := LoadBundle(dir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "hooks/hooks.json: event PreToolUse") {
		t.Fatalf("unwrapped event was not refused and named: %v", err)
	}
}

func TestBundleAgentMayInheritModels(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".claude-plugin/plugin.json", `{"name":"fixture","hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"true"}]}]},"mcpServers":{"srv":{"command":"true"}}}`)
	write(t, dir, "agents/child.md", "---\nname: child\n---\nChild prompt.\n")
	b, err := LoadBundle(dir, t.TempDir())
	if err != nil || len(b.Hooks) != 1 || len(b.MCPServers) != 1 || len(b.Agents) != 1 || b.Agents[0].Name != "fixture:child" || len(b.Agents[0].Models) != 0 {
		t.Fatalf("want a model-less agent alongside its bundle hooks and server: %+v, %v", b, err)
	}
}

func TestUnscopedPluginVariables(t *testing.T) {
	for _, prefix := range []string{"CLAUDE_PLUGIN_", "PLUGIN_"} {
		for _, suffix := range []string{"ROOT", "DATA"} {
			for _, variable := range []string{"$" + prefix + suffix, "${" + prefix + suffix + "}", "${" + prefix + suffix + "%/}", "${" + prefix + suffix + ":-x}"} {
				def := definition(t, fmt.Sprintf(`hooks: {PreToolUse: [{hooks: [{type: command, command: %q, args: [%q]}]}]}`, variable, variable))
				_, err := Resolve(def, false, Config{}, nil, "")
				if err == nil || !strings.Contains(err.Error(), "command: unsupported placeholder "+variable) ||
					!strings.Contains(err.Error(), "args[0]: unsupported placeholder "+variable) {
					t.Errorf("want both references to %s refused: %v", variable, err)
				}
			}
		}
	}
}

func TestServerMapKeysAreCaseSensitive(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		_, servers, _, err := LoadConfig(Config{MCPServers: map[string]any{
			"srv": map[string]any{"command": "server", "env": map[string]any{"PATH": "/bin", "Path": "/x"}},
		}}, t.TempDir())
		if err != nil || len(servers) != 1 || servers[0].Env["PATH"] != "/bin" || servers[0].Env["Path"] != "/x" {
			t.Fatalf("distinct environment keys did not load: %+v, %v", servers, err)
		}
	})
	t.Run("server names", func(t *testing.T) {
		_, servers, _, err := LoadConfig(Config{MCPServers: map[string]any{
			"srv": map[string]any{"command": "one"}, "SRV": map[string]any{"command": "two"},
		}}, t.TempDir())
		if err != nil || len(servers) != 2 || servers[0].Name != "SRV" || servers[1].Name != "srv" {
			t.Fatalf("distinct server names did not load: %+v, %v", servers, err)
		}
	})
	t.Run("headers", func(t *testing.T) {
		_, _, _, err := LoadConfig(Config{MCPServers: map[string]any{
			"srv": map[string]any{"url": "https://example.invalid", "headers": map[string]any{"X-Fixture": "one", "x-fixture": "two"}},
		}}, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), `"X-Fixture" and "x-fixture"`) {
			t.Fatalf("case aliases of an HTTP header were not refused: %v", err)
		}
	})
}

func TestResumeAfterRequiresPositiveDuration(t *testing.T) {
	for _, value := range []string{"0", "0s", "-1s"} {
		var c Config
		if err := yaml.Unmarshal([]byte("resume_after: "+value), &c); err == nil || !strings.Contains(err.Error(), "harness.extensions.resume_after") {
			t.Errorf("resume_after %q was not refused by name: %v", value, err)
		}
	}
	var c Config
	if err := yaml.Unmarshal([]byte("{}"), &c); err != nil || c.ResumeDelay() != time.Hour {
		t.Fatalf("omitted resume_after = %s, %v; want one hour", c.ResumeDelay(), err)
	}
}

func TestPreparedConfigRefusesEditedSources(t *testing.T) {
	for _, field := range []string{"hooks", "mcp_servers"} {
		t.Run(field, func(t *testing.T) {
			cfg, bundles, err := Prepare(Config{}, t.TempDir(), "")
			if err != nil {
				t.Fatal(err)
			}
			if field == "hooks" {
				cfg.Hooks = definition(t, `hooks: {PreToolUse: [{hooks: [{type: command, command: 'true'}]}]}`).Hooks
			} else {
				cfg.MCPServers = map[string]any{"server": map[string]any{"command": "true"}}
			}
			if _, err := Resolve(agentdef.Definition{}, false, cfg, bundles, ""); err == nil || !strings.Contains(err.Error(), "harness.extensions."+field) {
				t.Fatalf("prepared edit was silently ignored: %v", err)
			}
		})
	}
}

func TestAbsentFieldDoesNotUseEmptyKey(t *testing.T) {
	if got := fieldValue(map[string]any{"": "unexpected"}, "auth"); got != nil {
		t.Fatalf("absent auth returned %v; want nil", got)
	}
}

func TestMCPWrapperRefusesUnknownTopLevelKeys(t *testing.T) {
	for _, file := range []string{".mcp.json", "servers/custom.json"} {
		for _, tc := range []struct{ name, body, key string }{
			{"case alias", `{"mcpServers":{"kept":{"command":"one"}},"McpServers":{"lost":{"command":"two"}}}`, "McpServers"},
			{"unrelated field", `{"mcpServers":{"kept":{"command":"one"}},"extra":1}`, "extra"},
			{"bare map", `{"kept":{"command":"one"},"McpServers":{"command":"two"}}`, ""},
		} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				write(t, dir, ".claude-plugin/plugin.json", fmt.Sprintf(`{"name":"fixture","mcpServers":%q}`, file))
				write(t, dir, file, tc.body)
				b, err := LoadBundle(dir, t.TempDir())
				if tc.key == "" {
					if err != nil || len(b.MCPServers) != 2 || b.MCPServers[0].Name != "McpServers" || b.MCPServers[1].Name != "kept" {
						t.Fatalf("bare server map did not load: %+v, %v", b.MCPServers, err)
					}
					return
				}
				var refusal *LoadError
				if !errors.As(err, &refusal) {
					t.Fatalf("bundle loaded while ignoring MCP wrapper keys: %v", err)
				}
				if want := fmt.Sprintf("%s: unexpected top-level key %q; server names belong inside mcpServers", file, tc.key); !slices.Contains(refusal.Parts, want) {
					t.Errorf("refusal omitted wrapper key %q: %v", tc.key, refusal.Parts)
				}
			})
		}
	}
}
