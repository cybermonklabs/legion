package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
)

func newIssueStatusCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status <issue> todo|backlog|icebox --sequence <last_seq> --operator-token-file <file>",
		Short: "set an issue's Dispatch status to todo, backlog or icebox, as a controller does",
		Args:  exactWords(2, "the issue and its status, todo, backlog or icebox"),
	}
	c := newOperatorCall(cmd, "file holding the operator bearer, which mints the controller grant (required)", stdout, stderr)
	sequence := cmd.Flags().Int64("sequence", 0,
		"last_seq of your newest reading of the issue (dispatch api --path '/api/v1/issues/<issue>?referenced_by_count=none'), the sequence the status was decided on (required, at least 1)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		return runIssueStatus(ctx, c, args[0], args[1], *sequence)
	})
	return cmd
}

func runIssueStatus(ctx context.Context, c *operatorCall, issue, status string, sequence int64) int {
	if code, ok := c.check("operator-token-file"); !ok {
		return code
	}
	if status != "todo" && status != "backlog" && status != "icebox" {
		return clicmd.Refuse(c.cmd, "the status is todo, backlog or icebox, not %q", status)
	}
	if sequence < 1 {
		return clicmd.Refuse(c.cmd, "--sequence is required and at least 1: the last_seq of your newest reading of %s (dispatch api --path '/api/v1/issues/%s?referenced_by_count=none')", issue, issue)
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	var grant string
	if code := c.send(ctx, op, http.MethodPost, "/legion/v1/grants", struct{}{}, func(_ io.Writer, answer []byte) error {
		var minted api.GrantResponse
		if err := json.Unmarshal(answer, &minted); err != nil || minted.GrantID == "" {
			return fmt.Errorf("no grant in it: %s", answer)
		}
		grant = minted.GrantID
		return nil
	}); code != 0 {
		return code
	}
	return c.send(ctx, clicmd.Operator{Base: op.Base}, http.MethodPost, "/legion/v1/issues/status",
		api.IssueStatusRequest{GrantID: grant, Issue: issue, Status: status, ExpectedSequence: sequence}, writeLine)
}

func writeLine(w io.Writer, answer []byte) error {
	if len(answer) == 0 {
		return nil
	}
	if _, err := w.Write(answer); err != nil {
		return err
	}
	if answer[len(answer)-1] != '\n' {
		_, err := fmt.Fprintln(w)
		return err
	}
	return nil
}
