package cipherclient

import (
	"net/http"

	internal "github.com/sjawhar/envoy/internal/cipherclient"
)

// SessionCredentialConfig names the one HTTP origin the credential can serve as
// scheme://host[:port]. Set Session to "" to follow the environment's session rules.
// AsOf requires Read.
type SessionCredentialConfig = internal.SessionCredentialConfig

// SessionCredential provides a Transport that signs requests to its configured origin.
// It can share a traded token and its key through an owner-only directory under
// $XDG_RUNTIME_DIR. With no suitable runtime directory, the credential stays in memory.
// The session runtime's token-file credential is read from its own files on each request.
type SessionCredential = internal.SessionCredential

// ErrNoBrokerRoute means the environment names no broker or no identity to trade.
var ErrNoBrokerRoute = internal.ErrNoBrokerRoute

// ErrDeviceLoginEnded means the broker no longer honours this machine's device login: it was
// revoked, ran out, or its refresh token was spent again after the broker replaced it.
var ErrDeviceLoginEnded = internal.ErrDeviceLoginEnded

// ErrDeviceLoginReplaced means the device-login file now holds another login than the one this
// process traded, so this process needs a new session to trade it.
var ErrDeviceLoginReplaced = internal.ErrDeviceLoginReplaced

// IsFinalRefusal reports whether a trade failed in a way no retry cures.
func IsFinalRefusal(err error) bool { return internal.IsFinalRefusal(err) }

// BrokerRoute reads only the environment and reports which route it selects: nil where it
// selects a broker trade or the token-file identity, an error wrapping ErrNoBrokerRoute where it
// names none, and another error where the selected identity lacks a setting it requires. It
// opens no file and checks no URL, so nil does not mean a trade can be made: a
// SessionCredential makes those checks on its first request.
func BrokerRoute(getenv func(string) string) error { return internal.BrokerRoute(getenv) }

// NewSessionCredential validates the config. The first request reads the environment and
// obtains a credential for that origin.
func NewSessionCredential(cfg SessionCredentialConfig) (*SessionCredential, error) {
	return internal.NewSessionCredential(cfg)
}

// DispatchTokenFileVar names the Dispatch broker token file.
const DispatchTokenFileVar = internal.DispatchTokenFileVar

// DispatchDPoPKeyFileVar names the key file for the Dispatch broker token.
const DispatchDPoPKeyFileVar = internal.DispatchDPoPKeyFileVar

// TokenFiles names the Dispatch broker token and key files and the URL whose origin can receive
// requests made with them. ProofOrigin can name the public origin to use in proofs sent to the
// Kubernetes Service.
type TokenFiles = internal.TokenFiles

// DispatchTokenFiles reads the settings for the Dispatch file-backed credential. It returns
// false when both file variables are unset. If either is set, the pair and DISPATCH_URL are required.
func DispatchTokenFiles(getenv func(string) string) (TokenFiles, bool, error) {
	return internal.DispatchTokenFiles(getenv)
}

// NewTokenFilesTransport reads the token and key files on each request to the configured origin.
// It uses http.DefaultTransport when base is nil.
func NewTokenFilesTransport(files TokenFiles, base http.RoundTripper) http.RoundTripper {
	return internal.NewTokenFilesTransport(files, base)
}
