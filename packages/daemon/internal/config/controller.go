package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

const ControllerConfigExample = "deploy/kubernetes/daemon/controller.yaml.example"

var controllerKeys = []string{
	"project", "daemon_url", "operator_token_file", "envoy_url", "envoy_token_file", "nats_urls",
	"nats_nkey_seed_file", "dispatch_url", "dispatch_token_file", "dispatch_token_broker",
	"instructions", "backend", "omp_invocation", "omp_launch_prefix", "state_dir",
}

type ControllerConfig struct {
	Project              string
	DaemonURL            string
	OperatorTokenFile    string
	EnvoyURL             string
	EnvoyTokenFile       string
	NatsURLs             []string
	NatsNkeySeedFile     string
	DispatchURL          string
	DispatchTokenFile    string
	DispatchTokenBroker  bool
	InstructionsPath     string
	instructionsUnshaped bool
	OmpInvocation        string
	OmpLaunchPrefix      []string
	Backend              runtime.Backend
	StateDir             string
}

func LoadController(path, daemonURL string) (ControllerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ControllerConfig{}, fmt.Errorf("controller configuration %s could not be read: %w", path, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return ControllerConfig{}, fmt.Errorf("Invalid controller configuration: %s", yamlerr.Reason(err))
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return ControllerConfig{}, errors.New("controller.yaml must be a mapping")
	}
	root := document.Content[0]
	values := map[string]*yaml.Node{}
	var unknown []string
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		if !slices.Contains(controllerKeys, key) {
			shown := fmt.Sprintf("unknown key %q", key)
			if !keyShape(key) {
				shown = unknownKeyAt(root.Content[i], "")
			}
			unknown = append(unknown, fmt.Sprintf("%s in the controller configuration; legion controller start reads only %s — see %s",
				shown, strings.Join(controllerKeys, ", "), ControllerConfigExample))
			continue
		}
		values[key] = root.Content[i+1]
	}
	if len(unknown) > 0 {
		return ControllerConfig{}, errors.New(strings.Join(unknown, "; "))
	}

	configDir := filepath.Dir(path)
	const inController = " in the controller configuration"
	required := func(key string) (string, error) { return requiredString(values[key], key, inController) }
	optionalPath := func(key string) (string, error) {
		value, err := optionalString(values[key], key)
		if err != nil || value == "" {
			return "", err
		}
		return underConfig(value, configDir), nil
	}

	var cfg ControllerConfig
	project, err := required("project")
	if err != nil {
		return ControllerConfig{}, err
	}
	if cfg.Project, err = claim.ProjectToken(project); err != nil {
		return ControllerConfig{}, errors.New("project in the controller configuration must include at least one letter or digit")
	}
	fileDaemonURL, err := required("daemon_url")
	if err != nil {
		return ControllerConfig{}, err
	}
	if cfg.DaemonURL, err = daemonBase(fileDaemonURL, "daemon_url"); err != nil {
		return ControllerConfig{}, err
	}
	operatorTokenFile, err := required("operator_token_file")
	if err != nil {
		return ControllerConfig{}, err
	}
	cfg.OperatorTokenFile = underConfig(operatorTokenFile, configDir)
	if cfg.EnvoyURL, err = required("envoy_url"); err != nil {
		return ControllerConfig{}, err
	}
	if _, err := endpointURL(cfg.EnvoyURL, "envoy_url"); err != nil {
		return ControllerConfig{}, err
	}
	if node, set := values["nats_urls"]; set {
		if cfg.NatsURLs, err = readNatsURLs(node, "nats_urls"); err != nil {
			return ControllerConfig{}, err
		}
	}
	if len(cfg.NatsURLs) == 0 {
		return ControllerConfig{}, errors.New("nats_urls is required in the controller configuration")
	}
	if cfg.EnvoyTokenFile, err = optionalPath("envoy_token_file"); err != nil {
		return ControllerConfig{}, err
	}
	if cfg.NatsNkeySeedFile, err = optionalPath("nats_nkey_seed_file"); err != nil {
		return ControllerConfig{}, err
	}
	dispatchURL, err := optionalString(values["dispatch_url"], "dispatch_url")
	if err != nil {
		return ControllerConfig{}, err
	}
	if cfg.DispatchTokenFile, err = optionalPath("dispatch_token_file"); err != nil {
		return ControllerConfig{}, err
	}
	if node, set := values["dispatch_token_broker"]; set {
		if node.Tag != "!!bool" || node.Decode(&cfg.DispatchTokenBroker) != nil {
			return ControllerConfig{}, errors.New("dispatch_token_broker must be true or false")
		}
	}
	switch {
	case cfg.DispatchTokenFile != "" && cfg.DispatchTokenBroker:
		return ControllerConfig{}, errors.New("dispatch_token_file and dispatch_token_broker are both set: the controller's Dispatch credential is the bearer a file holds or this machine's own identity traded at the secrets broker, never both")
	case dispatchURL == "" && cfg.DispatchTokenFile != "":
		return ControllerConfig{}, errors.New("dispatch_token_file is set but dispatch_url is not")
	case dispatchURL == "" && cfg.DispatchTokenBroker:
		return ControllerConfig{}, errors.New("dispatch_token_broker is set but dispatch_url is not")
	case dispatchURL != "":
		if cfg.DispatchURL, err = dispatchBase(dispatchURL, "dispatch_url"); err != nil {
			return ControllerConfig{}, err
		}
	}
	instructions, err := optionalString(values["instructions"], "instructions")
	if err != nil {
		return ControllerConfig{}, err
	}
	if instructions != "" {
		cfg.InstructionsPath, cfg.instructionsUnshaped = underConfig(instructions, configDir), !pathShape(instructions)
	}
	backend, err := optionalString(values["backend"], "backend")
	if err != nil {
		return ControllerConfig{}, err
	}
	if backend != "" {
		if _, err := runtime.LookupBackend(runtime.Backend(backend)); err != nil {
			return ControllerConfig{}, fmt.Errorf("backend in the controller configuration: %w", err)
		}
		cfg.Backend = runtime.Backend(backend)
	}
	if cfg.OmpInvocation, err = optionalString(values["omp_invocation"], "omp_invocation"); err != nil {
		return ControllerConfig{}, err
	}
	if node, set := values["omp_launch_prefix"]; set {
		if cfg.OmpLaunchPrefix, err = readStrings(node, "omp_launch_prefix"); err != nil {
			return ControllerConfig{}, err
		}
	}
	if cfg.StateDir, err = optionalPath("state_dir"); err != nil {
		return ControllerConfig{}, err
	}
	if daemonURL != "" {
		if cfg.DaemonURL, err = daemonBase(daemonURL, "--daemon-url"); err != nil {
			return ControllerConfig{}, err
		}
	}
	return cfg, nil
}

func daemonBase(value, key string) (string, error) {
	return baseURL(value, key)
}

// CheckControllerTerminal refuses, by name, a program `legion controller start` cannot run at a terminal.
func CheckControllerTerminal(backend runtime.Backend) error {
	if runtime.Of(backend) == runtime.BackendOmp {
		return nil
	}
	info, err := runtime.LookupBackend(backend)
	if err != nil {
		return err
	}
	return fmt.Errorf("backend: %s has no terminal launch: Legion starts %s through its bridge, which speaks a machine protocol over stdin and stdout, so a person at a terminal cannot talk to it. "+
		"The daemon can run the controller on %s: set controller: daemon and worker_backends.controller: %s in the daemon's configuration. "+
		"`legion controller start` runs the controller on Oh My Pi (backend: omp)", info.Name, info.Name, info.Name, backend)
}
