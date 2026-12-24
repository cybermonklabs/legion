// Package airlockrelay carries local HTTP proxy connections to one TLS airlock.
package airlockrelay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"time"
)

// Start binds an ephemeral IPv4 loopback port and returns its HTTP proxy URL.
// Each connection uses only upstream's HTTPS authority and the supplied roots.
// The airlock still interprets and authorizes the client's proxy request: the
// relay neither reads credentials nor uses the request to choose a TLS peer.
// Cancel ctx to close the listener and its active connections.
func Start(ctx context.Context, upstream string, roots *x509.CertPool) (*url.URL, error) {
	u, err := url.Parse(upstream)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || roots == nil {
		return nil, errors.New("airlock relay requires an HTTPS proxy origin and trusted roots")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return nil, errors.New("invalid airlock relay upstream port")
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{
			ServerName: u.Hostname(),
			RootCAs:    roots.Clone(),
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"},
		},
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	go func() {
		defer stop()
		defer ln.Close()
		var backoff time.Duration
		for {
			local, err := ln.Accept()
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					return
				}
				// Every released command in the actor goes through this one listener, so a
				// transient failure such as running out of file descriptors must not end it.
				backoff = min(max(2*backoff, 5*time.Millisecond), time.Second)
				slog.Warn("airlock relay: accept failed; retrying", "error", err, "after", backoff)
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				continue
			}
			backoff = 0
			go relay(ctx, local.(*net.TCPConn), dialer, addr)
		}
	}()
	return &url.URL{Scheme: "http", Host: ln.Addr().String()}, nil
}

func relay(ctx context.Context, local *net.TCPConn, dialer *tls.Dialer, addr string) {
	defer local.Close()
	upstream, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("airlock relay: could not reach the airlock", "addr", addr, "error", err)
		}
		return
	}
	remote := upstream.(*tls.Conn)
	defer remote.Close()
	stop := context.AfterFunc(ctx, func() {
		_ = local.Close()
		_ = remote.SetDeadline(time.Now())
	})
	defer stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := io.Copy(remote, local); err != nil {
			_ = remote.SetDeadline(time.Now())
			return
		}
		_ = remote.CloseWrite()
	}()
	_, _ = io.Copy(local, remote)
	// The HTTP proxy owns the session. Once its response stream ends, stop
	// reading local input even if a client leaves the connection open.
	_ = local.Close()
	_ = remote.SetDeadline(time.Now())
	<-done
}
