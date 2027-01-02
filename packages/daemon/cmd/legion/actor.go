package main

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

func newActorCommand(stdout, stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "actor", Short: "act on the actor the daemon runs an issue's roles in"},
		newActorDeleteCommand(stdout, stderr),
	)
}

func newActorDeleteCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "delete a rescued issue's actor and its volume, once the issue's work is saved elsewhere",
		Long: "Delete a rescued issue's actor and its volume, once the issue's work is saved elsewhere and the tree's cleanup waits on the actor. " +
			"--rescued is your word that nothing on the volume is still needed. The daemon refuses (409 ACTOR_HELD) while a role runs in the actor, or while " +
			"the actor holds a saved report with no final answer or a saved request it cannot read, and names them. It refuses (404 NO_ACTOR) an issue it runs no actor of. " +
			"A second call finishes a delete that stopped halfway: the daemon sends the recorded actor's delete again, and Agent Substrate " +
			"removes the actor's volume within that delete. Once the daemon has recorded the actor deleted, a call answers 404 NO_ACTOR.",
		Args: clicmd.NoArguments,
	}
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names (required)", stdout, stderr)
	asJSON := c.flags.Bool("json", false, "print the daemon's answer as it served it")
	issue := c.flags.String("issue", "", "key of the issue whose actor goes, as PROJECT-123 (required)")
	rescued := c.flags.Bool("rescued", false, "your word that the issue's work is saved elsewhere, so the actor's volume may go (required)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file", "issue"); !ok {
			return code
		}
		if !*rescued {
			return clicmd.Refuse(cmd, "--rescued is required: it says %s's work is saved elsewhere, and the actor's volume goes with the actor", terminalText(*issue))
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		print := printActorDelete
		if *asJSON {
			print = writeAnswer
		}
		return c.send(ctx, op, http.MethodPost, api.OperatorActorDeleteRoute, api.OperatorActorDeleteRequest{Issue: *issue, Rescued: true}, print)
	})
	return cmd
}

func printActorDelete(w io.Writer, answer []byte) error {
	var deleted api.OperatorActorDeleteResponse
	if err := decodeAnswer(answer, &deleted); err != nil {
		return err
	}
	if !deleted.Deleted {
		return fmt.Errorf("the daemon did not say %s's actor is deleted", deleted.Issue)
	}
	_, err := fmt.Fprintf(w, "actor of %s deleted, with its volume\n", terminalText(deleted.Issue))
	return err
}
