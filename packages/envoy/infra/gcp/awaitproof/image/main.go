//go:build ignore

// The workflow compiles this file explicitly, not as a package of the component.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	name := filepath.Base(os.Args[0])
	var address string
	switch name {
	case "envoy-dispatch":
		address = ":8766"
	case "envoy-listener":
		address = ":9020"
	case "cloud-sql-proxy":
		// The component supplies the real proxy's arguments. This fixture only
		// supplies its startup/liveness contract; it opens no database socket.
		address = ":9801"
	default:
		log.Fatalf("unknown fixture command %q", name)
	}
	ready := os.Getenv("AWAIT_FIXTURE_READY") == "true"
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready {
			log.Printf("%s readiness returns 503", name)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if name == "cloud-sql-proxy" {
		mux.HandleFunc("/startup", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		mux.HandleFunc("/liveness", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	}
	server := &http.Server{Addr: address, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		log.Printf("%s serving %s, ready=%t", name, address, ready)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		log.Fatal(err)
	}
}
