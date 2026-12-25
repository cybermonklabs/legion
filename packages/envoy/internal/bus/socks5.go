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

// within bounds the SOCKS5 negotiation by the try's own connect timeout (connectTrying), so the one
// setting that bounds a try's NATS handshake bounds its proxy negotiation too.
func (d *socks5Dialer) within(timeout time.Duration) *socks5Dialer {
	if timeout == d.timeout {
		return d
	}
	return &socks5Dialer{address: d.address, proxy: d.proxy, timeout: timeout, lastErr: d.lastErr}
}

func (d *socks5Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	conn, err := d.proxy.DialContext(ctx, network, address)
	d.lastErr.Store(&err)
	return conn, err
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
