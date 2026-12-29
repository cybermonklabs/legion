package testdb

import (
	"net"
	"sync/atomic"
	"testing"
)

type Connection int

const (
	Forward Connection = iota
	Reset
	Silent
)

type OutageProxy struct {
	DSN string

	proxy  *proxy
	plan   []Connection
	silent atomic.Bool
}

func Outage(t testing.TB, dsn string, plan ...Connection) *OutageProxy {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the outage Postgres proxy", true)
	o := &OutageProxy{DSN: through, proxy: startProxy(t, listener, upstream), plan: plan}
	n := 0
	o.proxy.serve(func(client net.Conn) {
		handling := Forward
		if n < len(o.plan) {
			handling = o.plan[n]
		}
		n++
		if o.silent.Load() {
			handling = Silent
		}
		switch handling {
		case Reset:
			_ = client.(*net.TCPConn).SetLinger(0)
			_ = client.Close()
		case Silent:
			o.proxy.track(client)
		default:
			o.proxy.forward(client, o.answer)
		}
	})
	return o
}

func (o *OutageProxy) Silence() {
	o.silent.Store(true)
}

func (o *OutageProxy) answer(client, server net.Conn) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := server.Read(buffer)
		if n > 0 && !o.silent.Load() {
			if _, err := client.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
