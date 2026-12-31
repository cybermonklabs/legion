package main

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func newIntakeCommand(stdout, stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "intake", Short: "replay or discard the messages the daemon's intake gave up on"},
		newIntakeReplayCommand(stdout, stderr),
		newIntakeDiscardCommand(stdout, stderr),
	)
}

const intakeTokenUsage = "file holding the operator bearer the daemon's operator_token_file names (required)"

type intakeCall struct {
	*operatorCall
	giveUp     *int64
	consumer   *string
	throughSeq *uint64
}

func newIntakeCall(cmd *cobra.Command, stdout, stderr io.Writer) *intakeCall {
	c := &intakeCall{operatorCall: newOperatorCall(cmd, intakeTokenUsage, stdout, stderr)}
	c.giveUp = c.flags.Int64("give-up", 0, "the id of one give-up, as legion state lists it")
	c.consumer = c.flags.String("consumer", "", "the durable consumer whose open give-ups to take, with --through-seq")
	c.throughSeq = c.flags.Uint64("through-seq", 0, "the highest stream sequence of --consumer's open give-ups to take; legion state gives each consumer's newest")
	return c
}

func (c *intakeCall) selection(required ...string) (api.IntakeSelection, int, bool) {
	if code, ok := c.check(required...); !ok {
		return api.IntakeSelection{}, code, false
	}
	one := c.flags.Changed("give-up")
	consumer, through := c.flags.Changed("consumer"), c.flags.Changed("through-seq")
	bulk := consumer || through
	switch {
	case one && bulk:
		return api.IntakeSelection{}, clicmd.Refuse(c.cmd, "name --give-up, or --consumer with --through-seq, not both"), false
	case !one && !bulk:
		return api.IntakeSelection{}, clicmd.Refuse(c.cmd, "name --give-up <id>, or --consumer <name> with --through-seq <seq>"), false
	case bulk && !(consumer && through):
		return api.IntakeSelection{}, clicmd.Refuse(c.cmd, "give --consumer and --through-seq together"), false
	}
	return api.IntakeSelection{GiveUp: *c.giveUp, Consumer: *c.consumer, ThroughSeq: *c.throughSeq}, 0, true
}

func newIntakeReplayCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "replay --operator-token-file <file> (--give-up <id> | --consumer <name> --through-seq <seq>)",
		Short: "apply again, through the live handling, one give-up or a consumer's open give-ups at or below a stream sequence; under native custody a project issue's give-up is reconciled instead: it applies nothing and the issue's reconcile reads Dispatch's current facts",
		Args:  clicmd.NoArguments,
	}
	c := newIntakeCall(cmd, stdout, stderr)
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int { return runIntakeReplay(ctx, c) })
	return cmd
}

func runIntakeReplay(ctx context.Context, c *intakeCall) int {
	selection, code, ok := c.selection("operator-token-file")
	if !ok {
		return code
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	failed := false
	if code := c.send(ctx, op, http.MethodPost, "/legion/v1/operator/intake/replay", api.OperatorIntakeReplayRequest{IntakeSelection: selection},
		func(w io.Writer, answer []byte) error {
			var replay api.IntakeReplayResponse
			if err := decodeAnswer(answer, &replay); err != nil {
				return err
			}
			for _, line := range replayLines(replay) {
				if _, err := fmt.Fprintln(w, line); err != nil {
					return err
				}
			}
			failed = replayFailed(replay)
			return nil
		}); code != 0 {
		return code
	}
	if failed {
		return 1
	}
	return 0
}

func replayLines(replay api.IntakeReplayResponse) []string {
	lines := make([]string, 0, len(replay.Replayed)+1)
	for _, record := range replay.Replayed {
		line := fmt.Sprintf("%d %s seq %d: %s", record.ID, record.Consumer, record.StreamSeq, record.Outcome)
		if record.Error != "" {
			line += ": " + terminalText(record.Error)
		}
		lines = append(lines, line)
	}
	return append(lines, fmt.Sprintf("remaining %d", replay.Remaining))
}

func replayFailed(replay api.IntakeReplayResponse) bool {
	for _, record := range replay.Replayed {
		if record.Outcome == intake.ReplayFailed {
			return true
		}
	}
	return false
}

func newIntakeDiscardCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "discard --operator-token-file <file> (--give-up <id> | --consumer <name> --through-seq <seq>) --reason <text>",
		Short: "close one give-up, or a consumer's open give-ups at or below a stream sequence, as discarded for a reason, applying nothing",
		Args:  clicmd.NoArguments,
	}
	c := newIntakeCall(cmd, stdout, stderr)
	reason := c.flags.String("reason", "", "why the give-ups are let go, which each record keeps (required)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int { return runIntakeDiscard(ctx, c, *reason) })
	return cmd
}

func runIntakeDiscard(ctx context.Context, c *intakeCall, reason string) int {
	selection, code, ok := c.selection("operator-token-file", "reason")
	if !ok {
		return code
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	return c.send(ctx, op, http.MethodPost, "/legion/v1/operator/intake/discard",
		api.OperatorIntakeDiscardRequest{IntakeSelection: selection, Reason: reason},
		func(w io.Writer, answer []byte) error {
			var discard api.IntakeDiscardResponse
			if err := decodeAnswer(answer, &discard); err != nil {
				return err
			}
			if len(discard.Discarded) == 0 {
				_, err := fmt.Fprintln(w, "discarded none")
				return err
			}
			for _, id := range discard.Discarded {
				if _, err := fmt.Fprintf(w, "discarded %d\n", id); err != nil {
					return err
				}
			}
			return nil
		})
}
