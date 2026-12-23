// Command merge-window serves Dispatch's conflict worker: the merge window's conflict and
// forward-merge questions, answered from bare, blobless clones by the method of CI's former
// priority check (packages/envoy/README.md, "Merge window conflict worker").
//
//	MERGE_WINDOW_LISTEN    the address it serves on (:8780)
//	MERGE_WINDOW_GIT_DIR   where it keeps its clones (/var/lib/merge-window)
//	MERGE_WINDOW_ORIGIN    the server it fetches from (https://github.com)
//	MERGE_WINDOW_PARALLEL  how many comparisons run at once (GOMAXPROCS: the container's CPU limit)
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
	// Each request's fetch token rides the origin's requests, so plain http, which the worker reads
	// for a test's origin, may name a loopback host alone.
	if parsed, err := url.Parse(origin); err == nil && parsed.Scheme == "http" {
		if ip := net.ParseIP(parsed.Hostname()); parsed.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("MERGE_WINDOW_ORIGIN may use plain http only on a loopback host, got " + strconv.Quote(origin))
		}
	}
	server := &http.Server{Addr: addr, Handler: conflicts.NewHandler(gitDir, origin, parallel), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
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
