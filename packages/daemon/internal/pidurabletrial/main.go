// Package pidurabletrial runs the daemon's answer loop, and serves its tools, for the trial that
// compares Pi Durable with it.
package pidurabletrial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/pflag"
)

const subcommands = "migrate, register, daemon, tools, gh and dispatch"

// Main runs the answer-trial command with the arguments after its name, and returns its exit status.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx := context.Background()
	name := "answer-trial"
	var err error
	switch {
	case len(args) == 0:
		err = fmt.Errorf("name a subcommand: %s", subcommands)
	case args[0] == "gh", args[0] == "dispatch":
		name = args[0]
		err = runStandIn(ctx, args[0], args[1:], stdin, stdout)
	default:
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		err = runTrial(ctx, args[0], args[1:], stdout, slog.New(slog.NewJSONHandler(stderr, nil)))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

func runStandIn(ctx context.Context, name string, args []string, stdin io.Reader, stdout io.Writer) error {
	flags := pflag.NewFlagSet(name, pflag.ContinueOnError)
	address := flags.String("destination", "", "the destination's URL")
	realGH := ""
	if name == "gh" {
		flags.StringVar(&realGH, "gh", "", "the real gh, run for --help alone")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *address == "" {
		return errors.New("--destination is required")
	}
	to := newDestination(*address, name)
	if name == "dispatch" {
		return runDispatch(ctx, to, flags.Args(), stdin, stdout)
	}
	return runGH(ctx, to, realGH, flags.Args(), stdin, stdout)
}

func runTrial(ctx context.Context, name string, args []string, stdout io.Writer, log *slog.Logger) error {
	flags := pflag.NewFlagSet("answer-trial "+name, pflag.ContinueOnError)
	var run func() error
	switch name {
	case "migrate":
		run = migrateCommand(ctx, flags, stdout)
	case "register":
		run = registerCommand(ctx, flags)
	case "daemon":
		run = daemonCommand(ctx, flags, log)
	case "tools":
		run = toolsCommand(ctx, flags, log)
	default:
		return fmt.Errorf("no subcommand %q: name one of %s", name, subcommands)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%s takes flags alone, and not %q", name, flags.Args())
	}
	var missing []string
	flags.VisitAll(func(f *pflag.Flag) {
		if f.Value.String() == "" && (f.Changed || !optionalFlags[f.Name]) {
			missing = append(missing, "--"+f.Name)
		}
	})
	if len(missing) > 0 {
		return fmt.Errorf("%s needs %s", name, strings.Join(missing, ", "))
	}
	return run()
}

func migrateCommand(ctx context.Context, flags *pflag.FlagSet, stdout io.Writer) func() error {
	dsnFile := flags.String("store-dsn-file", "", "the file that holds the daemon store's database URL")
	return func() error {
		st, err := openStore(ctx, *dsnFile)
		if err != nil {
			return err
		}
		defer st.Close()
		applied, err := st.Migrate(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "applied %d migrations\n", applied)
		return err
	}
}

func registerCommand(ctx context.Context, flags *pflag.FlagSet) func() error {
	dsnFile := flags.String("store-dsn-file", "", "the file that holds the daemon store's database URL")
	session := flags.String("session", "", "the stopped agent's session id")
	issue := flags.String("issue", "", "the agent's issue")
	role := flags.String("role", "", "the agent's role")
	return func() error {
		st, err := openStore(ctx, *dsnFile)
		if err != nil {
			return err
		}
		defer st.Close()
		return register(ctx, st, *session, *issue, *role)
	}
}

const (
	messageFlag  = "message"
	portFileFlag = "port-file"
	keyFlag      = "key"
)

var optionalFlags = map[string]bool{messageFlag: true, portFileFlag: true, keyFlag: true}

func servingFlags(flags *pflag.FlagSet) *serving {
	var at serving
	flags.StringVar(&at.Address, "listen", "", "the address to serve on, whose port 0 is any free port")
	flags.StringVar(&at.PortFile, portFileFlag, "", "the file to write the port in, as decimal digits, once the server listens")
	flags.StringVar(&at.Key, keyFlag, "", "the path segment below which alone the server answers")
	return &at
}

func toolFlags(flags *pflag.FlagSet, cfg *toolConfig) {
	flags.StringVar(&cfg.Dir, "dir", "", "the directory this process writes in, its own alone")
	flags.StringVar(&cfg.ModelURL, "model-url", "", "the Anthropic Messages API's base URL, without /v1")
	flags.StringVar(&cfg.Model, "model", "", "the model, as anthropic/<model>")
	flags.StringVar(&cfg.Destination, "destination", "", "the destination's URL")
	flags.StringVar(&cfg.Legion, "legion", "", "the legion command")
	flags.StringVar(&cfg.GH, "gh", "", "the real gh, run for --help alone")
}

func daemonCommand(ctx context.Context, flags *pflag.FlagSet, log *slog.Logger) func() error {
	var cfg daemonConfig
	toolFlags(flags, &cfg.toolConfig)
	at := servingFlags(flags)
	flags.StringVar(&cfg.StoreDSNFile, "store-dsn-file", "", "the file that holds the daemon store's database URL")
	flags.StringVar(&cfg.SessionDSNFile, "session-dsn-file", "", "the file that holds the session table's database URL")
	flags.StringVar(&cfg.OMP, "omp", "", "the Oh My Pi that resumes the conversation")
	flags.DurationVar(&cfg.Sweep, "sweep", 2*time.Second, "how often the loop reads the open questions")
	return func() error {
		if err := errors.Join(cfg.resolve(), at.prepare()); err != nil {
			return err
		}
		d, err := newDaemon(ctx, cfg, log)
		if err != nil {
			return err
		}
		defer d.close()
		return d.run(ctx, *at)
	}
}

func toolsCommand(ctx context.Context, flags *pflag.FlagSet, log *slog.Logger) func() error {
	var cfg toolsConfig
	toolFlags(flags, &cfg.toolConfig)
	at := servingFlags(flags)
	flags.StringVar(&cfg.Question, "question", "", "the question's id, which each write's footer names")
	flags.StringVar(&cfg.Session, "session", "", "the stopped agent's session id")
	flags.StringVar(&cfg.Issue, "issue", "", "the agent's issue")
	flags.StringVar(&cfg.Role, "role", "", "the agent's role")
	flags.StringVar(&cfg.Message, messageFlag, "", "the message asked, which the dispatch tool then refuses to reply to, as the daemon's does")
	return func() error {
		if err := errors.Join(cfg.resolve(), at.prepare()); err != nil {
			return err
		}
		server, err := newToolServer(ctx, cfg, log)
		if err != nil {
			return err
		}
		return errors.Join(serve(ctx, *at, server.handler(), log), server.opened.close())
	}
}

func (c *toolConfig) resolve() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(c.Dir)
	if err != nil {
		return err
	}
	c.Self, c.Dir = self, dir
	return nil
}
