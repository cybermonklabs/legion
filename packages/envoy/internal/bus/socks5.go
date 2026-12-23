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

// SOCKS5ProxyEnvVar names the setting that sends bus connections through a SOCKS5 proxy.
const SOCKS5ProxyEnvVar = natscred.SOCKS5ProxyEnvVar

// CheckSOCKS5Proxy validates a proxy address without printing its value.
var CheckSOCKS5Proxy = natscred.CheckSOCKS5Proxy

type socks5Dialer struct {
	address string
	proxy   proxy.ContextDialer
	timeout time.Duration
	lastErr *atomic.Pointer[error]
}

func (d *socks5Dialer) bounded(remaining time.Duration) *socks5Dialer {
	if remaining >= d.timeout {
		return d
	}
	return &socks5Dialer{address: d.address, proxy: d.proxy, timeout: remaining, lastErr: d.lastErr}
}

// DialContext connects through the proxy, until ctx ends or timeout passes, and records the error it
// returns.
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

// LastError is the error the latest dial returned, or nil.
func (d *socks5Dialer) LastError() error {
	if err := d.lastErr.Load(); err != nil {
		return *err
	}
	return nil
}

// Address is the proxy's host:port.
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
