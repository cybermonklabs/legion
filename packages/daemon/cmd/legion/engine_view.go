package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func newEngineViewCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "view --issue <KEY>",
		Short: "Read the daemon's projected Dispatch facts for one issue",
		Args:  noArguments,
	}
	issue := cmd.Flags().String("issue", "", "Dispatch issue key")
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to the daemon's legion.yaml")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if !legionclaim.IsIssueKey(*issue) {
			return usageError{errors.New("--issue must give a Dispatch issue key")}
		}
		cfg, err := config.LoadForLookup(*configPath, nil)
		if err != nil {
			return err
		}
		st, err := store.Open(cmd.Context(), cfg.PostgresDSN)
		if err != nil {
			return err
		}
		defer st.Close()
		row, found, err := record.ReadEngineIssue(cmd.Context(), st.Pool(), *issue)
		if err != nil {
			return err
		}
		if !found || row.Project != cfg.Project {
			return fmt.Errorf("the daemon has not read an engine fact for %s in %s", *issue, cfg.Project)
		}
		return json.NewEncoder(stdout).Encode(row)
	}
	return cmd
}
