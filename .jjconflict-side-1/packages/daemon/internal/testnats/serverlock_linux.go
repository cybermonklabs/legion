//go:build linux

package testnats

import (
	"errors"
	"net"
	"syscall"
)

func externalLockName(url string) string { return "@" + lockKey(url) }

func tryLockExternal(name string) (release func(), held bool, err error) {
	listener, err := net.Listen("unix", name)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return func() { _ = listener.Close() }, false, nil
}
