package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"text/tabwriter"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/server"
	"github.com/cybermonklabs/legion/packages/envoy/internal/serviceboot"
)

const name = "envoy-role-service"

const stopGrace = 15 * time.Second

func main() {
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	slog.SetDefault(logger)
	var flagOutput bytes.Buffer
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(&flagOutput)
	flags.Usage = func() { usage(flags.Output()) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = stdout.Write(flagOutput.Bytes())
			return 0
		}
		_, _ = stderr.Write(flagOutput.Bytes())
		return 2
	}
	if flags.NArg() != 0 {
		logger.Error("role service arguments refused", "error", "unexpected argument")
		return 2
	}
	values, err := server.ReadSettings(environ)
	if err != nil {
		logger.Error("role service settings refused", "error", err)
		return 2
	}
	replica, err := os.Hostname()
	if err != nil {
		logger.Warn("role service lines name no replica: the host name is unreadable", "error", err)
	}
	lines := &eventline.StopWindow{}
	lines.Watch(ctx, func(arrived time.Time) time.Time { return arrived.Add(stopGrace) })
	eventline.Start(eventline.RoleService, replica)
	defer lines.StopLog()
	if err := server.Run(ctx, values, logger); err != nil {
		logger.Error("role service failed", "error", err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nSay who holds each role, keep its messages, and pass a send or a question about any other role on to a listener.\nThe service reads only these settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range server.Settings() {
		fmt.Fprintf(table, "  %s\t%s (default: %s; %s)\n", row.Name, row.Description, row.Default, row.RuleText)
	}
	_ = table.Flush()
}
