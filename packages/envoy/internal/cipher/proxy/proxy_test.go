// packages/envoy/internal/cipher/proxy/proxy_test.go
//
// Every row here drives the real proxy: a real listener on loopback, a real HTTP client that
// points its proxy at it, real TLS in both directions, a stand-in service that records what it
// was sent, and a fake GrantSource standing in for the two reads of requests.Machine. Nothing is
// mocked at the HTTP layer, because what each row is about - what a command's own client sends,
// what the proxy swaps, what the service receives, what the command reads back - is exactly what
// a mock would have to decide for itself.
//
// The two seams a row drives are the ones the production code has: Options.Dial, which is where
// every upstream connection is made, and Server.resolve, which answers the addresses a name has.
// Together they let a public name reach a stand-in service on loopback without the loopback
// refusal standing in the way, and let a row say which addresses a name has when that refusal is
// what it is about.
package proxy

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestACredentialThatOpensNothingIsRefusedAndTunnelsNothing: the proxy's password is a
// placeholder of a live grant, and every other credential - none, one that is not Basic, one
// that is not base64, one no row holds, one whose grant has ended, one whose names are all
// withheld - is 407 with nothing dialled. A proxy that tunnelled first and checked afterwards
// would be an open relay for anyone who can reach the pod.
// If this test fails because it is brittle, delete it.
func TestACredentialThatOpensNothingIsRefusedAndTunnelsNothing(t *testing.T) {
	r := newRig(t, Options{})
	ended := placeholder.Prefix + "endedendedendedendedendedended01"
	noNames := placeholder.Prefix + "nonamesnonamesnonamesnonames0001"
	r.grants.refusals[ended] = requests.ErrGrantNotLive
	r.grants.refusals[noNames] = requests.ErrAirlockNoNames

	for _, row := range []struct{ name, header, want string }{
		{"no credential at all", "", "carries none"},
		{"a credential that is not Basic", "Proxy-Authorization: Bearer " + workerPlaceholder + "\r\n", "not Basic"},
		{"a Bas" + "ic credential that is not base64", "Proxy-Authorization: Bas" + "ic not-base-64-at-all\r\n", "not base64"},
		{"a password no grant holds", basic(placeholder.Prefix + "unknownunknownunknownunknown001"), requests.ErrGrantNotLive.Error()},
		{"an empty password", basic(""), requests.ErrGrantNotLive.Error()},
		{"a grant that has ended", basic(ended), requests.ErrGrantNotLive.Error()},
		{"a grant holding no name this session may have", basic(noNames), requests.ErrAirlockNoNames.Error()},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := r.dials.Load()
			answer, _, _ := r.connectRaw(net.JoinHostPort(tunnelHost, "443"), row.header)
			body := bodyOf(t, answer)
			if answer.StatusCode != http.StatusProxyAuthRequired {
				t.Fatalf("CONNECT with %s = %d %q; want 407: a connection whose credential opens nothing must open nothing", row.name, answer.StatusCode, body)
			}
			if got := answer.Header.Get("Proxy-Authenticate"); got != `Basic realm="airlock"` {
				t.Errorf("Proxy-Authenticate = %q; want Basic realm=\"airlock\", which is how a client knows to send its placeholder", got)
			}
			if !strings.Contains(body, row.want) {
				t.Errorf("the refusal reads %q; want it to name %q, the broker's own reason", body, row.want)
			}
			if strings.Contains(body, workerPlaceholder) || strings.Contains(body, ended) || strings.Contains(body, noNames) {
				t.Errorf("the refusal names a placeholder: %q", body)
			}
			if after := r.dials.Load(); after != before {
				t.Fatalf("the proxy dialled %d time(s) for a credential it refused; want none tunnelled", after-before)
			}
		})
	}
}

// TestABoundHostGetsTheValueSwappedIntoTheHeaderTheEntryNames is the airlock itself: the command
// holds a placeholder, the service receives the value, and what the command sent in any other
// place is sent on as it was. A placeholder anywhere but the header its entry names is refused
// (TestARequestThatStillCarriesAPlaceholderAfterTheSwapIsRefused); the body is not read, so a
// placeholder there travels as the command wrote it.
func TestABoundHostGetsTheValueSwappedIntoTheHeaderTheEntryNames(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	answer, body := r.do(client, http.MethodPost, "https://"+boundHost+"/v1/things?token=query-text", "the body holds "+workerPlaceholder,
		"Authorization", "Bearer "+workerPlaceholder,
		"X-Other", "carried: other-text")
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the call answered %d %q; want 200 from the service", answer.StatusCode, body)
	}
	seen := r.requests()
	if len(seen) != 1 {
		t.Fatalf("the service saw %d requests; want exactly one", len(seen))
	}
	got := seen[0]
	if want := "Bearer " + workerValue; got.Header.Get("Authorization") != want {
		t.Errorf("the service saw Authorization %q; want %q: the entry names that header, so the value goes in it", got.Header.Get("Authorization"), want)
	}
	if want := "carried: other-text"; got.Header.Get("X-Other") != want {
		t.Errorf("the service saw X-Other %q; want %q: a header the entry does not name is not swapped", got.Header.Get("X-Other"), want)
	}
	if want := "token=query-text"; got.Query != want {
		t.Errorf("the service saw the query %q; want %q: the airlock changes no query", got.Query, want)
	}
	if want := "the body holds " + workerPlaceholder; got.Body != want {
		t.Errorf("the service saw the body %q; want %q: the airlock reads no body and changes none", got.Body, want)
	}
	if got.Host != boundHost {
		t.Errorf("the service saw Host %q; want %q, the CONNECT target's host", got.Host, boundHost)
	}
	if got.Method != http.MethodPost || got.Path != "/v1/things" {
		t.Errorf("the service saw %s %s; want POST /v1/things", got.Method, got.Path)
	}
}

// TestARequestWhoseHostIsNotTheConnectTargetIsRefused: the CONNECT says where this connection
// goes and the Host header says which service is being addressed, so a request that disagrees is
// a request trying to carry the value somewhere the rules were never read for.
// If this test fails because it is brittle, delete it.
func TestARequestWhoseHostIsNotTheConnectTargetIsRefused(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	answer, body := r.get(client, "https://"+boundHost+"/v1/things",
		"Authorization", "Bearer "+workerPlaceholder,
		"Host", "elsewhere.example.com")
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "host header mismatch") {
		t.Fatalf("the call answered %d %q; want 403 naming the host header mismatch", answer.StatusCode, body)
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service was sent %d requests; want none: a refused request reaches no service", len(seen))
	}
}

// TestABoundNameOnAnotherPortIsTunnelled: the entry binds a name, and every name the decision
// compares carries no port, so 443 is the only port those rules speak about and another port
// of that name is another service. Such a CONNECT is the plain tunnel any unbound host gets -
// the proxy opens no TLS of its own, reads nothing and logs no call - rather than a refusal,
// because the airlock blocks nothing it does not bind.
func TestABoundNameOnAnotherPortIsTunnelled(t *testing.T) {
	r := newRig(t, Options{})
	r.dialTo[net.JoinHostPort(boundHost, "8443")] = r.service.Addr()
	target := net.JoinHostPort(boundHost, "8443")

	answer, conn, _ := r.connectRaw(target, basic(workerPlaceholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s answered %d %q; want 200, the tunnel any host the rules say nothing about gets", target, answer.StatusCode, bodyOf(t, answer))
	}
	service := tls.Client(conn, &tls.Config{ServerName: boundHost, RootCAs: r.service.Authority().Pool()})
	if err := service.SetDeadline(readDeadline(t)); err != nil {
		t.Fatalf("bound the tunneled exchange: %v", err)
	}
	if err := service.Handshake(); err != nil {
		t.Fatalf("the TLS handshake inside the tunnel on port 8443: %v; want the stand-in service's own certificate", err)
	}
	if _, err := fmt.Fprintf(service, "GET /v1/things HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", boundHost, workerPlaceholder); err != nil {
		t.Fatalf("write the tunneled request: %v", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(service), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read the tunneled answer: %v", err)
	}
	body := bodyOf(t, response)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the tunneled request answered %d %q; want 200", response.StatusCode, body)
	}
	seen := r.requests()
	if len(seen) != 1 || seen[0].Header.Get("Authorization") != "Bearer "+workerPlaceholder {
		t.Fatalf("the service received %+v; want one request with its Authorization header unchanged", seen)
	}

	second, conn2, _ := r.connectRaw(target, basic(workerPlaceholder))
	if second.StatusCode != http.StatusOK {
		t.Fatalf("the second CONNECT %s answered %d; want 200", target, second.StatusCode)
	}
	if err := conn2.SetDeadline(readDeadline(t)); err != nil {
		t.Fatalf("bound the second tunnel's handshake: %v", err)
	}
	proxyOnly := x509.NewCertPool()
	proxyOnly.AddCert(r.authority.Certificate())
	if err := tls.Client(conn2, &tls.Config{ServerName: boundHost, RootCAs: proxyOnly}).Handshake(); err == nil {
		t.Fatal("the connection on port 8443 was answered by a certificate of the proxy's own authority; want a tunnel the proxy does not read")
	}
	if calls := r.logs.calls(); len(calls) != 0 {
		t.Errorf("the proxy logged %d call(s) to a bound host for a tunnelled port; want none: it read no request", len(calls))
	}
}

// TestTheLogLineOfARefusedDotSegmentRequestNamesTheReason: every call to a bound host logs one
// line, and a refused one's line is its refusal record, whose reason is the decision's own words.
// An operator reading the line has to see that it was the dot segment that refused the call,
// since the path as written is inside the entry's prefix.
// If this test fails because it is brittle, delete it.
func TestTheLogLineOfARefusedDotSegmentRequestNamesTheReason(t *testing.T) {
	for _, path := range []string{"/v1/../admin/things", "/v1/things/../../admin/things"} {
		t.Run(path, func(t *testing.T) {
			r := newRig(t, Options{})
			client := r.client(workerPlaceholder)
			answer, body := r.get(client, "https://"+boundHost+path, "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "path has a dot segment") {
				t.Fatalf("the call answered %d %q; want 403 naming the dot segment", answer.StatusCode, strings.TrimSpace(body))
			}
			refusals := r.logs.refusals()
			if len(refusals) != 1 {
				t.Fatalf("the proxy wrote %d refusal records; want exactly one", len(refusals))
			}
			if calls := r.logs.calls(); len(calls) != 0 {
				t.Fatalf("the refused call also logged %d call lines; want its refusal record alone: %v", len(calls), calls)
			}
			line := refusals[0]
			if reason, _ := line.fields["reason"].(string); reason != "path has a dot segment" {
				t.Errorf("the refused call logged the reason %q; want the decision's own words", reason)
			}
			if line.level != slog.LevelWarn || line.fields["status"] != int64(403) || line.fields["code"] != codeNotAllowed {
				t.Errorf("the refused call logged %v at %v; want status 403 and code %s at WARN", line.fields, line.level, codeNotAllowed)
			}
			if got, _ := line.fields["path"].(string); got != path {
				t.Errorf("the refused call logged the path %q; want %q", got, path)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("the service was sent %d requests; want none", len(seen))
			}
		})
	}
}

// TestARequestThatAlreadyCarriesTheValueIsRefused: a command that holds the real value learnt it
// somewhere other than this swap, so the airlock refuses the request rather than carrying it.
// If this test fails because it is brittle, delete it.
func TestARequestThatAlreadyCarriesTheValueIsRefused(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerValue)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "request already carries the value") {
		t.Fatalf("the call answered %d %q; want 403 naming that the request already carries the value", answer.StatusCode, body)
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service was sent %d requests; want none", len(seen))
	}
}

// TestPlainHTTPToABoundHostIsRefused: the value may travel only inside TLS the proxy itself
// opened, so an http:// request to a bound host is refused rather than forwarded.
// If this test fails because it is brittle, delete it.
func TestPlainHTTPToABoundHostIsRefused(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	answer, body := r.get(client, "http://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "refusing plain http") {
		t.Fatalf("plain http to a bound host answered %d %q; want 403 naming the rule", answer.StatusCode, body)
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service was sent %d requests; want none", len(seen))
	}
	if r.dials.Load() != 0 {
		t.Fatalf("the proxy dialled %d time(s) for a refused plain-http request; want none", r.dials.Load())
	}
}

// TestATunnelledHostKeepsItsOwnCertificateAndItsBytes: a host no name of the grant is bound to is
// a tunnel. The proxy opens no TLS on it - the command's own client verifies the service's own
// certificate, which the proxy's authority did not sign - and the bytes arrive as they were sent.
func TestATunnelledHostKeepsItsOwnCertificateAndItsBytes(t *testing.T) {
	r := newRig(t, Options{})
	answer, conn, _ := r.connectRaw(net.JoinHostPort(tunnelHost, "443"), basic(workerPlaceholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT to a tunnelled host answered %d; want 200 Connection established", answer.StatusCode)
	}
	client := tls.Client(conn, &tls.Config{ServerName: tunnelHost, RootCAs: r.trust})
	if err := client.Handshake(); err != nil {
		t.Fatalf("the tunnelled handshake: %v", err)
	}
	peer := client.ConnectionState().PeerCertificates[0]
	if err := peer.CheckSignatureFrom(r.authority.Certificate()); err == nil {
		t.Fatal("the tunnelled service's certificate was signed by the proxy's own authority: the proxy opened a tunnel it was supposed to leave alone")
	}
	sent := "the bytes the command sent\n"
	if _, err := client.Write([]byte(sent)); err != nil {
		t.Fatalf("write through the tunnel: %v", err)
	}
	read := make([]byte, len(sent))
	if _, err := io.ReadFull(client, read); err != nil {
		t.Fatalf("read back through the tunnel: %v", err)
	}
	if string(read) != sent {
		t.Fatalf("the tunnel answered %q; want %q", read, sent)
	}
	if calls := r.logs.calls(); len(calls) != 0 {
		t.Fatalf("the proxy logged %d call(s) to a bound host for a tunnel; want none: it reads nothing on a tunnel", len(calls))
	}
}

// TestTheBoundOnlyPortCarriesOnlyBoundHosts: on the port an actor reaches through its egress
// gateway, a tunnel to a host no grant binds and a plain forward are refused before anything is
// dialled, and the bound host is still read and answered. The ordinary port still tunnels the
// same host, so the refusal comes from the port.
func TestTheBoundOnlyPortCarriesOnlyBoundHosts(t *testing.T) {
	r := newRig(t, Options{})
	ordinary := r.addr
	r.addr = serveBoundOnly(t, r)

	if code, body := connectRefused(t, r, net.JoinHostPort(tunnelHost, "443"), workerPlaceholder); code != "HOST_NOT_BOUND" {
		t.Fatalf("CONNECT to an unbound host on the bound-only port was refused %s (%q); want HOST_NOT_BOUND", code, body)
	}
	before := r.dials.Load()
	answer, body := r.get(r.client(workerPlaceholder), "http://"+echoHost+"/")
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get("Cipher-Proxy-Code") != "HOST_NOT_BOUND" || r.dials.Load() != before {
		t.Fatalf("plain http on the bound-only port = %d %s (%q) after %d dial(s); want 403 HOST_NOT_BOUND and none",
			answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), body, r.dials.Load()-before)
	}
	if answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things",
		"Authorization", "Bearer "+workerPlaceholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the bound host on the bound-only port answered %d %q; want 200", answer.StatusCode, body)
	}

	r.addr = ordinary
	answer, conn, _ := r.connectRaw(net.JoinHostPort(tunnelHost, "443"), basic(workerPlaceholder))
	defer conn.Close()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT to the same unbound host on the ordinary port answered %d; want 200", answer.StatusCode)
	}
}

// serveBoundOnly serves r's proxy on a second, bound-only port and answers its address.
func serveBoundOnly(t *testing.T, r *rig) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the bound-only port: %v", err)
	}
	go func() {
		if err := r.proxy.ServeBoundOnly(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("the bound-only port stopped serving: %v", err)
		}
	}()
	return ln.Addr().String()
}

// TestTheBoundOnlyPortHoldsAMintedGrantToItsHostAndPort: the minted refusal compares host and
// port, so a plain request to the grant's own host on port 80 is outside the grant and refused as
// minted, while the same host on 443 passes that check and is refused by the port. Neither dials.
func TestTheBoundOnlyPortHoldsAMintedGrantToItsHostAndPort(t *testing.T) {
	r, _ := newDPoPRig(t)
	r.addr = serveBoundOnly(t, r)
	for _, c := range []struct{ url, code string }{
		{"http://" + boundHost + "/", "MINTED_GRANT_HOST_ONLY"},
		{"http://" + net.JoinHostPort(boundHost, "443") + "/", "HOST_NOT_BOUND"},
	} {
		before := r.dials.Load()
		answer, body := r.get(r.client(mintedPlaceholder), c.url)
		if answer.StatusCode != http.StatusForbidden || answer.Header.Get("Cipher-Proxy-Code") != c.code || r.dials.Load() != before {
			t.Errorf("minted plain %s = %d %s (%q) after %d dial(s); want 403 %s and none",
				c.url, answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), body, r.dials.Load()-before, c.code)
		}
	}
}

// TestTheProxyRefusesTheAddressesItMustNeverDial: without this the proxy is a way into the
// cluster the broker runs in. Each row names the rule and the address family in its refusal, and
// nothing is dialled.
// If this test fails because it is brittle, delete it.
func TestTheProxyRefusesTheAddressesItMustNeverDial(t *testing.T) {
	r := newRig(t, Options{})
	r.addresses["mixed.example.net"] = []netip.Addr{netip.MustParseAddr("93.184.216.40"), netip.MustParseAddr("10.9.9.9")}
	for _, row := range []struct{ host, want string }{
		{"127.0.0.1", "a loopback IPv4 address"},
		{"::1", "a loopback IPv6 address"},
		{"10.1.2.3", "a private IPv4 address"},
		{"172.16.3.4", "a private IPv4 address"},
		{"192.168.5.6", "a private IPv4 address"},
		{"fc00::1", "a unique-local IPv6 address"},
		{"169.254.169.254", "a link-local IPv4 address"},
		{"fe80::1", "a link-local IPv6 address"},
		{"100.64.1.2", "a cluster IPv4 address"},
		{"0.1.2.3", "an IPv4 address of 0.0.0.0/8"},
		{"224.0.0.1", "a link-local IPv4 address"},
		{"239.1.2.3", "not a global unicast IPv4 address"},
		{"::", "not a global unicast IPv6 address"},
		{"mixed.example.net", "a private IPv4 address"},
	} {
		t.Run(row.host, func(t *testing.T) {
			before := r.dials.Load()
			answer, _, _ := r.connectRaw(net.JoinHostPort(row.host, "443"), basic(workerPlaceholder))
			body := bodyOf(t, answer)
			if answer.StatusCode != http.StatusForbidden {
				t.Fatalf("CONNECT %s = %d %q; want 403", row.host, answer.StatusCode, body)
			}
			if !strings.Contains(body, row.want) {
				t.Errorf("the refusal of %s reads %q; want it to name %q", row.host, body, row.want)
			}
			if after := r.dials.Load(); after != before {
				t.Fatalf("the proxy dialled %s %d time(s); want none: the refusal comes before any dial", row.host, after-before)
			}
		})
	}
}

// serviceRange is GKE's default Service range, which a cluster's ClusterIPs are drawn from. It is
// global unicast, so none of netaddr.DialRefusal's fixed rules refuses an address in it: only
// Options.ClusterRanges does.
var serviceRange = netip.MustParsePrefix("34.118.224.0/20")

// clusterRangeRule is the words every refusal of an address inside Options.ClusterRanges carries.
const clusterRangeRule = "inside BROKER_AIRLOCK_CLUSTER_RANGES, the broker cluster's own addresses"

// clusterIPs are three ClusterIPs of Services in a cluster whose Service range is serviceRange.
var clusterIPs = []string{"34.118.237.200", "34.118.227.252", "34.118.234.195"}

// TestTheProxyRefusesTheBrokerClustersOwnRanges: without Options.ClusterRanges the proxy is a way
// into the broker's own cluster through every Service it has, because a Service range such as
// serviceRange is global unicast and passes every fixed rule. Each refused row's address is wired
// to a service, so a proxy that admits it opens the tunnel and answers 200 rather than failing for
// want of a route; each admitted row is the control that the refusal is about the range and not
// about the address's neighbourhood.
// If this test fails because it is brittle, delete it.
func TestTheProxyRefusesTheBrokerClustersOwnRanges(t *testing.T) {
	ranges := []netip.Prefix{serviceRange, netip.MustParsePrefix("2001:db8:5::/48")}
	newRangeRig := func(t *testing.T, ranges []netip.Prefix) *rig {
		r := newRig(t, Options{ClusterRanges: ranges})
		r.addresses["service.example.net"] = []netip.Addr{netip.MustParseAddr(clusterIPs[0])}
		r.addresses["mixed-service.example.net"] = []netip.Addr{netip.MustParseAddr("93.184.216.40"), netip.MustParseAddr(clusterIPs[1])}
		echo := r.dialTo[net.JoinHostPort(echoHost, "443")]
		for _, addr := range []string{clusterIPs[0], clusterIPs[1], clusterIPs[2], "34.118.224.0", "34.118.239.255", "2001:db8:5::10",
			"2001:db8:5::10%eth0", "2001:db8:5::10%0", "2001:db8:5::10%x", "::%x",
			"34.118.240.0", "34.118.223.255", "2001:db8:6::10", "93.184.216.40"} {
			r.dialTo[net.JoinHostPort(addr, "443")] = echo
		}
		return r
	}
	refusedWith := func(t *testing.T, r *rig, host, want, why string) {
		t.Helper()
		before := r.dials.Load()
		answer, _, _ := r.connectRaw(net.JoinHostPort(host, "443"), basic(workerPlaceholder))
		if answer.StatusCode != http.StatusForbidden {
			t.Fatalf("CONNECT %s = %d after %d dial(s); want 403 and none: %s",
				host, answer.StatusCode, r.dials.Load()-before, why)
		}
		body := bodyOf(t, answer)
		if !strings.Contains(body, want) {
			t.Errorf("the refusal of %s reads %q; want it to name %q", host, body, want)
		}
		if after := r.dials.Load(); after != before {
			t.Fatalf("the proxy dialled %s %d time(s); want none: the refusal comes before any dial", host, after-before)
		}
	}
	refused := func(t *testing.T, r *rig, host, family string) {
		t.Helper()
		refusedWith(t, r, host, "an "+family+" address "+clusterRangeRule, "it is inside BROKER_AIRLOCK_CLUSTER_RANGES")
	}
	admitted := func(t *testing.T, r *rig, host string) {
		t.Helper()
		before := r.dials.Load()
		answer, _, _ := r.connectRaw(net.JoinHostPort(host, "443"), basic(workerPlaceholder))
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT %s = %d %q; want 200: it is inside no range", host, answer.StatusCode, bodyOf(t, answer))
		}
		if after := r.dials.Load(); after != before+1 {
			t.Fatalf("the proxy dialled %s %d time(s); want one", host, after-before)
		}
	}

	r := newRangeRig(t, ranges)
	for _, row := range []struct{ name, host, family string }{
		{"a ClusterIP in the cluster's Service range (" + clusterIPs[0] + ")", clusterIPs[0], "IPv4"},
		{"a ClusterIP in the cluster's Service range (" + clusterIPs[1] + ")", clusterIPs[1], "IPv4"},
		{"a ClusterIP in the cluster's Service range (" + clusterIPs[2] + ")", clusterIPs[2], "IPv4"},
		{"the first address of the range", "34.118.224.0", "IPv4"},
		{"the last address of the range", "34.118.239.255", "IPv4"},
		{"an address in an IPv6 range", "2001:db8:5::10", "IPv6"},
		{"a name that resolves to a ClusterIP", "service.example.net", "IPv4"},
		{"a name whose answer holds a ClusterIP beside a public address", "mixed-service.example.net", "IPv4"},
		{"a zoned IPv6 literal in a range (%25eth0)", "2001:db8:5::10%25eth0", "IPv6"},
		{"a zoned IPv6 literal in a range (%250)", "2001:db8:5::10%250", "IPv6"},
		{"a zoned IPv6 literal in a range (%25x)", "2001:db8:5::10%25x", "IPv6"},
	} {
		t.Run("refuses "+row.name, func(t *testing.T) { refused(t, r, row.host, row.family) })
	}
	t.Run("refuses the unspecified address with a zone (::%25x), which a socket connects on the loopback", func(t *testing.T) {
		refusedWith(t, r, "::%25x", "not a global unicast IPv6 address", "a socket to it connects on the pod's own loopback")
	})
	for _, row := range []struct{ name, host string }{
		{"the address after the range", "34.118.240.0"},
		{"the address before the range", "34.118.223.255"},
		{"an IPv6 address outside its range", "2001:db8:6::10"},
		{"a public address", "93.184.216.40"},
	} {
		t.Run("dials "+row.name, func(t *testing.T) { admitted(t, r, row.host) })
	}
	open := newRangeRig(t, nil)
	for _, addr := range clusterIPs {
		t.Run("with no ranges dials "+addr, func(t *testing.T) { admitted(t, open, addr) })
	}
}

// TestAClusterRangeAddressIsRefusedOnEveryPathTheProxyDials: a CONNECT is one of three ways a
// command reaches an address through the proxy. A bound host is decrypted and its requests are
// dialled by the proxy's own transport, and a plain-HTTP request is forwarded; both must refuse a
// ClusterIP as a tunnel does, and the controls show each path still carries a public address.
// If this test fails because it is brittle, delete it.
func TestAClusterRangeAddressIsRefusedOnEveryPathTheProxyDials(t *testing.T) {
	clusterIP := netip.MustParseAddr(clusterIPs[0])
	options := Options{ClusterRanges: []netip.Prefix{serviceRange, netip.MustParsePrefix("2001:db8:5::/48")}}

	t.Run("a bound host whose name resolves to a ClusterIP is refused at its CONNECT", func(t *testing.T) {
		r := newRig(t, options)
		r.addresses[boundHost] = []netip.Addr{clusterIP}
		r.dialTo[net.JoinHostPort(clusterIP.String(), "443")] = r.service.Addr()
		answer, _, _ := r.connectRaw(net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
		if answer.StatusCode != http.StatusForbidden {
			t.Fatalf("CONNECT %s at %s = %d; want 403: the ClusterIP is inside BROKER_AIRLOCK_CLUSTER_RANGES", boundHost, clusterIP, answer.StatusCode)
		}
		if body := bodyOf(t, answer); !strings.Contains(body, clusterRangeRule) {
			t.Fatalf("the refusal of %s at %s reads %q; want it to name %q", boundHost, clusterIP, body, clusterRangeRule)
		}
		if seen := r.requests(); len(seen) != 0 {
			t.Fatalf("the service at the ClusterIP was sent %d requests; want none", len(seen))
		}
	})

	t.Run("a bound host's request is refused when its name resolves to a ClusterIP at the dial", func(t *testing.T) {
		r := newRig(t, options)
		r.answers[boundHost] = [][]netip.Addr{{netip.MustParseAddr("93.184.216.34")}, {clusterIP}}
		r.dialTo[net.JoinHostPort(clusterIP.String(), "443")] = r.service.Addr()
		answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode == http.StatusOK || !strings.Contains(body, clusterRangeRule) {
			t.Fatalf("the request answered %d %q; want it refused naming %q", answer.StatusCode, body, clusterRangeRule)
		}
		if seen := r.requests(); len(seen) != 0 {
			t.Fatalf("the service at the ClusterIP was sent %d requests; want none", len(seen))
		}
		for _, addr := range r.dialedAddresses() {
			if strings.HasPrefix(addr, clusterIP.String()+":") {
				t.Fatalf("the proxy dialled the ClusterIP at %s", addr)
			}
		}
	})

	t.Run("a bound host other than the private destination is refused when its name resolves to a ClusterIP at the dial", func(t *testing.T) {
		withDestination := options
		withDestination.PrivateUpstreams = []PrivateUpstream{privateDestination()}
		r := newRig(t, withDestination)
		r.addresses[privateName] = []netip.Addr{clusterIP}
		r.answers[boundHost] = [][]netip.Addr{{netip.MustParseAddr("93.184.216.34")}, {clusterIP}}
		r.dialTo[net.JoinHostPort(clusterIP.String(), "443")] = r.service.Addr()
		r.dialTo[net.JoinHostPort(clusterIP.String(), privatePort)] = r.service.Addr()
		answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		for _, addr := range r.dialedAddresses() {
			if strings.HasPrefix(addr, clusterIP.String()+":") {
				t.Errorf("the proxy dialled the ClusterIP at %s", addr)
			}
		}
		if answer.StatusCode == http.StatusOK || !strings.Contains(body, clusterRangeRule) {
			t.Errorf("the request answered %d %q; want it refused naming %q", answer.StatusCode, body, clusterRangeRule)
		}
		if seen := r.requests(); len(seen) != 0 {
			t.Errorf("the service at the ClusterIP was sent %d requests; want none", len(seen))
		}
	})

	t.Run("the private destination's bound host is sent its allowed request at a ClusterIP", func(t *testing.T) {
		// BROKER_PROXY_PRIVATE_UPSTREAM's one exception to the ranges: the destination resolves
		// to a ClusterIP inside them, and the allowed write to its bound host reaches the service
		// there, while a CONNECT to that ClusterIP, or to the destination's name, is refused: by a
		// secret grant, which may tunnel to a host its names do not bind, naming the ranges, and by
		// the minted grant, which reaches its bound host alone, by that rule.
		r, standIn := newPrivateRig(t, clusterIP, options.ClusterRanges)
		answer, body, err := r.writeMinted()
		if err != nil || answer.StatusCode != http.StatusCreated || len(standIn.writes()) != 1 {
			t.Fatalf("the allowed write answered %v %v and the service received %+v; want 201 and one write", answer, err, standIn.writes())
		}
		if dialed := r.dialedAddresses(); len(dialed) != 1 || dialed[0] != net.JoinHostPort(clusterIP.String(), privatePort) {
			t.Fatalf("the proxy dialled %v; want the ClusterIP %s:%s alone (%s)", dialed, clusterIP, privatePort, body)
		}
		for _, target := range []string{net.JoinHostPort(clusterIP.String(), privatePort), net.JoinHostPort(privateName, privatePort)} {
			if _, refusal := connectRefused(t, r, target, workerPlaceholder); !strings.Contains(refusal, clusterRangeRule) {
				t.Errorf("the refusal of a secret grant's CONNECT %s reads %q; want it to name %q", target, refusal, clusterRangeRule)
			}
			if code, refusal := connectRefused(t, r, target, mintedPlaceholder); code != codeMintedHostOnly {
				t.Errorf("the minted grant's CONNECT %s was refused %s (%q); want %s", target, code, refusal, codeMintedHostOnly)
			}
		}
	})

	t.Run("control: a bound host at a public address is carried", func(t *testing.T) {
		r := newRig(t, options)
		answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("the request answered %d %q; want 200", answer.StatusCode, body)
		}
		if seen := r.requests(); len(seen) != 1 {
			t.Fatalf("the service was sent %d requests; want one", len(seen))
		}
	})

	plainRig := func(t *testing.T) (*rig, *atomic.Int64) {
		r := newRig(t, options)
		var served atomic.Int64
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			served.Add(1)
			io.WriteString(w, "the plain service answered")
		}))
		t.Cleanup(plain.Close)
		r.addresses["service.example.net"] = []netip.Addr{clusterIP}
		for _, addr := range []string{clusterIP.String(), "93.184.216.40", "2001:db8:5::10%eth0", "2001:db8:5::10%0", "2001:db8:5::10%x", "2001:db8:6::10"} {
			r.dialTo[net.JoinHostPort(addr, "80")] = plain.Listener.Addr().String()
		}
		return r, &served
	}
	for _, host := range []string{clusterIP.String(), "service.example.net"} {
		t.Run("a plain-HTTP request to "+host+" is refused", func(t *testing.T) {
			r, served := plainRig(t)
			answer, body := r.get(r.client(workerPlaceholder), "http://"+host+"/status")
			if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, clusterRangeRule) {
				t.Fatalf("plain http to %s answered %d %q; want 403 naming %q", host, answer.StatusCode, body, clusterRangeRule)
			}
			if r.dials.Load() != 0 || served.Load() != 0 {
				t.Fatalf("the proxy dialled %d time(s) and the service answered %d request(s); want none", r.dials.Load(), served.Load())
			}
		})
	}
	for _, host := range []string{"[2001:db8:5::10%25eth0]", "[2001:db8:5::10%250]", "[2001:db8:5::10%25x]"} {
		t.Run("a plain-HTTP request to the zoned literal "+host+" is refused", func(t *testing.T) {
			r, served := plainRig(t)
			answer, body := r.plainRaw(host, "/status", basic(workerPlaceholder))
			if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, clusterRangeRule) {
				t.Fatalf("plain http to %s answered %d %q after the dials %v; want 403 naming %q", host, answer.StatusCode, body, r.dialedAddresses(), clusterRangeRule)
			}
			if r.dials.Load() != 0 || served.Load() != 0 {
				t.Fatalf("the proxy dialled %v and the service answered %d request(s); want none", r.dialedAddresses(), served.Load())
			}
		})
	}
	t.Run("control: a plain-HTTP request to a zoned literal outside the ranges is forwarded to the address it was checked as", func(t *testing.T) {
		r, served := plainRig(t)
		answer, body := r.plainRaw("[2001:db8:6::10%25eth0]", "/status", basic(workerPlaceholder))
		if answer.StatusCode != http.StatusOK || body != "the plain service answered" || served.Load() != 1 {
			t.Fatalf("plain http to [2001:db8:6::10%%25eth0] answered %d %q with %d request(s) served after the dials %v; want 200 from the service", answer.StatusCode, body, served.Load(), r.dialedAddresses())
		}
		if dialed := r.dialedAddresses(); !slices.Equal(dialed, []string{"[2001:db8:6::10]:80"}) {
			t.Fatalf("the proxy dialled %v; want [[2001:db8:6::10]:80], the address without its zone", dialed)
		}
	})
	t.Run("control: a plain-HTTP request to a public address is forwarded", func(t *testing.T) {
		r, served := plainRig(t)
		answer, body := r.get(r.client(workerPlaceholder), "http://93.184.216.40/status")
		if answer.StatusCode != http.StatusOK || body != "the plain service answered" || served.Load() != 1 {
			t.Fatalf("plain http to a public address answered %d %q with %d request(s) served; want 200 from the service", answer.StatusCode, body, served.Load())
		}
	})
}

// TestTheIdleLimitEndsAQuietConnectionAndKeepsABusyOne: a connection carries a grant's
// placeholders, so one a command walked away from is state the broker holds for nobody. A
// connection with bytes crossing it is not ended, however long it lives.
func TestTheIdleLimitEndsAQuietConnectionAndKeepsABusyOne(t *testing.T) {
	const idle = 400 * time.Millisecond
	t.Run("a connection with no byte is ended", func(t *testing.T) {
		fake := fakeClock()
		r := newRig(t, Options{Idle: idle, Clock: fake})
		answer, conn, reader := r.connectRaw(net.JoinHostPort(echoHost, "443"), basic(workerPlaceholder))
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT answered %d; want 200", answer.StatusCode)
		}
		armed := fake.AwaitArmed(t, "the idle limit on both ends of the tunnel", 2)
		for _, at := range armed {
			if want := fake.Now().Add(idle); !at.Equal(want) {
				t.Fatalf("the idle limit is armed for %s; want %s, the whole of the %s window", at, want, idle)
			}
		}
		fake.Advance(idle)
		conn.SetReadDeadline(readDeadline(t))
		if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) && err == nil {
			t.Fatal("the quiet tunnel answered a byte once its idle limit had run out; want it closed")
		} else if err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("the quiet tunnel was still open once its %v idle limit had run out", idle)
		}
	})
	t.Run("a connection with bytes is kept", func(t *testing.T) {
		fake := fakeClock()
		r := newRig(t, Options{Idle: idle, Clock: fake})
		_, conn, reader := r.connectRaw(net.JoinHostPort(echoHost, "443"), basic(workerPlaceholder))
		fake.AwaitArmed(t, "the idle limit on both ends of the tunnel", 2)
		for range 6 {
			if _, err := conn.Write([]byte("x")); err != nil {
				t.Fatalf("the busy tunnel was closed while it was carrying bytes: %v", err)
			}
			conn.SetReadDeadline(readDeadline(t))
			if _, err := reader.ReadByte(); err != nil {
				t.Fatalf("the busy tunnel was closed while it was carrying bytes: %v", err)
			}
			fake.Advance(idle / 2)
		}
	})
}

// TestShutdownClosesAnOpenTunnel: http.Server.Shutdown neither closes a hijacked connection nor
// waits for one, so without the proxy's own registry a drained pod would leave every tunnel open
// until the kubelet killed it.
func TestShutdownClosesAnOpenTunnel(t *testing.T) {
	r := newRig(t, Options{})
	answer, conn, reader := r.connectRaw(net.JoinHostPort(echoHost, "443"), basic(workerPlaceholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %d; want 200", answer.StatusCode)
	}
	if _, err := conn.Write([]byte("open\n")); err != nil {
		t.Fatalf("write through the tunnel: %v", err)
	}
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("the tunnel was not carrying bytes before the drain: %v", err)
	}
	if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	conn.SetReadDeadline(readDeadline(t))
	if _, err := reader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the tunnel was still open after the drain (%v); want it closed", err)
	}
}

// TestTheValuesOfOneGrantAreReadOnceOnThisPod: AirlockValues runs the full release checks - the
// record chain, the policy re-evaluation, the max-grant, the airlock fingerprint - so running it
// per request would put that whole read on every call a command makes.
func TestTheValuesOfOneGrantAreReadOnceOnThisPod(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	for range 2 {
		answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("the call answered %d %q; want 200", answer.StatusCode, body)
		}
		client.CloseIdleConnections()
	}
	if calls := r.grants.valueReads(testGrantID); calls != 1 {
		t.Fatalf("AirlockValues ran %d times for two connections of one grant; want once per grant per pod", calls)
	}
	if r.grants.connCalls < 2 {
		t.Fatalf("the proxy took %d connections; want two, so that the row is about two connections of one grant", r.grants.connCalls)
	}
}

// TestEachCallToABoundHostLogsOneLine: an operator reading the broker's log must be able to say
// which session carried which secret where, and on what issue's authority - and must never read
// a placeholder or a value there. A carried call logs its call line, and a refused one its
// refusal record in that line's place, so each call logs exactly one.
// If this test fails because it is brittle, delete it.
func TestEachCallToABoundHostLogsOneLine(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	carried, _ := r.get(client, "https://"+boundHost+"/v1/things?token=secret-query", "Authorization", "Bearer "+workerPlaceholder)
	refusedAnswer, _ := r.do(client, http.MethodDelete, "https://"+boundHost+"/v1/things", "", "Authorization", "Bearer "+workerPlaceholder)

	calls := r.logs.callsAtLeast(t, 1)
	refusals := r.logs.refusals()
	if len(calls) != 1 || len(refusals) != 1 {
		t.Fatalf("the proxy logged %d call lines and %d refusal records for one carried and one refused call; want one each", len(calls), len(refusals))
	}
	allowed, refused := calls[0], refusals[0]
	for _, line := range []logLine{allowed, refused} {
		if strings.Contains(fmt.Sprint(line.fields), workerValue) {
			t.Errorf("the line names the value: %v", line.fields)
		}
		if strings.Contains(fmt.Sprint(line.fields), workerPlaceholder) {
			t.Errorf("the line names the placeholder: %v", line.fields)
		}
		if strings.Contains(fmt.Sprint(line.fields["path"]), "token=") {
			t.Errorf("the line's path carries the query: %v", line.fields["path"])
		}
		if got := line.fields["host"]; got != boundHost {
			t.Errorf("the line's host = %v; want %s", got, boundHost)
		}
		if got := line.fields["path"]; got != "/v1/things" {
			t.Errorf("the line's path = %v; want /v1/things", got)
		}
		if got := line.fields["issue"]; got != testIssue {
			t.Errorf("the line's issue = %v; want %s", got, testIssue)
		}
	}
	if allowed.level != slog.LevelInfo {
		t.Errorf("the call line is at %v; want info", allowed.level)
	}
	for field, want := range map[string]any{
		"enrollment": testEnrollID, "grant": testGrantID, "secret": workerName, "method": http.MethodGet,
		"allowed": true, "status": int64(200), "answer_id": carried.Header.Get(answer.Header),
	} {
		if got := allowed.fields[field]; got != want {
			t.Errorf("the allowed call's %s = %v; want %v", field, got, want)
		}
	}
	if _, named := allowed.fields["reason"]; named {
		t.Errorf("the allowed call logged a reason: %v", allowed.fields)
	}
	if _, named := allowed.fields["slot"]; named {
		t.Errorf("the call line names a slot for a single stored value: %v", allowed.fields)
	}
	if refused.level != slog.LevelWarn {
		t.Errorf("the refusal record is at %v; want warn", refused.level)
	}
	for field, want := range map[string]any{
		"caller": testGrantID + "@" + testEnrollID, "caller_class": answer.CallerAirlock, "method": http.MethodDelete,
		"status": int64(403), "code": codeNotAllowed, "reason": "not allowed by rule", "answer_id": refusedAnswer.Header.Get(answer.Header),
	} {
		if got := refused.fields[field]; got != want {
			t.Errorf("the refused call's %s = %v; want %v", field, got, want)
		}
	}
	if got := fmt.Sprint(refused.fields["secrets"]); got != "["+workerName+"]" {
		t.Errorf("the refused call's secrets = %s; want [%s]", got, workerName)
	}

	if carried.StatusCode != http.StatusOK || refusedAnswer.StatusCode != http.StatusForbidden {
		t.Fatalf("GET and DELETE on the allowed path answered %d and %d; want 200 and 403", carried.StatusCode, refusedAnswer.StatusCode)
	}
	outside, body := r.get(client, "https://"+boundHost+"/admin/things", "Authorization", "Bearer "+workerPlaceholder)
	if outside.StatusCode != http.StatusForbidden || !strings.Contains(body, "not allowed by rule") {
		t.Fatalf("GET outside the allowed prefix answered %d %q; want 403 naming the rule", outside.StatusCode, body)
	}
	if seen := r.requests(); len(seen) != 1 || seen[0].Path != "/v1/things" {
		t.Fatalf("the service received %+v; want only the allowed GET", seen)
	}
}

// TestACarriedCallWhoseAnswerIsCutLogsItsOneLine: a call the proxy carried writes its one call
// line however the copy of its answer to the command ended. When that copy fails after the
// service has answered - the command went away, the service broke off its answer, or the watcher
// ended the call because its grant stopped carrying it - ReverseProxy aborts the handler, and the
// line still comes, marked aborted, with the status the service answered, so whoever counts the
// lines counts the call. The control is a call whose answer was copied whole: its whole line,
// masked only in its time and its answer id, is the one below, and names nothing aborted.
// If this test fails because it is brittle, delete it.
func TestACarriedCallWhoseAnswerIsCutLogsItsOneLine(t *testing.T) {
	const partial = "partial"
	served := airlockAnswers("served", "HTTP_200")
	cutRig := func(t *testing.T, end func(*http.Request)) (*rig, *metrics.Registry) {
		registry := metrics.New()
		r := newRig(t, Options{Clock: fakeClock(), Answers: answer.NewAnswers(registry)})
		r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, partial)
			_ = http.NewResponseController(w).Flush()
			end(request)
			return true
		})
		return r, registry
	}
	untilCancelled := func(request *http.Request) { <-request.Context().Done() }
	call := func(t *testing.T, r *rig, ctx context.Context) *http.Response {
		t.Helper()
		request, err := newRequest(ctx, http.MethodGet, "https://"+boundHost+"/v1/things", "", "Authorization", "Bearer "+workerPlaceholder)
		if err != nil {
			t.Fatal(err)
		}
		reply, err := r.client(workerPlaceholder).Do(request)
		if err != nil {
			t.Fatalf("the call through the proxy: %v", err)
		}
		t.Cleanup(func() { reply.Body.Close() })
		got := make([]byte, len(partial))
		if _, err := io.ReadFull(reply.Body, got); err != nil || string(got) != partial {
			t.Fatalf("the answer's first bytes are %q (%v); want the service's %q", got, err, partial)
		}
		return reply
	}
	for _, row := range []struct {
		name string
		// cut sends the row's call, ends the copy of its answer before the answer's end, and
		// answers the rig, its registry and the answer the command was sent.
		cut func(t *testing.T) (*rig, *metrics.Registry, *http.Response)
		// cuts is how many lines of the watcher's cut the row writes (cutMessage).
		cuts int
	}{
		{name: "the command leaves while the answer streams", cut: func(t *testing.T) (*rig, *metrics.Registry, *http.Response) {
			r, registry := cutRig(t, untilCancelled)
			ctx, leave := context.WithCancel(testwait.Context(t))
			defer leave()
			reply := call(t, r, ctx)
			leave()
			return r, registry, reply
		}},
		{name: "the service breaks off its answer", cut: func(t *testing.T) (*rig, *metrics.Registry, *http.Response) {
			r, registry := cutRig(t, func(*http.Request) { panic(http.ErrAbortHandler) })
			reply := call(t, r, testwait.Context(t))
			if _, err := io.Copy(io.Discard, reply.Body); err == nil {
				t.Fatal("the answer the service broke off reached its end without a read error")
			}
			return r, registry, reply
		}},
		{name: "the watcher ends the call once its grant stops carrying it", cuts: 1, cut: func(t *testing.T) (*rig, *metrics.Registry, *http.Response) {
			r, registry := cutRig(t, untilCancelled)
			reply := call(t, r, testwait.Context(t))
			r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
			r.watchTick(t)
			if err := streamEnd(t, "the answer to end once the watcher read its ended grant", reply.Body); err == nil {
				t.Fatal("the answer reached its end after the watcher read its ended grant; want it cut by the proxy")
			}
			return r, registry, reply
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, registry, reply := row.cut(t)
			answersCountedReach(t, registry, served, 2)
			id := reply.Header.Get(answer.Header)
			lines := linesNaming(r.logs.calls(), id)
			if len(lines) != 1 {
				t.Fatalf("the cut call wrote %d call lines naming its answer id %s; want one (every call line: %v)", len(lines), id, r.logs.calls())
			}
			for field, want := range map[string]any{
				"aborted": true, "allowed": true, "status": int64(http.StatusOK), "upstream_status": int64(http.StatusOK),
				"secret": workerName, "method": http.MethodGet, "path": "/v1/things",
			} {
				if got := lines[0].fields[field]; got != want {
					t.Errorf("the cut call's %s = %v; want %v (whole line: %v)", field, got, want, lines[0].fields)
				}
			}
			if cuts := r.logs.cuts(); len(cuts) != row.cuts {
				t.Errorf("the row wrote %d lines of the watcher's cut; want %d: %v", len(cuts), row.cuts, cuts)
			}
		})
	}

	t.Run("control: an answer copied whole writes its whole line and names nothing aborted", func(t *testing.T) {
		registry := metrics.New()
		r := newRig(t, Options{Clock: fakeClock(), Answers: answer.NewAnswers(registry)})
		reply, _ := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		answersCountedReach(t, registry, served, 2)
		var written []string
		for line := range strings.Lines(r.logs.written.String()) {
			if strings.Contains(line, `"message":"`+callMessage+`"`) {
				written = append(written, strings.TrimSuffix(line, "\n"))
			}
		}
		if len(written) != 1 {
			t.Fatalf("the call wrote %d call lines; want one: %q", len(written), written)
		}
		line := regexp.MustCompile(`^\{"time":"[^"]*",`).ReplaceAllString(written[0], `{"time":"<time>",`)
		line = strings.Replace(line, `"answer_id":"`+reply.Header.Get(answer.Header)+`"`, `"answer_id":"<answer id>"`, 1)
		const want = `{"time":"<time>","severity":"INFO","message":"airlock proxy: a call to a bound host","answer_id":"<answer id>",` +
			`"enrollment":"enrollment-00000000","grant":"grant-00000000","secret":"WORKER_TOKEN","issue":"INFRA-1352",` +
			`"host":"example.com","method":"GET","path":"/v1/things","status":200,"allowed":true,"way":"swap","upstream_status":200}`
		if line != want {
			t.Errorf("the call wrote the line\n%s\nwant\n%s", line, want)
		}
	})
}

// TestOneRequestIsHandledForOneNameOfTheGrant: two secrets of one grant can be bound to one host,
// and the decision is over one secret, so the request is handled for the secret it carries a
// placeholder of - and for the first candidate when it carries none, which is still decided and
// still forwarded with nothing swapped.
// If this test fails because it is brittle, delete it.
func TestOneRequestIsHandledForOneNameOfTheGrant(t *testing.T) {
	const (
		alphaName        = "ALPHA_TOKEN"
		betaName         = "BETA_TOKEN"
		alphaValue       = "the-real-alpha"
		betaValue        = "the-real-beta"
		alphaPlaceholder = placeholder.Prefix + "alphaalphaalphaalphaalphaalpha01"
		betaPlaceholder  = placeholder.Prefix + "betabetabetabetabetabetabetabe01"
	)
	r := newRuledRig(t, twoNameRules(alphaName, betaName), Options{})
	r.grants.connections[alphaPlaceholder] = requests.AirlockConnection{
		GrantID: testGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{
			alphaName: {Slots: map[string]string{requests.SlotValue: alphaPlaceholder}},
			betaName:  {Slots: map[string]string{requests.SlotValue: betaPlaceholder}},
		},
	}
	r.grants.values[testGrantID] = map[string]requests.AirlockSecret{
		alphaName: {Slots: map[string]string{requests.SlotValue: alphaValue}},
		betaName:  {Slots: map[string]string{requests.SlotValue: betaValue}},
	}
	client := r.client(alphaPlaceholder)

	r.get(client, "https://"+boundHost+"/v1/things", "X-Beta", "Token "+betaPlaceholder)
	seen := r.requests()
	if len(seen) != 1 {
		t.Fatalf("the service saw %d requests; want one", len(seen))
	}
	if want := "Token " + betaValue; seen[0].Header.Get("X-Beta") != want {
		t.Fatalf("the service saw X-Beta %q; want %q: the request carried beta's placeholder, so it is handled for beta", seen[0].Header.Get("X-Beta"), want)
	}
	if secret := r.logs.callsAtLeast(t, 1)[0].fields["secret"]; secret != betaName {
		t.Fatalf("the call logged the secret %v; want %s", secret, betaName)
	}

	r.get(client, "https://"+boundHost+"/v1/other", "X-Plain", "nothing of this grant")
	seen = r.requests()
	if len(seen) != 2 {
		t.Fatalf("the service saw %d requests; want two", len(seen))
	}
	if got := seen[1].Header.Get("X-Plain"); got != "nothing of this grant" {
		t.Errorf("the service saw X-Plain %q; want it unchanged", got)
	}
	if secret := r.logs.callsAtLeast(t, 2)[1].fields["secret"]; secret != alphaName {
		t.Fatalf("the call logged the secret %v; want %s, the first candidate in name order", secret, alphaName)
	}

	answer, body := r.get(client, "https://"+boundHost+"/v1/both", "Authorization", "Bearer "+alphaPlaceholder, "X-Beta", "Token "+betaPlaceholder)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "placeholder") {
		t.Errorf("the request carrying both answered %d %q; want 403: one request is handled for one name, and beta's placeholder would leave the proxy", answer.StatusCode, body)
	}
	if seen := r.requests(); len(seen) != 2 {
		t.Errorf("the service saw %d requests; want the two above alone", len(seen))
	}
}

// TestAGrantTheReleaseChecksRefuseIsRefused: the full checks run once per grant per pod, and
// their refusal is this request's. A grant that is no longer live is 407, as the connection
// check's own refusals are; every other refusal those checks make is 403 in the broker's own
// words, since no retry clears one of them; a read of those checks that did not happen at all
// is 503 in the broker's own fixed words, and the store's own error reaches the log and no
// answer.
// If this test fails because it is brittle, delete it.
func TestAGrantTheReleaseChecksRefuseIsRefused(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
		want int
		says string
	}{
		{"a grant that is no longer live", fmt.Errorf("%w: AUTO_TOKEN's airlock entry changed since this grant was decided", requests.ErrGrantNotLive), http.StatusProxyAuthRequired, requests.ErrGrantNotLive.Error()},
		{"a read of those checks the broker could not make", databaseDown, http.StatusServiceUnavailable, grantUnreadable},
		{"a grant whose approval chain no longer verifies", fmt.Errorf("%w: record 9f2c: stored body does not reproduce its id", requests.ErrGrantChainInvalid), http.StatusForbidden, requests.ErrGrantChainInvalid.Error()},
		{"a secret the store no longer holds", fmt.Errorf("%w: AUTO_TOKEN", requests.ErrSecretNotInStore), http.StatusForbidden, requests.ErrSecretNotInStore.Error()},
		{"a mint the secret's own minter refused", fmt.Errorf("%w: the minter said no", requests.ErrMintFailed), http.StatusForbidden, requests.ErrMintFailed.Error()},
		{"a mint whose upstream could not be asked", fmt.Errorf("%w: %w: github app 42: installation 7: 502 Bad Gateway", requests.ErrMintFailed, secrets.ErrMintUpstream), http.StatusServiceUnavailable, grantUnreadable},
		{"a value the airlock cannot take apart", fmt.Errorf("release %s behind the airlock: %w: its value is not a JSON object, which the airlock must take apart to stand placeholders in for its fields", workerName, requests.ErrAirlockValueShape), http.StatusForbidden, requests.ErrAirlockValueShape.Error()},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			r.grants.valuesErr = row.err
			client := r.client(workerPlaceholder)
			answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != row.want || !strings.Contains(body, row.says) {
				t.Fatalf("the call answered %d %q; want %d naming %q", answer.StatusCode, body, row.want, row.says)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("the service was sent %d requests; want none", len(seen))
			}
		})
	}
}

// TestAProfilesRefusalOfTheGrantIsARefusalAtTheProxy: the two refusals a profile makes of a
// grant's release — a target the live profile does not hold (requests.ErrTargetRefused), and a
// scope its minter refuses (secrets.ErrMintNarrowingRefused: a cut that leaves no permission, a
// repository GitHub refuses) — are the broker's answer about that grant, which no retry clears.
// So the proxy answers each 403 in the broker's own words, under the code the API port answers
// the same refusal of a release with, and never the 503 of a read that did not happen, which
// tells a command to make the call again.
// If this test fails because it is brittle, delete it.
func TestAProfilesRefusalOfTheGrantIsARefusalAtTheProxy(t *testing.T) {
	for _, row := range []struct {
		name       string
		err        error
		code, says string
	}{
		{"a target outside the live profile", fmt.Errorf("%w: PROOFS_READ: the target ada/site is outside the profile, which names the account ada and the repositories ada/lean", requests.ErrTargetRefused), "TARGET_REFUSED", "ada/site"},
		{"a scope the minter refuses", fmt.Errorf("%w: github app 42: GitHub answered HTTP 422 to the profile's token for ada: likely a repository it names (missing) that the installation does not reach", secrets.ErrMintNarrowingRefused), "PROFILE_MINT_REFUSED", "(missing)"},
		{"a stored secret under a dpop block", fmt.Errorf("release %s behind the airlock: %w", workerName, requests.ErrMintedOnly), "MINTED_ONLY", "never a stored secret's release"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			r.grants.valuesErr = row.err
			client := r.client(workerPlaceholder)
			answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, row.says) {
				t.Fatalf("the call answered %d %q; want 403 naming %q", answer.StatusCode, body, row.says)
			}
			if records := r.logs.refusals(); len(records) != 1 || records[0].fields["code"] != row.code {
				t.Fatalf("the refusal recorded %v; want one record coded %s", records, row.code)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("the service was sent %d requests; want none", len(seen))
			}
		})
	}
}

// TestAGrantReadThatFailedIsNotTheGrantsOwnRefusal: a read of a grant that did not happen - the
// store did not answer - is the broker's own 503 and not the grant's 407, on the CONNECT and on
// a request of a connection already open alike. Two things hang on it. A 407 is what tells a
// command that its grant has ended and that it needs a new one, so a store down for a minute
// would otherwise send every agent in the middle of a call to ask for a grant, which on the
// human tier is a person approving each one; and the store's own words name the database's
// user, its name and its address, which no command may read. A grant that really has ended is
// 407 in the broker's own words, as it always was.
// If this test fails because it is brittle, delete it.
func TestAGrantReadThatFailedIsNotTheGrantsOwnRefusal(t *testing.T) {
	store := []string{"user=broker", "10.20.0.7", "db.internal"}
	for _, row := range []struct {
		name      string
		err       error
		want      int
		says      string
		challenge string
	}{
		{"a grant that has ended", requests.ErrGrantNotLive, http.StatusProxyAuthRequired, requests.ErrGrantNotLive.Error(), `Basic realm="airlock"`},
		{"a read the store did not answer", databaseDown, http.StatusServiceUnavailable, grantUnreadable, ""},
	} {
		t.Run(row.name+", on the CONNECT", func(t *testing.T) {
			r := newRig(t, Options{})
			r.grants.refuseConnection(workerPlaceholder, row.err)
			answer, _, _ := r.connectRaw(net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			body := bodyOf(t, answer)
			if answer.StatusCode != row.want || !strings.Contains(body, row.says) {
				t.Fatalf("the CONNECT answered %d %q; want %d naming %q", answer.StatusCode, body, row.want, row.says)
			}
			if got := answer.Header.Get("Proxy-Authenticate"); got != row.challenge {
				t.Errorf("Proxy-Authenticate = %q; want %q: a credential is asked for again only where the grant itself refused", got, row.challenge)
			}
			for _, word := range store {
				if strings.Contains(body, word) {
					t.Errorf("the answer carries %q of the store's own error; want nothing of it", word)
				}
			}
			if dialed := r.dialedAddresses(); len(dialed) != 0 {
				t.Fatalf("the proxy dialled %v; want nothing: a CONNECT this port could not decide opens nothing", dialed)
			}
		})
		t.Run(row.name+", on an open connection", func(t *testing.T) {
			r := newRig(t, Options{})
			client := r.client(workerPlaceholder)
			if answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder); answer.StatusCode != http.StatusOK {
				t.Fatalf("the first call answered %d %q; want 200", answer.StatusCode, body)
			}
			r.grants.refuseConnection(workerPlaceholder, row.err)
			answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
			if answer.StatusCode != row.want || !strings.Contains(body, row.says) {
				t.Fatalf("the second call answered %d %q; want %d naming %q", answer.StatusCode, body, row.want, row.says)
			}
			for _, word := range store {
				if strings.Contains(body, word) {
					t.Errorf("the answer carries %q of the store's own error; want nothing of it", word)
				}
			}
			if seen := r.requests(); len(seen) != 1 {
				t.Fatalf("the service was sent %d requests; want the one from before the read failed", len(seen))
			}
		})
	}
}

// testClock is the clock the hold's rows (held_test.go) drive the hold gate's Now and the Dispatch
// client's with: read on the proxy's goroutines and set on the test's, so it is taken under a
// mutex. The proxy's own clock is Options.Clock, a clocktest.Fake in the rows that move it.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// cachedNames is the names a grant's held values still carry, which is what DropName changes.
// Read through the same mutexes the proxy's own paths take.
func cachedNames(s *Server, grantID string) []string {
	held := heldEntry(s, grantID)
	if held == nil {
		return nil
	}
	held.mu.Lock()
	defer held.mu.Unlock()
	return slices.Sorted(maps.Keys(held.values))
}

// TestAMintedValueIsMintedAgainBeforeItExpires: a minted token the proxy holds until it lapses
// would be handed to a call that then fails on it, so a value within mintAgainBefore of its
// expiry is read - and so minted - again. A value further off than that is not, since the read
// costs the whole of the release checks.
func TestAMintedValueIsMintedAgainBeforeItExpires(t *testing.T) {
	const (
		firstToken  = "ya2" + "9.the-first-access-token"
		secondToken = "ya2" + "9.the-second-access-token"
	)
	fake := fakeClock()
	expires := fake.Now().Add(time.Hour)
	r := newRig(t, Options{Clock: fake})
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName: {Slots: map[string]string{requests.SlotValue: firstToken}, Expires: expires, Type: "google-login"},
	})
	client := r.client(workerPlaceholder)
	call := func(path string) string {
		t.Helper()
		answer, body := r.get(client, "https://"+boundHost+path, "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("the call to %s answered %d %q; want 200", path, answer.StatusCode, body)
		}
		seen := r.requests()
		return seen[len(seen)-1].Header.Get("Authorization")
	}

	if got, want := call("/v1/first"), "Bearer "+firstToken; got != want {
		t.Fatalf("the service saw Authorization %q; want %q", got, want)
	}
	fake.Set(expires.Add(-6 * time.Minute))
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName: {Slots: map[string]string{requests.SlotValue: secondToken}, Expires: expires.Add(time.Hour), Type: "google-login"},
	})
	if got, want := call("/v1/second"), "Bearer "+firstToken; got != want {
		t.Fatalf("the service saw Authorization %q six minutes before the expiry; want the held %q", got, want)
	}
	if calls := r.grants.valueReads(testGrantID); calls != 1 {
		t.Fatalf("AirlockValues ran %d times while the token had six minutes left; want once", calls)
	}

	fake.Set(expires.Add(-4 * time.Minute))
	if got, want := call("/v1/third"), "Bearer "+secondToken; got != want {
		t.Fatalf("the service saw Authorization %q four minutes before the expiry; want the freshly minted %q", got, want)
	}
	if calls := r.grants.valueReads(testGrantID); calls != 2 {
		t.Fatalf("AirlockValues ran %d times; want twice: once for the first call and once inside the five minutes", calls)
	}

	if got, want := call("/v1/fourth"), "Bearer "+secondToken; got != want {
		t.Fatalf("the service saw Authorization %q; want the held %q", got, want)
	}
	if calls := r.grants.valueReads(testGrantID); calls != 2 {
		t.Fatalf("AirlockValues ran %d times; want twice: the second answer is held as the first was", calls)
	}
}

// TestAStoredValueIsReadAgainWithinTenMinutes: a stored value, such as a person's gh or GitLab
// token, carries no expiry of its own, and the full release checks can come to refuse its grant
// while its connection still reads as live: its person leaves a Google group the secret's
// requesters tag names, which moves no policy version and rereads no name, and which only the
// release checks read. So the proxy holds such a value for ten minutes from the read that took it
// at most. A grant still live is read again then and its calls keep their value; a grant the
// release checks refuse is refused at the first call ten minutes after the read, the service is
// sent nothing, and the pod no longer holds the value. A grant whose requesters group has no read in
// the last two hours is carried from the held value until that read, and paused from it: the call is
// refused 503 ROSTER_UNAVAILABLE in words that name the secret, the service is sent nothing, and
// the grant is carried again once a read succeeds. A minted capability's value ends with its
// grant, whose end every request's connection read checks, so it is held to that end and minted
// no second time.
//
// The rows move the clock by a literal ten minutes, not by the constant the proxy holds, so a
// longer hold fails them. The named reverts: proxy-stored-value-held-past-ten-minutes, which holds
// a stored value one second longer, and proxy-stored-hold-from-first-read, which measures the hold
// from the first read alone.
func TestAStoredValueIsReadAgainWithinTenMinutes(t *testing.T) {
	const tenMinutes = 10 * time.Minute
	carried := func(t *testing.T, r *rig, path string) {
		t.Helper()
		r.getWatchEnded(t, r.client(workerPlaceholder), "https://"+boundHost+path, "Authorization", "Bearer "+workerPlaceholder)
		seen := r.requests()
		if got, want := seen[len(seen)-1].Header.Get("Authorization"), "Bearer "+workerValue; got != want {
			t.Fatalf("the service saw Authorization %q on %s; want %q", got, path, want)
		}
	}

	t.Run("a grant still live is read again and keeps its value", func(t *testing.T) {
		fake := fakeClock()
		r := newRig(t, Options{Clock: fake})
		read := fake.Now()
		carried(t, r, "/v1/first")
		fake.Set(read.Add(time.Minute))
		carried(t, r, "/v1/second")
		if reads := r.grants.valueReads(testGrantID); reads != 1 {
			t.Fatalf("AirlockValues ran %d times a minute after the read; want once: a held value serves the calls between reads", reads)
		}
		fake.Set(read.Add(tenMinutes))
		carried(t, r, "/v1/third")
		if reads := r.grants.valueReads(testGrantID); reads != 2 {
			t.Fatalf("AirlockValues ran %d times ten minutes after the read; want twice: a stored value is read again within ten minutes", reads)
		}
		// The ten minutes run from the last read, not the first: the read at ten minutes holds
		// the value until twenty.
		fake.Set(read.Add(tenMinutes + time.Minute))
		carried(t, r, "/v1/fourth")
		if reads := r.grants.valueReads(testGrantID); reads != 2 {
			t.Fatalf("AirlockValues ran %d times eleven minutes after the first read; want twice: the read at ten minutes holds the value for ten more", reads)
		}
	})

	t.Run("a grant the release checks refuse carries nothing from ten minutes after the read", func(t *testing.T) {
		fake := fakeClock()
		r := newRig(t, Options{Clock: fake})
		read := fake.Now()
		carried(t, r, "/v1/first")
		r.grants.refuseValues(requests.ErrGrantNotLive)
		fake.Set(read.Add(tenMinutes))
		sent := len(r.requests())
		answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/second", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Get(codeHeader) != codeGrantNotLive {
			t.Fatalf("the call ten minutes after the read of a grant the release checks now refuse = %d, %s %q (%s); want 407 %s", answer.StatusCode, codeHeader, answer.Header.Get(codeHeader), body, codeGrantNotLive)
		}
		if got := r.requests()[sent:]; len(got) != 0 {
			t.Fatalf("the service was sent %+v; want nothing once the release checks refuse the grant", got)
		}
		if names := cachedNames(r.proxy, testGrantID); len(names) != 0 {
			t.Errorf("the pod still holds %v of a grant the release checks refused; want none of its values", names)
		}
	})

	t.Run("a grant whose requesters group is unread is carried until its next read, then paused", func(t *testing.T) {
		// The connection read checks a requesters group only for a name with a requester role
		// (requests' TestARolelessRequestersGroupIsCheckedAtTheValuesRead), so for any other name
		// the values read is where an unread group pauses the grant.
		fake := fakeClock()
		r := newRig(t, Options{Clock: fake})
		read := fake.Now()
		carried(t, r, "/v1/first")
		unread := requests.RequesterGroupUnread{Name: workerName, Groups: "readers@example.com"}
		r.grants.refuseValues(unread)
		fake.Set(read.Add(tenMinutes - time.Minute))
		carried(t, r, "/v1/second")
		if reads := r.grants.valueReads(testGrantID); reads != 1 {
			t.Fatalf("AirlockValues ran %d times nine minutes after the read; want once: the held value carries the calls until the next read", reads)
		}
		fake.Set(read.Add(tenMinutes))
		sent := len(r.requests())
		answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/third", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != codeRosterUnavailable || !strings.Contains(body, unread.Error()) || !strings.Contains(body, unread.Groups) {
			t.Fatalf("the call ten minutes after the read of a grant whose requesters group is unread = %d, %s %q (%s); want 503 %s naming %s and %s", answer.StatusCode, codeHeader, answer.Header.Get(codeHeader), body, codeRosterUnavailable, workerName, unread.Groups)
		}
		if got := r.requests()[sent:]; len(got) != 0 {
			t.Fatalf("the service was sent %+v; want nothing while the grant is paused", got)
		}
		r.grants.refuseValues(nil)
		carried(t, r, "/v1/fourth")
	})

	t.Run("a minted capability's value is held to its grant's end", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		fake := fakeClock()
		r := newRuledRig(t, dpopRules(), Options{DPoPKey: key, Clock: fake})
		r.grants.setConnection(mintedPlaceholder, mintedConnection())
		r.grants.setValues(mintedGrantID, storedValues(mintedName, mintedToken))
		read := fake.Now()
		for _, at := range []time.Time{read, read.Add(tenMinutes)} {
			fake.Set(at)
			if answer, body := r.postMinted("Authorization", "DPoP "+mintedPlaceholder); answer.StatusCode != http.StatusOK {
				t.Fatalf("the minted grant's call %s after the read = %d %s; want 200", at.Sub(read), answer.StatusCode, body)
			}
		}
		if reads := r.grants.valueReads(mintedGrantID); reads != 1 {
			t.Fatalf("AirlockValues ran %d times for the minted grant; want once: its value ends with its grant, not ten minutes after the read", reads)
		}
	})
}

// TestACallWhoseBodyIsHeldOpenReadsItsGrantAgainBeforeItLeaves: the proxy reads a call's values
// when the call starts, and the AWS sign path and a Limited Slack post then read the whole body
// before anything leaves, for as long as the command holds the body open. So once the body has
// come, the values are read again before the signed call or the swapped token leaves. An AWS key
// or a Slack token whose grant the release checks refused while the body was held is refused
// there, and the service is sent nothing: an IAM query call carries its action in the body, so the
// command would otherwise choose the action after the refusal. A grant whose own end passes while
// the body is held is refused there too, though its values are still within their hold. A Limited
// post is held to the channels that second read lists, so a channel the project's owner took off
// while the body was held is refused. A key whose grant is still live is read again and its call
// leaves signed. The rows move the clock by a literal ten minutes while the body is held; the
// grant-end row moves it to the grant's end, five minutes in.
//
// The named reverts: proxy-held-body-not-read-again, which signs and swaps with the values the
// call started with, proxy-held-body-past-grant-end, which reads no end of the grant after the
// body, and proxy-held-post-old-channels, which holds a post to the channels the call started
// with.
func TestACallWhoseBodyIsHeldOpenReadsItsGrantAgainBeforeItLeaves(t *testing.T) {
	const (
		tenMinutes = 10 * time.Minute
		iamHead    = "Action="
		iamBody    = iamHead + "CreateAccessKey&UserName=someone&Version=2010-05-08"
	)
	awsHeld := func(t *testing.T, r *rig) (func(), <-chan heldBodyAnswer) {
		t.Helper()
		request := awsRequest(t, http.MethodPost, "https://"+boundHost+"/", iamBody, "iam", false, "Content-Type", slackForm)
		return sendHeldOpen(t, r.client(awsKeyPlaceholder), request, iamHead, iamBody[len(iamHead):])
	}
	slackHeld := func(t *testing.T, r *rig, channel string) (func(), <-chan heldBodyAnswer) {
		t.Helper()
		post := postTo(channel)
		request, err := http.NewRequest(http.MethodPost, "https://"+boundHost+slackPostPath, strings.NewReader(post))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+limitedPlaceholder)
		request.Header.Set("Content-Type", slackJSON)
		head := `{"channel":"`
		return sendHeldOpen(t, r.client(limitedPlaceholder), request, head, post[len(head):])
	}
	limitedTo := func(expires time.Time, channels ...string) requests.AirlockSecret {
		return requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: slackValue}, Limited: true, Channels: channels, Expires: expires}
	}
	refusedAndUnsent := func(t *testing.T, r *rig, got heldBodyAnswer) {
		t.Helper()
		if got.err != nil || got.status != http.StatusProxyAuthRequired || got.code != codeGrantNotLive {
			t.Fatalf("the call whose body came after its grant was refused = %d, %s %q (%s, %v); want 407 %s", got.status, codeHeader, got.code, got.body, got.err, codeGrantNotLive)
		}
		if seen := r.requests(); len(seen) != 0 {
			t.Fatalf("the service was sent %+v; want nothing once the release checks refuse the grant", seen)
		}
	}

	t.Run("an AWS call signed with a stored key whose grant is refused", func(t *testing.T) {
		fake := fakeClock()
		r := newRuledRig(t, awsRules(), Options{Clock: fake, Watch: time.Hour})
		awsGrant(r, false)
		verifyingStandIn(r, false)
		read := fake.Now()
		finish, done := awsHeld(t, r)
		awaitValueReads(t, r, testGrantID, 1)
		r.grants.refuseValues(requests.ErrGrantNotLive)
		fake.Set(read.Add(tenMinutes))
		finish()
		refusedAndUnsent(t, r, testwait.Receive(t, "the held AWS call to be answered", done))
	})

	t.Run("a Limited Slack post whose grant is refused", func(t *testing.T) {
		const grantID = "grant-slack-limited"
		fake := fakeClock()
		r := newRuledRig(t, slackRules(), Options{Clock: fake, Watch: time.Hour})
		read := fake.Now()
		grantSlack(r, limitedPlaceholder, grantID, limitedTo(read.Add(tenMinutes), channelA))
		finish, done := slackHeld(t, r, channelA)
		awaitValueReads(t, r, grantID, 1)
		r.grants.refuseValues(requests.ErrGrantNotLive)
		fake.Set(read.Add(tenMinutes))
		finish()
		refusedAndUnsent(t, r, testwait.Receive(t, "the held Slack post to be answered", done))
	})

	t.Run("a Limited Slack post to a channel its owner took off while the body was held", func(t *testing.T) {
		const grantID = "grant-slack-limited"
		fake := fakeClock()
		r := newRuledRig(t, slackRules(), Options{Clock: fake, Watch: time.Hour})
		read := fake.Now()
		grantSlack(r, limitedPlaceholder, grantID, limitedTo(read.Add(tenMinutes), channelA, channelB))
		finish, done := slackHeld(t, r, channelB)
		awaitValueReads(t, r, grantID, 1)
		r.grants.setValues(grantID, map[string]requests.AirlockSecret{slackName: limitedTo(read.Add(2*tenMinutes), channelA)})
		fake.Set(read.Add(tenMinutes))
		finish()
		got := testwait.Receive(t, "the held Slack post to be answered", done)
		if got.err != nil || got.status != http.StatusForbidden || got.code != codeChannelNotAllowed {
			t.Fatalf("the post to %s, which the owner took off while its body was held = %d, %s %q (%s, %v); want 403 %s", channelB, got.status, codeHeader, got.code, got.body, got.err, codeChannelNotAllowed)
		}
		if seen := r.requests(); len(seen) != 0 {
			t.Fatalf("the service was sent %+v; want nothing for a channel the owner took off", seen)
		}
		if reads := r.grants.valueReads(grantID); reads != 2 {
			t.Fatalf("AirlockValues ran %d times; want twice: once as the post started and once after its body came", reads)
		}
	})

	t.Run("an AWS call whose grant ends while the body is held", func(t *testing.T) {
		fake := fakeClock()
		// The watch of a call held to its grant while its body is read reads the grant at each
		// interval, values and all, and ends the call at its grant's end on its own. This row is of
		// the read after the body alone, so the watch's first interval comes after the clock moves
		// here: the fake broker, unlike requests.Machine, answers an ended grant's connection as
		// live, and a watch read at the end would read the values the cache let go at it.
		r := newRuledRig(t, awsRules(), Options{Clock: fake, Watch: time.Hour})
		awsGrant(r, false)
		verifyingStandIn(r, false)
		read := fake.Now()
		// The grant ends five minutes in, well inside the ten minutes its stored key is held, so
		// no read of the values would see the end.
		ends := read.Add(5 * time.Minute)
		connection := r.grants.connections[awsKeyPlaceholder]
		connection.Expires = &ends
		r.grants.setConnection(awsKeyPlaceholder, connection)
		finish, done := awsHeld(t, r)
		awaitValueReads(t, r, testGrantID, 1)
		fake.Set(ends)
		finish()
		refusedAndUnsent(t, r, testwait.Receive(t, "the held AWS call to be answered", done))
		if reads := r.grants.valueReads(testGrantID); reads != 1 {
			t.Fatalf("AirlockValues ran %d times; want once: the grant's own end refuses the call, with no read", reads)
		}
	})

	t.Run("an AWS call signed with a stored key whose grant is still live", func(t *testing.T) {
		fake := fakeClock()
		r := newRuledRig(t, awsRules(), Options{Clock: fake, Watch: time.Hour})
		awsGrant(r, false)
		verifyingStandIn(r, false)
		read := fake.Now()
		finish, done := awsHeld(t, r)
		awaitValueReads(t, r, testGrantID, 1)
		fake.Set(read.Add(tenMinutes))
		finish()
		got := testwait.Receive(t, "the held AWS call to be answered", done)
		if got.err != nil || got.status != http.StatusOK || got.body != awsStandInAnswer {
			t.Fatalf("the held call of a live grant = %d %q (%v); want 200 %q", got.status, got.body, got.err, awsStandInAnswer)
		}
		if seen := r.requests(); len(seen) != 1 || seen[0].Body != iamBody {
			t.Fatalf("the service was sent %+v; want the one call with its whole body", seen)
		}
		if reads := r.grants.valueReads(testGrantID); reads != 2 {
			t.Fatalf("AirlockValues ran %d times; want twice: once as the call started and once after its body came ten minutes on", reads)
		}
	})
}

// heldBodyAnswer is what a call sendHeldOpen sent was answered, and whether the answer closes its
// connection (Connection: close on HTTP/1.1).
type heldBodyAnswer struct {
	status     int
	code, body string
	close      bool
	err        error
}

// sendHeldOpen sends request through client with a body that stops after head until the row
// calls finish, which sends rest and ends the body, and answers the call on done. request is built
// with the whole body, so a signature over it covers what is sent; its body is replaced here.
func sendHeldOpen(t *testing.T, client *http.Client, request *http.Request, head, rest string) (finish func(), done <-chan heldBodyAnswer) {
	t.Helper()
	body, feed := io.Pipe()
	t.Cleanup(func() { _ = feed.Close() })
	request = request.WithContext(testwait.Context(t))
	request.Body, request.GetBody, request.ContentLength = body, nil, int64(len(head)+len(rest))
	answered := make(chan heldBodyAnswer, 1)
	go func() {
		answer, err := client.Do(request)
		if err != nil {
			answered <- heldBodyAnswer{err: err}
			return
		}
		defer answer.Body.Close()
		read, err := io.ReadAll(answer.Body)
		answered <- heldBodyAnswer{status: answer.StatusCode, code: answer.Header.Get(codeHeader), body: string(read), close: answer.Close, err: err}
	}()
	headSent := make(chan struct{})
	go func() {
		_, _ = feed.Write([]byte(head))
		close(headSent)
	}()
	return func() {
		go func() {
			<-headSent
			_, _ = feed.Write([]byte(rest))
			_ = feed.Close()
		}()
	}, answered
}

// awaitValueReads waits until the values of grantID have been read at least n times.
func awaitValueReads(t *testing.T, r *rig, grantID string, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the values of grant %s to be read %d times", grantID, n), func() (int, bool) {
		reads := r.grants.valueReads(grantID)
		return reads, reads >= n
	})
}

// TestTheWatchEndsACallWhoseReadAfterItsBodyStalls: the read of a held call's values after its
// body can wait on the broker up to its release deadline, longer than the watch's interval, so the
// watch can end the call while that read waits. The call is then answered as the watch answers
// each call it ends: 407 GRANT_NOT_LIVE, and on HTTP/1.1 Connection: close, so the connection
// whose request was cut carries nothing more. The next call on the same client, of the grant live
// again, is served. An answer of 503 GRANT_UNREADABLE, which tells the command to make the call
// again, on a connection kept open fails both: the next HTTP/1.1 call on it is refused 403.
func TestTheWatchEndsACallWhoseReadAfterItsBodyStalls(t *testing.T) {
	const (
		iamHead = "Action="
		iamBody = iamHead + "ListUsers&Version=2010-05-08"
	)
	fake := fakeClock()
	grants := &stalledValueRead{fakeGrants: newFakeGrants(), reading: make(chan struct{})}
	grants.setRules(awsRules())
	r := newRuledRig(t, awsRules(), Options{Clock: fake, Grants: grants})
	r.grants = grants.fakeGrants
	awsGrant(r, false)
	verifyingStandIn(r, false)
	client := r.client(awsKeyPlaceholder)
	request := awsRequest(t, http.MethodPost, "https://"+boundHost+"/", iamBody, "iam", false, "Content-Type", slackForm)
	finish, done := sendHeldOpen(t, client, request, iamHead, iamBody[len(iamHead):])
	awaitValueReads(t, r, testGrantID, 1)
	// A new policy version has the read after the body read the grant again, and that read waits
	// until its request ends.
	grants.armed.Store(true)
	grants.setPolicyVersion("policy-v2")
	finish()
	testwait.Receive(t, "the read after the body to start", grants.reading)
	grants.refuseConnection(awsKeyPlaceholder, requests.ErrGrantNotLive)
	r.watchTick(t)
	got := testwait.Receive(t, "the call the watch ended to be answered", done)
	if got.err != nil || got.status != http.StatusProxyAuthRequired || got.code != codeGrantNotLive {
		t.Errorf("the call the watch ended while its read after the body waited = %d, %s %q (%s, %v); want 407 %s", got.status, codeHeader, got.code, got.body, got.err, codeGrantNotLive)
	}
	if r.protocol == protocolHTTP1 && !got.close {
		t.Errorf("the HTTP/1.1 answer of the call the watch ended keeps its connection open; want Connection: close")
	}

	r.grants.mu.Lock()
	delete(r.grants.refusals, awsKeyPlaceholder)
	r.grants.mu.Unlock()
	next := awsRequest(t, http.MethodPost, "https://"+boundHost+"/", iamBody, "iam", false, "Content-Type", slackForm).WithContext(testwait.Context(t))
	answer, err := client.Do(next)
	if err != nil {
		t.Fatalf("the next call on the same client: %v", err)
	}
	defer answer.Body.Close()
	said, _ := io.ReadAll(answer.Body)
	if answer.StatusCode != http.StatusOK {
		t.Errorf("the next call on the same client, of a grant live again = %d, %s %q (%.120q); want 200", answer.StatusCode, codeHeader, answer.Header.Get(codeHeader), said)
	}
}

// stalledValueRead is a fake broker whose one armed read of a grant's values closes reading as it
// starts and then waits until its request ends.
type stalledValueRead struct {
	*fakeGrants
	armed   atomic.Bool
	reading chan struct{}
}

func (s *stalledValueRead) AirlockValues(ctx context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	if s.armed.CompareAndSwap(true, false) {
		close(s.reading)
		<-ctx.Done()
		return nil, "", ctx.Err()
	}
	return s.fakeGrants.AirlockValues(ctx, grantID)
}

// TestAnEndedStoredGrantsValuesAreDropped: a grant released from a stored secret ends at the end
// its connection carries, as a minted capability's does, and nothing extends it, so the value
// cache's expiry index takes the grant's entry out at that end on the proxy's own clock, with no
// request of any grant and no read of the grant that ended. It keeps every live grant's entry,
// the older ones' too, and the entry of a grant with no end at all, which leaves only an hour
// unused (TestAValueUnusedForAnHourLeaves) or when a read finds it ended
// (TestAThousandEndedGrantsLeaveTheValueCache). TestAnEndedMintedGrantsValuesAreDropped is the
// minted half, with the same script.
// If this test fails because it is brittle, delete it.
func TestAnEndedStoredGrantsValuesAreDropped(t *testing.T) {
	fake := fakeClock()
	r := newRig(t, Options{Clock: fake})
	type storedGrant struct {
		id, placeholder string
		ends            time.Time
	}
	grants := []storedGrant{
		{"grant-00000011", placeholder.Prefix + "QqRrSsTtUuVvWwXxYyZz0123456789cd", fake.Now().Add(15 * time.Minute)},
		{"grant-00000012", placeholder.Prefix + "QqRrSsTtUuVvWwXxYyZz0123456789ef", fake.Now().Add(time.Hour)},
		{"grant-00000013", placeholder.Prefix + "QqRrSsTtUuVvWwXxYyZz0123456789gh", fake.Now().Add(time.Hour)},
		{"grant-00000014", placeholder.Prefix + "QqRrSsTtUuVvWwXxYyZz0123456789ij", time.Time{}},
	}
	for _, g := range grants {
		connection := testConnection()
		connection.GrantID, connection.Expires = g.id, nil
		if !g.ends.IsZero() {
			connection.Expires = &g.ends
		}
		connection.Names = map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: g.placeholder}}}
		r.grants.setConnection(g.placeholder, connection)
		r.grants.setValues(g.id, storedValues(workerName, workerValue))
	}
	call := func(g storedGrant) {
		t.Helper()
		r.getWatchEnded(t, r.client(g.placeholder), "https://"+boundHost+"/v1/call", "Authorization", "Bearer "+g.placeholder)
	}
	holds := func(g storedGrant) bool { return slices.Contains(heldGrants(r.proxy), g.id) }
	first, second, third, endless := grants[0], grants[1], grants[2], grants[3]

	start := fake.Now()
	call(endless)
	call(first)
	if !holds(first) || !holds(endless) {
		t.Fatalf("held: first %v, endless %v after their calls; the row cannot see a drop", holds(first), holds(endless))
	}
	fake.Set(first.ends.Add(-time.Minute))
	call(second)
	if !holds(first) || !holds(second) {
		t.Fatalf("held: first %v, second %v; want both, since neither grant has ended", holds(first), holds(second))
	}
	fake.Set(first.ends)
	if holds(first) {
		t.Errorf("the pod still holds the values of stored grant %s, which ended at %s, with the clock at %s and no request since", first.id, first.ends, fake.Now())
	}
	r.grants.refuseConnection(first.placeholder, requests.ErrGrantNotLive)
	call(third)
	if holds(first) {
		t.Errorf("the pod holds the values of stored grant %s again after another grant's read", first.id)
	}
	if !holds(second) || !holds(third) {
		t.Errorf("held: second %v, third %v; want both, since neither grant has ended", holds(second), holds(third))
	}
	if !holds(endless) {
		t.Errorf("the pod holds no values of grant %s, which has no end and was used %s ago, under the hour that ends an unused entry", endless.id, fake.Now().Sub(start))
	}
	for _, g := range []storedGrant{first, endless} {
		if reads := r.grants.valueReads(g.id); reads != 1 {
			t.Errorf("the values of grant %s were read %d times; want once, for its call", g.id, reads)
		}
	}
}

// TestDropNameDropsOneNameAndKeepsTheGrantsOthers: a reread says one secret has a new version,
// and says nothing about the rest of a grant, so the drop is of that name alone - and the next
// request reads the grant's values again, which is what puts the new version in front of it. A
// drop names a secret and no grant or generation, so it takes no grant's entry out of the cache:
// the entry and its generation stand across it. The read after it replaces values the entry held,
// so it begins the entry's next generation (valueCache.advance), as every read that replaces held
// values does: a value it mints is that generation's one mint, and a minted value the drop ended
// may be minted again.
// If this test fails because it is brittle, delete it.
func TestDropNameDropsOneNameAndKeepsTheGrantsOthers(t *testing.T) {
	const (
		alphaName        = "ALPHA_TOKEN"
		betaName         = "BETA_TOKEN"
		alphaPlaceholder = placeholder.Prefix + "alphaalphaalphaalphaalphaalpha01"
		betaPlaceholder  = placeholder.Prefix + "betabetabetabetabetabetabetabe01"
	)
	r := newRuledRig(t, twoNameRules(alphaName, betaName), Options{})
	r.grants.connections[alphaPlaceholder] = requests.AirlockConnection{
		GrantID: testGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{
			alphaName: {Slots: map[string]string{requests.SlotValue: alphaPlaceholder}},
			betaName:  {Slots: map[string]string{requests.SlotValue: betaPlaceholder}},
		},
	}
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		alphaName: {Slots: map[string]string{requests.SlotValue: "alpha-v1"}},
		betaName:  {Slots: map[string]string{requests.SlotValue: "beta-v1"}},
	})
	client := r.client(alphaPlaceholder)
	r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+alphaPlaceholder)
	if want := []string{alphaName, betaName}; !slices.Equal(cachedNames(r.proxy, testGrantID), want) {
		t.Fatalf("the grant holds %v; want %v after its first request", cachedNames(r.proxy, testGrantID), want)
	}
	generation := cachedGeneration(r.proxy, testGrantID)

	r.proxy.DropName("A_NAME_NO_GRANT_HOLDS")
	if want := []string{alphaName, betaName}; !slices.Equal(cachedNames(r.proxy, testGrantID), want) {
		t.Fatalf("the grant holds %v after a reread of another secret; want %v", cachedNames(r.proxy, testGrantID), want)
	}
	r.proxy.DropName(betaName)
	if want := []string{alphaName}; !slices.Equal(cachedNames(r.proxy, testGrantID), want) {
		t.Fatalf("the grant holds %v after beta was reread; want %v: the drop is of that name alone", cachedNames(r.proxy, testGrantID), want)
	}
	if calls := r.grants.valueReads(testGrantID); calls != 1 {
		t.Fatalf("AirlockValues ran %d times; want once: a drop reads nothing by itself", calls)
	}
	if got := cachedGeneration(r.proxy, testGrantID); got != generation {
		t.Fatalf("the grant's entry is of generation %d after the drops; want %d, the one entry the drop of a name leaves in place", got, generation)
	}

	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		alphaName: {Slots: map[string]string{requests.SlotValue: "alpha-v1"}},
		betaName:  {Slots: map[string]string{requests.SlotValue: "beta-v2"}},
	})
	r.get(client, "https://"+boundHost+"/v1/other", "X-Beta", "Token "+betaPlaceholder)
	if calls := r.grants.valueReads(testGrantID); calls != 2 {
		t.Fatalf("AirlockValues ran %d times; want twice: the request after a drop reads the grant again", calls)
	}
	seen := r.requests()
	if got, want := seen[len(seen)-1].Header.Get("X-Beta"), "Token beta-v2"; got != want {
		t.Fatalf("the service saw X-Beta %q; want %q, the version the reread brought", got, want)
	}
	if want := []string{alphaName, betaName}; !slices.Equal(cachedNames(r.proxy, testGrantID), want) {
		t.Fatalf("the grant holds %v; want %v", cachedNames(r.proxy, testGrantID), want)
	}
	if got := cachedGeneration(r.proxy, testGrantID); got != generation+1 {
		t.Fatalf("the grant's entry is of generation %d after the read that followed the drop; want %d: that read replaced the entry's held values, which begins the entry's next generation", got, generation+1)
	}
}

// TestAPolicyChangeTheReloadTookReachesTheValuesThisPodHolds: the one thing that dropped a held
// value was the reread of one name (DropName), which `agent-secrets secret set` drives. A change
// made any other way - a console or infra-applier retag that takes a session off requesters, a
// raised tier, a disabled version, or a peer's reread this pod missed while its LISTEN
// connection was down - reaches the broker by its periodic reload, which moves the policy
// version and nothing else, so a pod that had already read a grant's values went on swapping
// them into every new connection until the grant ended. The held values are read again once
// that version moves, and are not read again while it stands; the read runs the full release
// checks, which is what ends a grant the policy now refuses.
// If this test fails because it is brittle, delete it.
func TestAPolicyChangeTheReloadTookReachesTheValuesThisPodHolds(t *testing.T) {
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
	if calls := r.grants.valueReads(testGrantID); calls != 1 {
		t.Fatalf("AirlockValues ran %d times for the first request; want once", calls)
	}

	r.grants.setValues(testGrantID, storedValues(workerName, "value-v2"))
	r.get(client, "https://"+boundHost+"/v1/second", "Authorization", "Bearer "+workerPlaceholder)
	if calls := r.grants.valueReads(testGrantID); calls != 1 {
		t.Fatalf("AirlockValues ran %d times while the policy version stood; want once: nothing had changed", calls)
	}
	seen := r.requests()
	if got, want := seen[len(seen)-1].Header.Get("Authorization"), "Bearer "+workerValue; got != want {
		t.Fatalf("the service saw Authorization %q; want the held %q", got, want)
	}

	r.grants.setPolicyVersion("policy-v2")
	r.get(client, "https://"+boundHost+"/v1/third", "Authorization", "Bearer "+workerPlaceholder)
	if calls := r.grants.valueReads(testGrantID); calls != 2 {
		t.Fatalf("AirlockValues ran %d times; want twice: the request after the policy moved reads the grant again", calls)
	}
	seen = r.requests()
	if got, want := seen[len(seen)-1].Header.Get("Authorization"), "Bearer value-v2"; got != want {
		t.Fatalf("the service saw Authorization %q after the policy moved; want %q, what the new read answered", got, want)
	}

	r.get(client, "https://"+boundHost+"/v1/fourth", "Authorization", "Bearer "+workerPlaceholder)
	if calls := r.grants.valueReads(testGrantID); calls != 2 {
		t.Fatalf("AirlockValues ran %d times; want twice: the second answer is held as the first was", calls)
	}
}

// TestAGitHubAppInstallationsTokenIsSwappedForItsOwnSlotsPlaceholder: a github-app name holds
// one token per installation and no value slot, so what a request is handled for is the (name,
// slot) pair whose placeholder it carries - the owner the command asked for - and the value
// swapped in is that installation's own token.
// If this test fails because it is brittle, delete it.
func TestAGitHubAppInstallationsTokenIsSwappedForItsOwnSlotsPlaceholder(t *testing.T) {
	const (
		appName    = "GITHUB_APP_KEY"
		acmeSlot   = requests.SlotGitHubPrefix + "acme"
		zedSlot    = requests.SlotGitHubPrefix + "zed"
		acmeHolder = placeholder.Prefix + "acmeacmeacmeacmeacmeacmeacmeac01"
		zedHolder  = placeholder.Prefix + "zedzedzedzedzedzedzedzedzedzed01"
		acmeToken  = "ghs_the-real-acme-installation-token"
		zedToken   = "ghs_the-real-zed-installation-token"
	)
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{{
			Name: "github", Hosts: []string{boundHost}, Headers: []string{"authorization"}, Ways: []string{proxyrules.WayMint},
			Allow: []proxyrules.Allow{{Method: http.MethodGet, PathPrefix: "/v1/"}},
		}},
		Names: []proxyrules.Binding{{Name: appName, Kind: "github", Way: proxyrules.WayMint}},
	}
	r := newRuledRig(t, rules, Options{})
	r.grants.connections[acmeHolder] = requests.AirlockConnection{
		GrantID: testGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{
			appName: {Type: "github-app", Slots: map[string]string{acmeSlot: acmeHolder, zedSlot: zedHolder}},
		},
	}
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		appName: {Type: "github-app", Slots: map[string]string{acmeSlot: acmeToken, zedSlot: zedToken}},
	})
	client := r.client(acmeHolder)

	r.get(client, "https://"+boundHost+"/v1/repos", "Authorization", "Bearer "+zedHolder)
	seen := r.requests()
	if len(seen) != 1 {
		t.Fatalf("the service saw %d requests; want one", len(seen))
	}
	if got, want := seen[0].Header.Get("Authorization"), "Bearer "+zedToken; got != want {
		t.Fatalf("the service saw Authorization %q; want %q: the request carried zed's placeholder", got, want)
	}
	line := r.logs.callsAtLeast(t, 1)[0]
	if line.fields["secret"] != appName || line.fields["slot"] != zedSlot {
		t.Fatalf("the call logged %v; want secret %s and slot %s", line.fields, appName, zedSlot)
	}
	for _, never := range []string{acmeToken, zedToken, acmeHolder, zedHolder} {
		if strings.Contains(fmt.Sprint(line.fields), never) {
			t.Errorf("the call line names a value or a placeholder: %v", line.fields)
		}
	}

	r.get(client, "https://"+boundHost+"/v1/issues", "Authorization", "Bearer "+acmeHolder)
	seen = r.requests()
	if got, want := seen[1].Header.Get("Authorization"), "Bearer "+acmeToken; got != want {
		t.Fatalf("the service saw Authorization %q; want %q: the request carried acme's placeholder", got, want)
	}
	if slot := r.logs.callsAtLeast(t, 2)[1].fields["slot"]; slot != acmeSlot {
		t.Fatalf("the call logged the slot %v; want %s", slot, acmeSlot)
	}

	r.get(client, "https://"+boundHost+"/v1/plain", "X-Plain", "nothing of this grant")
	seen = r.requests()
	if got := seen[2].Header.Get("X-Plain"); got != "nothing of this grant" {
		t.Errorf("the service saw X-Plain %q; want it unchanged", got)
	}
	if slot := r.logs.callsAtLeast(t, 3)[2].fields["slot"]; slot != acmeSlot {
		t.Fatalf("the call logged the slot %v; want %s, the first candidate in slot order", slot, acmeSlot)
	}
}

// TestANameIsDialledWhereItWasChecked: the refusal of a private address is worth nothing if the
// name is looked up again to dial it. A name under the caller's control answers a public address
// to the check and the node's metadata server to the lookup after it - DNS rebinding - and what
// must reach the socket is the address that was checked, or nothing. The second half is the
// other shape of the same trick: one answer holding a public address beside a private one, which
// is refused whole, since which of them a dialer picked would otherwise decide what the proxy
// reached.
// If this test fails because it is brittle, delete it.
func TestANameIsDialledWhereItWasChecked(t *testing.T) {
	const rebindHost = "rebind.example.net"
	const checked, metadata = "93.184.216.40", "169.254.169.254"

	t.Run("a name that answers another address after the check is dialled where it was checked", func(t *testing.T) {
		r := newRig(t, Options{})
		r.answers[rebindHost] = [][]netip.Addr{
			{netip.MustParseAddr(checked)},
			{netip.MustParseAddr(metadata)},
		}
		r.dialTo[net.JoinHostPort(checked, "443")] = r.dialTo[net.JoinHostPort(echoHost, "443")]

		answer, conn, reader := r.connectRaw(net.JoinHostPort(rebindHost, "443"), basic(workerPlaceholder))
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT %s = %d %q; want 200 through the address the check read", rebindHost, answer.StatusCode, bodyOf(t, answer))
		}
		if _, err := conn.Write([]byte("through the checked address\n")); err != nil {
			t.Fatalf("write through the tunnel: %v", err)
		}
		conn.SetReadDeadline(readDeadline(t))
		if line, err := reader.ReadString('\n'); err != nil || line != "through the checked address\n" {
			t.Fatalf("the tunnel answered %q, %v; want the echo of what was written", line, err)
		}
		dialed := r.dialedAddresses()
		if len(dialed) != 1 || dialed[0] != net.JoinHostPort(checked, "443") {
			t.Fatalf("the proxy dialled %v; want the one address it checked, %s", dialed, net.JoinHostPort(checked, "443"))
		}
		for _, addr := range dialed {
			if strings.HasPrefix(addr, metadata) {
				t.Fatalf("the proxy dialled the metadata server at %s: the name was resolved again for the dial", addr)
			}
		}
	})

	t.Run("a name whose answer holds a private address beside a public one is refused and nothing is dialled", func(t *testing.T) {
		r := newRig(t, Options{})
		r.answers[rebindHost] = [][]netip.Addr{{netip.MustParseAddr(checked), netip.MustParseAddr(metadata)}}
		r.dialTo[net.JoinHostPort(checked, "443")] = r.dialTo[net.JoinHostPort(echoHost, "443")]

		answer, _, _ := r.connectRaw(net.JoinHostPort(rebindHost, "443"), basic(workerPlaceholder))
		body := bodyOf(t, answer)
		if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "a link-local IPv4 address") {
			t.Fatalf("CONNECT %s = %d %q; want 403 naming the link-local address among the name's answers", rebindHost, answer.StatusCode, body)
		}
		if dialed := r.dialedAddresses(); len(dialed) != 0 {
			t.Fatalf("the proxy dialled %v for a refused name; want nothing: a name is refused whole", dialed)
		}
	})
}

// TestTheGrantIsReadAgainForEveryRequestOfABoundConnection: the grant is what a connection may
// carry, and a connection outlives the grant - a command sending one request every few minutes
// holds one open for as long as it likes, and the idle limit never fires. So a grant that has
// ended, been revoked or had a name withheld must stop at the next request on that connection,
// and the service must see nothing of it.
// If this test fails because it is brittle, delete it.
func TestTheGrantIsReadAgainForEveryRequestOfABoundConnection(t *testing.T) {
	t.Run("a grant that has ended between two requests of one connection is 407", func(t *testing.T) {
		r := newRig(t, Options{})
		client := r.client(workerPlaceholder)
		answer, body := r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("the first call answered %d %q; want 200", answer.StatusCode, body)
		}
		r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)

		answer, body = r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		if answer.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("the call after the grant ended answered %d %q; want 407", answer.StatusCode, body)
		}
		if !strings.Contains(body, requests.ErrGrantNotLive.Error()) {
			t.Errorf("the refusal reads %q; want the broker's own words for an ended grant", body)
		}
		if seen := r.requests(); len(seen) != 1 {
			t.Fatalf("the service was sent %d requests; want the one from before the grant ended", len(seen))
		}
		if reads := r.grants.connectionReads(); reads < 3 {
			t.Fatalf("the password was read as a grant %d times; want one per request beside the CONNECT's own", reads)
		}
	})

	t.Run("a name withheld between two requests stops while the grant's other name goes on", func(t *testing.T) {
		const (
			alphaName        = "ALPHA_TOKEN"
			betaName         = "BETA_TOKEN"
			alphaValue       = "the-real-alpha"
			betaValue        = "the-real-beta"
			alphaPlaceholder = placeholder.Prefix + "alphaalphaalphaalphaalphaalpha01"
			betaPlaceholder  = placeholder.Prefix + "betabetabetabetabetabetabetabe01"
		)
		both := requests.AirlockConnection{
			GrantID: testGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
			Names: map[string]requests.AirlockGrantName{
				alphaName: {Slots: map[string]string{requests.SlotValue: alphaPlaceholder}},
				betaName:  {Slots: map[string]string{requests.SlotValue: betaPlaceholder}},
			},
		}
		r := newRuledRig(t, twoNameRules(alphaName, betaName), Options{})
		r.grants.setConnection(alphaPlaceholder, both)
		r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
			alphaName: {Slots: map[string]string{requests.SlotValue: alphaValue}},
			betaName:  {Slots: map[string]string{requests.SlotValue: betaValue}},
		})
		client := r.client(alphaPlaceholder)
		if answer, body := r.get(client, "https://"+boundHost+"/v1/things", "X-Beta", "Token "+betaPlaceholder); answer.StatusCode != http.StatusOK {
			t.Fatalf("the first call answered %d %q; want 200", answer.StatusCode, body)
		}

		withheld := both
		withheld.Names = map[string]requests.AirlockGrantName{
			alphaName: {Slots: map[string]string{requests.SlotValue: alphaPlaceholder}},
		}
		r.grants.setConnection(alphaPlaceholder, withheld)

		answer, body := r.get(client, "https://"+boundHost+"/v1/things", "X-Beta", "Token "+betaPlaceholder)
		if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, "placeholder") {
			t.Fatalf("the call carrying the withheld name's placeholder answered %d %q; want 403: beta is withheld, so no name swaps its placeholder and it does not leave the proxy", answer.StatusCode, body)
		}
		if seen := r.requests(); len(seen) != 1 {
			t.Fatalf("the service saw %d requests; want the first alone", len(seen))
		}

		r.get(client, "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+alphaPlaceholder)
		seen := r.requests()
		if got, want := seen[1].Header.Get("Authorization"), "Bearer "+alphaValue; got != want {
			t.Fatalf("the service saw Authorization %q; want %q: the grant's other name goes on", got, want)
		}
	})
}

// TestATunnelToAServiceThatNeverClosesIsGoneWithinTheIdleLimit: the command's side alone cannot
// bound a tunnel. A command that half-closes its side and a service that reads nothing, answers
// nothing and closes nothing would leave the upstream socket, both copy goroutines and the
// registry's entry for as long as the pod lives, which is a command opening tunnels to its own
// service until the broker runs out of file descriptors - the process that also serves the
// broker's API.
// If this test fails because it is brittle, delete it.
func TestATunnelToAServiceThatNeverClosesIsGoneWithinTheIdleLimit(t *testing.T) {
	const idle = 400 * time.Millisecond
	const sinkHost = "sink.example.net"
	fake := fakeClock()
	r := newRig(t, Options{Idle: idle, Clock: fake})
	sink, accepted := startSink(t)
	r.addresses[sinkHost] = []netip.Addr{netip.MustParseAddr("93.184.216.41")}
	r.dialTo[net.JoinHostPort(sinkHost, "443")] = sink

	answer, conn, _ := r.connectRaw(net.JoinHostPort(sinkHost, "443"), basic(workerPlaceholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s = %d; want 200", sinkHost, answer.StatusCode)
	}
	if _, err := conn.Write([]byte("everything this command has to say\n")); err != nil {
		t.Fatalf("write through the tunnel: %v", err)
	}
	upstream := <-accepted
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatalf("half-close the command's side: %v", err)
	}

	fake.AwaitArmed(t, "the idle limit on both ends of the tunnel", 2)
	testwait.Until(t, "the proxy to hold no connection and no tunnel goroutine of the quiet tunnel, the fake moved to each idle window its timers arm", func() (string, bool) {
		open, running := openTunnels(r.proxy), goroutinesIn(t, "connectTunnel")
		if open == 0 && !running {
			return "", true
		}
		armed, _ := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return time.Time{}, false
			}
			return armed[0], true
		})
		return fmt.Sprintf("%d connection(s) open, tunnel goroutines %v, timers armed at %v", open, running, armed), false
	})
	upstream.SetReadDeadline(readDeadline(t))
	if _, err := io.Copy(io.Discard, upstream); errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the service's own connection was still open after the tunnel ended; want it closed with both ends")
	}
}

// TestTheIdleLimitKeepsATunnelTheCommandOnlyReads: a stream the command only reads - a download,
// a service's events - crosses the command's side of the tunnel as the proxy's writes alone, so
// those writes are what keep that side's window open. A tunnel whose bytes all go to the command
// is not ended while they keep coming.
func TestTheIdleLimitKeepsATunnelTheCommandOnlyReads(t *testing.T) {
	const idle = 400 * time.Millisecond
	const sinkHost = "sink.example.net"
	fake := fakeClock()
	r := newRig(t, Options{Idle: idle, Clock: fake})
	sink, accepted := startSink(t)
	r.addresses[sinkHost] = []netip.Addr{netip.MustParseAddr("93.184.216.41")}
	r.dialTo[net.JoinHostPort(sinkHost, "443")] = sink

	answer, conn, reader := r.connectRaw(net.JoinHostPort(sinkHost, "443"), basic(workerPlaceholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s = %d; want 200", sinkHost, answer.StatusCode)
	}
	upstream := testwait.Receive(t, "the service's end of the tunnel", accepted)
	fake.AwaitArmed(t, "the idle limit on both ends of the tunnel", 2)
	for range 6 {
		if _, err := upstream.Write([]byte("x")); err != nil {
			t.Fatalf("the tunnel the command only reads was closed while bytes were coming: the service's write: %v", err)
		}
		conn.SetReadDeadline(readDeadline(t))
		if _, err := reader.ReadByte(); err != nil {
			t.Fatalf("the tunnel the command only reads was closed while bytes were coming: %v", err)
		}
		fake.Advance(idle / 2)
	}
}

// openTunnels is how many hijacked connections the proxy's registry holds, read through the same
// mutex the proxy's own paths take.
func openTunnels(s *Server) int {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	return len(s.open)
}

// goroutinesIn reports whether any goroutine of this process is inside the named function, which
// is how a row reads that a tunnel left none behind.
func goroutinesIn(t *testing.T, name string) bool {
	t.Helper()
	buf := make([]byte, 1<<20)
	return strings.Contains(string(buf[:runtime.Stack(buf, true)]), name)
}

// startSink is a TCP service that accepts and then does nothing at all: it reads nothing, writes
// nothing and closes nothing, which is the service a tunnel must not outlive. It answers its
// address and the connections it accepted, so a row can read that its end was closed for it.
func startSink(t *testing.T) (addr string, accepted chan *net.TCPConn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind the sink service: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	accepted = make(chan *net.TCPConn, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
			accepted <- conn.(*net.TCPConn)
		}
	}()
	return listener.Addr().String(), accepted
}

func TestLegionFullSuiteInstallationTokenPostsOnlyItsStatusContext(t *testing.T) {
	rules := testRules()
	rules.Kinds[0].Allow = []proxyrules.Allow{
		{Method: http.MethodGet, PathPrefix: "/repos/cybermonklabs/legion/commits/"},
		{Method: http.MethodPost, PathPrefix: "/repos/cybermonklabs/legion/statuses/", Operation: "legion-full-suite-status"},
	}
	r := newRuledRig(t, rules, Options{GitHubAPIHost: boundHost})
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		workerName: {Type: "github-app", GitHubValue: "token", Slots: map[string]string{requests.SlotValue: workerValue}},
	})
	c := r.client(workerPlaceholder)
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const statusPath = "/repos/cybermonklabs/legion/statuses/" + sha
	const readPath = "/repos/cybermonklabs/legion/commits/" + sha + "/statuses?per_page=100"
	call := func(method, path, body string) (*http.Response, string) {
		return r.do(c, method, "https://"+boundHost+path, body, "Authorization", "Bearer "+workerPlaceholder, "Content-Type", "application/json")
	}
	if res, text := call(http.MethodGet, readPath, ""); res.StatusCode != http.StatusOK {
		t.Fatalf("read prior statuses = %d %s", res.StatusCode, text)
	}
	const good = `{"state":"success","context":"legion/full-suite","target_url":"https://example.test/job","description":"passed"}`
	if res, text := call(http.MethodPost, statusPath, good); res.StatusCode != http.StatusOK {
		t.Fatalf("post full-suite status = %d %s", res.StatusCode, text)
	}
	before := len(r.service.Requests())
	if before != 2 {
		t.Fatalf("GitHub stand-in saw %d calls, want the read and the scoped status", before)
	}
	for _, tc := range []struct{ name, path, body string }{
		{"other context", statusPath, `{"state":"success","context":"ci-ok"}`},
		{"missing context", statusPath, `{"state":"success"}`},
		{"duplicate context", statusPath, `{"state":"success","context":"ci-ok","context":"legion/full-suite"}`},
		{"wrong case", statusPath, `{"state":"success","Context":"legion/full-suite"}`},
		{"other repository", strings.Replace(statusPath, "/legion/", "/other/", 1), good},
		{"other route", "/repos/cybermonklabs/legion/check-runs", good},
		{"invalid commit", "/repos/cybermonklabs/legion/statuses/main", good},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, text := call(http.MethodPost, tc.path, tc.body)
			if res.StatusCode != http.StatusForbidden {
				t.Errorf("post = %d %s, want 403", res.StatusCode, text)
			}
			if got := len(r.service.Requests()); got != before {
				t.Errorf("GitHub stand-in saw %d calls, want only the %d permitted ones", got, before)
			}
		})
	}
}
