package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// harnessCommands are the constructors of `legion harness`'s commands, in the order they were
// registered.
var harnessCommands []func(stdout, stderr io.Writer) *cobra.Command

// registerHarnessCommand adds a command under `legion harness`. A file of this package that
// declares one calls it from its own init function, so adding a command edits no other file.
// stderr is the URL rule's writer (redact.Writer), as every command's own is.
func registerHarnessCommand(newCommand func(stdout, stderr io.Writer) *cobra.Command) {
	harnessCommands = append(harnessCommands, newCommand)
}

func init() {
	registerHarnessCommand(newHarnessRunCommand)
	registerHarnessCommand(newHarnessGatewayCommand)
}

// newHarnessCommand is `legion harness`, the agent harness: sessions that are ordered event logs
// in a Postgres database of their own, served to clients over ACP.
func newHarnessCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := group(&cobra.Command{Use: "harness", Short: "run the agent harness: sessions kept as event logs in Postgres, served over ACP"})
	for _, newCommand := range harnessCommands {
		cmd.AddCommand(newCommand(stdout, stderr))
	}
	return cmd
}

// harnessFlags are the flags every harness command that serves clients reads.
type harnessFlags struct {
	dsnFile string
	listen  string
	agent   string
}

func (f *harnessFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database (never the agent-session database), reached directly, not through a transaction pooler, since the harness LISTENs")
	cmd.Flags().StringVar(&f.listen, "listen", "", "serve ACP on this loopback address (127.0.0.1:<port> or [::1]:<port>) instead of stdin and stdout")
	cmd.Flags().StringVar(&f.agent, "agent", "", "the agent definition of a session whose session/new names none in _meta.legion.agent")
}

// newHarnessRunCommand is `legion harness run`: every part of the harness in one process.
func newHarnessRunCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the whole harness in this process and serve ACP on stdin and stdout, or on --listen; until the driver lands, a stub answers each prompt with a fixed reply",
		Args:  noArguments,
	}
	var flags harnessFlags
	flags.register(cmd)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		return serveHarness(ctx, flags, true, cmd.InOrStdin(), stdout, stderr)
	})
	return cmd
}

// newHarnessGatewayCommand is `legion harness gateway`: the ACP gateway alone, for a deployment
// whose drivers and executors run in other processes.
func newHarnessGatewayCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "serve the harness's sessions over ACP on stdin and stdout, or on --listen, with the drivers in other processes",
		Args:  noArguments,
	}
	var flags harnessFlags
	flags.register(cmd)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		return serveHarness(ctx, flags, false, cmd.InOrStdin(), stdout, stderr)
	})
	return cmd
}

// serveHarness opens the harness's log, brings its schema forward, and serves ACP until the
// client on stdio disconnects or ctx ends. In stdio mode stdout carries ACP alone, so every
// diagnostic goes to stderr.
func serveHarness(ctx context.Context, flags harnessFlags, stubTurns bool, stdin io.Reader, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "legion harness: "+format+"\n", a...)
		return 1
	}
	if flags.dsnFile == "" {
		return fail("--postgres-dsn-file names no file")
	}
	var ln net.Listener
	if flags.listen != "" {
		addr, err := loopbackAddr(flags.listen)
		if err != nil {
			return fail("%v", err)
		}
		if ln, err = net.Listen("tcp", addr); err != nil {
			return fail("listen: %v", err)
		}
		defer ln.Close()
	}
	raw, err := os.ReadFile(flags.dsnFile)
	if err != nil {
		return fail("read the DSN: %v", err)
	}
	log, err := sessionlog.Open(ctx, strings.TrimSpace(string(raw)), sessionlog.Config{})
	if err != nil {
		return fail("open the log: %v", err)
	}
	defer log.Close()
	if _, err := log.Migrate(ctx); err != nil {
		return fail("bring the log's schema forward: %v", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, err := gateway.New(ctx, log, gateway.Options{Agent: flags.agent, Version: dispatchRelease(), Logger: logger})
	if err != nil {
		return fail("%v", err)
	}
	if stubTurns {
		go runStubTurns(ctx, log, g, logger)
	}
	if ln != nil {
		logger.Info("legion harness: serving ACP", "address", ln.Addr().String())
		err = g.Serve(ctx, ln)
	} else {
		err = g.ServeStdio(ctx, stdin, stdout)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return fail("%v", err)
	}
	return 0
}

// loopbackAddr is listen when it names a loopback IP and a port: Slice A's listeners serve
// clients on this machine only, since the gateway asks a client for no credential.
func loopbackAddr(listen string) (string, error) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return "", fmt.Errorf("--listen %q is no IP address and port: %v", listen, err)
	}
	if !ap.Addr().IsLoopback() {
		return "", fmt.Errorf("--listen %q is not a loopback address: the gateway serves this machine only", listen)
	}
	return ap.String(), nil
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
		g.Delta(gateway.Delta{Session: sid, Turn: turn, Step: 1, Text: word})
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
