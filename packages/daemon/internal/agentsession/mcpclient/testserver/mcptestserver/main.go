// Command mcptestserver is testserver's MCP server as a process: on stdio, or with --http on
// Streamable HTTP at the address given, where it prints its endpoint URL as its first line.
// SIGUSR1 releases every block call.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver"
)

func main() {
	protocols := flag.String("protocols", "", "the protocol versions the server speaks, comma separated; every version the SDK knows when empty")
	tools := flag.String("tools", "", "the tools it serves, comma separated; all of them when empty")
	record := flag.String("record", "", "the file it appends its record lines to")
	httpAddr := flag.String("http", "", "serve Streamable HTTP at this address instead of stdio")
	bearer := flag.String("bearer", "", "with --http, the bearer token every request must carry")
	oauthClient := flag.String("oauth-client", "", "with --http, serve an authorization server beside /mcp, whose one public client is this id, and take only its tokens")
	flag.Parse()
	if err := run(*protocols, *tools, *record, *httpAddr, *bearer, *oauthClient); err != nil {
		fmt.Fprintln(os.Stderr, "mcptestserver:", err)
		os.Exit(1)
	}
}

func split(list string) []string {
	if list == "" {
		return nil
	}
	return strings.Split(list, ",")
}

func run(protocols, tools, record, httpAddr, bearer, oauthClient string) error {
	var names []testserver.Tool
	for _, t := range split(tools) {
		names = append(names, testserver.Tool(t))
	}
	s := testserver.New(split(protocols), names...)
	if record != "" {
		if _, err := s.Record(record); err != nil {
			return err
		}
	}
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	go func() {
		<-usr1
		s.Release()
	}()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if httpAddr == "" {
		return s.ServeStdio(ctx)
	}
	ln, err := net.Listen("tcp", httpAddr)
	if err != nil {
		return err
	}
	fmt.Printf("http://%s/mcp\n", ln.Addr())
	h := s.Handler()
	switch {
	case bearer != "":
		h = s.RequireBearer(bearer)
	case oauthClient != "":
		as := testserver.NewOAuthServer(map[string]string{oauthClient: ""})
		as.SetIssuer("http://" + ln.Addr().String())
		mux := http.NewServeMux()
		mux.Handle("/", as)
		mux.Handle("/mcp", s.Protected(as))
		mux.Handle(testserver.ProtectedResourcePath, s.Protected(as))
		h = mux
	}
	srv := &http.Server{Handler: h}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); err != http.ErrServerClosed {
		return err
	}
	return nil
}
