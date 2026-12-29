//go:build !unix

package main

import (
	"os/exec"
)

const renewalSupported = false

func tryRenewerLock(string, bool) (func(), bool, error) { return nil, false, errNoFlock }

func detach(*exec.Cmd) {}
