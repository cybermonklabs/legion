package cipheraddr

import (
	"net/netip"

	"github.com/sjawhar/envoy/internal/cipher/netaddr"
)

var (
	ErrForwardedLines   = netaddr.ErrForwardedLines
	ErrForwardedEntries = netaddr.ErrForwardedEntries
	ErrForwardedAddress = netaddr.ErrForwardedAddress
	ErrRangeNotCIDR     = netaddr.ErrRangeNotCIDR
	ErrRangeMapped      = netaddr.ErrRangeMapped
	ErrRangeNotNetwork  = netaddr.ErrRangeNotNetwork
	ErrRangeEveryPeer   = netaddr.ErrRangeEveryPeer
)

func Canonical(addr netip.Addr) netip.Addr { return netaddr.Canonical(addr) }

func ForwardedClient(lines []string) (string, error) { return netaddr.ForwardedClient(lines) }

// AppendedClient reads the client a trusted proxy writes at the end of one X-Forwarded-For line.
func AppendedClient(lines []string) (string, error) { return netaddr.AppendedClient(lines) }

func TrustedRange(text string) (netip.Prefix, error) { return netaddr.TrustedRange(text) }
