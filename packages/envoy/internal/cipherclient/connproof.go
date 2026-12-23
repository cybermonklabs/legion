package cipherclient

import (
	"crypto/ecdsa"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

// ErrNoNonce is ConnectionProof's answer for a server that sent no nonce. A server sends a nonce
// whenever it has an nkey user, which a hub behind the auth service always has (the service's
// own), so no nonce means a hub with no auth service: the caller chose a session's credential for
// a hub that takes none. What that hub does take is the caller's to say (cmd/natsprobe names its
// flags for it).
var ErrNoNonce = errors.New("brokerclient: the NATS server sent no nonce to sign, so it runs no auth service and takes no session's broker token")

// ConnectionProof is the proof of key a session presents to connect to NATS with accessToken, a
// broker access token bound to key: the RFC 9449-shaped proof the auth service checks
// (ciphertoken.VerifyConnectionProof), naming the connection's method and target
// (oauthwire.ConnectionProofMethod, oauthwire.ConnectionProofTarget), the token's hash (ath) and
// nonce, the nonce the server sent this one connection. A proof is good for that connection
// alone: another connection is sent another nonce.
func ConnectionProof(key *ecdsa.PrivateKey, accessToken, nonce string) (string, error) {
	return ConnectionProofAt(key, accessToken, nonce, time.Now())
}

// ConnectionProofAt is ConnectionProof signed at at, the moment of the caller's own clock
// (Client.Now), where ConnectionProof signs at the wall clock's.
func ConnectionProofAt(key *ecdsa.PrivateKey, accessToken, nonce string, at time.Time) (string, error) {
	return registeredConnectionProofAt(key, accessToken, nonce, "", at)
}

// RegisteredConnectionProof signs the prepared address with the same nonce and key as CONNECT.
func RegisteredConnectionProof(key *ecdsa.PrivateKey, accessToken, nonce, registration string) (string, error) {
	if registration == "" {
		return "", errors.New("brokerclient: no prepared delivery registration")
	}
	return registeredConnectionProofAt(key, accessToken, nonce, registration, time.Now())
}

func registeredConnectionProofAt(key *ecdsa.PrivateKey, accessToken, nonce, registration string, at time.Time) (string, error) {
	switch {
	case key == nil:
		return "", errors.New("brokerclient: no key to prove for a NATS connection")
	case accessToken == "":
		return "", errors.New("brokerclient: no access token to prove a NATS connection for")
	case nonce == "":
		return "", ErrNoNonce
	}
	return dpopproof.SignDeliveryConnectionAt(key, oauthwire.ConnectionProofMethod, oauthwire.ConnectionProofTarget, nonce, dpopproof.TokenHash(accessToken), registration, at)
}
