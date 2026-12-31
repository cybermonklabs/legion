// Command merge-window serves Dispatch's conflict worker: the merge window's conflict and
// forward-merge questions, answered from bare, blobless clones by the method of CI's former
// priority check (packages/envoy/README.md, "Merge window conflict worker").
//
//	MERGE_WINDOW_LISTEN    the address it serves on (:8780)
//	MERGE_WINDOW_GIT_DIR   where it keeps its clones (/var/lib/merge-window)
//	MERGE_WINDOW_ORIGIN    the server it fetches from (https://github.com)
//	MERGE_WINDOW_PARALLEL  how many comparisons run at once (GOMAXPROCS: the container's CPU limit)
//	MERGE_WINDOW_SUB_BATCHES  how many sub-batches a request's conflict questions split into at
//	                          most (one per comparison slot); each starts its own git processes
//	MERGE_WINDOW_BATCH_OBJECTS  1: each sub-batch writes its merge results into a throwaway object
//	                            directory, removed once it has its answers (unset: into the clone)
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
	parallel, err := positiveEnv("MERGE_WINDOW_PARALLEL")
	if err != nil {
		return err
	}
	subBatches, err := positiveEnv("MERGE_WINDOW_SUB_BATCHES")
	if err != nil {
		return err
	}
	batchObjects, err := positiveEnv("MERGE_WINDOW_BATCH_OBJECTS")
	if err != nil {
		return err
	}
	if batchObjects > 1 {
		return errors.New("MERGE_WINDOW_BATCH_OBJECTS must be 1 or unset, got " + strconv.Quote(os.Getenv("MERGE_WINDOW_BATCH_OBJECTS")))
	}
	addr := cmp.Or(os.Getenv("MERGE_WINDOW_LISTEN"), ":8780")
	gitDir := cmp.Or(os.Getenv("MERGE_WINDOW_GIT_DIR"), "/var/lib/merge-window")
	origin := cmp.Or(os.Getenv("MERGE_WINDOW_ORIGIN"), "https://github.com")
	handler := conflicts.NewHandler(gitDir, origin, parallel, conflicts.SubBatches(subBatches), conflicts.BatchObjects(batchObjects == 1))
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// A signal drains the server for up to 10 s: Shutdown makes Serve return at once, and
	// run returns only once the requests in flight have answered or the drain's time is up.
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
	slog.Info("merge window: the worker serves", "address", listener.Addr().String(), "git_dir", gitDir, "origin", origin, "parallel", parallel, "sub_batches", subBatches, "batch_objects", batchObjects == 1)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	return nil
}

// positiveEnv reads the positive integer in the environment variable name, or 0 when it is unset
// or empty.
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
