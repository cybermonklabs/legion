// Package serverfixture is the server of the clitest server fixtures: fixture-server, a
// serverentry program that takes the options -poll and -label. When it starts, it reads its
// settings file and contacts once each endpoint that FIXTURE_DATABASE_URL (a URL) and
// FIXTURE_SOCKET (a Unix socket's path) name, with a GET of /start?label=LABEL&poll=POLL that
// names the options it parsed, then exits 0. It imports no cobra.
package serverfixture

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/serverentry"
)

// New returns the server's declaration and its start function.
func New() (serverentry.Server, func() int) {
	options := flag.NewFlagSet("fixture-server", flag.ContinueOnError)
	poll := options.Duration("poll", time.Second, "how often the server polls its database")
	label := options.String("label", "fixture", "the server's `label` in its log")
	server := serverentry.Server{
		Name:            "fixture-server",
		Serves:          "the clitest fixture's database",
		SettingsCommand: "fixture-server-settings check",
		Options:         options,
	}
	return server, func() int { return Start(*poll, *label) }
}

// Start reads the settings file and contacts each endpoint once with the options it was given.
func Start(poll time.Duration, label string) int {
	settings := filepath.Join(serverentry.Getenv("XDG_CONFIG_HOME"), "fixture-server", "settings.json")
	if _, err := os.ReadFile(settings); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "fixture-server: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	contacted := 0
	start := url.Values{"label": {label}, "poll": {poll.String()}}
	for _, endpoint := range []struct{ variable, network string }{{"FIXTURE_DATABASE_URL", "tcp"}, {"FIXTURE_SOCKET", "unix"}} {
		value := serverentry.Getenv(endpoint.variable)
		if value == "" {
			continue
		}
		if err := contact(ctx, endpoint.network, value, start.Encode()); err != nil {
			fmt.Fprintf(os.Stderr, "fixture-server: %s: %v\n", endpoint.variable, err)
			return 1
		}
		contacted++
	}
	fmt.Printf("fixture-server started, polling every %s, after %d contact(s)\n", poll, contacted)
	return 0
}

// Contact makes one GET request of /start to the URL value over TCP, or over the Unix socket at
// value.
func Contact(ctx context.Context, network, value string) error {
	return contact(ctx, network, value, "")
}

func contact(ctx context.Context, network, value, query string) error {
	target := value + "/start"
	transport := &http.Transport{DisableKeepAlives: true}
	if network == "unix" {
		target = "http://fixture-server/start"
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", value)
		}
	}
	if query != "" {
		target += "?" + query
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return err
	}
	return response.Body.Close()
}
