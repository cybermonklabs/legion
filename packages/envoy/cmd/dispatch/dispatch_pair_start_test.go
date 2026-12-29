//go:build multiprocess

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func (p *dispatchPair) start(t *testing.T, env map[string]string) {
	t.Helper()
	p.startSettling(t, env, 0, 0)
}

func (p *dispatchPair) startSettling(t *testing.T, env map[string]string, settleA, settleB time.Duration) {
	t.Helper()
	p.a = p.startProcessSettling(t, env, settleA)
	p.b = p.startProcessSettling(t, env, settleB)
	p.a.waitHealthy(t)
	p.b.waitHealthy(t)
}

func (p *dispatchPair) startProcessSettling(t *testing.T, env map[string]string, settle time.Duration) *dispatchProcess {
	t.Helper()
	proxy := testnats.StartProxy(t, p.nats)
	process := startDispatchProcessWith(t, p.databaseURL(t),
		dispatchOptions{NATSURL: proxy.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env, SettleDelay: settle, Binary: p.binary})
	p.proxies[process] = proxy
	return process
}

func (p *dispatchPair) proxy(one *dispatchProcess) *testnats.Proxy {
	return p.proxies[one]
}
