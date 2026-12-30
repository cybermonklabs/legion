//go:build !unix

package main

import "os/exec"

func relayInOwnSession(*exec.Cmd) {}
