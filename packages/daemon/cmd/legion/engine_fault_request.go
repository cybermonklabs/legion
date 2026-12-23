//go:build enginefault

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func addTestEngineRequest(parent *cobra.Command, stdout io.Writer) {
	cmd := &cobra.Command{
		Use:   "request --kind <KIND> --issue <KEY> --body-file <FILE>",
		Short: "Queue a request in the scratch daemon's engine outbox",
		Args:  noArguments,
	}
	kind := cmd.Flags().String("kind", "", "Dispatch engine request kind")
	issue := cmd.Flags().String("issue", "", "Dispatch issue key")
	file := cmd.Flags().String("body-file", "", "path to the Dispatch request body")
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to the scratch daemon's legion.yaml")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		switch *kind {
		case "architect_authority", "admission_grant", "obligation", "session_fact", "close_request":
		default:
			return usageError{errors.New("--kind must name architect_authority, admission_grant, obligation, session_fact or close_request")}
		}
		if !legionclaim.IsIssueKey(*issue) || *file == "" {
			return usageError{errors.New("give an issue key in --issue and a path in --body-file")}
		}
		body, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		var wire struct {
			ID               uuid.UUID `json:"request_id"`
			RunEpoch         int64     `json:"run_epoch"`
			ModeEpoch        int64     `json:"mode_epoch"`
			ExpectedRevision int64     `json:"expected_revision"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			return usageError{fmt.Errorf("read the request body: %w", err)}
		}
		if wire.ID == uuid.Nil || wire.RunEpoch < 1 || wire.ModeEpoch < 1 || wire.ExpectedRevision < 0 {
			return usageError{errors.New("the request must give an ID, a run epoch, a mode epoch and a nonnegative expected revision")}
		}
		cfg, err := config.LoadForLookup(*configPath, nil)
		if err != nil {
			return err
		}
		if legionclaim.ProjectOfKey(*issue) != cfg.Project {
			return usageError{fmt.Errorf("issue %s is not in the scratch daemon's project %s", *issue, cfg.Project)}
		}
		ctx := pg.Worker(cmd.Context(), pg.ClassFacts)
		st, err := store.Open(ctx, cfg.PostgresDSN)
		if err != nil {
			return err
		}
		defer st.Close()
		var row int64
		id := wire.ID.String()
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			row, err = record.QueueEngineRequest(ctx, tx, record.NewStore(), record.EngineRequest{
				ID: id, Kind: *kind, Issue: *issue, RunEpoch: wire.RunEpoch, ModeEpoch: wire.ModeEpoch,
				ExpectedRevision: wire.ExpectedRevision, Body: body,
			}, time.Now().UTC())
			return err
		}); err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(struct {
			RequestID string `json:"request_id"`
			OutboxID  int64  `json:"outbox_id"`
		}{id, row})
	}
	parent.AddCommand(cmd)
}
