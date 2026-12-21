package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

func init() {
	registerHarnessCommand(newHarnessBundlesCommand)
}

func newHarnessBundlesCommand(stdout, stderr io.Writer) *cobra.Command {
	check := &cobra.Command{
		Use:   "check <dir>...",
		Short: "check installed plugin directories without running their hooks or servers",
		Args: func(_ *cobra.Command, dirs []string) error {
			if len(dirs) == 0 {
				return usageError{errors.New("name at least one plugin directory")}
			}
			return nil
		},
		RunE: runs(func(_ context.Context, dirs []string) int {
			dataRoot, err := os.MkdirTemp("", "legion-bundles-check-")
			if err != nil {
				fmt.Fprintf(stderr, "legion harness bundles check: %v\n", err)
				return 1
			}
			defer os.RemoveAll(dataRoot)
			code := 0
			var loaded []bundle.Bundle
			for _, dir := range dirs {
				b, err := bundle.LoadBundle(dir, dataRoot)
				if err == nil {
					err = bundle.CheckBundleSet(append(loaded, b))
				}
				if err != nil {
					code = 1
					fmt.Fprintf(stdout, "refused %s:\n", dir)
					var refused *bundle.LoadError
					if errors.As(err, &refused) {
						for _, part := range refused.Parts {
							fmt.Fprintln(stdout, "  "+part)
						}
					} else {
						fmt.Fprintln(stdout, "  "+err.Error())
					}
					continue
				}
				loaded = append(loaded, b)
				fmt.Fprintf(stdout, "loaded %s: hooks=%d servers=%d skills=%d agents=%d\n", b.Name, len(b.Hooks), len(b.MCPServers), len(b.Skills), len(b.Agents))
				for _, part := range b.Skipped {
					fmt.Fprintf(stdout, "skipped %s\n", part)
				}
			}
			return code
		}),
	}
	return group(&cobra.Command{Use: "bundles", Short: "inspect harness extension bundles"}, check)
}

type harnessBundleSources struct {
	config, definition string
	bundles            []string
}

func (s *harnessBundleSources) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&s.config, "config", "", "the harness configuration file (keys under harness:; extensions.resume_after defaults to 1h when zero or omitted)")
	cmd.Flags().StringVar(&s.definition, "definition", "", "a deployment-owned agent definition file")
	cmd.Flags().StringArrayVar(&s.bundles, "bundle", nil, "an additional installed plugin directory; repeat for each bundle")
}

func (s harnessBundleSources) loadConfig(workspace string) (harnessConfig, error) {
	if s.config == "" {
		return harnessConfig{}, errors.New("--config names no file")
	}
	path, err := bundle.CheckSource(s.config, workspace)
	if err != nil {
		return harnessConfig{}, err
	}
	return loadHarnessConfig(path)
}

func (s harnessBundleSources) resolve(cfg harnessConfig, workspace string) (bundle.Extensions, error) {
	var root agentdef.Definition
	if s.definition != "" {
		path, err := bundle.CheckSource(s.definition, workspace)
		if err != nil {
			return bundle.Extensions{}, err
		}
		root, err = agentdef.Load(path)
		if err != nil {
			return bundle.Extensions{}, err
		}
	}
	for _, dir := range s.bundles {
		path, err := filepath.Abs(dir)
		if err != nil {
			return bundle.Extensions{}, err
		}
		cfg.Extensions.Bundles = append(cfg.Extensions.Bundles, path)
	}
	var bundles []bundle.Bundle
	if len(cfg.Extensions.Bundles) != 0 {
		state := xdgstate.StateHome(os.Getenv)
		if state == "" {
			return bundle.Extensions{}, errors.New("set HOME or an absolute XDG_STATE_HOME for bundle data")
		}
		prepared, loaded, err := bundle.Prepare(cfg.Extensions, filepath.Join(state, "legion", "harness", "bundles"), workspace)
		if err != nil {
			return bundle.Extensions{}, err
		}
		cfg.Extensions = prepared
		bundles = loaded
	}
	return bundle.Resolve(root, false, cfg.Extensions, bundles, workspace)
}
