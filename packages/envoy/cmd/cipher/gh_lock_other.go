//go:build !unix

// packages/envoy/cmd/cipher/gh_lock_other.go
//
// agent-secrets gh serializes its calls' releases of the session's grant on a flock
// (gh_lock_unix.go). Where there is no flock the form refuses rather than release without the lock;
// this client is released for Linux and macOS alone.
package main

import "errors"

func lockGhHeld(string) (func(), error) {
	return nil, errors.New("the held release needs a flock to be released once, and this platform has none")
}
