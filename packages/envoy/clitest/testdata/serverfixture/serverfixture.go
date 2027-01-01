// Package serverfixture is the server of the clitest server fixtures: fixture-server, a
// serverentry program that takes the options -poll and -label. When it starts, it reads its
// settings file and contacts once each endpoint that FIXTURE_DATABASE_URL (a URL) and
// FIXTURE_SOCKET (a Unix socket's path) name, then exits 0. It imports no cobra.
package serverfixture

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/serverentry"
)

// New returns the server's declaration and its start function.
func New() (serverentry.Server, func() int) {
	options := flag.NewFlagSet("fixture-server", flag.ContinueOnError)
	poll := options.Duration("poll", time.Second, "how often the server polls its database")
	options.String("label", "fixture", "the server's `label` in its log")
	server := serverentry.Server{
		Name:            "fixture-server",
		Serves:          "the clitest fixture's database",
		SettingsCommand: "fixture-server-settings check",
		Options:         options,
	}
	return server, func() int { return Start(*poll) }
}

// Start reads the settings file and contacts each endpoint once.
func Start(poll time.Duration) int {
	settings := filepath.Join(serverentry.Getenv("XDG_CONFIG_HOME"), "fixture-server", "settings.json")
	if _, err := os.ReadFile(settings); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "fixture-server: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	contacted := 0
	for _, endpoint := range []struct{ variable, network string }{{"FIXTURE_DATABASE_URL", "tcp"}, {"FIXTURE_SOCKET", "unix"}} {
		value := serverentry.Getenv(endpoint.variable)
		if value == "" {
			continue
		}
		if err := Contact(ctx, endpoint.network, value); err != nil {
			fmt.Fprintf(os.Stderr, "fixture-server: %s: %v\n", endpoint.variable, err)
			return 1
		}
		contacted++
	}
	fmt.Printf("fixture-server started, polling every %s, after %d contact(s)\n", poll, contacted)
	return 0
}

// Contact makes one GET request to the URL value over TCP, or over the Unix socket at value.
func Contact(ctx context.Context, network, value string) error {
	url := value + "/start"
	transport := &http.Transport{DisableKeepAlives: true}
	if network == "unix" {
		url = "http://fixture-server/start"
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", value)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return err
	}
	return response.Body.Close()
}
