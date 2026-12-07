//go:build natslive && !linux

package gcp_test

import "errors"

// addSandboxIPv4 gives no address off Linux: the closed network namespace of block-network, and
// the route netlink that gives it an address (clusteredhub_listener_address_linux_test.go), are
// Linux's alone, so a machine here with no IPv4 address off loopback fails as it did before.
func addSandboxIPv4() error {
	return errors.New("no step gives a machine that is not Linux an IPv4 address off loopback")
}
