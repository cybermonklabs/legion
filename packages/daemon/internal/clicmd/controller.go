package clicmd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"path/filepath"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func LoadControllerConfig(configPath, daemonURL string) (config.ControllerConfig, error) {
	absolute, err := filepath.EvalSymlinks(configPath)
	if err == nil {
		absolute, err = filepath.Abs(absolute)
	}
	if err != nil {
		return config.ControllerConfig{}, fmt.Errorf("controller configuration %s could not be read: %w", configPath, err)
	}
	return config.LoadController(absolute, daemonURL)
}

type BrokerTrade struct {
	Client   *cipherclient.Client
	Broker   cipheraddr.Address
	Identity cipherclient.Source
}

func MachineBrokerTrade(getenv func(string) string, session, uses, whose string) (BrokerTrade, error) {
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return BrokerTrade{}, err
	}
	if identity == nil {
		return BrokerTrade{}, fmt.Errorf("dispatch_token_broker is set, so %s, and %s names none", uses, cipherclient.IdentityVar)
	}
	broker := cipheraddr.New(getenv(cipherclient.BrokerURLVar))
	if broker.Empty() {
		return BrokerTrade{}, fmt.Errorf("%s names the identity this machine proves, so %s must name the secrets broker it proves it to",
			cipherclient.IdentityVar, cipherclient.BrokerURLVar)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return BrokerTrade{}, fmt.Errorf("make the key %s trade is proved with: %w", whose, err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: broker, Key: key, Subject: identity, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return BrokerTrade{}, err
	}
	return BrokerTrade{Client: client, Broker: broker, Identity: identity}, nil
}
