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

// LoadControllerConfig reads the controller's file at configPath with the strict operator-side
// loader (config.LoadController), daemonURL as the start's --daemon-url: the path with its symbolic
// links resolved and made absolute first, a path that does not resolve refused as a file that
// could not be read. `legion controller start` (admincmd's controllerStart) and `legion
// reopened-report` (reopenedReportReader) read it so.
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

// BrokerTrade is a token client that trades this machine's own identity at the secrets broker,
// with the broker's address and the identity it proves, which its caller names in what it prints.
type BrokerTrade struct {
	Client   *cipherclient.Client
	Broker   cipheraddr.Address
	Identity cipherclient.Source
}

// MachineBrokerTrade makes the token client of a `dispatch_token_broker` route (admincmd's
// controllerDispatchBroker, legion's reopenedReportBroker): this machine's identity, which getenv
// names, the broker AGENT_SECRETS_URL names, a key of the run's own and the session name session,
// which its caller makes new on every run so that the trade takes nothing from a session's own. It
// declines the launcher credential (cipherclient.Config.NoLauncherCredential): the run enrols
// nothing, and its key dies with it. uses and whose are the caller's words in its refusals: a
// machine that proves no identity is refused as "dispatch_token_broker is set, so <uses>, and
// AGENT_SECRETS_MACHINE_IDENTITY names none", and a key it cannot make as "make the key <whose>
// trade is proved with".
func MachineBrokerTrade(getenv func(string) string, session, uses, whose string) (BrokerTrade, error) {
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return BrokerTrade{}, err
	}
	if identity == nil {
		return BrokerTrade{}, fmt.Errorf("dispatch_token_broker is set, so %s, and %s names none", uses, cipherclient.IdentityVar)
	}
	// The address may carry a user name, a password, a query or a fragment, and the caller names it
	// in its refusal and on stderr, so it is held as a cipheraddr.Address from the moment it is read:
	// each of those prints it through the Address, and only the token client reads its raw value, to
	// build its request.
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
