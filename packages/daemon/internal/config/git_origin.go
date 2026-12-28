package config

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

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
