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

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

// harnessCommands are the constructors of `legion-harness`'s commands, in the order they were
// registered.
var harnessCommands []func(stdout, stderr io.Writer) *cobra.Command

// registerHarnessCommand adds a command under `legion-harness`. A file of this package that
// declares one calls it from its own init function, so adding a command edits no other file.
// stderr is the URL rule's writer (redact.Writer), as every command's own is.
func registerHarnessCommand(newCommand func(stdout, stderr io.Writer) *cobra.Command) {
	harnessCommands = append(harnessCommands, newCommand)
}

func init() {
	registerHarnessCommand(newHarnessGatewayCommand)
}

// newHarnessRoot is `legion-harness`, the agent harness: sessions that are ordered event logs
// in a Postgres database of their own, served to clients over ACP.
func newHarnessRoot(stdout, stderr io.Writer) *cobra.Command {
	cmd := cli.Group(&cobra.Command{
		Use:           "legion-harness",
		Short:         "run the agent harness: sessions kept as event logs in Postgres, served over ACP",
		SilenceErrors: true,
		SilenceUsage:  true,
	})
	for _, newCommand := range harnessCommands {
		cmd.AddCommand(newCommand(stdout, stderr))
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetHelpCommand(cli.NewHelpCommand())
	return cmd
}

// harnessFlags are the flags of every harness command that serves clients over ACP.
type harnessFlags struct {
	dsnFile     string
	stdio       bool
	stdioActor  string
	listen      string
	callerFlags []string
	callers     []harnessCaller
	operators   []string
	agent       string
	executorID  string
}

func (f *harnessFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database (never the agent-session database), reached directly, not through a transaction pooler, since the harness LISTENs")
	cmd.Flags().BoolVar(&f.stdio, "stdio", false, "serve one ACP connection on stdin and stdout until stdin closes; needs --stdio-actor")
	cmd.Flags().StringVar(&f.stdioActor, "stdio-actor", "", "the person or service using --stdio (person:<lowercase-email> or service:<name>)")
	cmd.Flags().StringVar(&f.listen, "listen", "", "serve ACP connections on this loopback address (127.0.0.1:<port> or [::1]:<port>); needs --caller")
	cmd.Flags().StringArrayVar(&f.callerFlags, "caller", nil, "ACTOR=FILE for a person or service using --listen; repeat for each caller, with a distinct token in each file")
	cmd.Flags().StringArrayVar(&f.operators, "operator", nil, "a lowercase email address allowed to act on any session; repeat for each operator")
	cmd.Flags().StringVar(&f.agent, "agent", "", "the agent definition of a session whose session/new names none")
	cmd.Flags().StringVar(&f.executorID, "executor-id", "", "the executor whose directory a session/new's cwd is, when it names no workspace")
}

type gatewayEndpoint struct {
	address    string
	stdioActor event.Actor
	callers    []access.Caller
}

// check validates the transport and its callers before opening the log: stdio needs its own
// actor, and a loopback listener needs a token file for each caller.
func (f harnessFlags) check() (gatewayEndpoint, error) {
	hasCallers := len(f.callerFlags) != 0 || len(f.callers) != 0
	switch {
	case f.dsnFile == "":
		return gatewayEndpoint{}, errors.New("--postgres-dsn-file names no file")
	case f.stdio == (f.listen != ""):
		return gatewayEndpoint{}, errors.New("serve on exactly one of --stdio and --listen")
	case f.stdio && hasCallers:
		return gatewayEndpoint{}, errors.New("--caller is for --listen, not --stdio")
	case f.stdio && f.stdioActor == "":
		return gatewayEndpoint{}, errors.New("name the actor at this terminal with harness.stdio_actor or --stdio-actor")
	case !f.stdio && !hasCallers:
		return gatewayEndpoint{}, errors.New("--listen needs --caller: a client authenticates with its own token")
	}
	for _, email := range f.operators {
		if !event.Person(email).CanAct() {
			return gatewayEndpoint{}, fmt.Errorf("--operator %q must be a lowercase email address", email)
		}
	}
	if f.stdio {
		actor, err := parseHarnessActor("--stdio-actor", f.stdioActor)
		return gatewayEndpoint{stdioActor: actor}, err
	}
	addr, err := loopbackAddr(f.listen)
	if err != nil {
		return gatewayEndpoint{}, err
	}
	callers, err := f.readCallers()
	return gatewayEndpoint{address: addr, callers: callers}, err
}

func parseHarnessActor(flag, text string) (event.Actor, error) {
	actor, err := event.ParseActor(text)
	if err != nil || (actor.Kind != event.ActorPerson && actor.Kind != event.ActorService) {
		return event.Actor{}, fmt.Errorf("%s %q must name a person or service (person:<lowercase-email> or service:<name>)", flag, text)
	}
	if actor.IsUnrecorded() {
		return event.Actor{}, fmt.Errorf("%s %q is reserved for migrated records", flag, text)
	}
	return actor, nil
}

func (f harnessFlags) readCallers() ([]access.Caller, error) {
	n := len(f.callers)
	if len(f.callerFlags) != 0 {
		n = len(f.callerFlags)
	}
	callers := make([]access.Caller, n)
	seen := make(map[string]event.Actor, n)
	for i := range callers {
		var actorText, path string
		if len(f.callerFlags) != 0 {
			actorText, path, _ = strings.Cut(f.callerFlags[i], "=")
		} else {
			actorText, path = f.callers[i].Actor, f.callers[i].TokenFile
		}
		if actorText == "" || path == "" {
			return nil, errors.New("--caller needs ACTOR=FILE")
		}
		actor, err := parseHarnessActor("--caller", actorText)
		if err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("--caller %q: read the token: %w", actorText, err)
		}
		token := bytes.TrimSpace(raw)
		if len(token) == 0 {
			return nil, fmt.Errorf("--caller %q: the token file %s is empty", actorText, path)
		}
		if other, exists := seen[string(token)]; exists {
			return nil, fmt.Errorf("--caller %q and %q have the same token", other, actor)
		}
		seen[string(token)] = actor
		callers[i] = access.Caller{Actor: actor, Token: token}
	}
	return callers, nil
}

// newHarnessGatewayCommand is `legion-harness gateway`: the ACP gateway alone, for a deployment
// whose drivers and executors run in other processes.
func newHarnessGatewayCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "serve the harness's sessions over ACP on --stdio or --listen, with the drivers in other processes",
		Args:  cli.NoArguments,
	}
	var flags harnessFlags
	flags.register(cmd)
	var routes routeFlags
	routes.register(cmd)
	registerHarnessConfig(cmd, &routes.models, &flags)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarnessGateway(ctx, flags, routes, cmd.InOrStdin(), stdout, logger); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness gateway: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessGateway(ctx context.Context, flags harnessFlags, routes routeFlags, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	endpoint, err := flags.check()
	if err != nil {
		return err
	}
	stopTracing, err := startTracing(ctx, "gateway")
	if err != nil {
		return err
	}
	defer stopTracing()
	log, err := openHarnessLog(ctx, flags, sessionlog.Config{Operators: flags.operators})
	if err != nil {
		return err
	}
	defer log.Close()
	if routes.agentsDir == "" {
		return errors.New("--agents-dir names no directory; use the same agent definitions as the driver")
	}
	deployment, err := routes.deployment()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	activity, stopRelease := releaseIdleHeap(ctx, logger)
	defer stopRelease()
	g, err := gateway.New(ctx, log, gateway.Options{
		Agent: flags.agent, Executor: flags.executorID, Version: dispatchRelease(), StdioActor: endpoint.stdioActor, Logger: logger,
		Agents: definitionsIn(routes.agentsDir), Deployment: deployment, SkillDirs: routes.skillDirs,
		ConnectionActivity: activity,
	})
	if err != nil {
		return err
	}
	return serveGateway(ctx, g, endpoint, stdin, stdout, logger)
}

// openHarnessLog opens the log in the database the DSN file names, with cfg, and refuses a
// schema older than this binary's: bringing it forward is the operator's step,
// `legion-harness migrate`, since a serving role need not own the schema.
func openHarnessLog(ctx context.Context, flags harnessFlags, cfg sessionlog.Config) (*sessionlog.PG, error) {
	log, err := dialHarnessLog(ctx, flags, cfg)
	if err != nil {
		return nil, err
	}
	if err := log.CheckSchema(ctx); err != nil {
		log.Close()
		if errors.Is(err, sessionlog.ErrSchemaOld) {
			return nil, fmt.Errorf("%w; run `legion-harness migrate --postgres-dsn-file %s` first", err, flags.dsnFile)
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

// On stdio, stdout carries ACP alone.
func serveGateway(ctx context.Context, g *gateway.Gateway, endpoint gatewayEndpoint, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	var err error
	if endpoint.address == "" {
		err = g.ServeStdio(ctx, stdin, stdout)
	} else {
		err = listenGateway(ctx, g, endpoint, logger)
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func listenGateway(ctx context.Context, g *gateway.Gateway, endpoint gatewayEndpoint, logger *slog.Logger) error {
	ln, err := net.Listen("tcp", endpoint.address)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()
	logger.Info("legion-harness: serving ACP", "address", ln.Addr().String())
	return g.Serve(ctx, ln, endpoint.callers)
}

// loopbackAddr confines the listener to clients on this machine; it does not provide TLS.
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
