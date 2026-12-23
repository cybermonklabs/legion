package main

// edge_forwarded.go is how a listener behind a load balancer reads its caller's address. Such a
// listener's every request comes from one of the balancer's proxies: the connection's own address
// (r.RemoteAddr) names that proxy, which many callers share, and one caller's requests come from
// many proxies. The broker-token credential keys its introspection bucket on a caller's address
// (ciphertoken.DefaultAddressLimit), and a bucket keyed on the proxy would let a stranger's junk
// tokens refuse every caller behind it while bounding no one caller; and the caller record of each
// send and publish (requestRecord) would name the proxy, not the caller.
//
// The edge listener is reached through Google's global external Application Load Balancer, whose
// proxies connect from googleFrontEnds (https://cloud.google.com/load-balancing/docs/firewall-rules).
// Any listener may be reached through another proxy, such as an internal Application Load
// Balancer, whose proxies connect from its region's proxy-only subnet: ENVOY_TRUSTED_PROXY_RANGES
// names those (parseTrustedProxyRanges). Each such balancer appends "<client address>,<load
// balancer address>" to the X-Forwarded-For line the client sent, as one line
// (https://cloud.google.com/load-balancing/docs/https#x-forwarded-for_header). A request from a
// peer in forwardingProxies is keyed and recorded on the address netaddr.ForwardedClient reads
// from that one line, the entry the balancer appended, an IPv4 address or the /64 an IPv6 address
// is in, and is refused 400 when it carries no such line; every entry left of it is the client's
// own text and chooses nothing. A request from any other peer is keyed and recorded on its
// connection, as before, and its forwarded headers choose nothing. The proxy's own address reaches
// the pod only with container-native backends (zonal NEGs), which a Gateway's route uses: behind
// instance-group backends kube-proxy rewrites the source to a node's address, outside those ranges,
// and every request would be keyed on the node.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/netaddr"
	"github.com/sjawhar/envoy/internal/cipher/netaddr/proxyrange"
)

// googleFrontEnds are the ranges Google's load balancer proxies connect to a zonal NEG's backends
// from, IPv4 and IPv6, and its IPv4 health checkers from 35.191.0.0/16
// (https://cloud.google.com/load-balancing/docs/firewall-rules, "GFE proxy ranges").
var googleFrontEnds = []netip.Prefix{
	netip.MustParsePrefix("35.191.0.0/16"),
	netip.MustParsePrefix("130.211.0.0/22"),
	netip.MustParsePrefix("2600:2d00:1:1::/64"),
}

// trustedProxyRangesEnvVar names the proxies besides Google's front ends whose X-Forwarded-For a
// listener reads its caller from (parseTrustedProxyRanges).
const trustedProxyRangesEnvVar = "ENVOY_TRUSTED_PROXY_RANGES"

// parseTrustedProxyRanges reads ENVOY_TRUSTED_PROXY_RANGES as Dispatch reads
// DISPATCH_TRUSTED_PROXY_RANGES: each comma-separated entry, trimmed, a range proxyrange.TrustedRange
// takes: a CIDR, IPv4 or IPv6 but no IPv4-mapped IPv6 prefix, which no peer's address is ever
// inside, written as the network it names (10.129.0.0/23, not 10.129.0.5/23, so the setting trusts
// what it says), with a prefix longer than /0, since 0.0.0.0/0 or ::/0 would trust every peer's
// X-Forwarded-For and let any caller pick the address it is recorded and rate limited by. A value of
// nothing but whitespace is unset. It refuses an empty entry and any other, naming the entry by its
// position; nil for none.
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
		prefix, err := proxyrange.TrustedRange(entry)
		switch {
		case errors.Is(err, proxyrange.ErrRangeNotCIDR):
			return nil, fmt.Errorf("%s entry %d of %d must be a CIDR such as 192.0.2.0/24 or 2001:db8::/64", trustedProxyRangesEnvVar, index+1, len(entries))
		case errors.Is(err, proxyrange.ErrRangeMapped):
			return nil, fmt.Errorf("%s entry %d of %d is an IPv4-mapped IPv6 prefix, which no peer's address is ever inside, since the listener reads each peer's address as the IPv4 address it holds: write it as an IPv4 prefix", trustedProxyRangesEnvVar, index+1, len(entries))
		case errors.Is(err, proxyrange.ErrRangeNotNetwork):
			return nil, fmt.Errorf("%s entry %d of %d must be written as the network it names, %s", trustedProxyRangesEnvVar, index+1, len(entries), prefix.Masked())
		case errors.Is(err, proxyrange.ErrRangeEveryPeer):
			return nil, fmt.Errorf("%s entry %d of %d trusts every peer's X-Forwarded-For, so any caller would pick the address it is recorded and rate limited by: name the proxies' own ranges", trustedProxyRangesEnvVar, index+1, len(entries))
		}
		ranges[index] = prefix
	}
	return ranges, nil
}

// forwardingProxies are the peers whose X-Forwarded-For a listener reads its caller's address
// from: the trusted ranges ENVOY_TRUSTED_PROXY_RANGES names, on every listener, and on an edge
// listener Google's front ends before them. nil, every other listener with none set, reads no
// forwarded address.
func forwardingProxies(edge bool, trusted []netip.Prefix) []netip.Prefix {
	if !edge {
		return trusted
	}
	return slices.Concat(googleFrontEnds, trusted)
}

// describeForwardingProxies names, for the boot log, the peers whose X-Forwarded-For /v1 reads its
// caller from (forwardingProxies), so an operator sees whether ENVOY_TRUSTED_PROXY_RANGES took.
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

// forwardedForHeader is the header a load balancer writes the client's address into.
const forwardedForHeader = "X-Forwarded-For"

// forwardedRefusal is the 400 a listener answers a request from a forwarding proxy that carries no
// address the proxy forwarded.
const forwardedRefusal = "the listener reads its caller's address from the second-to-last entry of one " +
	forwardedForHeader + " line, the entry the load balancer in front of it appends, and this request from that balancer's proxies carries no such line"

// forwardedCallerAddress is the address a listener keys and records r's caller on, and whether a
// forwarding proxy forwarded it. For a connection from proxies it is netaddr.ForwardedClient's
// reading of r's X-Forwarded-For, and that reading's error when r carries no address the balancer
// wrote. For any other connection it is "" and false: that peer did not come through the balancer,
// so what it wrote in the header is its own and chooses nothing, and callerPeer and
// listenerSourceAddress read it from the connection.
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

// fromForwardingProxy reports whether remote, a connection's address as net/http writes it
// (host:port), is in proxies, read as netaddr.Canonical reads it: an IPv4-mapped address is the
// IPv4 address it holds, and a zone is dropped, either of which netip.Prefix.Contains would
// otherwise not find in an IPv4 range.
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

// callerAddressKey is the context key the address apiAuth read for a request's caller is carried
// under (withCallerAddress).
type callerAddressKey struct{}

// withCallerAddress carries the address a listener read for a request's caller from a forwarding
// proxy (forwardedCallerAddress) to the introspection bucket (listenerSourceAddress) and the
// admission warning (callerPeer). apiAuth sets it once, where it refuses a request it reads no
// address from, so the address that decides the refusal is the one the bucket keys on.
func withCallerAddress(ctx context.Context, address string) context.Context {
	return context.WithValue(ctx, callerAddressKey{}, address)
}

// callerPeer is the address a record of r names its caller by: the address a forwarding proxy
// forwarded for it (withCallerAddress), and otherwise its connection's own, port included, which on
// ENVOY_PROXY_PORT is the PROXY header's source (proxyHTTPConn.RemoteAddr).
func callerPeer(r *http.Request) string {
	if address, ok := r.Context().Value(callerAddressKey{}).(string); ok {
		return address
	}
	return r.RemoteAddr
}
