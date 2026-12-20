//go:build !linux

// packages/envoy/cmd/cipher/gh_child_other.go
//
// Only Linux has a parent-death signal (gh_child_linux.go). Elsewhere a step killed outright
// leaves gh running until gh's next write to a pipe nobody reads.
package main

import "os/exec"

func ghChildDies(*exec.Cmd) {}
