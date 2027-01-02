// Command envoy-agent runs beside an agent of Legion: one that Legion's launcher runs, or a conversation
// of Legion's harness. It carries the agent's Envoy messages into the conversation (package beside).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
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
	gateway := flag.String("harness-gateway", "", "the loopback address (127.0.0.1:<port>) of the gateway of Legion's harness; the messages go to the conversation that -harness-session names, by its submit method, and not to a launcher's socket")
	tokenFile := flag.String("harness-token-file", "", "the file with the token of the gateway's relay service (service:envoy)")
	session := flag.String("harness-session", "", "the session ID of the harness's conversation, which is also its session at Envoy and Dispatch")
	flag.Parse()
	s, err := settings(log, *role, *title)
	s.EveryEvent = *every
	if err == nil && (*gateway != "" || *tokenFile != "" || *session != "") {
		s.Harness, err = harness(*gateway, *tokenFile, *session, *role)
	}
	if err == nil && s.Harness == nil && s.Socket == "" {
		err = fmt.Errorf("%s is not set", legionacp.SocketVariable)
	}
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
	for name, value := range map[string]string{"ENVOY_URL": s.ListenerURL, "ENVOY_NATS_URL": hub} {
		if value == "" {
			return s, fmt.Errorf("%s is not set", name)
		}
	}
	s.NATSURLs = strings.Split(hub, ",")
	for url := range strings.SplitSeq(os.Getenv("ENVOY_NATIVE_NATS_URL"), ",") {
		if url = strings.TrimSpace(url); url != "" {
			s.NativeNATSURLs, s.NativeLogin = append(s.NativeNATSURLs, url), nativeLogin
		}
	}
	var err error
	if s.Dir, err = os.Getwd(); err != nil {
		return s, err
	}
	return s, nil
}

func harness(gateway, tokenFile, session, role string) (*beside.HarnessSettings, error) {
	if role != "" {
		return nil, errors.New("-role is for an agent beside a launcher; a harness conversation takes no role here")
	}
	host, port, err := net.SplitHostPort(gateway)
	if err != nil {
		return nil, fmt.Errorf("-harness-gateway %q: %w", gateway, err)
	}
	if !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("-harness-gateway %q is not a loopback address", gateway)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, fmt.Errorf("-harness-gateway %q has no port", gateway)
	}
	id, err := uuid.Parse(session)
	if err != nil {
		return nil, fmt.Errorf("-harness-session %q is not a session ID: %w", session, err)
	}
	if tokenFile == "" {
		return nil, errors.New("-harness-token-file is not set")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("-harness-token-file: %w", err)
	}
	t := strings.TrimSpace(string(token))
	if t == "" {
		return nil, fmt.Errorf("-harness-token-file %s holds no token", tokenFile)
	}
	return &beside.HarnessSettings{Gateway: gateway, Token: t, Session: id.String()}, nil
}

func address(name string) string { return strings.TrimRight(strings.TrimSpace(os.Getenv(name)), "/") }

func login(session string) (http.RoundTripper, []bus.DialOption, error) {
	subject, err := cipherclient.OwnKeyIdentity(os.Getenv, "envoy-agent")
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
	key, err := cipherclient.OwnKeyMachineKey(os.Getenv, "envoy-agent")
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

func nativeLogin(session string, replaces []string) (beside.NativeLogin, error) {
	client, err := cipherclient.NewSessionClient(os.Getenv, session, beside.MailPaths, replaces)
	if err != nil {
		return beside.NativeLogin{}, err
	}
	return beside.NativeLogin{
		Client: client, Transport: cipherclient.NewTokenTransport(client, nil),
		Credential: func() (nats.Option, natscred.Keeper) { return natscred.Session(client) },
	}, nil
}
