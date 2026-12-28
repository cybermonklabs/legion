//go:build !linux

package codexbridge

import (
	"errors"
	"net"
)

func authenticateWorkerPeer(net.Conn, int, string) (workerProcess, error) {
	return workerProcess{}, errors.New("the Codex worker Dispatch proof requires Linux SO_PEERCRED")
}

func readWorkerProcess(int) (workerProcess, error) {
	return workerProcess{}, errors.New("the Codex worker Dispatch proof requires Linux procfs")
}
