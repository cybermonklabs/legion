// cover_control.go, a browser-cover plant: copied into packages/envoy/cmd/dispatch by the
// browser-cover Job's pod, never committed. Under BROWSERSELECT_COVER_DIR it serves a Unix socket
// that writes this process's coverage counters to a named directory and clears them, so the
// browser harness can read what each row executed in the server. The binary is built with
// `go build -cover -covermode=atomic`, which ClearCounters needs.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/coverage"
	"strings"
	"sync"
	"time"
)

var browserSelectName = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}$`)

func init() {
	dir := os.Getenv("BROWSERSELECT_COVER_DIR")
	if dir == "" {
		return
	}
	// A stack's server (started by globalSetup) is named by its port; a server a worker started
	// itself carries the worker's TEST_PARALLEL_INDEX.
	proc := fmt.Sprintf("g%d", os.Getpid())
	if worker := os.Getenv("TEST_PARALLEL_INDEX"); worker != "" {
		proc = fmt.Sprintf("w%s-%d", worker, os.Getpid())
	} else if port := os.Getenv("DISPATCH_PORT"); port != "" {
		proc = "p" + port
	}
	for _, sub := range []string{"s", "id"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "browserselect: %v\n", err)
			return
		}
	}
	// Who this process is, for a coverage file the runtime writes at its exit (GOCOVERDIR), which
	// names it by its pid alone.
	_ = os.WriteFile(filepath.Join(dir, "id", fmt.Sprint(os.Getpid())),
		[]byte(fmt.Sprintf("%s %d %s\n", proc, time.Now().UnixMilli(), strings.Join(os.Args[1:], " "))), 0o644)
	socket := filepath.Join(dir, "s", proc+".sock")
	_ = os.Remove(socket)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "browserselect: listen %s: %v\n", socket, err)
		return
	}
	var mu sync.Mutex
	started := false
	write := func(name string) error {
		target := filepath.Join(dir, "c", fmt.Sprintf("%s-%d", proc, os.Getpid()), name)
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
		if err := coverage.WriteCountersDir(target); err != nil {
			return err
		}
		return coverage.ClearCounters()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/flush", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if !browserSelectName.MatchString(name) {
			http.Error(w, "bad name", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if !started {
			meta := filepath.Join(dir, "meta")
			if err := os.MkdirAll(meta, 0o755); err != nil {
				http.Error(w, "meta: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if err := coverage.WriteMetaDir(meta); err != nil {
				http.Error(w, "meta: "+err.Error(), http.StatusInternalServerError)
				return
			}
			// Everything the process ran before its first flush: its start-up, which every row of
			// its stack depends on.
			if err := write("_startup"); err != nil {
				http.Error(w, "startup: "+err.Error(), http.StatusInternalServerError)
				return
			}
			started = true
		}
		if err := write(name); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	go func() { _ = http.Serve(listener, mux) }()
}
