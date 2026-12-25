package bus

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/nats-io/nats.go"
)

// operatorMadeConns holds, by weak key, each connection of a client with StreamsOperatorMadeEnvVar
// set, and what that client makes with the variable unset. A connection keeps its entry as long as
// it lives: a client that drains or closes leaves liveClients first and its connection still
// carries requests, so clientOwning cannot tell it from a client with the variable unset.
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
	if !c.operatorMade {
		return
	}
	key := weak.Make(conn)
	if _, kept := operatorMadeConns.LoadOrStore(key, ownStores{notificationStream: c.streamConfig != nil, buckets: c.keptBuckets}); !kept {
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
