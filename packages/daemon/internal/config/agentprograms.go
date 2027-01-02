package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const agentProgramsKey = "agent_programs"

// AgentProgram is a program of agent_programs. File is the path of its file, and Lacks names what an agent role needs
// of its program and that file does not give.
type AgentProgram struct {
	runtime.ProgramFile
	File  string
	Lacks []string
}

type programFile struct {
	Command      []string            `yaml:"command"`
	Environment  map[string]string   `yaml:"environment"`
	Capabilities programCapabilities `yaml:"capabilities"`
}

type programCapabilities struct {
	LoadsSession bool   `yaml:"session/load"`
	RoleText     string `yaml:"role-text"`
	Skills       string `yaml:"skills"`
}

func readAgentPrograms(value *yaml.Node, key string) (map[runtime.Backend]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of a program's name to the path of its file, e.g. {helper: /etc/legion/helper.yaml}", key)
	}
	files := map[runtime.Backend]string{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, fileNode := value.Content[i], value.Content[i+1]
		if !keyShape(nameNode.Value) {
			return nil, errors.New(unknownKeyAt(nameNode, key))
		}
		name := runtime.Backend(nameNode.Value)
		if _, own := runtime.Backends[name]; own {
			return nil, fmt.Errorf("%s names %s, which is Legion's own and takes no file", key, name)
		}
		if _, twice := files[name]; twice {
			return nil, fmt.Errorf("%s names %s twice", key, name)
		}
		var file string
		if fileNode.Kind != yaml.ScalarNode || fileNode.Tag != "!!str" || fileNode.Decode(&file) != nil || file == "" {
			return nil, fmt.Errorf("%s.%s must be the path of the program's file", key, name)
		}
		files[name] = file
	}
	return files, nil
}

func resolveAgentPrograms(files map[runtime.Backend]string, configDir string) (map[runtime.Backend]AgentProgram, error) {
	if len(files) == 0 {
		return nil, nil
	}
	programs := make(map[runtime.Backend]AgentProgram, len(files))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		program, err := readProgramFile(underConfig(files[name], configDir))
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", agentProgramsKey, name, err)
		}
		programs[name] = program
	}
	return programs, nil
}

func readProgramFile(path string) (AgentProgram, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return AgentProgram{}, err
	}
	refuse := func(format string, args ...any) (AgentProgram, error) {
		return AgentProgram{}, fmt.Errorf("the file %s "+format, append([]any{path}, args...)...)
	}
	var file programFile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return refuse("is wrong: %w", err)
	}
	switch {
	case len(file.Command) == 0:
		return refuse("names no command")
	case !filepath.IsAbs(file.Command[0]):
		return refuse("starts its command with %q, which is no absolute path", file.Command[0])
	}
	for _, name := range slices.Sorted(maps.Keys(file.Environment)) {
		switch {
		case !runtime.IsEnvName(name):
			return refuse("names %q under environment, which no variable can be called", name)
		case runtime.HoldsSecretValue(name):
			return refuse("sets %s, a credential-shaped variable: name the key in provider_keys instead", name)
		}
	}
	can := file.Capabilities
	switch {
	case can.RoleText != "" && !runtime.IsEnvName(can.RoleText):
		return refuse("names %q as role-text, which no variable can be called", can.RoleText)
	case runtime.HoldsSecretValue(can.RoleText):
		return refuse("names %s as role-text, a credential-shaped variable", can.RoleText)
	case can.Skills != "" && !becomesPath(can.Skills, file.Environment):
		return refuse("names %q as skills: it must be an absolute path, or begin with $HOME, an XDG directory such as $XDG_STATE_HOME, or a variable of environment that does", can.Skills)
	}
	program := AgentProgram{File: path, ProgramFile: runtime.ProgramFile{
		Command: file.Command,
		Launch:  shimwire.LauncherProgramFile{Environment: file.Environment, RoleText: can.RoleText, Skills: can.Skills},
	}}
	for _, needed := range []struct {
		name  string
		given bool
	}{
		{"session/load", can.LoadsSession},
		{"role-text", can.RoleText != ""},
		{"skills", can.Skills != ""},
	} {
		if !needed.given {
			program.Lacks = append(program.Lacks, needed.name)
		}
	}
	return program, nil
}

func becomesPath(value string, environment map[string]string) bool {
	role := func(name string) string {
		switch name {
		case "$":
			return name
		case "HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME":
			return "/"
		}
		return "?"
	}
	return filepath.IsAbs(os.Expand(value, func(name string) string {
		if own, set := environment[name]; set {
			return os.Expand(own, role)
		}
		return role(name)
	}))
}

func checkAgentPrograms(cfg Config) error {
	for _, role := range slices.Sorted(maps.Keys(cfg.WorkerBackends)) {
		name := cfg.WorkerBackends[role]
		if _, own := runtime.Backends[name]; own {
			continue
		}
		field := "worker_backends." + string(role)
		program, named := cfg.AgentPrograms[name]
		switch {
		case !named:
			return fmt.Errorf("%s must be one of %s, or a program that %s names (got %q)",
				field, strings.Join(runtime.BackendNames(), ", "), agentProgramsKey, name)
		case len(program.Lacks) > 0:
			return fmt.Errorf("%s is %s, and the %s needs of its program what the file %s does not give under capabilities: %s",
				field, name, role, program.File, strings.Join(program.Lacks, ", "))
		case !cfg.ACPRole(role):
			return fmt.Errorf("%s is %s, which only the launcher of a pod starts: name %s in %s", field, name, role, acpRolesKey)
		case cfg.Runtime.Kubernetes == nil:
			return fmt.Errorf("%s is %s, which needs runtime.kubernetes: under %s nothing brings it its messages", field, name, cfg.Runtime.Name)
		case cfg.Runtime.Kubernetes.Pod.Env["NATS_AUTH"] != "broker":
			return fmt.Errorf("%s is %s: only Envoy's own program brings it its messages, and it needs runtime.kubernetes.pod.env.NATS_AUTH: broker", field, name)
		}
	}
	return nil
}
