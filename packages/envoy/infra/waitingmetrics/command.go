package waitingmetrics

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const usageText = "usage: envoy-infra waiting-items-metrics --monitor <http URL> --account <account> --listen <address>\n"

// Command serves Handler's metrics until ctx ends.
func Command(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("waiting-items-metrics", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var monitor, account, address string
	fs.StringVar(&monitor, "monitor", "", "the local hub monitoring URL")
	fs.StringVar(&account, "account", "", "the NATS account that should hold the store")
	fs.StringVar(&address, "listen", "", "the metrics listener address")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = io.WriteString(stderr, usageText)
		return 0
	}
	if err != nil || fs.NArg() != 0 || monitor == "" || account == "" || address == "" {
		_, _ = io.WriteString(stderr, usageText)
		return 2
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	handler, err := Handler(monitor, account, client, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "waiting-items-metrics: %v\n", err)
		return 2
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "waiting-items-metrics: could not listen")
		return 1
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		_, _ = fmt.Fprintln(stderr, "waiting-items-metrics: HTTP serving failed")
		return 1
	}
	return 0
}
