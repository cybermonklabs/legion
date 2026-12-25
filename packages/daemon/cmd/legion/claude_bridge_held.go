package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

func claudeBridgeHeldClient(getenv func(string) string, sessionID string, stderr io.Writer) *http.Client {
	transport, err := claudeBridgeHeldTransport(getenv, sessionID)
	if err != nil {
		log.New(redact.Writer(stderr), "[claude-bridge] ", 0).Printf("reporting no held state to Dispatch: %v", err)
		return nil
	}
	return &http.Client{Transport: transport}
}

func claudeBridgeHeldTransport(getenv func(string) string, sessionID string) (http.RoundTripper, error) {
	if strings.TrimSpace(getenv("DISPATCH_URL")) == "" {
		return nil, errors.New("this pane names no DISPATCH_URL")
	}
	if sessionID == "" {
		return nil, errors.New("the bridge has no Claude Code session id to report as")
	}
	switch strings.TrimSpace(getenv("DISPATCH_TOKEN_BROKER")) {
	case "1":
	case "":
		file := strings.TrimSpace(getenv("DISPATCH_TOKEN_FILE"))
		if file == "" {
			return nil, errors.New("this pane names neither DISPATCH_TOKEN_BROKER=1 nor DISPATCH_TOKEN_FILE")
		}
		return heldBearerTransport{file: file, base: http.DefaultTransport}, nil
	default:
		return nil, errors.New("DISPATCH_TOKEN_BROKER takes 1, or is unset where DISPATCH_TOKEN_FILE names the credential")
	}
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, fmt.Errorf("DISPATCH_TOKEN_BROKER=1 makes this pod's identity the bridge's Dispatch credential, and %s names none", cipherclient.IdentityVar)
	}
	broker := cipheraddr.New(getenv(cipherclient.BrokerURLVar))
	if broker.Empty() {
		return nil, fmt.Errorf("%s names the identity this pod proves, so %s must name the secrets broker it proves it to", cipherclient.IdentityVar, cipherclient.BrokerURLVar)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, err
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: sessionID,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, err
	}
	return cipherclient.NewTokenTransport(client, nil), nil
}

type heldBearerTransport struct {
	file string
	base http.RoundTripper
}

func (t heldBearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	data, err := os.ReadFile(t.file)
	token := strings.TrimSpace(string(data))
	if err == nil && token == "" {
		err = errors.New("it holds no token")
	}
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, fmt.Errorf("read the Dispatch bearer DISPATCH_TOKEN_FILE names: %w", err)
	}
	presented := request.Clone(request.Context())
	presented.Header.Set("Authorization", "Bearer "+token)
	return t.base.RoundTrip(presented)
}
