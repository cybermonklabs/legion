package stream

import (
	"net"
	"time"
)

// Linux sends no keepalive probe while data is unacknowledged. The user timeout also bounds
// that case, including a stop frame sent to a vanished peer, and ends a connection whose peer
// keeps its receive window closed that long. Neither timer detects a process that stopped reading
// while its receive window still has room; the lock-out's silence window does.
const (
	keepaliveIdle     = 15 * time.Second
	keepaliveInterval = 15 * time.Second
	keepaliveCount    = 9
	userTimeout       = 2 * time.Minute
)

func (l *Listener) tune(nc net.Conn) {
	for {
		wrapped, ok := nc.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		nc = wrapped.NetConn()
	}
	tcp, ok := nc.(*net.TCPConn)
	if !ok {
		return
	}
	if err := tcp.SetKeepAliveConfig(net.KeepAliveConfig{
		Enable: true, Idle: keepaliveIdle, Interval: keepaliveInterval, Count: keepaliveCount,
	}); err != nil {
		l.log.Warn("worker-stream: could not set keepalive on an accepted connection", "address", l.addr, "error", err)
	}
	if err := setUserTimeout(tcp, userTimeout); err != nil {
		l.log.Warn("worker-stream: could not set TCP_USER_TIMEOUT on an accepted connection", "address", l.addr, "error", err)
	}
}
