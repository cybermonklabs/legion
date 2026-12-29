package bus

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"

	"github.com/sjawhar/envoy/natscred"
)

const SOCKS5ProxyEnvVar = natscred.SOCKS5ProxyEnvVar

var CheckSOCKS5Proxy = natscred.CheckSOCKS5Proxy

type socks5Dialer struct {
	address string
	proxy   proxy.ContextDialer
	timeout time.Duration
	lastErr *atomic.Pointer[error]
}

func (d *socks5Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.dialWithin(0)(ctx, network, address)
}

// dialWithin dials through the proxy under the shorter of bound and the dialer's own timeout, so
// that a connect whose dial and handshake have a shorter bound does not wait the dialer's out in
// the proxy. A bound of zero keeps the dialer's timeout.
func (d *socks5Dialer) dialWithin(bound time.Duration) func(context.Context, string, string) (net.Conn, error) {
	timeout := d.timeout
	if bound > 0 && bound < timeout {
		timeout = bound
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		conn, err := d.proxy.DialContext(ctx, network, address)
		d.lastErr.Store(&err)
		return conn, err
	}
}

type socketRecordingDialer struct{ net.Dialer }

func (d *socketRecordingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, address)
	if slot, ok := ctx.Value(socketSlot{}).(*net.Conn); ok && err == nil {
		*slot = conn
	}
	return conn, err
}

func (d *socks5Dialer) LastError() error {
	if err := d.lastErr.Load(); err != nil {
		return *err
	}
	return nil
}

func (d *socks5Dialer) Address() string {
	return d.address
}

func socks5Proxy(lookup func(string) (string, bool)) (*socks5Dialer, error) {
	address, set := lookup(SOCKS5ProxyEnvVar)
	if !set {
		return nil, nil
	}
	if err := CheckSOCKS5Proxy(address); err != nil {
		return nil, fmt.Errorf("%s %w", SOCKS5ProxyEnvVar, err)
	}
	dialer, err := proxy.SOCKS5("tcp", address, nil, &socketRecordingDialer{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", SOCKS5ProxyEnvVar, err)
	}
	return &socks5Dialer{address: address, proxy: dialer.(proxy.ContextDialer), timeout: connectTimeout, lastErr: new(atomic.Pointer[error])}, nil
}
