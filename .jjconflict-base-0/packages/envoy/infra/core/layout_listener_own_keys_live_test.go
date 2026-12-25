package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

// todayOwnKey is a key a listener of machine writes that names that machine or a session, so no
// reviewed row can carry it, with its bucket. A required key is one every listener's grant admits
// and no other machine's does.
type todayOwnKey struct {
	bucket, key string
	required    bool
}

func (k todayOwnKey) subject() string { return "$KV." + k.bucket + "." + k.key }

func (k todayOwnKey) get() string {
	return "$JS.API.DIRECT.GET." + kvStream(k.bucket) + "." + k.subject()
}

// todayOwnKeys are machine's lease, a session's last-seen key and a refusal record of machine's
// durable, the required one.
func todayOwnKeys(machine string) []todayOwnKey {
	return []todayOwnKey{
		{bucket: bus.ListenerStateBucket, key: bus.ListenerLeaseKey(machine)},
		{bucket: bus.LastSeenBucket, key: bus.LastSeenPrefix + "s1"},
		{bucket: bus.RefusalsBucket, key: bus.RefusalPrefix(bus.ListenerDurable(machine)) + "d1.s1", required: true},
	}
}

// ownKeyWrites: c, a static user of the listener's kind for machine, reaches through CLIENTS'
// imports each key of todayOwnKeys its rendered grant admits, each required one among them: the
// bucket's stream info where the grant admits it, the key's write, stored, and the key's direct get,
// which answers the stored value. Another machine's required keys are refused it, write and get.
func (d *todayRig) ownKeyWrites(t *testing.T, conn *rigClient, grant *clientsGrant, machine string) {
	for _, k := range todayOwnKeys(machine) {
		stream, subject := kvStream(k.bucket), k.subject()
		if k.required {
			require.True(t, grant.admits(subject), "%s's grant refuses its own key %s", machine, subject)
		}
		if !grant.admits(subject) {
			continue
		}
		if info := "$JS.API.STREAM.INFO." + stream; grant.admits(info) {
			require.Equal(t, stream, streamInfoName(t, requireAPIAnswer(t, conn.Conn, info, nil).Data))
		}
		requireStored(t, conn.Conn, d.streams[stream], subject)
		get := k.get()
		require.True(t, grant.admits(get), "%s's grant writes %s and has no direct get of it", machine, subject)
		answer := requireAPIAnswer(t, conn.Conn, get, nil)
		require.Empty(t, answer.Header.Get("Status"), "%s found no message: %v", get, answer.Header)
		require.Equal(t, "stored", string(answer.Data), "%s's value", subject)
	}
	for _, k := range todayOwnKeys("another-machine") {
		if k.required {
			requireRefusedPublish(t, conn, k.subject(), conn.NewInbox(), []byte("refused"))
			requireRefusedPublish(t, conn, k.get(), conn.NewInbox(), nil)
		}
	}
}
