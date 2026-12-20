package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// harnessConfigFile is the configuration file every `legion harness` command reads through
// --config: its keys are under `harness:`, and each slice adds its own.
type harnessConfigFile struct {
	Harness harnessConfig `yaml:"harness"`
}

// harnessConfig is the `harness:` section. A field left out leaves its flag's default; a flag
// given on the command line wins over the file for that run.
type harnessConfig struct {
	PostgresDSNFile string               `yaml:"postgres_dsn_file"`
	Models          *agentdef.ModelTable `yaml:"models"`
	AgentsDir       string               `yaml:"agents_dir"`
	SkillsDirs      []string             `yaml:"skills_dirs"`
	Lease           time.Duration        `yaml:"lease"`
	Renew           time.Duration        `yaml:"renew"`
	Stop            time.Duration        `yaml:"stop"`
	ToolEnv         map[string]string    `yaml:"tool_env"`
	CompactAt       *int                 `yaml:"compact_at"`
	OutputTokens    *int                 `yaml:"output_tokens"`
	CostLimit       *float64             `yaml:"cost_limit"`
	// Toolwrap is the legion-toolwrap binary; empty is the one beside the executable.
	Toolwrap string `yaml:"toolwrap"`
	Executor struct {
		ID        string `yaml:"id"`
		Dir       string `yaml:"dir"`
		Workdir   string `yaml:"workdir"`
		Listen    string `yaml:"listen"`
		URL       string `yaml:"url"`
		TokenFile string `yaml:"token_file"`
	} `yaml:"executor"`
	Gateway struct {
		Agent      string `yaml:"agent"`
		Listen     string `yaml:"listen"`
		TokenFile  string `yaml:"token_file"`
		ExecutorID string `yaml:"executor_id"`
	} `yaml:"gateway"`
	// Extensions is Slice F's, read by its commands; this slice keeps it as it is written.
	Extensions yaml.Node `yaml:"extensions"`
}

// registerHarnessConfig gives cmd --config. Before cmd runs, the file's values fill each of cmd's
// flags the command line left unset; models, when not nil, takes the file's model table.
func registerHarnessConfig(cmd *cobra.Command, models **agentdef.ModelTable) {
	var path string
	cmd.Flags().StringVar(&path, "config", "", "the harness's configuration file (keys under harness:); a flag given here wins over the file")
	cmd.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if path == "" {
			return nil
		}
		cfg, err := loadHarnessConfig(path)
		if err != nil {
			return err
		}
		if models != nil && cfg.Models != nil {
			*models = cfg.Models
		}
		return applyHarnessConfig(cmd, cfg)
	}
}

// loadHarnessConfig reads the file at path, refusing a key it does not know.
func loadHarnessConfig(path string) (harnessConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return harnessConfig{}, fmt.Errorf("--config: %w", err)
	}
	defer f.Close()
	var file harnessConfigFile
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return harnessConfig{}, fmt.Errorf("--config %s: %w", path, err)
	}
	return file.Harness, nil
}

// applyHarnessConfig sets each flag of cmd the command line left unset to the file's value, where
// the file holds one. The executor's id is the executor command's own id and `run`'s executor; the
// gateway's executor id is the gateway command's.
func applyHarnessConfig(cmd *cobra.Command, cfg harnessConfig) error {
	values := []struct {
		flag   string
		values []string
	}{
		{"postgres-dsn-file", cfgString(cfg.PostgresDSNFile)},
		{"agents-dir", cfgString(cfg.AgentsDir)},
		{"skills-dir", cfg.SkillsDirs},
		{"lease", cfgDuration(cfg.Lease)},
		{"renew", cfgDuration(cfg.Renew)},
		{"stop", cfgDuration(cfg.Stop)},
		{"tool-env", cfgEnv(cfg.ToolEnv)},
		{"compact-at", cfgInt(cfg.CompactAt)},
		{"output-tokens", cfgInt(cfg.OutputTokens)},
		{"cost-limit", cfgFloat(cfg.CostLimit)},
		{"executor-dir", cfgString(cfg.Executor.Dir)},
		{"workdir", cfgString(cfg.Executor.Workdir)},
		{"toolwrap", cfgString(cfg.Toolwrap)},
		{"executor-listen", cfgString(cfg.Executor.Listen)},
		{"executor-url", cfgString(cfg.Executor.URL)},
		{"executor-token-file", cfgString(cfg.Executor.TokenFile)},
		{"agent", cfgString(cfg.Gateway.Agent)},
		{"listen", cfgString(cfg.Gateway.Listen)},
		{"token-file", cfgString(cfg.Gateway.TokenFile)},
		{"executor-id", cfgExecutorID(cmd.Name(), cfg)},
	}
	for _, v := range values {
		f := cmd.Flags().Lookup(v.flag)
		if f == nil || f.Changed || len(v.values) == 0 {
			continue
		}
		for _, value := range v.values {
			if err := cmd.Flags().Set(v.flag, value); err != nil {
				return fmt.Errorf("--config: harness key for --%s: %w", v.flag, err)
			}
		}
	}
	return nil
}

func cfgExecutorID(command string, cfg harnessConfig) []string {
	if command == "gateway" || cfg.Executor.ID == "" {
		return cfgString(cfg.Gateway.ExecutorID)
	}
	return cfgString(cfg.Executor.ID)
}

func cfgString(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func cfgDuration(d time.Duration) []string {
	if d == 0 {
		return nil
	}
	return []string{d.String()}
}

func cfgInt(n *int) []string {
	if n == nil {
		return nil
	}
	return []string{strconv.Itoa(*n)}
}

func cfgFloat(f *float64) []string {
	if f == nil {
		return nil
	}
	return []string{strconv.FormatFloat(*f, 'f', -1, 64)}
}

func cfgEnv(m map[string]string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, k+"="+m[k])
	}
	return out
}
