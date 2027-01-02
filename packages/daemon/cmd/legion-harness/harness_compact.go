package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

func init() { registerHarnessCommand(newHarnessCompactCommand) }

func newHarnessCompactCommand(stdout, stderr io.Writer) *cobra.Command {
	var params legionacp.CompactParams
	flags := clientFlags{legion: true}
	cmd := &cobra.Command{Use: "compact", Short: "compact a session and print its committed outcome", Args: cli.NoArguments}
	cmd.Flags().StringVar(&params.SessionID, "session", "", "the session UUID")
	cmd.Flags().StringVar(&params.Method, "method", "", "allowed methods: "+agentdef.CompactionMethodNames()+"; omit to use the configured order")
	cmd.Flags().StringVar(&flags.connect, "gateway", "", "the address of the harness gateway (HOST:PORT)")
	cmd.Flags().StringVar(&flags.tokenFile, "token-file", "", "the file holding the session owner's or operator's gateway token")
	for _, flag := range []string{"session", "gateway", "token-file"} {
		_ = cmd.MarkFlagRequired(flag)
	}
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		if _, err := uuid.Parse(params.SessionID); err != nil {
			fmt.Fprintf(stderr, "legion-harness compact: --session %q is not a UUID\n", params.SessionID)
			return 2
		}
		if params.Method != "" && !agentdef.ValidCompactionMethod(event.Method(params.Method)) {
			fmt.Fprintf(stderr, "legion-harness compact: unknown compaction method %q\n", params.Method)
			return 2
		}
		code, err := runHarnessCompact(ctx, flags, params, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "legion-harness compact: %v\n", err)
			return 1
		}
		return code
	})
	return cmd
}

func runHarnessCompact(ctx context.Context, flags clientFlags, params legionacp.CompactParams, stdout, stderr io.Writer) (int, error) {
	token, err := readHarnessClientToken(flags.tokenFile)
	if err != nil {
		return 1, err
	}
	link, err := flags.dial(ctx, stderr)
	if err != nil {
		return 1, err
	}
	defer link.Close()
	conn := acp.NewConnection(answerNoMethod, link, link)
	conn.SetLogger(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err := flags.initialize(ctx, conn, token); err != nil {
		return 1, err
	}
	type response struct {
		legionacp.CompactResult
		QuarantineReason string `json:"quarantineReason"`
	}
	res, err := acp.SendRequest[response](conn, ctx, legionacp.MethodCompact, params)
	if err != nil {
		return 1, err
	}
	if res.QuarantineReason != "" {
		return 1, fmt.Errorf("compaction request queued at seq %d: session set aside: %s", res.Seq, res.QuarantineReason)
	}
	if res.Seq < 1 || (res.Kind != string(event.KindCheckpoint) && res.Kind != string(event.KindCompactionFailed)) {
		return 1, fmt.Errorf("gateway returned no compaction outcome: seq=%d kind=%q", res.Seq, res.Kind)
	}
	history, err := acp.SendRequest[legionacp.HistoryResult](conn, ctx, legionacp.MethodHistory,
		legionacp.HistoryParams{SessionID: params.SessionID, From: res.Seq, To: res.Seq})
	if err != nil {
		return 1, fmt.Errorf("read the compaction outcome: %w", err)
	}
	if len(history.Events) != 1 || history.Events[0].Seq != res.Seq || history.Events[0].Kind != res.Kind {
		return 1, fmt.Errorf("history did not return %s at seq %d", res.Kind, res.Seq)
	}
	body := history.Events[0].Body
	if res.Kind == string(event.KindCompactionFailed) {
		failed, err := event.Decode[event.CompactionFailed](body)
		if err != nil {
			return 1, fmt.Errorf("decode compaction failure at seq %d: %w", res.Seq, err)
		}
		_, err = fmt.Fprintf(stdout, "compaction_failed attempts=%s\n", compactionAttempts(failed.Attempts))
		return 1, err
	}
	cp, err := event.Decode[event.Checkpoint](body)
	if err != nil {
		return 1, fmt.Errorf("decode checkpoint at seq %d: %w", res.Seq, err)
	}
	_, err = fmt.Fprintf(stdout, "method=%s covers_to=%d tokens_before=%d tokens_after=%d frames=%d attempts=%s\n",
		cp.Method, cp.CoversToSeq, cp.TokensBefore, cp.TokensAfter, cp.Frames, compactionAttempts(cp.Attempts))
	return 0, err
}

func compactionAttempts(attempts []event.Attempt) string {
	var out strings.Builder
	for i, a := range attempts {
		if i > 0 {
			out.WriteByte(',')
		}
		out.WriteString(string(a.Method))
		out.WriteByte(':')
		out.WriteString(a.Outcome)
	}
	return out.String()
}
