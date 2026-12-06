// Command merge-window serves Dispatch's conflict worker: the merge window's conflict and
// forward-merge questions, answered from bare, blobless clones by the method of
// .github/scripts/priority-conflicts.sh (packages/envoy/README.md, "Merge window conflict worker").
//
//	MERGE_WINDOW_LISTEN     the address it serves on (:8780)
//	MERGE_WINDOW_LISTEN_FD  an inherited listening TCP socket, by descriptor number, it serves on
//	                        in place of binding, for a test harness that holds the port; with it
//	                        MERGE_WINDOW_LISTEN, when set and not empty, must name the socket's
//	                        address, and a descriptor that is no listening TCP socket refuses the
//	                        start, with nothing bound in its place
//	MERGE_WINDOW_GIT_DIR    where it keeps its clones (/var/lib/merge-window)
//	MERGE_WINDOW_ORIGIN     the server it fetches from (https://github.com)
//	MERGE_WINDOW_PARALLEL   how many comparisons run at once (GOMAXPROCS: the container's CPU limit)
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/listenfd"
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
	inherited, err := inheritedListener(os.LookupEnv)
	if err != nil {
		return err
	}
	addr := cmp.Or(os.Getenv("MERGE_WINDOW_LISTEN"), ":8780")
	served := []any{"address", addr}
	if inherited != nil {
		addr = inherited.Addr().String()
		served = []any{"address", addr, "inherited", "MERGE_WINDOW_LISTEN_FD=" + os.Getenv("MERGE_WINDOW_LISTEN_FD")}
	}
	gitDir := cmp.Or(os.Getenv("MERGE_WINDOW_GIT_DIR"), "/var/lib/merge-window")
	origin := cmp.Or(os.Getenv("MERGE_WINDOW_ORIGIN"), "https://github.com")
	server := &http.Server{Addr: addr, Handler: conflicts.NewHandler(gitDir, origin, parallel), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// A signal drains the server for up to 10 s: Shutdown makes the serve below return at once, and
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
	slog.Info("merge window: the worker serves", append(served, "git_dir", gitDir, "origin", origin, "parallel", parallel)...)
	if inherited != nil {
		err = server.Serve(inherited)
	} else {
		err = server.ListenAndServe()
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	return nil
}

// inheritedListener is the listener the worker serves on in place of binding: the inherited
// socket MERGE_WINDOW_LISTEN_FD names, looked up by lookup, adopted at its own address
// (listenfd.Inspect, listenfd.Adopt), and nil where the variable is unset. MERGE_WINDOW_LISTEN,
// when set and not empty beside it, must name the socket's address, as DISPATCH_LISTEN_HOST and
// DISPATCH_PORT must name Dispatch's: no default stands in for it. A descriptor that is no
// listening TCP socket, and a MERGE_WINDOW_LISTEN that names another address, are refused, and
// nothing is bound in the socket's place.
func inheritedListener(lookup func(string) (string, bool)) (net.Listener, error) {
	descriptor, set := lookup("MERGE_WINDOW_LISTEN_FD")
	if !set {
		return nil, nil
	}
	socket, err := listenfd.Inspect("MERGE_WINDOW_LISTEN_FD", descriptor)
	if err != nil {
		return nil, err
	}
	if listen, _ := lookup("MERGE_WINDOW_LISTEN"); listen != "" {
		host, port, err := net.SplitHostPort(listen)
		if err != nil {
			return nil, fmt.Errorf("MERGE_WINDOW_LISTEN=%q is no host and port: with %s it must be the socket's address: %w", listen, socket, err)
		}
		if err := socket.CheckAgainst(
			listenfd.Setting{Name: "MERGE_WINDOW_LISTEN's host", Value: host, Set: true},
			listenfd.Setting{Name: "MERGE_WINDOW_LISTEN's port", Value: port, Set: true},
		); err != nil {
			return nil, err
		}
	}
	return listenfd.Adopt(socket)
}
