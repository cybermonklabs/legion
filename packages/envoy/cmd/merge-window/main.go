package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/logging"
)

func main() {
	slog.SetDefault(slog.New(logging.NewCloudHandler(os.Stderr)))
	if err := run(); err != nil {
		slog.Error("merge window: the worker stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	parallel := 0
	if value := os.Getenv("MERGE_WINDOW_PARALLEL"); value != "" {
		var err error
		parallel, err = strconv.Atoi(value)
		if err != nil || parallel <= 0 {
			return errors.New("MERGE_WINDOW_PARALLEL must be a positive integer, got " + strconv.Quote(value))
		}
	}
	addr := cmp.Or(os.Getenv("MERGE_WINDOW_LISTEN"), ":8780")
	gitDir := cmp.Or(os.Getenv("MERGE_WINDOW_GIT_DIR"), "/var/lib/merge-window")
	origin := cmp.Or(os.Getenv("MERGE_WINDOW_ORIGIN"), "https://github.com")
	newHandler := conflicts.NewHandler
	if value := os.Getenv("MERGE_WINDOW_GIT_DISK_GUARD"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("MERGE_WINDOW_GIT_DISK_GUARD must be true or false, got " + strconv.Quote(value))
		}
		if enabled {
			newHandler = conflicts.NewDiskGuardedHandler
		}
	}
	server := &http.Server{Addr: addr, Handler: newHandler(gitDir, origin, parallel), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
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
	slog.Info("merge window: the worker serves", "address", listener.Addr().String(), "git_dir", gitDir, "origin", origin, "parallel", parallel)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	return nil
}
