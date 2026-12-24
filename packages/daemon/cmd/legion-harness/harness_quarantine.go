package main

import (
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func init() { registerHarnessCommand(newQuarantineCommand) }

func newQuarantineCommand(stdout, _ io.Writer) *cobra.Command {
	var dsnFile string
	var release bool
	cmd := &cobra.Command{
		Use:   "quarantine SESSION",
		Short: "show why a session was set aside, or release it for retry",
		Long:  "Show why a session was set aside. After correcting the cause or upgrading the driver, use --release with a driver database credential. This does not change the transcript.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := uuid.Parse(args[0])
			if err != nil || id == uuid.Nil {
				return fmt.Errorf("invalid session ID %q", args[0])
			}
			ctx := cmd.Context()
			log, err := openHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{})
			if err != nil {
				return err
			}
			defer log.Close()
			if release {
				if err := log.ClearQuarantine(ctx, id); err != nil {
					return err
				}
				_, err := fmt.Fprintf(stdout, "%s is not set aside\n", id)
				return err
			}
			head, err := log.Head(ctx, id)
			if head.QuarantineReason != "" {
				_, err := fmt.Fprintf(stdout, "%s is set aside: %s\n", id, head.QuarantineReason)
				return err
			}
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "%s is not set aside\n", id)
			return err
		},
	}
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the harness database connection string file")
	cmd.Flags().BoolVar(&release, "release", false, "clear the quarantine and wake the session")
	_ = cmd.MarkFlagRequired("postgres-dsn-file")
	return cmd
}
