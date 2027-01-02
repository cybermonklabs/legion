// Command envoy-login is the login of the NATS hub as a program of its own (internal/envoylogin). It answers the
// hub beside the broker, or only judges. Its command migrate makes the login's tables.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/envoylogin"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const (
	name           = "envoy-login"
	migrateCommand = "migrate"
)

func main() {
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	handler := logging.NewCloudHandlerThrough(stderr, logmask.Writer)
	logmask.SetDefault(handler)
	logger := slog.New(handler)
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		usage(stdout)
		return 0
	}
	if err != nil {
		logger.Error("envoy-login: its arguments are refused", "error", err)
		return 2
	}
	if flags.NArg() == 0 {
		return login(ctx, getenv, logger)
	}
	if flags.NArg() > 1 || flags.Arg(0) != migrateCommand {
		logger.Error("envoy-login: this release has the command "+migrateCommand+" alone, which takes no argument", "arguments", flags.NArg())
		return 2
	}
	if err := envoylogin.Migrate(ctx, getenv, stdout); err != nil {
		logger.Error("envoy-login: "+migrateCommand+" failed", "error", err)
		return 1
	}
	return 0
}

func login(ctx context.Context, getenv func(string) string, logger *slog.Logger) int {
	settings, err := envoylogin.Load(getenv)
	if err != nil {
		logger.Error("envoy-login: its settings are refused", "error", err)
		return 1
	}
	if err := envoylogin.Run(ctx, settings, logger); err != nil {
		logger.Error("envoy-login: it cannot go on", "error", err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintf(w, `usage: %[1]s
       %[1]s %[2]s

Without a command it decides sign-ins at the NATS hub beside the broker. With ENVOY_LOGIN_MODE=answer it answers them.
With ENVOY_LOGIN_MODE=judge it logs what it would have answered, and answers nobody.
The section on envoy-login in the broker's guide (docs/site/src/content/docs/broker/operate.md) lists its settings.

With %[2]s it makes the tables of the NATS login that are missing in the database of %[3]s, and prints that database's id.
A database that a later release has changed stays as it is, and the command ends with 1 where a table of this release is missing.
`, name, migrateCommand, config.NATSLoginDatabaseVariable)
}
