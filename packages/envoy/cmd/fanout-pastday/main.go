// Command fanout-pastday copies one past day of Envoy's notification stream and the listener's
// registration logs, and runs the fan-out queries over the copies (README.md beside it).
//
// It is an operator tool: no image or release ships it. Every input that names a deployment, a
// credential or a place to write is a required flag, so nothing here names one.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

const usage = `usage: fanout-pastday <command> [flags]

commands:
  stream   copy the stored messages of one day of the notification stream, keeping no body
  logs     read the listener's subscribe, unsubscribe, reaper and start lines out of Cloud Logging
  gauge    read each listener pod's live-session gauge out of Cloud Monitoring
  entries  read each listener pod's lines a minute out of Cloud Monitoring, for the mask
  prepare  build each session's filter from its topics with the listener's code, and match it to the day's subjects
  query    run the past-day query files over the copies with DuckDB

Run fanout-pastday <command> -h for each command's flags.
`

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "stream":
		return runStream(ctx, args[1:], stderr)
	case "logs":
		return runLogs(ctx, args[1:], stderr)
	case "entries":
		return runEntries(ctx, args[1:], stderr)
	case "gauge":
		return runGauge(ctx, args[1:], stderr)
	case "prepare":
		return runPrepare(ctx, args[1:], stderr)
	case "query":
		return runQuery(ctx, args[1:], stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "fanout-pastday: unknown command %q\n%s", args[0], usage)
		return 2
	}
}
