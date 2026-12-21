package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// newIssueStatusCommand is `legion issue status <issue> <status> --sequence <n>`, the operator's:
// Dispatch moves the issue to one of the two statuses a controller sets through the daemon, todo
// or icebox, through the daemon's issue status route, which takes a controller grant. Backlog is
// no status the daemon writes: Dispatch takes it from a person or the project's controller under
// their own credential, so the operator moves the issue to backlog in Dispatch. --sequence,
// required and at least 1, is the last_seq of the operator's newest reading of the issue, sent as
// the request's expectedSequence: the sequence the status was decided on. --operator-token-file,
// required, presents the operator's bearer to the grants route's operator form for that grant; the
// bearer is read and sent as every operator command reads and sends it (operatorCall). The daemon
// is found as `legion state` finds it.
func newIssueStatusCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status <issue> todo|icebox --sequence <last_seq> --operator-token-file <file>",
		Short: "set an issue's Dispatch status to todo or icebox, as a controller does",
		Args:  exactWords(2, "the issue and its status, todo or icebox"),
	}
	c := newOperatorCall(cmd, "file holding the operator bearer, which mints the controller grant (required)", stdout, stderr)
	sequence := cmd.Flags().Int64("sequence", 0,
		"last_seq of your newest reading of the issue (dispatch api --path /api/v1/issues/<issue>), the sequence the status was decided on (required, at least 1)")
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		return runIssueStatus(ctx, c, args[0], args[1], *sequence)
	})
	return cmd
}

func runIssueStatus(ctx context.Context, c *operatorCall, issue, status string, sequence int64) int {
	if code, ok := c.check("operator-token-file"); !ok {
		return code
	}
	if status == "backlog" {
		return refuse(c.cmd, "the daemon does not write backlog: Dispatch takes it from a person or the project's controller under their own credential, so move %s in Dispatch yourself: dispatch issue-update --issue %s --status backlog", issue, issue)
	}
	if status != "todo" && status != "icebox" {
		return refuse(c.cmd, "the status is todo or icebox, not %q", status)
	}
	if sequence < 1 {
		return refuse(c.cmd, "--sequence is required and at least 1: the last_seq of your newest reading of %s (dispatch api --path /api/v1/issues/%s)", issue, issue)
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
	// The grant authenticates the status request; the bearer has done its one job.
	return c.send(ctx, operator{base: op.base}, http.MethodPost, "/legion/v1/issues/status",
		api.IssueStatusRequest{GrantID: grant, Issue: issue, Status: status, ExpectedSequence: sequence}, writeLine)
}

// writeLine writes a 2xx answer as the daemon served it, ending in a newline.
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
