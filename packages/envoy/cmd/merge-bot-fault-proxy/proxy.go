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
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/hopheader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/tunnelconn"
)

const githubAPIHost = "api.github.com"

const dialTimeout = 30 * time.Second

const freshFirst = 10 * time.Second

const defaultTunnelIdle = 5 * time.Minute

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type config struct {
	host          string
	upstream      *url.URL
	upstreamRoots *x509.CertPool
	githubRoots   *x509.CertPool
	dialDirect    dialFunc
	dialUpstream  dialFunc
	clock         clock.Clock
	log           *slog.Logger
	tunnelIdle    time.Duration
}

type proxy struct {
	cfg      config
	ca       *authority
	switches *switchboard
	inner    *http.Server
	innerLn  *tunnelconn.Listener
	tunnels  sync.Map

	mu      sync.Mutex
	spliced map[*splice]struct{}
	closed  bool
}

type tunnelKey struct{}

const maxRefusalBody = 1 << 20

func refuseOwnPod(addresses func() ([]net.Addr, error)) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return err
		}
		ip = ip.Unmap().WithZone("")
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return fmt.Errorf("the proxy opens no tunnel to %s, a link-local address such as a cloud's metadata server", address)
		}
		refusal := fmt.Errorf("the proxy opens no tunnel to %s, an address of its own pod", address)
		if ip.IsLoopback() || ip.IsUnspecified() {
			return refusal
		}
		own, err := addresses()
		if err != nil {
			return fmt.Errorf("the proxy opens no tunnel to %s: it cannot list its own pod's addresses: %w", address, err)
		}
		for _, a := range own {
			var raw net.IP
			switch a := a.(type) {
			case *net.IPNet:
				raw = a.IP
			case *net.IPAddr:
				raw = a.IP
			}
			if mine, ok := netip.AddrFromSlice(raw); ok && mine.Unmap() == ip {
				return refusal
			}
		}
		return nil
	}
}

func newProxy(cfg config, ca *authority, switches *switchboard) *proxy {
	if cfg.host == "" {
		cfg.host = githubAPIHost
	}
	if cfg.dialDirect == nil {
		cfg.dialDirect = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second, Control: refuseOwnPod(net.InterfaceAddrs)}).DialContext
	}
	if cfg.dialUpstream == nil {
		cfg.dialUpstream = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	}
	if cfg.clock == nil {
		cfg.clock = clock.Real()
	}
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	if cfg.tunnelIdle == 0 {
		cfg.tunnelIdle = defaultTunnelIdle
	}
	p := &proxy{cfg: cfg, ca: ca, switches: switches, innerLn: tunnelconn.NewListener(), spliced: map[*splice]struct{}{}}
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

func (p *proxy) close() {
	_ = p.innerLn.Close()
	_ = p.inner.Close()
	p.mu.Lock()
	p.closed = true
	open := make([]*splice, 0, len(p.spliced))
	for s := range p.spliced {
		open = append(open, s)
	}
	p.mu.Unlock()
	for _, s := range open {
		s.end()
	}
}

func normalHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "merge-bot-fault-proxy answers CONNECT alone: name it in HTTPS_PROXY, never in HTTP_PROXY", http.StatusMethodNotAllowed)
		return
	}
	host, portText, err := net.SplitHostPort(r.Host)
	port, portErr := strconv.ParseUint(portText, 10, 16)
	if err != nil || host == "" || portErr != nil || port == 0 {
		http.Error(w, "a CONNECT names host:port, with a port from 1 to 65535", http.StatusBadRequest)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "this connection cannot carry a tunnel", http.StatusInternalServerError)
		return
	}
	intercepted := port == 443 && normalHost(host) == p.cfg.host
	t := &tunnel{
		p:           p,
		target:      net.JoinHostPort(host, strconv.FormatUint(port, 10)),
		host:        normalHost(host),
		viaUpstream: len(r.Header.Values("Proxy-Authorization")) > 0,
		header:      connectHeader(r.Header),
	}
	if intercepted {
		t.target = net.JoinHostPort(p.cfg.host, "443")
	}
	ctx, cancel := context.WithTimeout(r.Context(), dialTimeout)
	upstream, established, err := t.open(ctx)
	cancel()
	var refused *connectRefused
	if errors.As(err, &refused) {
		relayRefusal(w, refused.answer)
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
	var answer bytes.Buffer
	answer.WriteString("HTTP/1.1 200 Connection established\r\n")
	if established != nil {
		_ = copyHeader(established).Write(&answer)
	}
	answer.WriteString("\r\n")
	if _, err := client.Write(answer.Bytes()); err != nil {
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	if intercepted {
		p.intercept(client, t, upstream)
		return
	}
	p.splice(client, upstream)
}

func connectHeader(h http.Header) http.Header {
	sent := h.Clone()
	authorization := h.Values("Proxy-Authorization")
	hopheader.Remove(sent)
	if len(authorization) > 0 {
		sent["Proxy-Authorization"] = authorization
	}
	return sent
}

func copyHeader(src http.Header) http.Header {
	dst := src.Clone()
	hopheader.Remove(dst)
	dst.Del("Content-Length")
	return dst
}

func relayRefusal(w http.ResponseWriter, refusal *http.Response) {
	body, _ := io.ReadAll(refusal.Body)
	for name, values := range copyHeader(refusal.Header) {
		w.Header()[name] = values
	}
	if challenge := refusal.Header.Values("Proxy-Authenticate"); len(challenge) > 0 {
		w.Header()["Proxy-Authenticate"] = challenge
	}
	if _, ok := refusal.Header["Content-Type"]; !ok {
		w.Header()["Content-Type"] = nil
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(refusal.StatusCode)
	_, _ = w.Write(body)
}

type connectRefused struct {
	answer *http.Response
}

func (e *connectRefused) Error() string {
	return "the upstream proxy refused the CONNECT: " + e.answer.Status
}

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

func (t *tunnel) open(ctx context.Context) (net.Conn, http.Header, error) {
	if !t.viaUpstream {
		conn, err := t.p.cfg.dialDirect(ctx, "tcp", t.target)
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
	raw, err := t.p.cfg.dialUpstream(ctx, "tcp", address)
	if err != nil {
		return nil, nil, fmt.Errorf("dial the upstream proxy %s: %w", address, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	conn := raw
	if up.Scheme == "https" {
		secured := tls.Client(raw, &tls.Config{ServerName: up.Hostname(), RootCAs: t.p.cfg.upstreamRoots, MinVersion: tls.VersionTLS12})
		if err := secured.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, nil, fmt.Errorf("TLS to the upstream proxy %s: %w", address, err)
		}
		conn = secured
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: t.target}, Host: t.target, Header: t.header.Clone()}
	if err := req.Write(conn); err != nil {
		_ = raw.Close()
		return nil, nil, fmt.Errorf("send the CONNECT to the upstream proxy: %w", err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		_ = raw.Close()
		return nil, nil, fmt.Errorf("read the upstream proxy's answer to the CONNECT: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody+1))
		_ = raw.Close()
		if readErr == nil && len(body) > maxRefusalBody {
			readErr = fmt.Errorf("it passes %d bytes", maxRefusalBody)
		}
		if readErr != nil {
			return nil, nil, fmt.Errorf("the upstream proxy refused the CONNECT with %s, and its answer could not be read whole: %w", resp.Status, readErr)
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil, nil, &connectRefused{answer: resp}
	}
	if !stop() {
		_ = raw.Close()
		return nil, nil, ctx.Err()
	}
	if n := reader.Buffered(); n > 0 {
		rest, _ := reader.Peek(n)
		return &prefixConn{Conn: conn, rest: bytes.Clone(rest)}, resp.Header, nil
	}
	return conn, resp.Header, nil
}

func (p *proxy) intercept(client net.Conn, t *tunnel, first net.Conn) {
	t.first, t.firstAt = first, p.cfg.clock.Now()
	t.transport = &http.Transport{
		DialTLSContext:      t.dialTLS,
		DisableCompression:  true,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
	}
	decrypted := tls.Server(client, &tls.Config{
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if name := normalHost(hello.ServerName); name != "" && name != t.host {
				return nil, fmt.Errorf("the ClientHello names %q, not the CONNECT's host %s", hello.ServerName, t.host)
			}
			return p.ca.leaf(t.host)
		},
	})
	p.tunnels.Store(net.Conn(decrypted), t)
	if !p.innerLn.Hand(decrypted) {
		p.tunnels.Delete(net.Conn(decrypted))
		_ = decrypted.Close()
		t.close()
	}
}

func (t *tunnel) takeFirst() net.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	first := t.first
	t.first = nil
	if first != nil && t.p.cfg.clock.Now().Sub(t.firstAt) > freshFirst {
		_ = first.Close()
		return nil
	}
	return first
}

func (t *tunnel) dialTLS(ctx context.Context, _, _ string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	if first := t.takeFirst(); first != nil {
		if secured, err := t.secure(ctx, first); err == nil {
			return secured, nil
		}
	}
	raw, _, err := t.open(ctx)
	if err != nil {
		return nil, err
	}
	return t.secure(ctx, raw)
}

func (t *tunnel) secure(ctx context.Context, raw net.Conn) (net.Conn, error) {
	roots := t.p.cfg.githubRoots
	if t.viaUpstream {
		roots = t.p.cfg.upstreamRoots
	}
	secured := tls.Client(raw, &tls.Config{ServerName: t.host, RootCAs: roots, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12})
	if err := secured.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("TLS to %s: %w", t.target, err)
	}
	return secured, nil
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

func (t *tunnel) names(host string) bool {
	if name, port, err := net.SplitHostPort(host); err == nil {
		if port != "443" {
			return false
		}
		host = name
	}
	return normalHost(host) == t.host
}

type heldRead struct {
	s       *armedSwitch
	heldFor float64
	why     string
}

func (p *proxy) serveIntercepted(w http.ResponseWriter, r *http.Request) {
	t, _ := r.Context().Value(tunnelKey{}).(*tunnel)
	if t == nil {
		http.Error(w, "merge-bot-fault-proxy: the connection of this request is unknown", http.StatusInternalServerError)
		return
	}
	path := r.URL.EscapedPath()
	c := call{}
	if t.names(r.Host) {
		c = classify(r.Method, path)
	}
	d := p.switches.plan(c, r.Method, path, false)
	if d.refused {
		writeNotMergeable(w)
		return
	}
	var held *heldRead
	if d.hold != nil {
		heldSince := p.cfg.clock.Now()
		select {
		case <-d.hold.ended:
		case <-r.Context().Done():
		}
		if r.Context().Err() != nil {
			p.switches.callChanged(d.hold, r.Method, path, actionCallerLeft, nil)
			return
		}
		held = &heldRead{s: d.hold, heldFor: p.cfg.clock.Now().Sub(heldSince).Seconds(), why: d.hold.release()}
		d = p.switches.plan(c, r.Method, path, true)
	}
	out := outbound(r, t)
	var dropped []string
	if d.unknown != nil {
		for _, name := range []string{"If-None-Match", "If-Modified-Since"} {
			if _, ok := out.Header[name]; ok {
				out.Header.Del(name)
				dropped = append(dropped, "dropped the request's "+name)
			}
		}
	}
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err != nil || !wrote.CompareAndSwap(false, true) || held == nil {
			return
		}
		p.switches.callChanged(held.s, r.Method, path, actionReleased, func(e *entry) { e.HeldFor, e.Detail = &held.heldFor, held.why })
	}}
	out = out.WithContext(httptrace.WithClientTrace(out.Context(), trace))
	resp, err := t.transport.RoundTrip(out)
	if err != nil {
		p.forwardFailed(w, r, path, err, wrote.Load(), held, d, dropped)
		return
	}
	defer resp.Body.Close()
	if d.pass != nil {
		p.switches.callChanged(d.pass, r.Method, path, actionPassed, func(e *entry) { e.Status = resp.StatusCode })
	}
	if d.unknown != nil {
		changed, err := nullMergeable(resp)
		if err != nil {
			detail := "GitHub's answer passes as GitHub wrote it: " + err.Error()
			if errors.Is(err, errNotOK) {
				detail = fmt.Sprintf("GitHub answered %d, so its answer passes as GitHub wrote it", resp.StatusCode)
			}
			p.switches.callChanged(d.unknown, r.Method, path, actionNotRewritten, func(e *entry) {
				e.Status, e.Detail = resp.StatusCode, strings.Join(append([]string{detail}, dropped...), "; ")
			})
		} else {
			p.switches.callChanged(d.unknown, r.Method, path, actionMergeableNull, func(e *entry) {
				e.Status, e.Detail = resp.StatusCode, strings.Join(append(dropped, changed), "; ")
			})
		}
	}
	writeResponse(w, resp)
}

func (p *proxy) forwardFailed(w http.ResponseWriter, r *http.Request, path string, err error, wrote bool, held *heldRead, d decision, dropped []string) {
	status, detail := http.StatusBadGateway, err.Error()
	var refused *connectRefused
	if errors.As(err, &refused) {
		status, detail = refused.answer.StatusCode, refused.Error()
	}
	switch {
	case !wrote:
		for _, s := range []*armedSwitch{held.switchOf(), d.pass, d.unknown} {
			if s != nil {
				p.switches.callChanged(s, r.Method, path, actionNotSent, func(e *entry) { e.Status, e.Detail = status, detail })
			}
		}
	case d.pass != nil:
		p.switches.callChanged(d.pass, r.Method, path, actionPassed, func(e *entry) {
			e.Detail = "GitHub sent no answer; the call may have reached it: " + err.Error()
		})
	case d.unknown != nil:
		p.switches.callChanged(d.unknown, r.Method, path, actionNotRewritten, func(e *entry) {
			e.Detail = strings.Join(append([]string{"GitHub sent no answer; the read may have reached it: " + err.Error()}, dropped...), "; ")
		})
	}
	p.cfg.log.Warn("merge-bot-fault-proxy: a forwarded call failed", "method", r.Method, "path", path, "error", err)
	if refused != nil {
		w.Header().Set("Connection", "close")
		relayRefusal(w, refused.answer)
		return
	}
	http.Error(w, "merge-bot-fault-proxy: "+err.Error(), http.StatusBadGateway)
}

func (h *heldRead) switchOf() *armedSwitch {
	if h == nil {
		return nil
	}
	return h.s
}

func outbound(r *http.Request, t *tunnel) *http.Request {
	out := r.Clone(r.Context())
	out.Trailer = r.Trailer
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

func writeResponse(w http.ResponseWriter, resp *http.Response) {
	h := w.Header()
	for name, values := range copyHeader(resp.Header) {
		h[name] = values
	}
	if _, ok := resp.Header["Content-Type"]; !ok {
		h["Content-Type"] = nil
	}
	announced := make([]string, 0, len(resp.Trailer))
	for name := range resp.Trailer {
		announced = append(announced, name)
	}
	if len(announced) > 0 {
		slices.Sort(announced)
		h["Trailer"] = []string{strings.Join(announced, ", ")}
	}
	if resp.ContentLength >= 0 && len(announced) == 0 {
		h.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(flushingWriter{w: w, flush: http.NewResponseController(w)}, resp.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
	for name, values := range resp.Trailer {
		if slices.Contains(announced, name) {
			h[name] = values
		} else {
			h[http.TrailerPrefix+name] = values
		}
	}
}

type flushingWriter struct {
	w     io.Writer
	flush *http.ResponseController
}

func (f flushingWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if err == nil {
		_ = f.flush.Flush()
	}
	return n, err
}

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

type splice struct {
	client, upstream net.Conn
	once             sync.Once
	p                *proxy
}

func (s *splice) end() {
	s.once.Do(func() {
		_ = s.client.Close()
		_ = s.upstream.Close()
		s.p.mu.Lock()
		delete(s.p.spliced, s)
		s.p.mu.Unlock()
	})
}

func closeWrite(c net.Conn) bool {
	closer, ok := c.(interface{ CloseWrite() error })
	return ok && closer.CloseWrite() == nil
}

func (p *proxy) splice(rawClient, rawUpstream net.Conn) {
	client := tunnelconn.Idle(rawClient, p.cfg.tunnelIdle, p.cfg.clock)
	upstream := tunnelconn.Idle(rawUpstream, p.cfg.tunnelIdle, p.cfg.clock)
	s := &splice{client: client, upstream: upstream, p: p}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	p.spliced[s] = struct{}{}
	p.mu.Unlock()
	var wg sync.WaitGroup
	pipe := func(dst, src, rawDst net.Conn) {
		defer wg.Done()
		if _, err := io.Copy(dst, src); err != nil || !closeWrite(rawDst) {
			s.end()
		}
	}
	wg.Add(2)
	go pipe(upstream, client, rawUpstream)
	go pipe(client, upstream, rawClient)
	go func() {
		wg.Wait()
		s.end()
	}()
}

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
	return errors.New("the connection cannot half-close")
}
