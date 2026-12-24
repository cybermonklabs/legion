package main

import (
	"context"
	"fmt"
	"io"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func newRuntimeResolveCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "resolve",
		Short: "print the work a session request's runtime handle names, as Dispatch answers it to the daemon",
		Args:  clicmd.ConfigOnly,
	}
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names, which the read presents; the operator_token_file of the legion.yaml the command reads when it is left out", stdout, stderr)
	handle := cmd.Flags().String("handle", "", "the runtime handle of a session request (work.session_requested's runtime_handle)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int { return runRuntimeResolve(ctx, c, *handle, stdout, stderr) })
	return cmd
}

func runRuntimeResolve(ctx context.Context, c *operatorCall, handle string, stdout, stderr io.Writer) int {
	if handle == "" {
		fmt.Fprintln(stderr, "legion runtime resolve: --handle names the runtime handle to read")
		return 2
	}
	if code, ok := c.check(); !ok {
		return code
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	if op.Bearer == "" && c.configuredTokenFile != "" {
		bearer, err := config.ReadSecretPointer("operator_token_file", c.configuredTokenFile)
		if err != nil {
			redact.PrintRefusal(c.stderr, c.name(), err)
			return 1
		}
		op.Bearer = bearer
	}
	body, err := get(ctx, op.Base+"/legion/v1/runtime-handles/"+url.PathEscape(handle), op.Bearer)
	if err != nil {
		fmt.Fprintf(stderr, "legion runtime resolve: %v\n", err)
		return 1
	}
	if _, err := stdout.Write(body); err != nil {
		fmt.Fprintf(stderr, "legion runtime resolve: %v\n", err)
		return 1
	}
	return 0
}
