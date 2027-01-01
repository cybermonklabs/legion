package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/hopheader"
)

// dialTimeout bounds the opening of one upstream connection: the dial, and for an upstream proxy
// its TLS and its answer to the CONNECT.
const dialTimeout = 30 * time.Second

// freshFirst is how long the upstream connection that a CONNECT opened stays the one its
// tunnel's first request uses. A request that comes later, such as a read held for a window,
// opens a new one, since the far end may have closed a connection that carried nothing.
const freshFirst = 10 * time.Second

// config is what the proxy does with each CONNECT.
type config struct {
	// interceptHosts are the lower-case hosts whose CONNECT to port 443 the proxy opens and
	// reads. Every other CONNECT is a tunnel of bytes.
	interceptHosts map[string]bool
	// upstream is the proxy that each CONNECT carrying a Proxy-Authorization goes through, with
	// that Proxy-Authorization: the secrets broker's airlock. Nil refuses such a CONNECT.
	upstream *url.URL
	// upstreamRoots verify the upstream proxy's certificates: its own, where its URL is https,
	// and those it answers for an intercepted host.
	upstreamRoots *x509.CertPool
	// githubRoots verify an intercepted host reached without the upstream proxy. Nil is the
	// system's roots.
	githubRoots *x509.CertPool
	// dial opens each TCP connection.
	dial  func(ctx context.Context, network, addr string) (net.Conn, error)
	clock clock.Clock
	log   *slog.Logger
}

// proxy is the CONNECT proxy. Its ServeHTTP answers each CONNECT; an intercepted connection goes
// to inner, an ordinary http.Server on a listener of handed-over connections, whose handler
// applies the switches and forwards each request.
type proxy struct {
	cfg      config
	ca       *authority
	switches *switchboard
	inner    *http.Server
	innerLn  *chanListener
	tunnels  sync.Map // net.Conn (the intercepted *tls.Conn) -> *tunnel
}

type tunnelKey struct{}

func newProxy(cfg config, ca *authority, switches *switchboard) *proxy {
	if cfg.dial == nil {
		cfg.dial = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	}
	if cfg.clock == nil {
		cfg.clock = clock.Real()
	}
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	p := &proxy{cfg: cfg, ca: ca, switches: switches, innerLn: newChanListener()}
	p.inner = &http.Server{
		Handler:           http.HandlerFunc(p.serveIntercepted),
		ReadHeaderTimeout: time.Minute,
		IdleTimeout:       5 * time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if t, ok := p.tunnels.Load(c); ok {
				return context.WithValue(ctx, tunnelKey{}, t)
			}
			return ctx
		},
		ConnState: func(c net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				if t, ok := p.tunnels.LoadAndDelete(c); ok {
					t.(*tunnel).close()
				}
			}
		},
	}
	go func() { _ = p.inner.Serve(p.innerLn) }()
	return p
}

// close stops the inner server and every intercepted connection.
func (p *proxy) close() {
	_ = p.inner.Close()
}

// ServeHTTP answers a CONNECT. It opens the upstream connection before it answers, so the upstream
// proxy's refusal reaches the caller as the answer to its own CONNECT, as it would without this
// proxy between them. It then answers 200 and either opens the TLS itself, for an intercepted host
// on port 443, or carries bytes.
func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "merge-bot-fault-proxy answers CONNECT alone: name it in HTTPS_PROXY, never in HTTP_PROXY", http.StatusMethodNotAllowed)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" || port == "" {
		http.Error(w, "a CONNECT names host:port", http.StatusBadRequest)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "this connection cannot carry a tunnel", http.StatusInternalServerError)
		return
	}
	t := &tunnel{
		p:           p,
		target:      r.Host,
		host:        strings.ToLower(host),
		viaUpstream: len(r.Header.Values("Proxy-Authorization")) > 0,
		header:      connectHeader(r.Header),
	}
	ctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	upstream, refusal, err := t.open(ctx)
	cancel()
	if refusal != nil {
		relayRefusal(w, refusal)
		return
	}
	if err != nil {
		http.Error(w, "merge-bot-fault-proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	if n := buffered.Reader.Buffered(); n > 0 {
		rest, _ := buffered.Reader.Peek(n)
		client = &prefixConn{Conn: client, rest: bytes.Clone(rest)}
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	if port == "443" && p.cfg.interceptHosts[t.host] {
		p.intercept(client, t, upstream)
		return
	}
	splice(client, upstream)
}

// connectHeader is the header of the caller's CONNECT that the proxy sends on in its own CONNECT
// to the upstream proxy: every field, the Proxy-Authorization unchanged among them, but those that
// belong to the caller's connection alone.
func connectHeader(h http.Header) http.Header {
	sent := h.Clone()
	for _, value := range h.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			if name = strings.TrimSpace(name); name != "" && !strings.EqualFold(name, "Proxy-Authorization") {
				sent.Del(name)
			}
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive"} {
		sent.Del(name)
	}
	return sent
}

// relayRefusal answers the caller's CONNECT with the upstream proxy's refusal: its status, its
// fields (Proxy-Authenticate and the airlock's Cipher-Proxy-Code among them) and its body.
func relayRefusal(w http.ResponseWriter, refusal *http.Response) {
	defer refusal.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(refusal.Body, 1<<16))
	for name, values := range refusal.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Keep-Alive", "Transfer-Encoding", "Content-Length", "Proxy-Connection":
			continue
		}
		w.Header()[name] = values
	}
	if _, ok := refusal.Header["Content-Type"]; !ok {
		w.Header()["Content-Type"] = nil
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(refusal.StatusCode)
	_, _ = w.Write(body)
}

// tunnel is one CONNECT of the caller's: where it goes, whether through the upstream proxy, and,
// where the proxy intercepts it, the transport its requests are forwarded on.
type tunnel struct {
	p           *proxy
	target      string
	host        string
	viaUpstream bool
	header      http.Header

	transport *http.Transport

	mu      sync.Mutex
	first   net.Conn
	firstAt time.Time
}

// open opens one connection to the tunnel's target: straight to it, or through the upstream
// proxy with the caller's CONNECT header. A refusal is the upstream proxy's answer to a CONNECT
// that is not 200, with up to 64 KiB of its body.
func (t *tunnel) open(ctx context.Context) (net.Conn, *http.Response, error) {
	if !t.viaUpstream {
		conn, err := t.p.cfg.dial(ctx, "tcp", t.target)
		if err != nil {
			return nil, nil, fmt.Errorf("dial %s: %w", t.target, err)
		}
		return conn, nil, nil
	}
	up := t.p.cfg.upstream
	if up == nil {
		return nil, nil, errors.New("the CONNECT carries a Proxy-Authorization, and this proxy has no --upstream-proxy to send it to")
	}
	address := up.Host
	if up.Port() == "" {
		address = net.JoinHostPort(up.Hostname(), map[string]string{"http": "80", "https": "443"}[up.Scheme])
	}
	conn, err := t.p.cfg.dial(ctx, "tcp", address)
	if err != nil {
		return nil, nil, fmt.Errorf("dial the upstream proxy %s: %w", address, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if up.Scheme == "https" {
		secured := tls.Client(conn, &tls.Config{ServerName: up.Hostname(), RootCAs: t.p.cfg.upstreamRoots, MinVersion: tls.VersionTLS12})
		if err := secured.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("TLS to the upstream proxy %s: %w", address, err)
		}
		conn = secured
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: t.target}, Host: t.target, Header: t.header.Clone()}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("send the CONNECT to the upstream proxy: %w", err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("read the upstream proxy's answer to the CONNECT: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		_ = conn.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil, resp, nil
	}
	if !stop() {
		_ = conn.Close()
		return nil, nil, ctx.Err()
	}
	if n := reader.Buffered(); n > 0 {
		rest, _ := reader.Peek(n)
		return &prefixConn{Conn: conn, rest: bytes.Clone(rest)}, nil, nil
	}
	return conn, nil, nil
}

// intercept opens the TLS of the caller's connection with a leaf of the proxy's own CA for the
// CONNECT's host, not the ClientHello's name, and hands the connection to the inner server.
func (p *proxy) intercept(client net.Conn, t *tunnel, first net.Conn) {
	t.first, t.firstAt = first, time.Now()
	t.transport = &http.Transport{
		DialTLSContext:      t.dialTLS,
		DisableCompression:  true,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	decrypted := tls.Server(client, &tls.Config{
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return p.ca.leaf(t.host)
		},
	})
	p.tunnels.Store(net.Conn(decrypted), t)
	if !p.innerLn.hand(decrypted) {
		p.tunnels.Delete(net.Conn(decrypted))
		_ = decrypted.Close()
		t.close()
	}
}

// takeFirst is the connection the CONNECT opened, once, while it is fresh; nil after that.
func (t *tunnel) takeFirst() net.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	first := t.first
	t.first = nil
	if first != nil && time.Since(t.firstAt) > freshFirst {
		_ = first.Close()
		return nil
	}
	return first
}

// dialTLS is the tunnel's transport's one way to GitHub: the connection the CONNECT opened or a
// new one, with TLS verified for the CONNECT's host, by the upstream proxy's roots where the
// connection goes through it. The connection the CONNECT opened may have gone stale, so a TLS
// failure on it opens a new one once.
func (t *tunnel) dialTLS(ctx context.Context, _, _ string) (net.Conn, error) {
	raw := t.takeFirst()
	opened := raw == nil
	for {
		if raw == nil {
			conn, refusal, err := t.open(ctx)
			if refusal != nil {
				return nil, fmt.Errorf("the upstream proxy refused the CONNECT to %s: %s", t.target, refusal.Status)
			}
			if err != nil {
				return nil, err
			}
			raw = conn
		}
		roots := t.p.cfg.githubRoots
		if t.viaUpstream {
			roots = t.p.cfg.upstreamRoots
		}
		secured := tls.Client(raw, &tls.Config{ServerName: t.host, RootCAs: roots, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12})
		err := secured.HandshakeContext(ctx)
		if err == nil {
			return secured, nil
		}
		_ = raw.Close()
		if opened {
			return nil, fmt.Errorf("TLS to %s: %w", t.target, err)
		}
		raw, opened = nil, true
	}
}

func (t *tunnel) close() {
	if t.transport != nil {
		t.transport.CloseIdleConnections()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.first != nil {
		_ = t.first.Close()
		t.first = nil
	}
}

// serveIntercepted applies the armed switches to one request of an intercepted connection and
// forwards what they leave to GitHub.
func (p *proxy) serveIntercepted(w http.ResponseWriter, r *http.Request) {
	t, _ := r.Context().Value(tunnelKey{}).(*tunnel)
	if t == nil {
		http.Error(w, "merge-bot-fault-proxy: the connection of this request is unknown", http.StatusInternalServerError)
		return
	}
	plan := p.switches.plan(classify(r.Method, r.URL.Path))
	if plan.refuse != nil {
		p.switches.callChanged(plan.refuse, r, actionRefused, func(e *entry) { e.Status = http.StatusMethodNotAllowed })
		writeNotMergeable(w)
		return
	}
	if plan.hold != nil && !p.hold(r, plan) {
		return
	}
	out := outbound(r, t)
	var dropped []string
	if plan.unknown != nil {
		for _, name := range []string{"If-None-Match", "If-Modified-Since"} {
			if _, ok := out.Header[name]; ok {
				out.Header.Del(name)
				dropped = append(dropped, "dropped the request's "+name)
			}
		}
	}
	resp, err := t.transport.RoundTrip(out)
	if err != nil {
		if plan.pass != nil {
			p.switches.callChanged(plan.pass, r, actionPassed, func(e *entry) {
				e.Status, e.Detail = http.StatusBadGateway, "GitHub was not reached: "+err.Error()
			})
		}
		p.cfg.log.Warn("merge-bot-fault-proxy: a forwarded call failed", "method", r.Method, "path", r.URL.Path, "error", err)
		http.Error(w, "merge-bot-fault-proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if plan.pass != nil {
		p.switches.callChanged(plan.pass, r, actionPassed, func(e *entry) { e.Status = resp.StatusCode })
	}
	if plan.unknown != nil {
		changed, err := nullMergeable(resp)
		switch {
		case err != nil:
			p.cfg.log.Warn(`merge-bot-fault-proxy: an unknown switch could not set "mergeable" to null; GitHub's body passes unchanged`,
				"path", r.URL.Path, "error", err, "request_changes", dropped)
		case changed == "":
			p.cfg.log.Warn(`merge-bot-fault-proxy: GitHub answered a read that an unknown switch chose with a status other than 200; its answer passes unchanged`,
				"path", r.URL.Path, "status", resp.StatusCode, "request_changes", dropped)
		default:
			p.switches.callChanged(plan.unknown, r, actionMergeableNull, func(e *entry) {
				e.Status, e.Detail = resp.StatusCode, strings.Join(append(dropped, changed), "; ")
			})
		}
	}
	writeResponse(w, resp)
}

// hold keeps a read unanswered until its switch's window ends or the switch is disarmed, and
// answers true; or, where the caller leaves first, false, and the read is never sent.
func (p *proxy) hold(r *http.Request, plan plan) bool {
	start := p.cfg.clock.Now()
	p.switches.callChanged(plan.hold, r, actionWithheld, func(e *entry) { e.HeldUntil = plan.holdUntil.UTC().Format(logTime) })
	timer := p.cfg.clock.NewTimerAt(plan.holdUntil)
	defer timer.Stop()
	why := ""
	select {
	case <-timer.C():
		why = "the window ended"
	case <-plan.hold.disarmed:
		why = "the switch was disarmed"
	case <-r.Context().Done():
		p.switches.callChanged(plan.hold, r, actionCallerLeft, nil)
		return false
	}
	heldFor := p.cfg.clock.Now().Sub(start).Seconds()
	p.switches.callChanged(plan.hold, r, actionReleased, func(e *entry) { e.HeldFor, e.Detail = &heldFor, why })
	return true
}

// outbound is r as the proxy sends it to GitHub: the same method, request target, fields and
// body, less the fields that belong to the caller's connection alone. It adds no User-Agent where
// r has none.
func outbound(r *http.Request, t *tunnel) *http.Request {
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.URL.Scheme = "https"
	out.URL.Host = t.target
	if path, _, _ := strings.Cut(r.RequestURI, "?"); strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
		out.URL.Opaque = path
	}
	hopheader.Remove(out.Header)
	if _, ok := out.Header["User-Agent"]; !ok {
		out.Header["User-Agent"] = []string{""}
	}
	out.Close = false
	return out
}

// writeResponse answers GitHub's answer: its status, its fields less those of GitHub's connection
// alone, and its body.
func writeResponse(w http.ResponseWriter, resp *http.Response) {
	hopheader.Remove(resp.Header)
	h := w.Header()
	for name, values := range resp.Header {
		h[name] = values
	}
	if _, ok := resp.Header["Content-Type"]; !ok {
		h["Content-Type"] = nil
	}
	if resp.ContentLength >= 0 {
		h.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	} else {
		h.Del("Content-Length")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// notMergeableBody is GitHub's answer to a merge call of a pull request it cannot merge.
const notMergeableBody = `{"message":"Pull Request is not mergeable","documentation_url":"https://docs.github.com/rest/pulls/pulls#merge-a-pull-request","status":"405"}`

func writeNotMergeable(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-GitHub-Media-Type", "github.v3; format=json")
	h.Set("X-Merge-Bot-Fault-Proxy", "refused")
	h.Set("Content-Length", strconv.Itoa(len(notMergeableBody)))
	w.WriteHeader(http.StatusMethodNotAllowed)
	_, _ = io.WriteString(w, notMergeableBody)
}

// splice carries bytes both ways between the caller and the target, and passes a half-close on.
func splice(client, upstream net.Conn) {
	var once sync.Once
	end := func() {
		once.Do(func() {
			_ = client.Close()
			_ = upstream.Close()
		})
	}
	go func() {
		if _, err := io.Copy(upstream, client); err == nil {
			if closer, ok := upstream.(interface{ CloseWrite() error }); ok {
				_ = closer.CloseWrite()
				return
			}
		}
		end()
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		end()
	}()
}

// chanListener is how a hijacked connection reaches the inner server: a listener with no socket,
// whose Accept answers what intercept hands it.
type chanListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{ch: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return &net.TCPAddr{} }

// hand gives c to the inner server, and answers false once the listener is closed.
func (l *chanListener) hand(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.closed:
		return false
	}
}

// prefixConn reads rest before the connection under it: bytes a peer wrote before the CONNECT's
// answer, which a bufio.Reader read ahead.
type prefixConn struct {
	net.Conn
	rest []byte
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if len(c.rest) > 0 {
		n := copy(b, c.rest)
		c.rest = c.rest[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

func (c *prefixConn) CloseWrite() error {
	if closer, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return c.Conn.Close()
}
