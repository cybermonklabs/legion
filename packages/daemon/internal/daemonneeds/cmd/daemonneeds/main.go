// Command daemonneeds serves what a Legion daemon needs before it starts (package daemonneeds), for a script that
// starts a real daemon and is about something else. It is a test fixture: nothing deployed runs it.
//
//	daemonneeds -dir <empty directory> [-nats <url>] [-envoy <url> -envoy-token-file <file>] PROJECT...
//
// -nats names the script's own NATS server, which holds Envoy's stream; without it, daemonneeds runs one. -envoy names
// the script's own Envoy listener, which then decides about the roles; without it, nobody holds a role.
//
// For each PROJECT it writes <dir>/PROJECT.yaml, the keys that lead the daemon of that project to the services, for
// the end of its legion.yaml. For all of them it writes <dir>/environment, one NAME=VALUE on a line, for the daemon's
// environment, and <dir>/nats-service-token, the file for nats_daemon_service_token_file. <dir>/ready comes last, once
// everything is served, and the program then runs until SIGTERM or SIGINT. A script with a Dispatch and a broker of
// its own takes the service token alone.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/daemonneeds"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "daemonneeds: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("daemonneeds", flag.ContinueOnError)
	named := flags.String("dir", "", "the empty directory for the files")
	natsURL := flags.String("nats", "", "the script's own NATS server")
	envoyURL := flags.String("envoy", "", "the script's own Envoy listener, which decides about the roles")
	envoyToken := flags.String("envoy-token-file", "", "the file of that listener's bearer token")
	if err := flags.Parse(args); err != nil {
		return err
	}
	projects := flags.Args()
	if *named == "" || len(projects) == 0 || (*envoyURL == "") != (*envoyToken == "") {
		return errors.New("usage: daemonneeds -dir DIR [-nats URL] [-envoy URL -envoy-token-file FILE] PROJECT...")
	}
	dir, err := filepath.Abs(*named)
	if err != nil {
		return err
	}
	with := daemonneeds.Options{NATS: *natsURL}
	if *envoyURL != "" {
		token, err := os.ReadFile(*envoyToken)
		if err != nil {
			return err
		}
		with.Roles = notify.New(*envoyURL, strings.TrimSpace(string(token)))
	}
	needs, err := daemonneeds.Start(dir, with, projects...)
	if err != nil {
		return err
	}
	defer needs.Stop()
	files := map[string]string{"environment": strings.Join(needs.Environment(), "\n") + "\n"}
	for _, project := range projects {
		files[project+".yaml"] = needs.Keys(project)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}
