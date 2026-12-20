package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"

	"github.com/spf13/cobra"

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

// harnessFlags are the flags of every harness command that serves clients over ACP.
type harnessFlags struct {
	dsnFile    string
	stdio      bool
	listen     string
	tokenFile  string
	agent      string
	executorID string
}

func (f *harnessFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database (never the agent-session database), reached directly, not through a transaction pooler, since the harness LISTENs")
	cmd.Flags().BoolVar(&f.stdio, "stdio", false, "serve one ACP connection on stdin and stdout, with every diagnostic on stderr, and exit when stdin closes")
	cmd.Flags().StringVar(&f.listen, "listen", "", "serve ACP connections on this loopback address (127.0.0.1:<port> or [::1]:<port>); needs --token-file")
	cmd.Flags().StringVar(&f.tokenFile, "token-file", "", "the file holding the token a client of --listen authenticates with")
	cmd.Flags().StringVar(&f.agent, "agent", "", "the agent definition of a session whose session/new names none")
	cmd.Flags().StringVar(&f.executorID, "executor-id", "", "the executor whose directory a session/new's cwd is, when it names no workspace")
}

// check refuses flags that name no way to serve, or two: exactly one of --stdio and --listen, a
// listener on a loopback address with a token file, and no token file on stdio.
func (f harnessFlags) check() error {
	switch {
	case f.dsnFile == "":
		return errors.New("--postgres-dsn-file names no file")
	case f.stdio == (f.listen != ""):
		return errors.New("serve on exactly one of --stdio and --listen")
	case f.stdio && f.tokenFile != "":
		return errors.New("--token-file is for --listen: a client on stdio started this process")
	case f.listen != "" && f.tokenFile == "":
		return errors.New("--listen needs --token-file: a client authenticates with its token")
	}
	if f.listen != "" {
		if _, err := loopbackAddr(f.listen); err != nil {
			return err
		}
	}
	return nil
}

// newHarnessGatewayCommand is `legion harness gateway`: the ACP gateway alone, for a deployment
// whose drivers and executors run in other processes.
func newHarnessGatewayCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "serve the harness's sessions over ACP on --stdio or --listen, with the drivers in other processes",
		Args:  noArguments,
	}
	var flags harnessFlags
	flags.register(cmd)
	registerHarnessConfig(cmd, nil)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarnessGateway(ctx, flags, cmd.InOrStdin(), stdout, logger); err != nil {
			fmt.Fprintf(stderr, "legion harness gateway: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessGateway(ctx context.Context, flags harnessFlags, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	if err := flags.check(); err != nil {
		return err
	}
	stopTracing, err := startTracing(ctx, "gateway")
	if err != nil {
		return err
	}
	defer stopTracing()
	log, err := openHarnessLog(ctx, flags, sessionlog.Config{})
	if err != nil {
		return err
	}
	defer log.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, err := gateway.New(ctx, log, gateway.Options{Agent: flags.agent, Executor: flags.executorID, Version: dispatchRelease(), Logger: logger})
	if err != nil {
		return err
	}
	return serveGateway(ctx, g, flags, stdin, stdout, logger)
}

// openHarnessLog opens the log in the database the DSN file names, with cfg, and refuses a
// schema older than this binary's: bringing it forward is the operator's step, `legion harness
// migrate`, since a serving role need not own the schema.
func openHarnessLog(ctx context.Context, flags harnessFlags, cfg sessionlog.Config) (*sessionlog.PG, error) {
	log, err := dialHarnessLog(ctx, flags, cfg)
	if err != nil {
		return nil, err
	}
	if err := log.CheckSchema(ctx); err != nil {
		log.Close()
		if errors.Is(err, sessionlog.ErrSchemaOld) {
			return nil, fmt.Errorf("%w; run `legion harness migrate --postgres-dsn-file %s` first", err, flags.dsnFile)
		}
		return nil, fmt.Errorf("read the log's schema version: %w", err)
	}
	return log, nil
}

// dialHarnessLog opens the log in the database the DSN file names, with cfg, and checks nothing.
func dialHarnessLog(ctx context.Context, flags harnessFlags, cfg sessionlog.Config) (*sessionlog.PG, error) {
	raw, err := os.ReadFile(flags.dsnFile)
	if err != nil {
		return nil, fmt.Errorf("read the DSN: %w", err)
	}
	log, err := sessionlog.Open(ctx, strings.TrimSpace(string(raw)), cfg)
	if err != nil {
		return nil, fmt.Errorf("open the log: %w", err)
	}
	return log, nil
}

// serveGateway serves g on stdin and stdout until the client disconnects, or on the listener
// until ctx ends, whose clients authenticate with the token file's token. In stdio mode stdout
// carries ACP alone, so every diagnostic goes to stderr.
func serveGateway(ctx context.Context, g *gateway.Gateway, flags harnessFlags, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	if err := flags.check(); err != nil {
		return err
	}
	var err error
	if flags.stdio {
		err = g.ServeStdio(ctx, stdin, stdout)
	} else {
		err = listenGateway(ctx, g, flags, logger)
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func listenGateway(ctx context.Context, g *gateway.Gateway, flags harnessFlags, logger *slog.Logger) error {
	addr, err := loopbackAddr(flags.listen)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(flags.tokenFile)
	if err != nil {
		return fmt.Errorf("read the token: %w", err)
	}
	token := bytes.TrimSpace(raw)
	if len(token) == 0 {
		return fmt.Errorf("the token file %s is empty", flags.tokenFile)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()
	logger.Info("legion harness: serving ACP", "address", ln.Addr().String())
	return g.Serve(ctx, ln, token)
}

// loopbackAddr is listen when it names a loopback IP and a port: Slice A's listeners serve
// clients on this machine only.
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
