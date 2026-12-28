package main

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func newRollbackPreflightCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rollback-preflight",
		Short: "Check independent passes and daemon leases before rolling back a database",
		Args:  clicmd.ConfigOnly,
	}
	configs := cmd.Flags().StringArray("config", []string{clicmd.DefaultConfigPath}, "read legion.yaml (repeat for all projects on the database; the first provides postgres_dsn)")
	afterStop := cmd.Flags().Bool("after-stop", false, "also require that every daemon on the database has released its lease")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		ctx, cancel := context.WithTimeout(ctx, clicmd.RequestTimeout)
		defer cancel()
		checked, err := readRollbackPreflight(ctx, *configs, *afterStop)
		if err != nil {
			redact.PrintRefusal(stderr, "legion rollback-preflight", err)
			return 1
		}
		fmt.Fprintf(stdout, "Rollback preflight checked %d attesting deliveries and found no independent passes owed.\n", checked)
		if *afterStop {
			fmt.Fprintln(stdout, "No daemon on the database holds its lease.")
		}
		return 0
	})
	return cmd
}

func readRollbackPreflight(ctx context.Context, configs []string, afterStop bool) (int, error) {
	projects := make(map[string]ghrepo.Renames, len(configs))
	var dsn string
	for i, path := range configs {
		cfg, err := config.LoadForLookup(path, nil)
		if err != nil {
			return 0, err
		}
		if _, ok := projects[cfg.Project]; ok {
			return 0, fmt.Errorf("read the configuration for project %s once", cfg.Project)
		}
		if i == 0 {
			dsn = cfg.PostgresDSN
		}
		projects[cfg.Project] = cfg.RepositoryRenames
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	return workflow.RollbackPreflight(ctx, st.Pool(), projects, afterStop)
}
