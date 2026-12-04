// Command dispatch-stack starts the stacks Dispatch's browser harness runs against
// (packages/dispatch/e2e), builds the binaries it starts them from, and makes and drops a database
// a row runs its own servers on. It is a test fixture, not a product: nothing deployed runs it. The
// library it runs is internal/dispatchstack, whose package comments say what a stack is, the order
// its services start in and the lines this command writes.
//
//	dispatch-stack build --out <dir>
//	dispatch-stack create-db --name <name>
//	dispatch-stack drop-db --name <name>
//	dispatch-stack [--stacks <n>] [--bus] [--components <list>] [--log-dir <dir>]
//	               [--manifest-file <path>] [--listen-from <unix socket>] [--own-database <name>]
//	               [--no-peers] [--bin-dir <dir>] [--dispatch-dir <dir>]
//
// build builds dispatch-stack, dispatchd-test (cmd/dispatch with the testhooks tag),
// dev-oidc-issuer, cipherd and requestseed into <dir>, with CGO_ENABLED=0, from packages/envoy, the
// directory it runs in: `go run ./cmd/dispatch-stack build --out <dir>` is CI's build and a local
// run's.
//
// create-db creates the database <name> on the server DATABASE_URL names, with the vector
// extension Dispatch's migrations need, as each stack's own database is made, and writes its URL,
// DATABASE_URL naming <name> in place of its own database, to standard output. drop-db drops it,
// ending every session on it first, and drops nothing where it does not exist. Each refuses a
// DATABASE_URL whose host is neither loopback nor a unix socket before it connects.
//
// Without a subcommand it starts --stacks stacks (1 by default) from the binaries in --bin-dir
// (DISPATCH_E2E_BIN_DIR when not given), reading the harness's settings from its environment, and
// serves them until SIGTERM, SIGINT or SIGHUP, which stops them and exits 0. Standard output
// carries one JSON line per stack and then {"kind":"ready"}; --manifest-file writes the same stacks
// as one document once they are ready. A start that fails exits 1, naming the service and its last
// lines on standard error, and a process that ends by itself after the ready line is named in an
// {"kind":"exited"} line, and the command stops the rest and exits 1. A usage error exits 2.
//
// --bus gives each stack a JetStream server of its own. --components starts only the parts it
// names, separated by commas: postgres, bus, envoy, github, broker, embedder, signin, dispatch,
// realbroker and plainhttp. --log-dir writes each process's output to <name>.log there, rather
// than to standard error. --listen-from takes Dispatch's listening socket from the
// scripts/e2e/lib/held-port.py keeper serving that unix socket. --own-database creates that
// database on DATABASE_URL's server at the start and drops it at the stop. --no-peers points
// Dispatch at an Envoy and a GitHub address that refuse every connection, and at no broker.
// --dispatch-dir names packages/dispatch of the checkout, whose proxies and web dist the stack
// serves (the working directory when not given).
//
// Under DISPATCH_E2E_SIGNIN=oidc a whole stack runs its sign-in issuer and two Dispatch servers
// (DISPATCH_E2E_PROCESSES=2). A run of one half takes one process: --components with signin and no
// dispatch starts the issuer alone, for the client DISPATCH_E2E_SIGNIN_CLIENT_ID and
// DISPATCH_E2E_SIGNIN_CLIENT_SECRET name, with its one callback DISPATCH_E2E_SIGNIN_CALLBACK,
// signing DISPATCH_E2E_SIGNIN_AS in as a member of DISPATCH_E2E_SIGNIN_GROUP; with dispatch and no
// signin, Dispatch signs people in at the caller's issuer on DISPATCH_E2E_SIGNIN_ISSUER_PORT, as
// that client, admitting that group, with the cookie key DISPATCH_E2E_SIGNING_KEY.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatchstack"
)

const exitUsageError = 2

func main() {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	ctx, stop := context.WithCancel(context.Background())
	// The first signal stops every stack. A second SIGTERM is its sender saying they will not
	// wait, and takes its default action; a second SIGINT or SIGHUP changes nothing, since a
	// terminal that closes can send SIGHUP twice, once itself and once from its shell.
	go func() {
		<-signals
		stop()
		for again := range signals {
			if again == syscall.SIGTERM {
				signal.Reset(syscall.SIGTERM)
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			}
		}
	}()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "build":
			return build(ctx, args[1:], stderr)
		case "create-db":
			return database(args[0], "create the database `name`", args[1:], stderr, func(name string) error {
				return dispatchstack.CreateDatabase(ctx, name, stdout)
			})
		case "drop-db":
			return database(args[0], "drop the database `name`", args[1:], stderr, func(name string) error {
				return dispatchstack.DropDatabase(ctx, name)
			})
		}
	}
	fs := flag.NewFlagSet("dispatch-stack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts dispatchstack.Options
	fs.IntVar(&opts.Stacks, "stacks", 1, "start `n` stacks, each with services of its own")
	fs.BoolVar(&opts.Bus, "bus", false, "give each stack a JetStream server of its own")
	components := fs.String("components", "", "start only these parts of a stack, a comma-separated `list` (every part when not given)")
	fs.StringVar(&opts.LogDir, "log-dir", "", "write each process's output to <name>.log in `dir`, not to standard error")
	fs.StringVar(&opts.ManifestFile, "manifest-file", "", "write the stacks to `path` once they are ready")
	fs.StringVar(&opts.ListenFrom, "listen-from", "", "serve Dispatch on the socket the held-port.py keeper at this `unix socket` holds")
	fs.StringVar(&opts.OwnDatabase, "own-database", "", "create the database `name` on DATABASE_URL's server at the start and drop it at the stop")
	fs.BoolVar(&opts.NoPeers, "no-peers", false, "point Dispatch at an Envoy and a GitHub that refuse every connection, and at no broker")
	fs.StringVar(&opts.BinDir, "bin-dir", "", "start the binaries the build subcommand wrote into `dir` (DISPATCH_E2E_BIN_DIR when not given)")
	fs.StringVar(&opts.DispatchDir, "dispatch-dir", "", "serve the proxies and web dist of packages/dispatch in `dir` (the working directory when not given)")
	if code, parsed := parse(fs, args, stderr); !parsed {
		return code
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["components"] {
		parsed, err := dispatchstack.ParseComponents(*components)
		if err != nil {
			fmt.Fprintf(stderr, "dispatch-stack: %v\n", err)
			return exitUsageError
		}
		opts.Components = parsed
	}
	return exitCode(dispatchstack.Run(ctx, opts, stdout, stderr), stderr)
}

// build is `dispatch-stack build --out <dir>`.
func build(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatch-stack build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "build the launcher's binaries into `dir`")
	if code, parsed := parse(fs, args, stderr); !parsed {
		return code
	}
	if *out == "" {
		fmt.Fprintln(stderr, "dispatch-stack build: --out names the directory the binaries go into")
		return exitUsageError
	}
	return exitCode(dispatchstack.Build(ctx, ".", *out, stderr), stderr)
}

// database is `dispatch-stack create-db --name <name>` or `dispatch-stack drop-db --name <name>`,
// subcommand, which do runs on the name --name gives, with usage the flag's text.
func database(subcommand, usage string, args []string, stderr io.Writer, do func(name string) error) int {
	fs := flag.NewFlagSet("dispatch-stack "+subcommand, flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "", usage)
	if code, parsed := parse(fs, args, stderr); !parsed {
		return code
	}
	return exitCode(do(*name), stderr)
}

// parse parses args with fs, which writes its own refusal and help to stderr, and refuses an
// argument that is no flag, naming it as fs's command. parsed is false where the command ends
// there, with code its status: 0 for -h or -help, 2 for a usage error.
func parse(fs *flag.FlagSet, args []string, stderr io.Writer) (code int, parsed bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return exitUsageError, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
		return exitUsageError, false
	}
	return 0, true
}

// exitCode is the command's status for err, which it writes to stderr: 0 for none, 2 for a
// usage error, 1 for any other.
func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "dispatch-stack: %v\n", err)
	var usage dispatchstack.UsageError
	if errors.As(err, &usage) {
		return exitUsageError
	}
	return 1
}
