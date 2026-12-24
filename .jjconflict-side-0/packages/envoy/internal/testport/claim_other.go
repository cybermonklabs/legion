//go:build !linux || android

package testport

import "net"

func ClaimFrom(dir string, owner int, draw func() net.IP) (string, error) {
	return "127.0.0.1", nil
}

func Release(dir, host string, owner int) error {
	return nil
}
