// Package servetest holds the regression of the Dispatch front door's Tailscale image: requests
// through Tailscale Serve's HTTP proxy, the code tailscaled runs for the front door, must reach the
// client with the representation the backend chose and that representation's own validator.
//
// The front door is the tailscaled binary that SERVETEST_TAILSCALED names, run as its own process
// in userspace networking, as the image runs it. Through upstream v1.104.7's tailscaled the test
// fails: the proxy asks the backend for gzip on behalf of a client that sent no Accept-Encoding,
// decodes the answer and keeps the gzip coding's ETag.
//
// The backend is an in-process model of Dispatch's document route. Each read through the proxy
// must answer what the same read answers from that backend directly.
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
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"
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

type origin struct {
	identity, gzipped []byte
	mu                sync.Mutex
	received          *string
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
	o.received = &ae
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

func (o *origin) forget() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.received = nil
}

func (o *origin) last() (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.received == nil {
		return "", false
	}
	return *o.received, true
}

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

func startTailscaled(ctx context.Context, t *testing.T, binary, controlURL string) *local.Client {
	t.Helper()
	dir := t.TempDir()
	socketDir, err := os.MkdirTemp("", "ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "s")
	if len(socket) > 107 {
		t.Fatalf("the socket path %s passes the 107 bytes a unix socket path holds: run with a shorter TMPDIR", socket)
	}
	watch, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	if err := watch.Add(socketDir); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "tailscaled.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "--tun=userspace-networking", "--statedir="+dir, "--socket="+socket, "--port=0")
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
	if err := waitForSocket(ctx, watch, socket); err != nil {
		t.Fatalf("tailscaled LocalAPI socket: %v", err)
	}
	state, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		t.Fatalf("watch tailscaled state: %v", err)
	}
	defer state.Close()
	prefs := ipn.NewPrefs()
	prefs.ControlURL = controlURL
	prefs.WantRunning = true
	prefs.Hostname = "frontdoor"
	if err := lc.Start(ctx, ipn.Options{UpdatePrefs: prefs}); err != nil {
		t.Fatal(err)
	}
	loggingIn := false
	for {
		notify, err := state.Next()
		if err != nil {
			t.Fatalf("waiting for tailscaled to run: %v", err)
		}
		if notify.ErrMessage != nil {
			t.Fatalf("tailscaled: %s", *notify.ErrMessage)
		}
		if notify.State == nil {
			continue
		}
		switch *notify.State {
		case ipn.Running:
			return lc
		case ipn.NeedsLogin:
			if !loggingIn {
				if err := lc.StartLoginInteractive(ctx); err != nil {
					t.Fatal(err)
				}
				loggingIn = true
			}
		}
	}
}

func waitForSocket(ctx context.Context, watch *fsnotify.Watcher, socket string) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-watch.Errors:
			if !ok {
				return errors.New("socket watcher stopped")
			}
			return err
		case event, ok := <-watch.Events:
			if !ok {
				return errors.New("socket watcher stopped")
			}
			if event.Name != socket || !(event.Has(fsnotify.Create) || event.Has(fsnotify.Chmod)) {
				continue
			}
			conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
			if err == nil {
				return conn.Close()
			}
			if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
}

func awaitPeer(ctx context.Context, t *testing.T, lc *local.Client, peer key.NodePublic) {
	t.Helper()
	watch, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialStatus|ipn.NotifyPeerChanges)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	for {
		status, err := lc.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if status.Peer[peer] != nil {
			return
		}
		if _, err := watch.Next(); err != nil {
			t.Fatalf("waiting for peer %v: %v", peer, err)
		}
	}
}

func TestServeProxyKeepsEachRepresentation(t *testing.T) {
	binary := os.Getenv("SERVETEST_TAILSCALED")
	if binary == "" {
		t.Fatal("SERVETEST_TAILSCALED is unset: set it to the path of the tailscaled to run as the front door")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	netns.SetEnabled(false)
	t.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")

	direct := &http.Transport{DisableCompression: true}
	t.Cleanup(direct.CloseIdleConnections)

	model := newOrigin(t)
	backend := httptest.NewServer(model)
	t.Cleanup(backend.Close)
	backendURL := backend.URL

	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	control := &testcontrol.Server{DERPMap: derpMap, DNSConfig: &tailcfg.DNSConfig{Proxied: true}, MagicDNSDomain: "tail-scale.ts.net", Logf: logger.Discard}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)

	lc := startTailscaled(ctx, t, binary, control.HTTPTestServer.URL)
	client := &tsnet.Server{Dir: t.TempDir(), ControlURL: control.HTTPTestServer.URL, Hostname: "client", Store: new(mem.Store), Ephemeral: true, Logf: logger.Discard}
	t.Cleanup(func() { client.Close() })
	clientStatus, err := client.Up(ctx)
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
			ipn.HostPort(name + ":80"): {Handlers: map[string]*ipn.HTTPHandler{"/": {Proxy: backendURL}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	clientLocal, err := client.LocalClient()
	if err != nil {
		t.Fatal(err)
	}
	awaitPeer(ctx, t, clientLocal, status.Self.PublicKey)
	awaitPeer(ctx, t, lc, clientStatus.Self.PublicKey)

	proxied := &http.Transport{
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return client.Dial(ctx, "tcp", doorAddr)
		},
	}
	t.Cleanup(proxied.CloseIdleConnections)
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
		a, err := read(ctx, t, proxied, "http://"+name+documentPath, name, acceptEncoding, ifNoneMatch)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	identity, gzipped := readDirect(t, "", ""), readDirect(t, "gzip", "")
	if identity.status != http.StatusOK || gzipped.status != http.StatusOK || identity.coding != "" || gzipped.coding != "gzip" ||
		!strings.HasPrefix(identity.etag, `"`) || !strings.HasPrefix(gzipped.etag, `"`) || identity.etag == gzipped.etag {
		t.Fatalf("%s does not serve two representations with strong tags of their own: identity %d %q %s, gzip %d %q %s",
			backendURL+documentPath, identity.status, identity.coding, identity.etag, gzipped.status, gzipped.coding, gzipped.etag)
	}

	for _, rep := range []struct {
		name           string
		acceptEncoding string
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
				want := readDirect(t, rep.acceptEncoding, c.ifNoneMatch)
				wantStatus, wantCoding, wantBody := http.StatusOK, rep.own.coding, rep.own.body
				if c.notModified {
					wantStatus, wantCoding, wantBody = http.StatusNotModified, "", nil
				}
				if want.status != wantStatus || want.etag != rep.own.etag || want.coding != wantCoding || !bytes.Equal(want.body, wantBody) ||
					want.cacheControl != cacheControl || want.link != serviceDesc {
					t.Fatalf("read directly, the backend answers %d with ETag %s, Content-Encoding %q, Cache-Control %q, Link %q and %d bytes, want %d with %s, %q, %q, %q and %d bytes",
						want.status, want.etag, want.coding, want.cacheControl, want.link, len(want.body), wantStatus, rep.own.etag, wantCoding, cacheControl, serviceDesc, len(wantBody))
				}
				model.forget()
				got := readProxied(t, rep.acceptEncoding, c.ifNoneMatch)
				if received, ok := model.last(); !ok {
					t.Errorf("the origin received no request through the proxy")
				} else if received != rep.acceptEncoding {
					t.Errorf("the origin received Accept-Encoding %q, the client sent %q", received, rep.acceptEncoding)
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
