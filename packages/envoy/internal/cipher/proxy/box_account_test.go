// packages/envoy/internal/cipher/proxy/box_account_test.go
//
// A role's box account behind the airlock: a google-service-account token the broker mints, bound
// by its kind to Google's APIs, its package registries, GKE's DNS endpoints and the IAP tunnel,
// and carried in Authorization. The pod holds only the placeholder, so these rows are what keeps
// the token itself on those hosts: the proxy swaps it in on each of them, and on any other host the
// placeholder's call is a tunnel the proxy reads nothing of and puts nothing into.
package proxy

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const (
	boxAccountName  = "BOX_ENGINEERING"
	boxAccountKind  = "box"
	boxAccountType  = "google-service-account"
	boxAccountToken = "ya29.the-real-box-account-token"
)

// boxAccountPlaceholder is the placeholder of the box account's one grant, in the shape the broker
// mints them.
var boxAccountPlaceholder = placeholder.Prefix + "BoxAccountBoxAccountBoxAccount01"

// boxAccountHosts are the hosts the box account's kind binds, as a deployment writes them.
var boxAccountHosts = []string{"*.googleapis.com", "*.pkg.dev", "*.gke.goog", "tunnel.cloudproxy.app"}

// boxAccountServed is one host under each of boxAccountHosts, each answered by the rig's stand-in
// service; boxAccountOutside are hosts none of them binds, each answered by the rig's echo service:
// the apex of a wildcard, a name that only starts with a bound one, and other services.
var (
	boxAccountServed  = []string{"logging.googleapis.com", "us-docker.pkg.dev", "gke-0123.us-central1.gke.goog", "tunnel.cloudproxy.app"}
	boxAccountOutside = []string{"googleapis.com", "googleapis.com.attacker.example", "pkg.dev", "cloudproxy.app", "api.github.com"}
)

// newBoxAccountRig is the rig with the box account as its one grant: its kind on boxAccountHosts,
// minted and swapped into Authorization, the placeholder opening that grant, the token as the
// grant's value, and each host of boxAccountOutside resolving to an address of its own that the
// echo service answers.
func newBoxAccountRig(t *testing.T) *rig {
	t.Helper()
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: boxAccountKind, Hosts: boxAccountHosts, Headers: []string{"authorization"}, Ways: []string{proxyrules.WayMint}}},
		Names: []proxyrules.Binding{{Name: boxAccountName, Kind: boxAccountKind, Way: proxyrules.WayMint}},
	}
	r := newServedRig(t, boxAccountServed, rules, Options{})
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{
		boxAccountName: {Type: boxAccountType, Slots: map[string]string{requests.SlotValue: boxAccountPlaceholder}},
	}
	r.grants.setConnection(boxAccountPlaceholder, conn)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
		boxAccountName: {Type: boxAccountType, Slots: map[string]string{requests.SlotValue: boxAccountToken}},
	})
	echo := r.dialTo[net.JoinHostPort(echoHost, "443")]
	for i, host := range boxAccountOutside {
		r.addresses[host] = []netip.Addr{netip.AddrFrom4([4]byte{93, 184, 216, byte(80 + i)})}
		r.dialTo[net.JoinHostPort(host, "443")] = echo
	}
	return r
}

// TestTheBoxAccountGoesInAuthorizationOnEachHostOfItsKind: a call carrying the placeholder in
// Authorization to a host under each of the kind's hosts reaches that host with the minted token
// in the placeholder's place.
func TestTheBoxAccountGoesInAuthorizationOnEachHostOfItsKind(t *testing.T) {
	r := newBoxAccountRig(t)
	client := r.client(boxAccountPlaceholder)
	for _, host := range boxAccountServed {
		before := len(r.requests())
		answer, body := r.get(client, "https://"+host+"/v1/projects/example/things", "Authorization", "Bearer "+boxAccountPlaceholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("the call to %s answered %d %q; want 200", host, answer.StatusCode, body)
		}
		seen := r.requests()
		if len(seen) != before+1 {
			t.Fatalf("the stand-in was sent %d requests for the call to %s; want one", len(seen)-before, host)
		}
		if got := seen[len(seen)-1]; got.Host != host || got.Header.Get("Authorization") != "Bearer "+boxAccountToken {
			t.Fatalf("%s was sent Host %q with Authorization %q; want the minted token in the placeholder's place", host, got.Host, got.Header.Get("Authorization"))
		}
	}
}

// TestTheBoxAccountGoesToNoHostOutsideItsKind: a call carrying the placeholder to a host the kind
// does not bind is a tunnel: the bytes the command sent, the placeholder in them, arrive as they
// were sent, the proxy reads none of them and logs no call, and it never reads the grant's values,
// so the token is in hand for no such host.
func TestTheBoxAccountGoesToNoHostOutsideItsKind(t *testing.T) {
	r := newBoxAccountRig(t)
	for _, host := range boxAccountOutside {
		answer, conn, reader := r.connectRaw(net.JoinHostPort(host, "443"), basic(boxAccountPlaceholder))
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT to %s answered %d; want 200, a tunnel", host, answer.StatusCode)
		}
		sent := "GET /v1/projects/example/things HTTP/1.1\r\nHost: " + host + "\r\nAuthorization: Bearer " + boxAccountPlaceholder + "\r\n\r\n"
		if _, err := conn.Write([]byte(sent)); err != nil {
			t.Fatalf("write through the tunnel to %s: %v", host, err)
		}
		conn.SetReadDeadline(readDeadline(t))
		read := make([]byte, len(sent))
		if _, err := io.ReadFull(reader, read); err != nil {
			t.Fatalf("read back through the tunnel to %s: %v", host, err)
		}
		if string(read) != sent {
			t.Fatalf("%s received %q; want the bytes as the command sent them, the placeholder unswapped", host, read)
		}
		conn.Close()
	}
	if calls := r.logs.calls(); len(calls) != 0 {
		t.Fatalf("the proxy logged %d call(s) to a bound host; want none: every host here is outside the kind", len(calls))
	}
	if reads := r.grants.valueReads(testGrantID); reads != 0 {
		t.Fatalf("the proxy read the grant's values %d time(s); want none, so the token is in hand for no host outside its kind", reads)
	}
}
