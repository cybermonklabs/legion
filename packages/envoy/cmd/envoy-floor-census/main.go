// Command envoy-floor-census reads which listeners one NATS hub holds below the listener protocol
// floor, and which build of the auth callout serves it, from the monitoring port of each of the
// hub's servers. It logs every whole census and serves on /metrics the series that the alert rules
// of packages/envoy/alerts read. It holds no NATS credential, since the request that asks a hub for
// the same list needs the system account, which can also reconfigure the hub.
//
// With ENVOY_FLOOR_CENSUS_READER_ADDR it is instead the reader of one server, inside that server's
// pod: it answers a census in another pod with the connections of that server that a census records
// and a count of the rest, so a hub whose monitoring port no other pod may read has a census too.
// README.md has its settings, its record and its series.
//
// It takes no command-line argument: every setting is a variable of its environment. It exits 2 for
// a refused setting, 1 when it cannot serve on its address, and 0 at SIGTERM or an interrupt.
package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
)

const (
	exitStopped = 0
	exitFailed  = 1
	exitRefused = 2
)

func main() {
	ctx, stop := serviceboot.SignalContext(context.Background())
	code := run(ctx, os.Getenv, os.Stderr)
	stop()
	os.Exit(code)
}

func run(parent context.Context, getenv func(string) string, logs io.Writer) int {
	logger := slog.New(logging.NewCloudHandler(logs))
	values, err := loadSettings(getenv)
	if err != nil {
		logger.Error("floor census settings refused", "error", err)
		return exitRefused
	}
	listener, err := net.Listen("tcp", values.addr)
	if err != nil {
		logger.Error("floor census cannot serve on its address", "setting", values.addrSetting, "error", err)
		return exitFailed
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	work := func(ctx context.Context) { <-ctx.Done() }
	if values.isReader() {
		mux.Handle("GET "+readerPath, podReader{server: values.servers[0], pages: newConnzReader(), logger: logger})
	} else {
		registry := metrics.New()
		mux.Handle("GET /metrics", registry.Handler())
		work = newCensus(values, registry, logger).run
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			cancel(err)
		}
	}()
	logger.Info("floor census listening", "addr", listener.Addr().String(), "setting", values.addrSetting)
	work(ctx)
	_ = server.Close()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		logger.Error("floor census stopped serving", "error", err)
		return exitFailed
	}
	return exitStopped
}
