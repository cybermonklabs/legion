package admincmd

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func newTaskWorkflowRollbackCommand(stdout, stderr io.Writer) *cobra.Command {
	const name = "rollback-task-workflow"
	cmd := &cobra.Command{Use: name, Short: "project imported task reports for an earlier daemon", Args: clicmd.ConfigOnly}
	path := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to the paused project's legion.yaml")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		cfg, err := config.Load(*path, nil)
		if err != nil {
			redact.PrintRefusal(stderr, "legion "+name, err)
			return 1
		}
		result, err := daemon.PrepareTaskWorkflowRollback(ctx, cfg, slog.New(slog.NewTextHandler(stderr, nil)))
		if err != nil {
			redact.PrintRefusal(stderr, "legion "+name, err)
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(result); err != nil {
			redact.PrintRefusal(stderr, "legion "+name, err)
			return 1
		}
		return 0
	})
	return cmd
}
