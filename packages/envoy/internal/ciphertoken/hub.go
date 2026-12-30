package ciphertoken

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Errors of HubRefusal.
var (
	ErrNoExpiry    = errors.New("brokertoken: the token names no expiry")
	ErrSessionName = errors.New("brokertoken: the session's name is not one subject token")
	ErrPersonHeld  = errors.New("brokertoken: Dispatch holds the token's person")
)

// HubRefusal is why the hub lets no connection in with the token that answer is about, one that
// SessionCaller takes for a session's, whatever the connection proves and before the session's mail
// path is asked for. It is nil where the hub goes on to the path. A held person and a name that no NATS
// subject can hold are two of the reasons, and an answer that holds no longer than took, the time since
// the token was asked about, is another (Exhausted). The hub's auth service asks it, and so does the
// broker for a listener's question about the path, so that a listener neither keeps a path for a
// session that the hub would turn away nor is told the only path of one. A token whose entry leaves the
// hub out is not live to the hub, which so never comes to ask this.
func HubRefusal(answer Introspection, took time.Duration) error {
	switch {
	case answer.ExpiresAt <= 0:
		return ErrNoExpiry
	case !native.ValidSubjectToken(answer.Session):
		return ErrSessionName
	case answer.Held:
		return ErrPersonHeld
	}
	valid, err := ValidFor(answer)
	if err == nil && valid <= took {
		return Exhausted(answer)
	}
	return err
}
