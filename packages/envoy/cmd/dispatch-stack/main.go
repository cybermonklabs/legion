// Command dispatch-stack starts the stacks Dispatch's browser harness runs against
// (packages/dispatch/e2e), and builds the binaries it starts them from. It is a test fixture, not a
// product: nothing deployed runs it. The library it runs is internal/dispatchstack, whose package
// comments say what a stack is, the order its services start in and the lines this command writes.
//
//	dispatch-stack build --out <dir>
//	dispatch-stack [--stacks <n>] [--bus] [--components <list>] [--log-dir <dir>]
//	               [--manifest-file <path>] [--listen-from <unix socket>] [--own-database <name>]
//	               [--no-peers] [--bin-dir <dir>] [--dispatch-dir <dir>]
//
// build builds dispatch-stack, dispatchd-test (cmd/dispatch with the testhooks tag),
// dev-oidc-issuer, cipherd and requestseed into <dir>, with CGO_ENABLED=0, from packages/envoy, the
// directory it runs in: `go run ./cmd/dispatch-stack build --out <dir>` is CI's build and a local
// run's.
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
	if len(args) > 0 && args[0] == "build" {
		return build(ctx, args[1:], stderr)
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
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dispatch-stack: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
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
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dispatch-stack build: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	if *out == "" {
		fmt.Fprintln(stderr, "dispatch-stack build: --out names the directory the binaries go into")
		return exitUsageError
	}
	return exitCode(dispatchstack.Build(ctx, ".", *out, stderr), stderr)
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
