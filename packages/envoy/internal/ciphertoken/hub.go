package ciphertoken

import (
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
// the token was asked about, is another (Exhausted). The hub's auth service and the broker's word of a
// listener that serves a session both ask it, so that a listener keeps no path for a session that the
// hub would turn away. A token whose entry leaves the hub out is not live to the hub, which so never
// comes to ask this. The word full of a person who is limited by now is no reason here: the hub refuses
// that token too before it asks for the path, but the session goes on with its next token.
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
