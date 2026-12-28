package bus

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/nats-io/nats.go"
)

var operatorMadeConns sync.Map

type ownStores struct {
	notificationStream bool
	buckets            []string
}

func (s ownStores) holds(stream string) bool {
	bucket, isBucket := strings.CutPrefix(stream, "KV_")
	return stream == Stream && s.notificationStream || isBucket && slices.Contains(s.buckets, bucket)
}

func (c *Client) keepOperatorMade(conn *nats.Conn) {
	if c.operatorMade {
		markOperatorMade(conn, ownStores{notificationStream: c.streamConfig != nil, buckets: c.keptBuckets})
	}
}

func markOperatorMade(conn *nats.Conn, own ownStores) {
	key := weak.Make(conn)
	if _, kept := operatorMadeConns.LoadOrStore(key, own); !kept {
		runtime.AddCleanup(conn, func(key weak.Pointer[nats.Conn]) { operatorMadeConns.Delete(key) }, key)
	}
}

func operatorMadeOn(conn *nats.Conn) (ownStores, bool) {
	own, kept := operatorMadeConns.Load(weak.Make(conn))
	if !kept {
		return ownStores{}, false
	}
	return own.(ownStores), true
}
