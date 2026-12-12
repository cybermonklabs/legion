// Command fakegithub serves the hook inventory's fixtures for a local operator run.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/cmd/intake-hooks/internal/hookstest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	refuse := flag.String("refuse", "", "repository owner/name that answers the captured 403")
	flag.Parse()
	handler, err := hookstest.Handler(os.DirFS("cmd/intake-hooks/testdata"), *refuse)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "fakegithub listening on http://%s\n", listener.Addr())
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	if err := server.Serve(listener); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
