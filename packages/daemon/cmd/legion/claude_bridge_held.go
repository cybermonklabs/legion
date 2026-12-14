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

// claudeBridgeHeldClient is the client `legion claude-bridge` makes its held reports to Dispatch
// with (claudebridge.HeldReporterConfig.HTTP), carrying a credential that names sessionID, the
// bridge's own Claude Code session: Dispatch takes a held report only from the attempt's own
// session. It is nil, with one line on stderr naming what the pane lacks, where the pane gives
// the bridge no Dispatch or no credential, and the bridge then reports no held state.
//
// In a pod under DISPATCH_TOKEN_BROKER=1 it trades the role's pod identity at the secrets broker
// for a DPoP-bound token naming sessionID, proving the role's own key (cipherclient.MachineKey),
// which is the key the pod's registration of that session names. As the Envoy client does under
// that setting, it reads no bearer then, and a pod whose trade cannot be set up gets no client
// rather than one presenting some other credential. Under tmux the pane's DISPATCH_TOKEN_FILE is
// its one Dispatch credential, presented as a bearer; Dispatch takes the session from each
// report's body there.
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
		// Its value is not quoted: a token pasted into the wrong variable would be printed.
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
	// The bridge only reports to Dispatch: it enrols no session and reads no secret, so it
	// declines the launcher credential, which would add an operator-visible row on every start.
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: sessionID,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, err
	}
	// The transport trades when a report first needs a token, under that report's own bound, so
	// a broker that is down holds neither the bridge's start nor its loop.
	return cipherclient.NewTokenTransport(client, nil), nil
}

// heldBearerTransport presents the token in file as a bearer, read again for every request, so
// a token the pane's file is rotated to is the one sent.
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
		// A RoundTripper closes the body it is given, whether it sends the request or not.
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, fmt.Errorf("read the Dispatch bearer DISPATCH_TOKEN_FILE names: %w", err)
	}
	presented := request.Clone(request.Context())
	presented.Header.Set("Authorization", "Bearer "+token)
	return t.base.RoundTrip(presented)
}
