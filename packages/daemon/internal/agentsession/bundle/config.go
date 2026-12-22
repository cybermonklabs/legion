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
	"unicode"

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
	ResumeAfter     ResumeInterval `yaml:"resume_after"`
	BashInterceptor yaml.Node      `yaml:"bash_interceptor"`
	prepared        *preparedDeployment
}

type preparedDeployment struct {
	hooksJSON, serversJSON json.RawMessage
	hooks                  []hooks.Spec
	servers                []mcpclient.ServerSpec
}

// ResumeInterval is the configured idle interval. YAML must name a positive duration.
type ResumeInterval time.Duration

func (r *ResumeInterval) UnmarshalYAML(node *yaml.Node) error {
	delay, err := time.ParseDuration(node.Value)
	if err != nil || delay <= 0 {
		return errors.New("harness.extensions.resume_after: expected a positive duration")
	}
	*r = ResumeInterval(delay)
	return nil
}

// ResumeDelay is the idle interval that makes the next turn run SessionStart's resume hooks.
func (c Config) ResumeDelay() time.Duration {
	if c.ResumeAfter == 0 {
		return time.Hour
	}
	return time.Duration(c.ResumeAfter)
}

// LoadConfig loads the extension sources the deployment names. Resolve checks them against each
// session's workspace, then selects the bundles that its root definition permits.
func LoadConfig(c Config, dataRoot string) ([]hooks.Spec, []mcpclient.ServerSpec, []Bundle, error) {
	p, bundles, err := loadConfig(c, dataRoot, "")
	return p.hooks, p.servers, bundles, err
}

// Prepare loads a deployment once for callers that will resolve sessions from it.
// Resolve refuses edits to the hook or server configuration in its snapshot.
func Prepare(c Config, dataRoot, workspace string) (Config, []Bundle, error) {
	p, bundles, err := loadConfig(c, dataRoot, workspace)
	if err != nil {
		return Config{}, nil, err
	}
	c.prepared = &p
	return c, bundles, nil
}

func loadConfig(c Config, dataRoot, workspace string) (preparedDeployment, []Bundle, error) {
	p, problem := deploymentSnapshot(c)
	bundles := loadBundles(c.Bundles, dataRoot, workspace, problem)
	if _, err := indexBundleNames(bundles); err != nil {
		problem.add("harness.extensions.bundles", err.Error())
	}
	servers := slices.Clone(p.servers)
	for _, b := range bundles {
		servers = append(servers, b.MCPServers...)
	}
	if err := checkServerNames(servers); err != nil {
		problem.add("harness.extensions.mcp_servers", err.Error())
	}
	if len(problem.Parts) != 0 {
		return preparedDeployment{}, nil, problem
	}
	return p, bundles, nil
}

func loadBundles(paths []string, dataRoot, workspace string, problem *LoadError) []Bundle {
	var bundles []Bundle
	for _, dir := range paths {
		if !filepath.IsAbs(dir) {
			problem.add("harness.extensions.bundles", fmt.Sprintf("%q is not an absolute path", dir))
			continue
		}
		if workspace != "" {
			path, err := CheckSource(dir, workspace)
			if err != nil {
				problem.add("harness.extensions.bundles", err.Error())
				continue
			}
			dir = path
		}
		b, err := LoadBundle(dir, dataRoot)
		if err != nil {
			collectBundleError(problem, err)
			continue
		}
		bundles = append(bundles, b)
	}
	return bundles
}

func deployment(c Config) ([]hooks.Spec, []mcpclient.ServerSpec, *LoadError) {
	p, problem := deploymentSnapshot(c)
	return p.hooks[:len(p.hooks):len(p.hooks)], p.servers[:len(p.servers):len(p.servers)], problem
}

func deploymentSnapshot(c Config) (preparedDeployment, *LoadError) {
	path := c.Path
	if path == "" {
		path = "deployment configuration"
	}
	problem := &LoadError{Path: path}
	if c.ResumeAfter < 0 {
		problem.add("harness.extensions.resume_after", "expected a positive duration")
	}
	const hooksField = "harness.extensions.hooks"
	const serversField = "harness.extensions.mcp_servers"
	p := preparedDeployment{
		hooksJSON:   jsonObject(c.Hooks, hooksField, problem),
		serversJSON: jsonObject(c.MCPServers, serversField, problem),
	}
	if cached := c.prepared; cached != nil {
		if !bytes.Equal(p.hooksJSON, cached.hooksJSON) {
			problem.add(hooksField, "changed after Prepare")
		}
		if !bytes.Equal(p.serversJSON, cached.serversJSON) {
			problem.add(serversField, "changed after Prepare")
		}
		return *cached, problem
	}
	src := hooks.Source{Kind: hooks.SourceDeployment, Name: hooks.SourceDeployment}
	p.hooks = parseHooks(src, hooksField, p.hooksJSON, problem)
	p.servers = parseServers(src, serversField, p.serversJSON, false, problem)
	return p, problem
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
	if !validateJSONKeys(raw, where, jsonHookEvents, problem) {
		return nil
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
	if src.Kind == hooks.SourceBundle {
		// Parse before substitution so the ID does not depend on the installation path.
		rep := replacePluginPaths(src)
		for i := range specs {
			s := &specs[i]
			s.Command = rep.Replace(s.Command)
			for j := range s.Args {
				s.Args[j] = rep.Replace(s.Args[j])
			}
		}
	} else {
		for _, s := range specs {
			at := fmt.Sprintf("%s hook %s", s.Event, s.ID)
			refuseHookPluginPath(s.Command, at+" command", where, problem)
			for i, arg := range s.Args {
				refuseHookPluginPath(arg, fmt.Sprintf("%s args[%d]", at, i), where, problem)
			}
		}
	}
	return specs
}

var hookPluginPlaceholder = regexp.MustCompile(`\$\{(?:CLAUDE_)?PLUGIN_(?:ROOT|DATA)\b[^}]*\}|\$(?:CLAUDE_)?PLUGIN_(?:ROOT|DATA)\b`)

func refuseHookPluginPath(s, field, where string, problem *LoadError) {
	for _, key := range hookPluginPlaceholder.FindAllString(s, -1) {
		problem.add(where, fmt.Sprintf("%s: unsupported placeholder %s outside a bundle", field, key))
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
	if !validateJSONKeys(raw, where, jsonServerNames, problem) {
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
	var rawRefusals map[string][]string
	if clientSupplied {
		rawRefusals = make(map[string][]string, len(object))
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
		if clientSupplied {
			rawRefusals[name] = forbiddenClientFields(server)
			for _, field := range rawRefusals[name] {
				refuseClientServerField(problem, where, name, field)
			}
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
			refuseParsedClientServer(s, rawRefusals[s.Name], where, problem)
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

func forbiddenClientFields(raw map[string]any) []string {
	var fields []string
	auth, _ := fieldValue(raw, "auth").(string)
	transport, _ := fieldValue(raw, "type").(string)
	command, _ := fieldValue(raw, "command").(string)
	if transport == mcpclient.TypeStdio || (transport == "" && command != "") {
		if command != "" {
			fields = append(fields, "stdio command")
		}
		if transport == mcpclient.TypeStdio {
			fields = append(fields, "stdio type")
		}
	}
	if hasField(raw, "bearerTokenFile") {
		fields = append(fields, "bearerTokenFile")
	}
	oauth, _ := fieldValue(raw, "oauth").(map[string]any)
	if hasField(oauth, "clientSecretFile") {
		fields = append(fields, "oauth.clientSecretFile")
	}
	if (auth != "" && auth != "none") || (auth == "" && oauth != nil) {
		fields = append(fields, "auth")
	}
	return fields
}

func fieldValue(m map[string]any, name string) any {
	for key, value := range m {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return nil
}

func hasField(m map[string]any, name string) bool {
	for k := range m {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func refuseClientServerField(problem *LoadError, where, name, field string) {
	problem.add(where, name+": "+field+" is not allowed in a client definition")
}

func refuseParsedClientServer(s mcpclient.ServerSpec, named []string, where string, problem *LoadError) {
	refuse := func(field string) {
		if !slices.Contains(named, field) {
			refuseClientServerField(problem, where, s.Name, field)
		}
	}
	if s.Type == mcpclient.TypeStdio {
		if s.Command != "" {
			refuse("stdio command")
		} else {
			refuse("stdio type")
		}
	}
	if s.Auth != mcpclient.AuthNone {
		refuse("auth")
	}
	if s.BearerTokenFile != "" {
		refuse("bearerTokenFile")
	}
	if s.OAuth != nil && s.OAuth.ClientSecretFile != "" {
		refuse("oauth.clientSecretFile")
	}
}

type jsonKeyShape uint8

const (
	jsonExact jsonKeyShape = iota
	jsonManifest
	jsonHookEvents
	jsonMatcherGroups
	jsonMatcherGroup
	jsonHookHandlers
	jsonHookHandler
	jsonServerNames
	jsonServer
	jsonOAuth
	jsonHeaders
)

func (shape jsonKeyShape) foldKeys() bool {
	switch shape {
	case jsonManifest, jsonMatcherGroup, jsonHookHandler, jsonServer, jsonOAuth, jsonHeaders:
		return true
	default:
		return false
	}
}

func (shape jsonKeyShape) member(key string) jsonKeyShape {
	switch shape {
	case jsonManifest:
		switch key {
		case "HOOKS":
			return jsonHookEvents
		case "MCPSERVERS":
			return jsonServerNames
		}
	case jsonHookEvents:
		return jsonMatcherGroups
	case jsonMatcherGroup:
		if key == "HOOKS" {
			return jsonHookHandlers
		}
	case jsonServerNames:
		return jsonServer
	case jsonServer:
		switch key {
		case "OAUTH":
			return jsonOAuth
		case "HEADERS":
			return jsonHeaders
		}
	}
	return jsonExact
}

func validateJSONKeys(raw []byte, where string, shape jsonKeyShape, problem *LoadError) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := scanJSONKeys(decoder, shape); err != nil {
		problem.add(where, err.Error())
		return false
	}
	return true
}

// encoding/json folds field names when decoding structs, so two spellings can
// turn a real command into an apparent null, or discard an entire hook list.
func scanJSONKeys(decoder *json.Decoder, shape jsonKeyShape) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]string)
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key := token.(string)
			folded := key
			if shape.foldKeys() {
				folded = strings.Map(func(r rune) rune {
					for {
						next := unicode.SimpleFold(r)
						if next <= r {
							return next
						}
						r = next
					}
				}, key)
			}
			if first, exists := seen[folded]; exists {
				return fmt.Errorf("duplicate JSON keys %q and %q", first, key)
			}
			seen[folded] = key
			if err := scanJSONKeys(decoder, shape.member(folded)); err != nil {
				return err
			}
		}
	case json.Delim('['):
		element := jsonExact
		switch shape {
		case jsonMatcherGroups:
			element = jsonMatcherGroup
		case jsonHookHandlers:
			element = jsonHookHandler
		}
		for decoder.More() {
			if err := scanJSONKeys(decoder, element); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}
