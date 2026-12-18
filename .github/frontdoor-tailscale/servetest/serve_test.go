// Package servetest holds the regression of the Dispatch front door's Tailscale image: requests
// through Tailscale Serve's HTTP proxy, the code tailscaled runs for the front door, must reach the
// client with the representation the backend chose and that representation's own validator.
//
// The test runs the proxy of the tailscale.com module this go.mod requires. Against upstream
// v1.104.7 it fails: the proxy asks the backend for gzip on behalf of a client that sent no
// Accept-Encoding, decodes the answer and keeps the gzip coding's ETag. frontdoor-tailscale.Dockerfile
// runs it against the patched source (go mod edit -replace) before it builds tailscaled.
package servetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

const (
	cacheControl = "max-age=300"
	serviceDesc  = `</api/v2/openapi>; rel="service-desc"`
)

func strongTag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// origin answers as Dispatch's document route does: gzip to a request whose Accept-Encoding
// names gzip and the identity bytes otherwise, each with its own strong ETag, Vary,
// Cache-Control and the service-description link, and 304 to an If-None-Match that names the
// chosen representation's tag. It records the Accept-Encoding each request reached it with, which
// tells a header the proxy added from one the client sent.
type origin struct {
	identity, gzipped []byte
	mu                sync.Mutex
	received          []string
}

func newOrigin(t *testing.T) *origin {
	identity := bytes.Repeat([]byte(`{"openapi":"3.1.0","paths":{"/api/v2/openapi":{}}}`), 200)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	if _, err := w.Write(identity); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &origin{identity: identity, gzipped: gz.Bytes()}
}

func (o *origin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ae := strings.Join(r.Header.Values("Accept-Encoding"), ", ")
	o.mu.Lock()
	o.received = append(o.received, ae)
	o.mu.Unlock()
	body := o.identity
	h := w.Header()
	h.Set("Vary", "Accept-Encoding")
	h.Set("Cache-Control", cacheControl)
	h.Set("Link", serviceDesc)
	if strings.Contains(ae, "gzip") {
		body = o.gzipped
		h.Set("Content-Encoding", "gzip")
	}
	tag := strongTag(body)
	h.Set("ETag", tag)
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(body)
}

func (o *origin) last() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.received[len(o.received)-1]
}

// TestServeProxyKeepsEachRepresentation starts two tailnet nodes on Tailscale's own test control
// server and DERP, gives one of them a Serve config whose web handler proxies to the origin, and
// reads the origin through that node's proxy from the other with a client that sends only the
// headers each case names and decodes nothing. The front door serves HTTPS for a Tailscale
// Service; this node serves HTTP on its own name, and both reach the backend through one proxy
// (ipn/ipnlocal/serve.go: serveWebHandler, reverseProxy), so the representation each case
// receives is the one the front door's clients receive.
func TestServeProxyKeepsEachRepresentation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	netns.SetEnabled(false)
	t.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	control := &testcontrol.Server{DERPMap: derpMap, DNSConfig: &tailcfg.DNSConfig{Proxied: true}, MagicDNSDomain: "tail-scale.ts.net", Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)

	o := newOrigin(t)
	backend := httptest.NewServer(o)
	t.Cleanup(backend.Close)

	node := func(hostname string) *tsnet.Server {
		s := &tsnet.Server{Dir: t.TempDir(), ControlURL: control.HTTPTestServer.URL, Hostname: hostname, Store: new(mem.Store), Ephemeral: true, Logf: logger.Discard}
		t.Cleanup(func() { s.Close() })
		if _, err := s.Up(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	door, client := node("frontdoor"), node("client")
	lc, err := door.LocalClient()
	if err != nil {
		t.Fatal(err)
	}
	status, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSuffix(status.Self.DNSName, ".")
	doorAddr := net.JoinHostPort(status.TailscaleIPs[0].String(), "80")
	if err := lc.SetServeConfig(ctx, &ipn.ServeConfig{
		TCP: map[uint16]*ipn.TCPPortHandler{80: {HTTP: true}},
		Web: map[ipn.HostPort]*ipn.WebServerConfig{
			ipn.HostPort(name + ":80"): {Handlers: map[string]*ipn.HTTPHandler{"/": {Proxy: backend.URL}}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// DisableCompression keeps the client's own transport from adding Accept-Encoding or decoding
	// the body, so each case sends exactly the headers it names and reads the bytes delivered.
	transport := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return client.Dial(ctx, "tcp", doorAddr)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	read := func(t *testing.T, acceptEncoding, ifNoneMatch string) (*http.Response, []byte) {
		t.Helper()
		// The first read waits for the two nodes to reach each other over DERP.
		deadline := time.Now().Add(time.Minute)
		for {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+name+"/api/v2/openapi", nil)
			if err != nil {
				t.Fatal(err)
			}
			if acceptEncoding != "" {
				req.Header.Set("Accept-Encoding", acceptEncoding)
			}
			if ifNoneMatch != "" {
				req.Header.Set("If-None-Match", ifNoneMatch)
			}
			resp, err := transport.RoundTrip(req)
			if err == nil {
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return resp, body
			}
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	identityTag, gzipTag := strongTag(o.identity), strongTag(o.gzipped)
	for _, c := range []struct {
		name           string
		acceptEncoding string // what the client sends, "" for no header
		ifNoneMatch    string
		wantStatus     int
		wantGzip       bool // the representation the origin must choose and the client receive
	}{
		{name: "no Accept-Encoding", wantStatus: http.StatusOK},
		{name: "identity", acceptEncoding: "identity", wantStatus: http.StatusOK},
		{name: "gzip", acceptEncoding: "gzip", wantStatus: http.StatusOK, wantGzip: true},
		{name: "no Accept-Encoding, its own tag", ifNoneMatch: identityTag, wantStatus: http.StatusNotModified},
		{name: "no Accept-Encoding, the gzip tag", ifNoneMatch: gzipTag, wantStatus: http.StatusOK},
		{name: "gzip, its own tag", acceptEncoding: "gzip", ifNoneMatch: gzipTag, wantStatus: http.StatusNotModified, wantGzip: true},
		{name: "gzip, the identity tag", acceptEncoding: "gzip", ifNoneMatch: identityTag, wantStatus: http.StatusOK, wantGzip: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, body := read(t, c.acceptEncoding, c.ifNoneMatch)
			wantBody, wantTag, wantCoding := o.identity, identityTag, ""
			if c.wantGzip {
				wantBody, wantTag, wantCoding = o.gzipped, gzipTag, "gzip"
			}
			if got := o.last(); got != c.acceptEncoding {
				t.Errorf("the origin received Accept-Encoding %q, the client sent %q", got, c.acceptEncoding)
			}
			if resp.StatusCode != c.wantStatus {
				t.Errorf("status %d, want %d", resp.StatusCode, c.wantStatus)
			}
			if got := resp.Header.Get("ETag"); got != wantTag {
				t.Errorf("ETag %s, want %s, the tag of the representation chosen", got, wantTag)
			}
			if got := resp.Header.Get("Content-Encoding"); got != wantCoding {
				t.Errorf("Content-Encoding %q, want %q", got, wantCoding)
			}
			for _, h := range []struct{ name, want string }{{"Cache-Control", cacheControl}, {"Link", serviceDesc}, {"Vary", "Accept-Encoding"}} {
				if got := resp.Header.Get(h.name); got != h.want {
					t.Errorf("%s %q, want %q", h.name, got, h.want)
				}
			}
			if c.wantStatus == http.StatusNotModified {
				if len(body) != 0 {
					t.Errorf("delivered %d bytes, want none", len(body))
				}
				return
			}
			if !bytes.Equal(body, wantBody) {
				t.Errorf("delivered %d bytes with tag %s, want the %d bytes the tag %s names", len(body), strongTag(body), len(wantBody), wantTag)
			}
		})
	}
}
