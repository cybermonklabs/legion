package actorstart

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

const (
	ompConfigDir = ".omp"
	ompProfile   = "legion"
)

// OMPAgentDir is Oh My Pi's agent directory, $HOME/$PI_CONFIG_DIR/profiles/$OMP_PROFILE/agent, under
// the variables each Oh My Pi start sets itself (ompPlacement), which are the worker image's
// (docker/worker.Dockerfile): a pod mounts the operator's models.yml there. Each role of an actor has
// a home of its own over the image's (launcher role-init).
const OMPAgentDir = launcher.Home + "/" + ompConfigDir + "/profiles/" + ompProfile + "/agent"

// ompPlacing are the variables that decide Oh My Pi's agent directory. An Oh My Pi start sets them
// itself, whatever the image, the operator or the spec says, so that Oh My Pi reads its models.yml
// where the start installs it (ompdirs.AgentDir): HOME, PI_CONFIG_DIR and OMP_PROFILE, which wins
// over the legacy PI_PROFILE; the start drops PI_PROFILE and OMP_CONFIG_ROOT, which would move the
// whole config root. A spec may set none of them.
var ompPlacing = []string{"HOME", "PI_CONFIG_DIR", "OMP_PROFILE", "PI_PROFILE", ompdirs.ConfigRootVariable}

// ompPlacement is what an Oh My Pi start sets of ompPlacing.
func ompPlacement() []string {
	return []string{"HOME=" + launcher.Home, "PI_CONFIG_DIR=" + ompConfigDir, "OMP_PROFILE=" + ompProfile}
}

// OMPModelsFile is where Oh My Pi reads its model routes: models.yml in its agent directory. No flag
// or variable names another file for it.
const OMPModelsFile = OMPAgentDir + "/models.yml"

const (
	// ompModelsStartFile is the generation's file of a start's model routes, which the start copies
	// to OMPModelsFile before Oh My Pi starts.
	ompModelsStartFile = "omp-models.yml"
	ompModelsStaged    = OMPAgentDir + "/.models.yml.legion"
	ompModelsStartName = "legion-omp-models"
	ompModelsHeader    = "# Legion writes this file at each Oh My Pi start in an actor, from runtime.actors.model_routes_file;\n" +
		"# a change made here is lost at the next start.\n"
)

// OMPModels is the operator's Oh My Pi model-routes file (config runtime.actors.model_routes_file),
// as ParseOMPModels read and checked it. Its zero value holds none, and a start with none writes no
// models.yml.
type OMPModels struct {
	document map[string]any
}

// ParseOMPModels reads an operator's Oh My Pi model-routes file for the Oh My Pi roles of actors.
// It must be a YAML mapping whose top-level providers mapping names at least one provider, each a
// mapping with string keys that names its baseUrl; and each baseUrl of a provider, of one of its
// models or of one of its model overrides must be an https URL at the host and port of gateway, the
// model gateway's origin (runtime.actors.egress.model_gateway): an actor's egress passes no other
// model host, so a call to another would fail.
func ParseOMPModels(data []byte, gateway string) (OMPModels, error) {
	want, err := url.Parse(gateway)
	if err != nil || want.Scheme != "https" || want.Hostname() == "" {
		return OMPModels{}, fmt.Errorf("the model gateway %q is not an https origin", gateway)
	}
	var document map[string]any
	if err := yaml.Unmarshal(data, &document); err != nil {
		return OMPModels{}, fmt.Errorf("it is not an Oh My Pi model-routes file: %s", yamlerr.Reason(err))
	}
	providers, ok := document["providers"].(map[string]any)
	if !ok || len(providers) == 0 {
		return OMPModels{}, errors.New("it has no top-level providers mapping that names a provider, which is where an Oh My Pi model-routes file names each provider")
	}
	for _, name := range slices.Sorted(maps.Keys(providers)) {
		provider, ok := providers[name].(map[string]any)
		if !ok {
			return OMPModels{}, fmt.Errorf("its provider %s is not a mapping with string keys", name)
		}
		if _, named := provider["baseUrl"]; !named {
			return OMPModels{}, fmt.Errorf("its provider %s names no baseUrl, so Oh My Pi would call the provider's own API, which an actor's egress does not pass: name the model gateway %s", name, gateway)
		}
		if err := gatewayOnly(provider, name, endpointOf(want)); err != nil {
			return OMPModels{}, err
		}
	}
	return OMPModels{document: document}, nil
}

// StartFile is the models.yml of one Oh My Pi start: the operator's file, every key kept, with
// apiKey the key of each provider and of each model that names one, the key too for each header
// whose value was the provider's or the model's apiKey, and headers set over each provider's headers
// and over the headers of each model that names some, replacing a header of the same name in any
// case. key is an Oh My Pi config value, such as `!` and a command.
func (m OMPModels) StartFile(key string, headers map[string]string) (string, error) {
	if m.document == nil {
		return "", errors.New("it holds no model routes")
	}
	document, _ := cloneYAML(m.document).(map[string]any)
	providers, _ := document["providers"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(providers)) {
		provider, _ := providers[name].(map[string]any)
		original, _ := provider["apiKey"].(string)
		provider["apiKey"] = key
		if err := setHeaders(provider, []string{original}, key, headers, true); err != nil {
			return "", fmt.Errorf("its provider %s: %w", name, err)
		}
		models, err := providerModels(provider, name)
		if err != nil {
			return "", err
		}
		for _, model := range models {
			own, named := model.fields["apiKey"].(string)
			if named {
				model.fields["apiKey"] = key
			}
			if err := setHeaders(model.fields, []string{original, own}, key, headers, false); err != nil {
				return "", fmt.Errorf("its provider %s %s: %w", name, model.name, err)
			}
		}
	}
	encoded, err := yaml.Marshal(document)
	if err != nil {
		return "", fmt.Errorf("write its model routes: %w", err)
	}
	return ompModelsHeader + string(encoded), nil
}

// withOMPModels writes the start's models.yml as a generation's file, with the model-gateway token
// command as each provider's key and the start's own headers, and puts its install before agent,
// Oh My Pi's argv.
func (s *start) withOMPModels(agent []string) ([]string, error) {
	key, err := ompModelKey(s.in.ModelToken)
	if err != nil {
		return nil, fmt.Errorf("its Oh My Pi model routes: %w", err)
	}
	models, err := s.in.OMPModels.StartFile(key, s.ompModelHeaders())
	if err != nil {
		return nil, fmt.Errorf("its Oh My Pi model routes: %w", err)
	}
	s.files[ompModelsStartFile] = models
	s.ompExecutable = agent[0]
	return ompModelsArgv(s.dir+"/"+ompModelsStartFile, agent), nil
}

// ompModelHeaders are the request headers of the start's own, which its models.yml sets over each
// provider's headers and over the headers of each model that names some, replacing a header of the
// same name in any case: runtime.SpendTagsHeader with runtime.SpendTags of the role's LEGION_ISSUE,
// as Claude Code and Codex send it, and none where that is empty, as for the controller.
func (s *start) ompModelHeaders() map[string]string {
	tags := runtime.SpendTags(shimwire.EnvValue(s.env, "LEGION_ISSUE"))
	if tags == "" {
		return nil
	}
	return map[string]string{runtime.SpendTagsHeader: tags}
}

// ompModelKey is the Oh My Pi config value that runs the model-gateway token command: `!` and the
// command, each word quoted for the shell Oh My Pi runs it with.
func ompModelKey(token ModelToken) (string, error) {
	auth, err := ModelTokenAuth(token)
	if err != nil {
		return "", err
	}
	words := make([]string, 0, 1+len(auth.Args))
	for _, word := range append([]string{auth.Command}, auth.Args...) {
		words = append(words, shellprefix.Literal(word))
	}
	return "!" + strings.Join(words, " "), nil
}

// ompModelsArgv is agent, Oh My Pi's argv, behind the install of the generation's models.yml: sh
// copies the file beside OMPModelsFile, renames the copy over it, and execs Oh My Pi, which so
// becomes the process the start runs, in the old way or as the agent program. The script names the
// file itself, so that the install adds no argument that names a file of the start: a launcher that
// runs an agent program looks for each absolute argument in its image before it writes the start's
// files (launcher agentFilesOfTheImage).
func ompModelsArgv(file string, agent []string) []string {
	script := "set -eu\n" +
		"mkdir -p -- " + shellprefix.Literal(OMPAgentDir) + "\n" +
		"rm -f -- " + shellprefix.Literal(ompModelsStaged) + "\n" +
		"cp -- " + shellprefix.Literal(file) + " " + shellprefix.Literal(ompModelsStaged) + "\n" +
		"mv -f -- " + shellprefix.Literal(ompModelsStaged) + " " + shellprefix.Literal(OMPModelsFile) + "\n" +
		"exec \"$@\"\n"
	return append([]string{"/bin/sh", "-c", script, ompModelsStartName}, agent...)
}

type namedModel struct {
	name   string
	fields map[string]any
}

// providerModels are the provider's models and model overrides, each a mapping with string keys.
func providerModels(provider map[string]any, name string) ([]namedModel, error) {
	var models []namedModel
	if raw := provider["models"]; raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("the models of its provider %s are not a list", name)
		}
		for index, entry := range list {
			fields, ok := entry.(map[string]any)
			id, _ := fields["id"].(string)
			label := "model " + cmp.Or(id, strconv.Itoa(index+1))
			if !ok {
				return nil, fmt.Errorf("its provider %s %s is not a mapping with string keys", name, label)
			}
			models = append(models, namedModel{name: label, fields: fields})
		}
	}
	if raw := provider["modelOverrides"]; raw != nil {
		overrides, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("the model overrides of its provider %s are not a mapping with string keys", name)
		}
		for _, id := range slices.Sorted(maps.Keys(overrides)) {
			fields, ok := overrides[id].(map[string]any)
			if overrides[id] != nil && !ok {
				return nil, fmt.Errorf("its provider %s model override %s is not a mapping with string keys", name, id)
			}
			if fields != nil {
				models = append(models, namedModel{name: "model override " + id, fields: fields})
			}
		}
	}
	return models, nil
}

// gatewayOnly refuses a baseUrl of the provider, of one of its models or of one of its model
// overrides that is not an https URL at gateway, a host and port.
func gatewayOnly(provider map[string]any, name, gateway string) error {
	check := func(fields map[string]any, where string) error {
		raw, named := fields["baseUrl"]
		if !named {
			return nil
		}
		value, _ := raw.(string)
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || endpointOf(u) != gateway {
			return fmt.Errorf("the baseUrl %q of its %s is not an https URL at the model gateway %s, the one model host an actor's egress passes", value, where, gateway)
		}
		return nil
	}
	if err := check(provider, "provider "+name); err != nil {
		return err
	}
	models, err := providerModels(provider, name)
	if err != nil {
		return err
	}
	for _, model := range models {
		if err := check(model.fields, "provider "+name+" "+model.name); err != nil {
			return err
		}
	}
	return nil
}

// endpointOf is the URL's host, in lowercase, and its port: 443 where it names none.
func endpointOf(u *url.URL) string {
	return net.JoinHostPort(strings.ToLower(u.Hostname()), cmp.Or(u.Port(), "443"))
}

// setHeaders gives each header of fields but runtime.SpendTagsHeader whose value is one of originals
// the value key, and sets own over the headers, removing a header of the same name in any case. It
// makes the headers only where create is true and own names one.
func setHeaders(fields map[string]any, originals []string, key string, own map[string]string, create bool) error {
	raw := fields["headers"]
	headers, ok := raw.(map[string]any)
	switch {
	case raw != nil && !ok:
		return errors.New("its headers are not a mapping with string keys")
	case headers == nil && (!create || len(own) == 0):
		return nil
	case headers == nil:
		headers = map[string]any{}
		fields["headers"] = headers
	}
	for name, value := range headers {
		if text, _ := value.(string); text != "" && slices.Contains(originals, text) && !strings.EqualFold(name, runtime.SpendTagsHeader) {
			headers[name] = key
		}
	}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		for existing := range headers {
			if strings.EqualFold(existing, name) {
				delete(headers, existing)
			}
		}
		headers[name] = own[name]
	}
	return nil
}

// cloneYAML copies a value yaml.v3 decoded, so that a start's changes reach no other start.
func cloneYAML(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = cloneYAML(item)
		}
		return out
	case map[any]any:
		out := make(map[any]any, len(v))
		for key, item := range v {
			out[key] = cloneYAML(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = cloneYAML(item)
		}
		return out
	default:
		return v
	}
}
