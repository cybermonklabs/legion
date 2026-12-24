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

// harnessConfigFile wraps the settings in the top-level harness key of a --config file.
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
	Driver          struct {
		// Maximum time for one HTTP request to an executor, including its response (default 10s).
		ExecutorCallTimeout time.Duration `yaml:"executor_call_timeout"`
	} `yaml:"driver"`
	ToolEnv              map[string]string `yaml:"tool_env"`
	ToolSecretEnv        []string          `yaml:"tool_secret_env"`
	CompactAt            *int              `yaml:"compact_at"`
	OutputTokens         *int              `yaml:"output_tokens"`
	MaxModelSteps        yaml.Node         `yaml:"max_model_steps"`
	maxModelSteps        *int
	MaxActiveDescendants yaml.Node `yaml:"max_active_descendants"`
	maxActiveDescendants *int
	CostLimit            *float64 `yaml:"cost_limit"`
	// MemoryBudgetMiB is --memory-budget.
	MemoryBudgetMiB *int     `yaml:"memory_budget_mib"`
	Operators       []string `yaml:"operators"`
	StdioActor      string   `yaml:"stdio_actor"`
	RecordDir       string   `yaml:"record_dir"`
	OutputDir       string   `yaml:"output_dir"`
	// Toolwrap is the legion-toolwrap binary; empty is the one beside the executable.
	Toolwrap string `yaml:"toolwrap"`
	Executor struct {
		ID        string `yaml:"id"`
		Workdir   string `yaml:"workdir"`
		ToolUser  string `yaml:"tool_user"`
		Listen    string `yaml:"listen"`
		URL       string `yaml:"url"`
		TokenFile string `yaml:"token_file"`
	} `yaml:"executor"`
	Gateway struct {
		Agent      string          `yaml:"agent"`
		Listen     string          `yaml:"listen"`
		Callers    []harnessCaller `yaml:"callers"`
		ExecutorID string          `yaml:"executor_id"`
	} `yaml:"gateway"`
	// Extensions preserves the YAML for commands that consume extension settings.
	Extensions yaml.Node `yaml:"extensions"`
}

type harnessCaller struct {
	Actor     string `yaml:"actor"`
	TokenFile string `yaml:"token_file"`
}

// registerHarnessConfig gives cmd --config. Before cmd runs, the file's values fill each of cmd's
// flags the command line left unset; models, when not nil, takes the file's model table.
func registerHarnessConfig(cmd *cobra.Command, models **agentdef.ModelTable, gateway *harnessFlags) {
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
		return applyHarnessConfig(cmd, cfg, gateway)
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
	for _, bound := range []struct {
		node      *yaml.Node
		value     **int
		flag, key string
	}{
		{&file.Harness.MaxModelSteps, &file.Harness.maxModelSteps, "max-model-steps", "max_model_steps"},
		{&file.Harness.MaxActiveDescendants, &file.Harness.maxActiveDescendants, "max-active-descendants", "max_active_descendants"},
	} {
		if bound.node.Kind == 0 {
			continue
		}
		var limit int
		if bound.node.Tag != "!!int" || bound.node.Decode(&limit) != nil || limit < 1 {
			return harnessConfig{}, fmt.Errorf("--config %s: --%s must be positive (harness.%s)", path, bound.flag, bound.key)
		}
		*bound.value = &limit
	}
	return file.Harness, nil
}

// applyHarnessConfig fills values left unset on the command line. The executor and run
// commands prefer the executor's own ID when set; the gateway uses the gateway's executor ID.
func applyHarnessConfig(cmd *cobra.Command, cfg harnessConfig, gateway *harnessFlags) error {
	if gateway != nil && !cmd.Flags().Changed("caller") {
		// A YAML actor and token path need no split on "=".
		gateway.callers = cfg.Gateway.Callers
	}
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
		{"executor-call-timeout", cfgDuration(cfg.Driver.ExecutorCallTimeout)},
		{"tool-env", cfgEnv(cfg.ToolEnv)},
		{"tool-secret-env", cfg.ToolSecretEnv},
		{"compact-at", cfgInt(cfg.CompactAt)},
		{"output-tokens", cfgInt(cfg.OutputTokens)},
		{"max-model-steps", cfgInt(cfg.maxModelSteps)},
		{"max-active-descendants", cfgInt(cfg.maxActiveDescendants)},
		{"cost-limit", cfgFloat(cfg.CostLimit)},
		{"memory-budget", cfgInt(cfg.MemoryBudgetMiB)},
		{"record-dir", cfgString(cfg.RecordDir)},
		{"output-dir", cfgString(cfg.OutputDir)},
		{"workdir", cfgString(cfg.Executor.Workdir)},
		{"tool-user", cfgString(cfg.Executor.ToolUser)},
		{"toolwrap", cfgString(cfg.Toolwrap)},
		{"executor-listen", cfgString(cfg.Executor.Listen)},
		{"executor-url", cfgString(cfg.Executor.URL)},
		{"executor-token-file", cfgString(cfg.Executor.TokenFile)},
		{"agent", cfgString(cfg.Gateway.Agent)},
		{"listen", cfgString(cfg.Gateway.Listen)},
		{"operator", cfg.Operators},
		{"stdio-actor", cfgString(cfg.StdioActor)},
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
