//go:build !unix

package main

import (
	"os/exec"
)

// renewalSupported is whether this platform keeps a sign-in renewed: it has no flock.
const renewalSupported = false

func tryRenewerLock(string, bool) (func(), bool, error) { return nil, false, errNoFlock }

func detach(*exec.Cmd) {}
