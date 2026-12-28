package cistore

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

type connLife struct {
	conn       *nats.Conn
	reconnects uint64
}

func lifeOf(conn *nats.Conn) connLife {
	if conn == nil {
		return connLife{}
	}
	return connLife{conn: conn, reconnects: conn.Stats().Reconnects}
}

func (l connLife) over(watcher *kvwatch.Watcher) bool {
	return lifeOf(watcher.KV().Conn()) != l
}
