//go:build !linux

package testnats

import "os/exec"

// dieWithThisProcess does nothing where the kernel has no parent-death signal. The releases the
// package starts are Linux binaries, so no server runs there.
func dieWithThisProcess(*exec.Cmd) {}
