package config

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// resolveGitOrigin settles `git_base_url` and `git_ca_file` into cfg.GitOrigin. Neither set is
// GitHub with git's own trust, the zero origin. The base must be an https URL with a host and no
// user information, query or fragment (workspace.ParseGitBaseURL), its trailing slashes dropped;
// any other value is refused naming the key. A bundle with no base is refused, since a CA trusted
// for no named host has nothing to be scoped to. The bundle's path resolves against the file's
// directory, as every other path key's does, and is then made absolute against the working
// directory, as state_dir is: provisioning's git reads it from another directory, and a
// relative path there names another file. The loader reads neither the file nor the network.
func resolveGitOrigin(file fileConfig, configDir string, cfg *Config) error {
	if file.GitBaseURL == nil {
		if file.GitCAFile != nil {
			return errors.New("git_ca_file is set and git_base_url is not: the CA bundle is trusted for the git base URL alone; set git_base_url, or remove git_ca_file")
		}
		return nil
	}
	base, err := workspace.ParseGitBaseURL(*file.GitBaseURL)
	if err != nil {
		return fmt.Errorf("git_base_url %w", err)
	}
	cfg.GitOrigin = workspace.GitOrigin{Base: base}
	if file.GitCAFile != nil {
		absolute, err := filepath.Abs(underConfig(*file.GitCAFile, configDir))
		if err != nil {
			return fmt.Errorf("resolve git_ca_file: %w", err)
		}
		cfg.GitOrigin.CAFile = absolute
	}
	return nil
}
