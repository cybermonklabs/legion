//go:build !linux

package main

import "os/exec"

const repackSocketPathMax = 103

func startRepackServer(server *exec.Cmd) error {
	return server.Start()
}
