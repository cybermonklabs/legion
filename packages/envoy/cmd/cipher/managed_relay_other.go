//go:build !unix

package main

import "os/exec"

// detachManagedRelay changes nothing where the system has no Unix sessions. The managed airlock
// relay serves Linux Pods; this keeps the client building for every platform it ships for.
func detachManagedRelay(*exec.Cmd) {}
