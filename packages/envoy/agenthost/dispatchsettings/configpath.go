package dispatchsettings

import (
	"errors"
	"path/filepath"
)

func absolutePath(name, value string) (string, error) {
	if !filepath.IsAbs(value) {
		return "", errors.New(name + " is " + value + ", which is not an absolute path")
	}
	return value, nil
}

func neutralConfig(env Env) (string, error) {
	xdg, set := env.nonEmpty("XDG_CONFIG_HOME")
	if set && !filepath.IsAbs(xdg) {
		return "", errors.New("XDG_CONFIG_HOME is " + xdg + ", which is not an absolute path")
	}
	configHome := xdg
	if !set {
		configHome = filepath.Join(HomeDirectory(env), ".config")
	}
	return filepath.Join(configHome, "legion", "envoy.json"), nil
}

func namedDirectory(harness string, env Env) (string, bool) {
	if harness == "omp" {
		profile, set := env.nonEmpty("OMP_PROFILE")
		if !set || profile == "default" {
			return "", false
		}
		return env.nonEmpty("PI_CODING_AGENT_DIR")
	}
	return env.nonEmpty("CLAUDE_CONFIG_DIR")
}

func handedConfigPath(env Env) (string, bool, error) {
	handed, set := env.nonEmpty("ENVOY_CONFIG_FILE")
	if !set {
		return "", false, nil
	}
	if _, err := absolutePath("ENVOY_CONFIG_FILE", handed); err != nil {
		return "", false, err
	}
	return filepath.Clean(handed), true, nil
}

func envoyConfigPath(host string, env Env) (string, error) {
	if host == "claude" {
		if directory, set := namedDirectory("claude", env); set {
			if _, err := absolutePath("CLAUDE_CONFIG_DIR", directory); err != nil {
				return "", err
			}
			return filepath.Join(directory, "envoy.json"), nil
		}
	}
	handed, set, err := handedConfigPath(env)
	if err != nil {
		return "", err
	}
	if set {
		return handed, nil
	}
	return neutralConfig(env)
}

// SessionConfigFile is sessionConfigFile(host, env).
func SessionConfigFile(host string, env Env) ConfigFile {
	path, err := envoyConfigPath(host, env)
	if err != nil {
		return ConfigFile{Error: err.Error()}
	}
	return ConfigFile{Path: path}
}

// HandedConfigFile is handedConfigFile(env): false when ENVOY_CONFIG_FILE is unset or empty.
func HandedConfigFile(env Env) (ConfigFile, bool) {
	handed, set, err := handedConfigPath(env)
	if err != nil {
		return ConfigFile{Error: err.Error()}, true
	}
	if !set {
		return ConfigFile{}, false
	}
	return ConfigFile{Path: handed}, true
}
