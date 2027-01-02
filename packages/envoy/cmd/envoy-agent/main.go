// Command envoy-agent runs beside an agent that Legion's launcher runs. It carries the agent's Envoy
// messages into the conversation (package beside).
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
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
	role := flag.String("role", "", "the role that Legion gave this agent, as Envoy names it")
	title := flag.String("title", os.Getenv("ENVOY_SESSION_TITLE"), "what Envoy and Dispatch call the agent")
	every := flag.Bool("every-event", false, "show the agent also the events of Dispatch that are quiet or its own, as Legion's controller needs them")
	flag.Parse()
	s, err := settings(log, *role, *title)
	s.EveryEvent = *every
	if err != nil {
		log.Error("envoy-agent does not start", "error", err)
		os.Exit(1)
	}
	os.Exit(beside.Main(context.Background(), s))
}

func settings(log *slog.Logger, role, title string) (beside.Settings, error) {
	s := beside.Settings{
		Socket: os.Getenv(legionacp.SocketVariable), AgentSocket: os.Getenv("ENVOY_AGENT_SOCKET"), ListenerURL: address("ENVOY_URL"), DispatchURL: address("DISPATCH_URL"),
		Title: title, StateDir: os.Getenv("AGENT_ACP_STATE_DIR"), Version: buildversion.String(), Login: login, Log: log, Role: role,
		Resumed: os.Getenv(legionacp.ResumedVariable) == "1", Viewed: true,
	}
	hub := os.Getenv("ENVOY_NATS_URL")
	for name, value := range map[string]string{legionacp.SocketVariable: s.Socket, "ENVOY_URL": s.ListenerURL, "ENVOY_NATS_URL": hub} {
		if value == "" {
			return s, fmt.Errorf("%s is not set", name)
		}
	}
	s.NATSURLs = strings.Split(hub, ",")
	var err error
	if s.Dir, err = os.Getwd(); err != nil {
		return s, err
	}
	return s, nil
}

func address(name string) string { return strings.TrimRight(strings.TrimSpace(os.Getenv(name)), "/") }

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
