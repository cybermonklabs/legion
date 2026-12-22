package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func newFaultsCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "faults", Short: "list the daemon's operator faults, newest first", Args: configOnly}
	call := newOperatorCall(cmd, "file holding the operator bearer (default from legion.yaml)", stdout, stderr)
	since := cmd.Flags().Duration("since", 0, "list only faults opened within this duration, such as 24h")
	asJSON := cmd.Flags().Bool("json", false, "print each fault with its structured evidence as JSON")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		path := "/legion/v1/operator/faults"
		if cmd.Flags().Changed("since") {
			if *since <= 0 {
				return refuse(cmd, "--since must be a positive duration, such as 24h")
			}
			path += "?since=" + url.QueryEscape(since.String())
		}
		op, ok := call.connect()
		if !ok {
			return 1
		}
		if op.bearer == "" && op.configuredTokenFile != "" {
			bearer, err := config.ReadSecretPointer("operator_token_file", op.configuredTokenFile)
			if err != nil {
				printRefusal(stderr, call.name(), err)
				return 1
			}
			op.bearer = bearer
		}
		return call.send(ctx, op, http.MethodGet, path, nil, func(w io.Writer, data []byte) error {
			if *asJSON {
				_, err := w.Write(data)
				return err
			}
			var faults []struct {
				Issue, Kind string
				OpenedAt    time.Time
				Evidence    struct{ Reason string }
			}
			if err := json.Unmarshal(data, &faults); err != nil {
				return err
			}
			for _, f := range faults {
				if _, err := fmt.Fprintf(w, "%s %s %s: %s\n", f.OpenedAt.UTC().Format(time.RFC3339), f.Issue, f.Kind, f.Evidence.Reason); err != nil {
					return err
				}
			}
			return nil
		})
	})
	return cmd
}
