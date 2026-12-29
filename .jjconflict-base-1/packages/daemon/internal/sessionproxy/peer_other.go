//go:build !linux

package sessionproxy

import (
	"errors"
	"net"
)

func readPeer(net.Conn) (Peer, error) {
	return Peer{}, errors.New("this system has no SO_PEERCRED read in the session proxy")
}
