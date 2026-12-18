//go:build !linux

package pgrelay

import (
	"errors"
	"net"
	"syscall"
)

func projectionSocketControl(_, _ string, _ syscall.RawConn) error {
	return errors.New("pgrelay: bounded projection sockets require Linux")
}
func projectionSocketObservation(_ net.Conn) (SocketObservation, error) {
	return SocketObservation{}, errors.New("pgrelay: projection socket observations require Linux")
}
