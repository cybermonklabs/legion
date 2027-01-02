package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

type harnessConfigFile struct {
	Harness harnessConfig `yaml:"harness"`
}

type harnessConfig struct {
	PostgresDSNFile string               `yaml:"postgres_dsn_file"`
	Models          *agentdef.ModelTable `yaml:"models"`
	ModelQuotas     modelcall.Quotas     `yaml:"model_quotas"`
	Budgets         agentdef.Budgets     `yaml:"budgets"`
	AgentsDir       string               `yaml:"agents_dir"`
	SkillsDirs      []string             `yaml:"skills_dirs"`
	Lease           time.Duration        `yaml:"lease"`
	Renew           time.Duration        `yaml:"renew"`
	Stop            time.Duration        `yaml:"stop"`
	Driver          struct {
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
	MemoryBudgetMiB      *int     `yaml:"memory_budget_mib"`
	Operators            []string `yaml:"operators"`
	StdioActor           string   `yaml:"stdio_actor"`
	RecordDir            string   `yaml:"record_dir"`
	OutputDir            string   `yaml:"output_dir"`
	Toolwrap             string   `yaml:"toolwrap"`
	Executor             struct {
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
	Extensions yaml.Node `yaml:"extensions"`
}

type harnessCaller struct {
	Actor     string `yaml:"actor"`
	TokenFile string `yaml:"token_file"`
}

// registerHarnessConfig reads --config's file before cmd runs. routes, when set, takes the file's
// model table, token quotas and daily budgets.
func registerHarnessConfig(cmd *cobra.Command, routes *routeFlags, gateway *harnessFlags) {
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
		if routes != nil {
			if cfg.Models != nil {
				routes.models = cfg.Models
			}
			routes.quotas, routes.budgets = cfg.ModelQuotas, cfg.Budgets
		}
		return applyHarnessConfig(cmd, cfg, gateway)
	}
}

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
	if err := file.Harness.ModelQuotas.Validate(); err != nil {
		return harnessConfig{}, fmt.Errorf("--config %s: %w", path, err)
	}
	if err := file.Harness.Budgets.Validate(); err != nil {
		return harnessConfig{}, fmt.Errorf("--config %s: %w", path, err)
	}
	return file.Harness, nil
}

func applyHarnessConfig(cmd *cobra.Command, cfg harnessConfig, gateway *harnessFlags) error {
	if gateway != nil && !cmd.Flags().Changed("caller") {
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
