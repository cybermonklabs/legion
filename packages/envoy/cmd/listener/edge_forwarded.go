package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/netaddr"
)

var googleFrontEnds = []netip.Prefix{
	netip.MustParsePrefix("35.191.0.0/16"),
	netip.MustParsePrefix("130.211.0.0/22"),
	netip.MustParsePrefix("2600:2d00:1:1::/64"),
}

const trustedProxyRangesEnvVar = "ENVOY_TRUSTED_PROXY_RANGES"

func parseTrustedProxyRanges(value string) ([]netip.Prefix, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	ranges := make([]netip.Prefix, len(entries))
	for index, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%s entry %d of %d is empty", trustedProxyRangesEnvVar, index+1, len(entries))
		}
		prefix, err := netaddr.TrustedRange(entry)
		switch {
		case errors.Is(err, netaddr.ErrRangeNotCIDR):
			return nil, fmt.Errorf("%s entry %d of %d must be a CIDR such as 192.0.2.0/24 or 2001:db8::/64", trustedProxyRangesEnvVar, index+1, len(entries))
		case errors.Is(err, netaddr.ErrRangeMapped):
			return nil, fmt.Errorf("%s entry %d of %d is an IPv4-mapped IPv6 prefix, which no peer's address is ever inside, since the listener reads each peer's address as the IPv4 address it holds: write it as an IPv4 prefix", trustedProxyRangesEnvVar, index+1, len(entries))
		case errors.Is(err, netaddr.ErrRangeNotNetwork):
			return nil, fmt.Errorf("%s entry %d of %d must be written as the network it names, %s", trustedProxyRangesEnvVar, index+1, len(entries), prefix.Masked())
		case errors.Is(err, netaddr.ErrRangeEveryPeer):
			return nil, fmt.Errorf("%s entry %d of %d trusts every peer's X-Forwarded-For, so any caller would pick the address it is recorded and rate limited by: name the proxies' own ranges", trustedProxyRangesEnvVar, index+1, len(entries))
		}
		ranges[index] = prefix
	}
	return ranges, nil
}

func forwardingProxies(edge bool, trusted []netip.Prefix) []netip.Prefix {
	if !edge {
		return trusted
	}
	return slices.Concat(googleFrontEnds, trusted)
}

func describeForwardingProxies(auth listenerAPIAuth) string {
	proxies := forwardingProxies(len(auth.edgeProjects) > 0, auth.trustedProxies)
	if len(proxies) == 0 {
		return "none (each caller is its connection's address)"
	}
	names := make([]string, len(proxies))
	for i, prefix := range proxies {
		names[i] = prefix.String()
	}
	return strings.Join(names, ", ")
}

const forwardedForHeader = "X-Forwarded-For"

const forwardedRefusal = "the listener reads its caller's address from the second-to-last entry of one " +
	forwardedForHeader + " line, the entry the load balancer in front of it appends, and this request from that balancer's proxies carries no such line"

func forwardedCallerAddress(r *http.Request, proxies []netip.Prefix) (string, bool, error) {
	if !fromForwardingProxy(r.RemoteAddr, proxies) {
		return "", false, nil
	}
	address, err := netaddr.ForwardedClient(r.Header.Values(forwardedForHeader))
	if err != nil {
		return "", false, err
	}
	return address, true, nil
}

func fromForwardingProxy(remote string, proxies []netip.Prefix) bool {
	if len(proxies) == 0 {
		return false
	}
	peer, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	addr := netaddr.Canonical(peer.Addr())
	for _, prefix := range proxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

type callerAddressKey struct{}

func withCallerAddress(ctx context.Context, address string) context.Context {
	return context.WithValue(ctx, callerAddressKey{}, address)
}

func callerPeer(r *http.Request) string {
	if address, ok := r.Context().Value(callerAddressKey{}).(string); ok {
		return address
	}
	return r.RemoteAddr
}
