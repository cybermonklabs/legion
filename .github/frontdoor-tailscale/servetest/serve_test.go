// Package servetest holds the regression of the Dispatch front door's Tailscale image: requests
// through Tailscale Serve's HTTP proxy, the code tailscaled runs for the front door, must reach the
// client with the representation the backend chose and that representation's own validator.
//
// The test runs the proxy of the tailscale.com module this go.mod requires. Against upstream
// v1.104.7 it fails: the proxy asks the backend for gzip on behalf of a client that sent no
// Accept-Encoding, decodes the answer and keeps the gzip coding's ETag. frontdoor-tailscale.Dockerfile
// runs it against the patched source (go mod edit -replace) before it builds tailscaled, and again
// with the tailscaled it built.
//
// By default the front door is a tsnet node of that module. With SERVETEST_TAILSCALED set to the
// path of a tailscaled binary, the front door is that binary, run as its own process in userspace
// networking, as the image runs it.
//
// By default the backend is a model of Dispatch's document route. With SERVETEST_ORIGIN set to the
// base URL of a running Dispatch server, such as http://127.0.0.1:8766, the proxy forwards to that
// server instead: the test first reads it directly for each representation, and every read
// through the proxy must answer what the same read answers directly.
package servetest

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/client/local"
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
	documentPath = "/api/v2/openapi"
	cacheControl = "max-age=300"
	serviceDesc  = `</api/v2/openapi>; rel="service-desc"`
)

func strongTag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// ifNoneMatch reports whether an If-None-Match field names tag, as Dispatch's ifNoneMatchMatches
// reads it (packages/envoy/internal/dispatch/api/conditional_reads.go): * alone, or a
// comma-separated list holding the tag with or without the W/ prefix.
func ifNoneMatch(field, tag string) bool {
	if strings.TrimSpace(field) == "*" {
		return true
	}
	for _, t := range strings.Split(field, ",") {
		if strings.TrimPrefix(strings.TrimSpace(t), "W/") == tag {
			return true
		}
	}
	return false
}

// origin answers as Dispatch's document route does (api/openapi_serve.go, getOpenAPIV2): gzip to a
// request whose Accept-Encoding names gzip and the identity bytes otherwise, each with its own
// strong ETag, Vary, Cache-Control and the service-description link, and 304 with no body and no
// Content-Encoding to an If-None-Match that names the chosen representation's tag. It records the
// Accept-Encoding each request reached it with, which tells a header the proxy added from one the
// client sent.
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
	body, coding := o.identity, ""
	if strings.Contains(ae, "gzip") {
		body, coding = o.gzipped, "gzip"
	}
	h := w.Header()
	h.Set("Vary", "Accept-Encoding")
	h.Set("Cache-Control", cacheControl)
	h.Set("Link", serviceDesc)
	tag := strongTag(body)
	h.Set("ETag", tag)
	if ifNoneMatch(strings.Join(r.Header.Values("If-None-Match"), ", "), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if coding != "" {
		h.Set("Content-Encoding", coding)
	}
	w.Write(body)
}

func (o *origin) last() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.received[len(o.received)-1]
}

// answer is what a read delivered: its status, the headers the case checks and its bytes.
type answer struct {
	status                                 int
	etag, coding, cacheControl, link, vary string
	body                                   []byte
}

func read(ctx context.Context, t *testing.T, transport *http.Transport, url, host, acceptEncoding, ifNoneMatch string) (answer, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	h := resp.Header
	return answer{
		status: resp.StatusCode, etag: h.Get("ETag"), coding: h.Get("Content-Encoding"),
		cacheControl: h.Get("Cache-Control"), link: strings.Join(h.Values("Link"), ", "), vary: strings.Join(h.Values("Vary"), ", "),
		body: body,
	}, nil
}

// startTailscaled runs the tailscaled binary as the front door: its own process in userspace
// networking, with its state and LocalAPI socket in a directory of the test, logged in to the
// test's control server. It returns the client of that LocalAPI.
func startTailscaled(ctx context.Context, t *testing.T, binary, controlURL string) *local.Client {
	t.Helper()
	dir := t.TempDir()
	socket := filepath.Join(dir, "tailscaled.sock")
	logPath := filepath.Join(dir, "tailscaled.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "--tun=userspace-networking", "--statedir="+dir, "--socket="+socket, "--port=0")
	// No log upload, no port mapping, and no proxy between tailscaled and the local control server.
	cmd.Env = append(os.Environ(), "TS_NO_LOGS_NO_SUPPORT=true", "TS_DISABLE_PORTMAPPER=1", "TS_ASSUME_NETWORK_UP_FOR_TEST=1",
		"TS_NETCHECK_GENERATE_204_URL="+controlURL+"/generate_204",
		"HTTP_PROXY=", "HTTPS_PROXY=", "http_proxy=", "https_proxy=")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		logFile.Close()
		if t.Failed() {
			if out, err := os.ReadFile(logPath); err == nil {
				t.Logf("output of %s:\n%s", binary, out)
			}
		}
	})

	lc := &local.Client{Socket: socket, UseSocketOnly: true}
	deadline := time.Now().Add(time.Minute)
	wait := func(what string, err error) {
		t.Helper()
		if time.Now().After(deadline) {
			t.Fatalf("tailscaled: %s: %v", what, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for {
		_, err := lc.StatusWithoutPeers(ctx)
		if err == nil {
			break
		}
		wait("its LocalAPI never answered", err)
	}
	prefs := ipn.NewPrefs()
	prefs.ControlURL = controlURL
	prefs.WantRunning = true
	prefs.Hostname = "frontdoor"
	if err := lc.Start(ctx, ipn.Options{UpdatePrefs: prefs}); err != nil {
		t.Fatal(err)
	}
	for {
		status, err := lc.StatusWithoutPeers(ctx)
		if err == nil && status.BackendState == ipn.Running.String() && len(status.TailscaleIPs) > 0 {
			return lc
		}
		if err == nil && status.BackendState == ipn.NeedsLogin.String() {
			err = lc.StartLoginInteractive(ctx)
		}
		if err == nil {
			err = errors.New("backend state " + status.BackendState)
		}
		wait("it never reached Running", err)
	}
}

// TestServeProxyKeepsEachRepresentation starts two tailnet nodes on Tailscale's own test control
// server and DERP, gives one of them a Serve config whose web handler proxies to the backend, and
// reads the backend through that node's proxy from the other with a client that sends only the
// headers each case names and decodes nothing. The front door serves HTTPS for a Tailscale
// Service; this node serves HTTP on its own name, and both reach the backend through one proxy
// (ipn/ipnlocal/serve.go: serveWebHandler, reverseProxy), so the representation each case
// receives is the one the front door's clients receive.
func TestServeProxyKeepsEachRepresentation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	netns.SetEnabled(false)
	t.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")

	// DisableCompression keeps the client's own transport from adding Accept-Encoding or decoding
	// the body, so each read sends exactly the headers it names and reads the bytes delivered.
	direct := &http.Transport{DisableCompression: true}
	t.Cleanup(direct.CloseIdleConnections)

	backendURL := strings.TrimSuffix(os.Getenv("SERVETEST_ORIGIN"), "/")
	var model *origin
	if backendURL == "" {
		model = newOrigin(t)
		backend := httptest.NewServer(model)
		t.Cleanup(backend.Close)
		backendURL = backend.URL
	}

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	control := &testcontrol.Server{DERPMap: derpMap, DNSConfig: &tailcfg.DNSConfig{Proxied: true}, MagicDNSDomain: "tail-scale.ts.net", Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)

	node := func(hostname string) *tsnet.Server {
		s := &tsnet.Server{Dir: t.TempDir(), ControlURL: control.HTTPTestServer.URL, Hostname: hostname, Store: new(mem.Store), Ephemeral: true, Logf: logger.Discard}
		t.Cleanup(func() { s.Close() })
		if _, err := s.Up(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	var lc *local.Client
	if binary := os.Getenv("SERVETEST_TAILSCALED"); binary != "" {
		lc = startTailscaled(ctx, t, binary, control.HTTPTestServer.URL)
	} else {
		var err error
		if lc, err = node("frontdoor").LocalClient(); err != nil {
			t.Fatal(err)
		}
	}
	client := node("client")
	status, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSuffix(status.Self.DNSName, ".")
	doorAddr := net.JoinHostPort(status.TailscaleIPs[0].String(), "80")
	if err := lc.SetServeConfig(ctx, &ipn.ServeConfig{
		TCP: map[uint16]*ipn.TCPPortHandler{80: {HTTP: true}},
		Web: map[ipn.HostPort]*ipn.WebServerConfig{
			ipn.HostPort(name + ":80"): {Handlers: map[string]*ipn.HTTPHandler{"/": {Proxy: backendURL}}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxied := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return client.Dial(ctx, "tcp", doorAddr)
		},
	}
	t.Cleanup(proxied.CloseIdleConnections)
	// The proxy passes the client's Host on (reverseProxy's Rewrite sets Out.Host to In.Host), so
	// each direct read sends the same Host as its read through the proxy.
	readDirect := func(t *testing.T, acceptEncoding, ifNoneMatch string) answer {
		t.Helper()
		a, err := read(ctx, t, direct, backendURL+documentPath, name, acceptEncoding, ifNoneMatch)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	readProxied := func(t *testing.T, acceptEncoding, ifNoneMatch string) answer {
		t.Helper()
		// The first read waits for the two nodes to reach each other over DERP.
		deadline := time.Now().Add(time.Minute)
		for {
			a, err := read(ctx, t, proxied, "http://"+name+documentPath, name, acceptEncoding, ifNoneMatch)
			if err == nil {
				return a
			}
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	// The two representations and their tags: the model's own, or what the server answers
	// directly to a read with no Accept-Encoding and to one with gzip.
	var identity, gzipped answer
	if model != nil {
		identity = answer{status: http.StatusOK, etag: strongTag(model.identity), cacheControl: cacheControl, link: serviceDesc, vary: "Accept-Encoding", body: model.identity}
		gzipped = answer{status: http.StatusOK, etag: strongTag(model.gzipped), coding: "gzip", cacheControl: cacheControl, link: serviceDesc, vary: "Accept-Encoding", body: model.gzipped}
	} else {
		identity, gzipped = readDirect(t, "", ""), readDirect(t, "gzip", "")
		if identity.status != http.StatusOK || gzipped.status != http.StatusOK || identity.coding != "" || gzipped.coding != "gzip" ||
			!strings.HasPrefix(identity.etag, `"`) || !strings.HasPrefix(gzipped.etag, `"`) || identity.etag == gzipped.etag {
			t.Fatalf("%s does not serve two representations with strong tags of their own: identity %d %q %s, gzip %d %q %s",
				backendURL+documentPath, identity.status, identity.coding, identity.etag, gzipped.status, gzipped.coding, gzipped.etag)
		}
	}

	for _, rep := range []struct {
		name           string
		acceptEncoding string // what the client sends, "" for no header
		own, other     answer
	}{
		{name: "no Accept-Encoding", own: identity, other: gzipped},
		{name: "identity", acceptEncoding: "identity", own: identity, other: gzipped},
		{name: "gzip", acceptEncoding: "gzip", own: gzipped, other: identity},
	} {
		for _, c := range []struct {
			name        string
			ifNoneMatch string
			notModified bool
		}{
			{name: "no If-None-Match"},
			{name: "its own tag", ifNoneMatch: rep.own.etag, notModified: true},
			{name: "a list of two tags", ifNoneMatch: rep.other.etag + ", " + rep.own.etag, notModified: true},
			{name: "its own tag as a weak tag", ifNoneMatch: "W/" + rep.own.etag, notModified: true},
			{name: "*", ifNoneMatch: "*", notModified: true},
			{name: "the other representation's tag", ifNoneMatch: rep.other.etag},
		} {
			t.Run(rep.name+", "+c.name, func(t *testing.T) {
				got := readProxied(t, rep.acceptEncoding, c.ifNoneMatch)
				want := rep.own
				if c.notModified {
					want.status, want.body = http.StatusNotModified, nil
				}
				if model != nil {
					if received := model.last(); received != rep.acceptEncoding {
						t.Errorf("the origin received Accept-Encoding %q, the client sent %q", received, rep.acceptEncoding)
					}
					if c.notModified {
						want.coding = ""
					}
				} else {
					// The server's own answer to the same read, which the proxy must pass on as it is.
					want = readDirect(t, rep.acceptEncoding, c.ifNoneMatch)
					wantStatus := http.StatusOK
					if c.notModified {
						wantStatus = http.StatusNotModified
					}
					if want.status != wantStatus || want.etag != rep.own.etag {
						t.Fatalf("read directly, the server answers %d with ETag %s, want %d with %s", want.status, want.etag, wantStatus, rep.own.etag)
					}
				}
				if got.status != want.status {
					t.Errorf("status %d, want %d", got.status, want.status)
				}
				if got.etag != want.etag {
					t.Errorf("ETag %s, want %s, the tag of the representation chosen", got.etag, want.etag)
				}
				if got.coding != want.coding {
					t.Errorf("Content-Encoding %q, want %q", got.coding, want.coding)
				}
				for _, h := range []struct{ name, got, want string }{
					{"Cache-Control", got.cacheControl, want.cacheControl},
					{"Link", got.link, want.link},
					{"Vary", got.vary, want.vary},
				} {
					if h.got != h.want {
						t.Errorf("%s %q, want %q", h.name, h.got, h.want)
					}
				}
				if !bytes.Equal(got.body, want.body) {
					t.Errorf("delivered %d bytes with tag %s, want the %d bytes the tag %s names", len(got.body), strongTag(got.body), len(want.body), want.etag)
				}
			})
		}
	}
}
