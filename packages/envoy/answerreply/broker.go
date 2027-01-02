package answerreply

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
)

// BrokerCredential presents client's broker-issued access token to Dispatch as Dispatch reads a
// session's own credential: `Authorization: DPoP <token>` with a new DPoP proof for each request,
// signed with the key the token is bound to over the request's method and URL, with a fresh jti
// and the token's hash. It is the transport the daemon's own Dispatch clients send through
// (cipherclient.NewTokenTransport), which also trades again for a token that Dispatch answers is
// not live. Dispatch binds a keyed reply only to a proven session credential, so a bearer token
// (a personal token to Dispatch) is refused REPLY_FORBIDDEN.
func BrokerCredential(client *cipherclient.Client) Credential { return brokerCredential{client} }

type brokerCredential struct{ client *cipherclient.Client }

func (b brokerCredential) Transport(base http.RoundTripper) http.RoundTripper {
	return cipherclient.NewTokenTransport(b.client, base)
}

// BrokerClient is the broker client of the session that the standard broker environment names, as
// getenv reads it:
//   - AGENT_SECRETS_MACHINE_IDENTITY=token-file: the token file that the session runtime issues and
//     renews (CIPHER_TOKEN_FILE), for the session AGENT_SECRETS_SESSION, bound to the key
//     AGENT_SECRETS_KEY_DIR/key.pem.
//   - another machine identity (kubernetes in a role pod): a trade at the broker AGENT_SECRETS_URL
//     of that identity's token for a token of the session AGENT_SECRETS_SESSION, bound to the key
//     AGENT_SECRETS_KEY_DIR/key.pem, as a role pod's launcher trades to post as its session.
func BrokerClient(getenv func(string) string) (*cipherclient.Client, error) {
	if strings.TrimSpace(getenv(cipherclient.IdentityVar)) == cipherclient.IdentityTokenFile {
		return cipherclient.NewTokenFileClient(getenv, false, "")
	}
	subject, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	if subject == nil {
		return nil, fmt.Errorf("%s names no identity to present to Dispatch", cipherclient.IdentityVar)
	}
	broker := strings.TrimSpace(getenv(cipherclient.BrokerURLVar))
	if broker == "" {
		return nil, fmt.Errorf("%s is required to trade for a session's token", cipherclient.BrokerURLVar)
	}
	session := cipherclient.TradeSession(getenv, "")
	if session == "" {
		return nil, errors.New(cipherclient.SessionVar + " names no session whose token to trade for")
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, err
	}
	return cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker), Key: key, Subject: subject, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
}
