package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

func main() {
	slog.SetDefault(slog.New(logging.NewCloudHandler(os.Stderr)))
	if err := run(); err != nil {
		slog.Error("merge window: the worker stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	parallel, err := positiveEnv("MERGE_WINDOW_PARALLEL")
	if err != nil {
		return err
	}
	subBatches, err := positiveEnv("MERGE_WINDOW_SUB_BATCHES")
	if err != nil {
		return err
	}
	addr := cmp.Or(os.Getenv("MERGE_WINDOW_LISTEN"), ":8780")
	gitDir, err := filepath.Abs(cmp.Or(os.Getenv("MERGE_WINDOW_GIT_DIR"), "/var/lib/merge-window"))
	if err != nil {
		return errors.New("read MERGE_WINDOW_GIT_DIR: " + err.Error())
	}
	if strings.Contains(gitDir, ":") {
		return errors.New("MERGE_WINDOW_GIT_DIR must name a directory whose absolute path holds no colon, where git splits a list of directories, got " + strconv.Quote(gitDir))
	}
	origin := cmp.Or(os.Getenv("MERGE_WINDOW_ORIGIN"), "https://github.com")
	if parsed, err := url.Parse(origin); err == nil && parsed.Scheme == "http" {
		if ip := net.ParseIP(parsed.Hostname()); parsed.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("MERGE_WINDOW_ORIGIN may use plain http only on a loopback host, got " + strconv.Quote(origin))
		}
	}
	handler := conflicts.NewDiskGuardedHandler(gitDir, origin, parallel, conflicts.SubBatches(subBatches))
	stopRelay, relayStopped, err := conflicts.ReachOriginThroughRelay(handler)
	if err != nil {
		return err
	}
	defer stopRelay()
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	slog.Info("merge window: the worker serves", "address", listener.Addr().String(), "git_dir", gitDir, "origin", origin, "parallel", parallel, "sub_batches", subBatches)
	return serve(ctx, server, listener, relayStopped)
}

func serve(ctx context.Context, server *http.Server, listener net.Listener, relayStopped <-chan error) error {
	defer endMaintenance(server.Handler)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			slog.Warn("merge window: requests were still in flight when the drain's time was up", "error", err)
		}
	}()
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-relayStopped:
		return err
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	<-drained
	return nil
}

func endMaintenance(handler http.Handler) {
	conflicts.EndMaintenance(handler)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		conflicts.WaitMaintenance(handler)
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		slog.Warn("merge window: a maintenance pass had not ended 5 seconds after the worker ended it")
	}
}

func positiveEnv(name string) (int, error) {
	value := os.Getenv(name)
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0, errors.New(name + " must be a positive integer, got " + strconv.Quote(value))
	}
	return n, nil
}
