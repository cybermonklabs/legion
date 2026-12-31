// Command envoy-agent runs beside an agent that Legion's launcher runs. It carries the agent's Envoy
// messages into the conversation (package beside).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/beside"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/natscred"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	err := run(log)
	if err == nil {
		return
	}
	if !errors.Is(err, beside.ErrSessionEnded) {
		log.Error("envoy-agent ends", "error", err)
	}
	// Status 0 tells the launcher that everything is given back (legionacp.ResumedVariable).
	os.Exit(1)
}

func run(log *slog.Logger) error {
	settings := beside.Settings{
		Socket: os.Getenv(legionacp.SocketVariable), AgentSocket: os.Getenv("ENVOY_AGENT_SOCKET"), ListenerURL: address("ENVOY_URL"), DispatchURL: address("DISPATCH_URL"),
		Title: os.Getenv("ENVOY_SESSION_TITLE"), StateDir: os.Getenv("AGENT_ACP_STATE_DIR"), Version: buildversion.String(), Login: login, Log: log,
		Resumed: os.Getenv(legionacp.ResumedVariable) == "1",
	}
	hub := os.Getenv("ENVOY_NATS_URL")
	for name, value := range map[string]string{legionacp.SocketVariable: settings.Socket, "ENVOY_URL": settings.ListenerURL, "ENVOY_NATS_URL": hub} {
		if value == "" {
			return fmt.Errorf("%s is not set", name)
		}
	}
	settings.NATSURLs = strings.Split(hub, ",")
	var err error
	if settings.Dir, err = os.Getwd(); err != nil {
		return err
	}
	if settings.Title == "" {
		settings.Title = filepath.Base(settings.Dir)
	}
	return beside.Run(context.Background(), settings)
}

func address(name string) string { return strings.TrimRight(strings.TrimSpace(os.Getenv(name)), "/") }

// login is the login of the agent's own session, from the secrets broker.
func login(session string) (http.RoundTripper, []bus.DialOption, error) {
	subject, err := cipherclient.MachineIdentity(os.Getenv)
	if err != nil {
		return nil, nil, err
	}
	if subject == nil {
		return nil, nil, fmt.Errorf("%s names no identity, so the agent has no login at Envoy", cipherclient.IdentityVar)
	}
	projects, err := cipherclient.TradeProjects(os.Getenv)
	if err != nil {
		return nil, nil, err
	}
	key, err := cipherclient.MachineKey(os.Getenv)
	if err != nil {
		return nil, nil, err
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(os.Getenv(cipherclient.BrokerURLVar)), Key: key, Subject: subject, Session: session,
		Projects: projects, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, nil, err
	}
	option, keeper := natscred.Session(client)
	return cipherclient.NewTokenTransport(client, nil), []bus.DialOption{bus.WithCredential(option, keeper)}, nil
}
