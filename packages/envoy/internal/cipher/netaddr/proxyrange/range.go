// Package proxyrange validates the CIDR ranges whose peers may forward client addresses.
package proxyrange

import (
	"errors"
	"net/netip"
)

// The ways a CIDR is no range of trusted proxies (TrustedRange).
var (
	ErrRangeNotCIDR    = errors.New("not a CIDR")
	ErrRangeMapped     = errors.New("an IPv4-mapped IPv6 prefix")
	ErrRangeNotNetwork = errors.New("not written as the network it names")
	ErrRangeEveryPeer  = errors.New("a range of length 0")
)

// TrustedRange reads text as a range of proxies whose X-Forwarded-For a server trusts, the form
// Dispatch's DISPATCH_TRUSTED_PROXY_RANGES, its gcp:Dispatch component's trustedProxyRanges and the
// listener's ENVOY_TRUSTED_PROXY_RANGES take for each entry: a CIDR netip.ParsePrefix reads (else
// ErrRangeNotCIDR), IPv4 or IPv6 but no IPv4-mapped IPv6 prefix (ErrRangeMapped), which no peer's
// address is ever inside, since netaddr.Canonical reads each peer's address as the IPv4 address
// it holds; written as the network it names (ErrRangeNotNetwork), so the setting trusts what it says;
// and longer than /0 (ErrRangeEveryPeer), since 0.0.0.0/0 or ::/0 would trust every peer's
// X-Forwarded-For and let any caller pick the address it is keyed by. The prefix is answered as read
// with every refusal but ErrRangeNotCIDR, so a refusal can name its network. Each caller words its
// own refusal, by errors.Is.
func TrustedRange(text string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(text)
	switch {
	case err != nil:
		return netip.Prefix{}, ErrRangeNotCIDR
	case prefix.Addr().Is4In6():
		return prefix, ErrRangeMapped
	case prefix != prefix.Masked():
		return prefix, ErrRangeNotNetwork
	case prefix.Bits() == 0:
		return prefix, ErrRangeEveryPeer
	}
	return prefix, nil
}
