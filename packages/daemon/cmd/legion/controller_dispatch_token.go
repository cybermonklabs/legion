package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

var controllerDispatchTradeWait = 60 * time.Second

func init() {
	programbound.Register(&controllerDispatchTradeWait)
}

func controllerCheckSession() string { return "legion-controller-start-" + uuid.NewString() }

func controllerDispatchBroker(ctx context.Context, stderr io.Writer) error {
	daemon.RecordBrokerTLSTimeouts(&tlstimeout.Recorder{
		Client: "legion", Stderr: stderr, Start: procgroup.NoReaper,
		Curl: tlsTimeoutCurl, StampDir: tlsTimeoutStampDir, Bound: tlsTimeoutBound,
	})
	trade, err := machineBrokerTrade(os.Getenv, controllerCheckSession(),
		"the controller's Dispatch credential is this machine's own identity", "the controller's")
	if err != nil {
		return err
	}
	timed, cancel := context.WithTimeout(ctx, programbound.Of(&controllerDispatchTradeWait))
	defer cancel()
	token, err := trade.client.Token(timed)
	if err != nil {
		return fmt.Errorf("the controller's Dispatch credential cannot be minted at %s: %w", trade.broker, err)
	}
	fmt.Fprintf(stderr, "[legion] the controller's Dispatch credential is this machine's own: %s trades %s under a session name of its own for a token bound to the session's key, which the session mints and renews itself under its own session id (this check's own trade expires %s); no token is written down and no bearer is handed to Oh My Pi\n",
		trade.broker, trade.identity.Describe(), token.Expiry.UTC().Format(time.RFC3339))
	return nil
}

type brokerTrade struct {
	client   *cipherclient.Client
	broker   cipheraddr.Address
	identity cipherclient.Source
}

func machineBrokerTrade(getenv func(string) string, session, uses, whose string) (brokerTrade, error) {
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return brokerTrade{}, err
	}
	if identity == nil {
		return brokerTrade{}, fmt.Errorf("dispatch_token_broker is set, so %s, and %s names none", uses, cipherclient.IdentityVar)
	}
	broker := cipheraddr.New(getenv(cipherclient.BrokerURLVar))
	if broker.Empty() {
		return brokerTrade{}, fmt.Errorf("%s names the identity this machine proves, so %s must name the secrets broker it proves it to",
			cipherclient.IdentityVar, cipherclient.BrokerURLVar)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return brokerTrade{}, fmt.Errorf("make the key %s trade is proved with: %w", whose, err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return brokerTrade{}, err
	}
	return brokerTrade{client: client, broker: broker, identity: identity}, nil
}
