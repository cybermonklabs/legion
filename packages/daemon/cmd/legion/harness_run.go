package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func init() {
	registerHarnessCommand(newHarnessRunCommand)
}

// newHarnessRunCommand is `legion harness run`: every part of the harness in one process. Until
// the driver lands, a stub turn runner stands in for it.
func newHarnessRunCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the whole harness in this process and serve ACP on --stdio or --listen; until the driver lands, a stub answers each prompt with a fixed reply",
		Args:  noArguments,
	}
	var flags harnessFlags
	flags.register(cmd)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarness(ctx, flags, cmd.InOrStdin(), stdout, logger); err != nil {
			fmt.Fprintf(stderr, "legion harness run: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarness(ctx context.Context, flags harnessFlags, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	if err := flags.check(); err != nil {
		return err
	}
	log, err := dialHarnessLog(ctx, flags, sessionlog.Config{})
	if err != nil {
		return err
	}
	defer log.Close()
	if _, err := log.Migrate(ctx); err != nil {
		return fmt.Errorf("bring the log's schema forward: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, err := gateway.New(ctx, log, gateway.Options{Agent: flags.agent, Executor: flags.executorID, Version: dispatchRelease(), Logger: logger})
	if err != nil {
		return err
	}
	go runStubTurns(ctx, log, g, logger)
	return serveGateway(ctx, g, flags, stdin, stdout, logger)
}

// stubReply is the stub turn runner's one reply.
const stubReply = "legion harness run answers with this fixed reply: the driver that calls a model has not landed in this build."

// stubOwner is the lease owner the stub turn runner takes each session's lease as.
const stubOwner = "legion-harness-run-stub"

// runStubTurns stands in for the driver until it lands: for each session with an input that asks
// to wake it and no turn running, it takes the lease and writes one turn that takes every
// pending input and answers with stubReply, streaming the reply's words as deltas first.
func runStubTurns(ctx context.Context, log sessionlog.Log, g *gateway.Gateway, logger *slog.Logger) {
	wakes, err := log.Wake(ctx)
	if err != nil {
		logger.Error("legion harness: stub turns: listen for wakes", "error", err)
		return
	}
	for sid := range wakes {
		if sid == uuid.Nil {
			continue
		}
		if err := stubTurn(ctx, log, g, sid); err != nil && ctx.Err() == nil {
			logger.Error("legion harness: stub turn", "session", sid, "error", err)
		}
	}
}

func stubTurn(ctx context.Context, log sessionlog.Log, g *gateway.Gateway, sid uuid.UUID) error {
	epoch, err := log.Acquire(ctx, sid, stubOwner)
	if errors.Is(err, sessionlog.ErrHeld) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = log.Release(context.WithoutCancel(ctx), sid, epoch) }()
	snap, err := log.Load(ctx, sid)
	if err != nil {
		return err
	}
	pending := snap.Head.PendingInputs
	if snap.Head.OpenTurn != 0 || !wakes(snap, pending) {
		return nil
	}
	turn := 1
	for _, ev := range snap.Tail {
		if ev.Kind == event.KindTurnStarted {
			if started, err := event.Decode[event.TurnStarted](ev.Body); err == nil && started.Turn >= turn {
				turn = started.Turn + 1
			}
		}
	}
	for _, word := range strings.SplitAfter(stubReply, " ") {
		g.Delta(sid, turn, 1, false, word)
	}
	started, err := event.New(event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: turn, InputSeqs: pending})
	if err != nil {
		return err
	}
	reply, err := event.New(event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: turn, Step: 1, Provider: "stub", API: "stub", Model: "stub",
		Items:  []event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: stubReply}}}},
		Finish: "stop",
	})
	if err != nil {
		return err
	}
	ended, err := event.New(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: turn, Code: event.CodeDone, Model: "stub", InputSeqs: pending})
	if err != nil {
		return err
	}
	_, err = log.Write(ctx, sid, epoch, started, reply, ended)
	return err
}

// wakes says whether one of the pending inputs asks to wake its session.
func wakes(snap sessionlog.Snapshot, pending []int64) bool {
	for _, ev := range slices.Concat(snap.Inputs, snap.Tail) {
		if ev.Kind != event.KindInput || !slices.Contains(pending, ev.Seq) {
			continue
		}
		if in, err := event.Decode[event.Input](ev.Body); err == nil && in.Wake {
			return true
		}
	}
	return false
}
