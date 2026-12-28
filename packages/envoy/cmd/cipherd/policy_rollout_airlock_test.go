//go:build multiprocess

package main

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// openCallBound is how long after an activation commits a call may stay open to a host it removed.
const openCallBound = 15 * time.Second

// TestBrokerPolicyRolloutAcrossBothClustersWithAnAirlockHostRemoved activates a policy that takes a
// host out of an airlock kind, with connections and calls open to that host as it commits, and the
// same ones to a host whose kind it leaves alone, while both routes carry traffic. At the first, a new
// request is refused, a handshake gets no certificate, and each open call ends within openCallBound of
// the commit. At the second all go on.
func TestBrokerPolicyRolloutAcrossBothClustersWithAnAirlockHostRemoved(t *testing.T) {
	t.Parallel()
	r := preparedFleet(t)
	traffic := startTraffic(t, r.a, r.b)
	check := openAirlock(t, r.rolloutFleet, r.a, r.atA)
	traffic.round(t, "before the activation")
	r.publish(t, r.next.request)
	r.activates(t, r.next.request)
	check()
	traffic.round(t, "after the activation")
	traffic.halt()
	requireNoBreach(t, slices.Concat(traffic.verdict(), traffic.across(t, r.committed(t, r.next.request)), traffic.onceEach(t, r.rolloutFleet),
		r.oldWrites(t), r.endedLate(t)))
}

// openHost is what the airlock of one process has open to one host as the activation commits. Each
// has a session and a grant of its own: the first read of a grant's values under a policy whose kind
// lost a host ends that grant, so the end of one call would otherwise be the end of the next.
type openHost struct {
	secret, host string
	// idle holds a connection that has carried one request and is open.
	idle *airlockCaller
	// unshaken is a CONNECT whose TLS handshake has not begun.
	unshaken net.Conn
	// stream has had the first line of its answer, and unanswered has reached the service, which
	// has not answered it.
	stream, unanswered *airCall
}

func openAirlock(t *testing.T, r *rolloutFleet, c *rolloutCluster, p *rolloutProcess) (check func()) {
	t.Helper()
	granted := func(name string) fleetRelease {
		t.Helper()
		session := c.session(t, "airlock-"+rand.Text())
		asked, err := c.client.ask(session, name)
		if err == nil {
			err = asked.want("granted")
		}
		if err != nil {
			t.Fatalf("the ask for %s %v", name, err)
		}
		// The policy that takes the host out ends this grant, at the first read of its values.
		if name == rolloutDropped {
			r.ended = append(r.ended, *asked.GrantID)
		}
		released, err := c.client.release(session, *asked.GrantID)
		if err != nil {
			t.Fatalf("the release of %s: %v", name, err)
		}
		return released
	}
	authority := settingsOf(r.env)["BROKER_AIRLOCK_CA_CERT_FILE"]
	reached := func(host, path string) (n int) {
		for _, seen := range r.upstreams.service.Requests() {
			if seen.Host == host && seen.Path == path {
				n++
			}
		}
		return n
	}

	dropped, kept := &openHost{secret: rolloutDropped, host: droppedHost}, &openHost{secret: rolloutKept, host: keptHost}
	for _, h := range []*openHost{dropped, kept} {
		caller := func() *airlockCaller {
			t.Helper()
			return newAirlockCaller(t, p.airlock, authority, granted(h.secret), h.secret)
		}
		h.idle = caller()
		if first := startAirCall(t, h.idle, h.host, servicePath).answered(t, "the first call to "+h.host); first.err != nil || first.status != http.StatusOK || first.forwarded != "true" {
			t.Fatalf("the first call to %s = %s; want 200 from the service", h.host, first)
		}
		h.stream, h.unanswered = startAirCall(t, caller(), h.host, serviceStream), startAirCall(t, caller(), h.host, serviceUnanswered)
		testwait.Receive(t, "the first line of the stream from "+h.host, h.stream.began)
		testwait.Until(t, "the unanswered call to reach "+h.host, func() (int, bool) {
			n := reached(h.host, serviceUnanswered)
			return n, n == 1
		})
		h.unshaken = connectAir(t, p.airlock, granted(h.secret).Airlock.ProxyPassword, h.host)
	}
	shake := func(h *openHost) (*tls.Conn, error) {
		conn := tls.Client(h.unshaken, &tls.Config{RootCAs: c.roots, ServerName: h.host, MinVersion: tls.VersionTLS12})
		return conn, conn.HandshakeContext(testwait.Context(t))
	}

	return func() {
		t.Helper()
		var committed time.Time
		if err := r.conn.QueryRow(testwait.Context(t), `select committed_at from policy_activations order by revision desc limit 1`).Scan(&committed); err != nil {
			t.Fatalf("read when the activation committed: %v", err)
		}
		inTime := func(what string, a airAnswer) {
			t.Helper()
			if after := a.ended.Sub(committed); after > openCallBound {
				t.Errorf("%s ended %s after the commit; want within %s", what, after, openCallBound)
			}
		}

		if again := startAirCall(t, dropped.idle, dropped.host, servicePath).answered(t, "a new call to the dropped host"); again.err != nil || !again.reused ||
			again.status != http.StatusForbidden || again.code != "NO_NAME_BOUND" || again.forwarded != "false" {
			t.Errorf("a new request on the connection open to the dropped host = %s; want 403 NO_NAME_BOUND, not forwarded, on that connection", again)
		}
		if n := reached(dropped.host, servicePath); n != 1 {
			t.Errorf("the dropped host's service was asked for %s %d times; want once, before the activation", servicePath, n)
		}
		if _, err := shake(dropped); err == nil || !strings.Contains(err.Error(), "tls: internal error") {
			t.Errorf("the handshake of a CONNECT accepted before the activation ended with %v; want the alert internal_error and no certificate", err)
		}
		stream := dropped.stream.answered(t, "the stream from the dropped host")
		if !errors.Is(stream.err, io.ErrUnexpectedEOF) || stream.body != serviceFirstLine {
			t.Errorf("the stream from the dropped host = %s; want it broken off after its first line", stream)
		}
		inTime("the stream from the dropped host", stream)
		// Two reads of the call's grant can cross: the first ends the grant, and the second then
		// refuses the call for that end.
		unanswered := dropped.unanswered.answered(t, "the unanswered call to the dropped host")
		byRule := unanswered.status == http.StatusForbidden && unanswered.code == "REQUEST_NOT_ALLOWED"
		byEnd := unanswered.status == http.StatusProxyAuthRequired && unanswered.code == "GRANT_NOT_LIVE"
		if unanswered.err != nil || !byRule && !byEnd || unanswered.forwarded != "unknown" {
			t.Errorf("the unanswered call to the dropped host = %s; want 403 REQUEST_NOT_ALLOWED or 407 GRANT_NOT_LIVE, forwarded unknown", unanswered)
		}
		inTime("the unanswered call to the dropped host", unanswered)

		// The kept host's calls were open for as long as the dropped host's took to end.
		close(r.upstreams.finish)
		if again := startAirCall(t, kept.idle, kept.host, servicePath).answered(t, "a new call to the kept host"); again.err != nil || !again.reused || again.status != http.StatusOK {
			t.Errorf("a new request on the connection open to the kept host = %s; want 200 on that connection", again)
		}
		if conn, err := shake(kept); err != nil {
			t.Errorf("the handshake at the kept host after the activation: %v", err)
		} else if names := conn.ConnectionState().PeerCertificates[0].DNSNames; len(names) != 1 || names[0] != kept.host {
			t.Errorf("the kept host's certificate names %v; want %s", names, kept.host)
		}
		if stream := kept.stream.answered(t, "the stream from the kept host"); stream.err != nil || stream.status != http.StatusOK || stream.body != serviceFirstLine+serviceLastLine {
			t.Errorf("the stream from the kept host = %s; want it whole", stream)
		}
		if late := kept.unanswered.answered(t, "the unanswered call to the kept host"); late.err != nil || late.status != http.StatusOK || late.body != serviceLastLine {
			t.Errorf("the unanswered call to the kept host = %s; want the service's answer", late)
		}
		for _, seen := range r.upstreams.service.Requests() {
			if got := seen.Header.Get("Authorization"); seen.Host == keptHost && got != "Bearer "+rolloutKeptValue {
				t.Errorf("a call to the kept host's %s reached the service with Authorization %q; want the secret's value in it", seen.Path, got)
			}
		}
	}
}

// airCall is a call through the airlock and what became of it. began closes once the first line of
// its answer has come.
type airCall struct {
	began chan struct{}
	done  chan airAnswer
}

type airAnswer struct {
	status          int
	code, forwarded string
	body            string
	reused          bool
	err             error
	ended           time.Time
}

func startAirCall(t *testing.T, caller *airlockCaller, host, path string) *airCall {
	t.Helper()
	call := &airCall{began: make(chan struct{}), done: make(chan airAnswer, 1)}
	var answer airAnswer
	ctx := httptrace.WithClientTrace(testwait.Context(t), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { answer.reused = info.Reused }})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+caller.placeholder)
	go func() {
		answer.err = func() error {
			response, err := caller.client.Do(request)
			if err != nil {
				return err
			}
			defer response.Body.Close()
			answer.status = response.StatusCode
			answer.code, answer.forwarded = response.Header.Get("Cipher-Proxy-Code"), response.Header.Get("Cipher-Proxy-Forwarded")
			body := bufio.NewReader(response.Body)
			if answer.body, err = body.ReadString('\n'); err != nil {
				return err
			}
			close(call.began)
			rest, err := io.ReadAll(body)
			answer.body += string(rest)
			return err
		}()
		answer.ended = time.Now()
		call.done <- answer
	}()
	return call
}

func (c *airCall) answered(t *testing.T, what string) airAnswer {
	t.Helper()
	return testwait.Receive(t, "the end of "+what, c.done)
}

func (a airAnswer) String() string {
	return fmt.Sprintf("%d, Cipher-Proxy-Code %q, Cipher-Proxy-Forwarded %q, body %q, on an open connection: %t, error: %v", a.status, a.code, a.forwarded, a.body, a.reused, a.err)
}

// connectAir has the airlock accept a CONNECT to host, and stops before the TLS handshake.
func connectAir(t *testing.T, proxyAddr, password, host string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatalf("dial the airlock: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		_ = conn.SetDeadline(deadline)
	}
	target := net.JoinHostPort(host, "443")
	if _, err := io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("agent:"+password))+"\r\n\r\n"); err != nil {
		t.Fatalf("write the CONNECT to %s: %v", host, err)
	}
	// The airlock sends nothing more until the handshake, so this reader holds back no byte of it.
	answer, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil || answer.StatusCode != http.StatusOK {
		t.Fatalf("the CONNECT to %s = %v, %v; want 200", host, answer, err)
	}
	return conn
}
