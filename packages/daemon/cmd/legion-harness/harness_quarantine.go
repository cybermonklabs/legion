package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
)

func init() { registerHarnessCommand(newQuarantineCommand) }

func newQuarantineCommand(stdout, _ io.Writer) *cobra.Command {
	var dsnFile, by, note string
	var release, list bool
	cmd := &cobra.Command{
		Use:   "quarantine [SESSION]",
		Short: "list sessions set aside, inspect one, or release one",
		Long:  "List sessions set aside or inspect one. A new driver build can retry without an operator. Use --release --by person:EMAIL with a driver database credential to retry a single session with the same build. Release does not change its transcript.",
		Args: func(cmd *cobra.Command, args []string) error {
			if list {
				if release || by != "" || note != "" {
					return fmt.Errorf("--list cannot be combined with --release, --by, or --note")
				}
				return cobra.NoArgs(cmd, args)
			}
			if !release && (by != "" || note != "") {
				return fmt.Errorf("--by and --note are only for --release")
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var id uuid.UUID
			var actor event.Actor
			if !list {
				var err error
				id, err = uuid.Parse(args[0])
				if err != nil || id == uuid.Nil {
					return fmt.Errorf("invalid session ID %q", args[0])
				}
			}
			if release {
				var err error
				actor, err = parseHarnessActor("--by", by)
				if err != nil || actor.Kind != event.ActorPerson {
					return fmt.Errorf("--release requires --by person:<lowercase-email>")
				}
			}
			ctx := cmd.Context()
			log, err := openHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{})
			if err != nil {
				return err
			}
			defer log.Close()
			if list {
				sessions, err := log.ListQuarantined(ctx)
				if err != nil {
					return err
				}
				for _, q := range sessions {
					since := ""
					if q.Since != nil {
						since = q.Since.UTC().Format(time.RFC3339)
					}
					if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\t%q\n", q.Session, since, strings.Join(q.Builds, ","), q.Reason); err != nil {
						return err
					}
					if err := printReleaseAudit(stdout, q.Last); err != nil {
						return err
					}
				}
				return nil
			}
			if release {
				if err := log.ClearQuarantine(ctx, id, actor, note); err != nil {
					return err
				}
				_, err := fmt.Fprintf(stdout, "%s is not set aside\n", id)
				return err
			}
			head, err := log.Head(ctx, id)
			if err != nil && head.QuarantineReason == "" {
				return err
			}
			if head.QuarantineReason != "" {
				_, err = fmt.Fprintf(stdout, "%s is set aside: %s\n", id, head.QuarantineReason)
			} else {
				_, err = fmt.Fprintf(stdout, "%s is not set aside\n", id)
			}
			if err != nil {
				return err
			}
			last, err := log.LastQuarantineRelease(ctx, id)
			if err != nil {
				return err
			}
			return printReleaseAudit(stdout, last)
		},
	}
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the harness database connection string file")
	cmd.Flags().BoolVar(&release, "release", false, "clear the quarantine and wake the session")
	cmd.Flags().BoolVar(&list, "list", false, "list sessions set aside with their reason, time, and exhausted builds")
	cmd.Flags().StringVar(&by, "by", "", "the operator who releases the session (person:<lowercase-email>)")
	cmd.Flags().StringVar(&note, "note", "", "the operator's note recorded with the release")
	_ = cmd.MarkFlagRequired("postgres-dsn-file")
	return cmd
}

func printReleaseAudit(w io.Writer, r sessionlog.QuarantineRelease) error {
	if r.At == nil {
		return nil
	}
	_, err := fmt.Fprintf(w, "Last release: %s by %s; fault %q; note %q\n", r.At.UTC().Format(time.RFC3339), r.By, r.LastFault, r.Note)
	return err
}
