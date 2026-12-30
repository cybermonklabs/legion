package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natslayout"
)

type todayOwnKey struct {
	bucket, key string
	required    bool
}

func (k todayOwnKey) subject() string { return "$KV." + k.bucket + "." + k.key }

func (k todayOwnKey) get() string {
	return "$JS.API.DIRECT.GET." + kvStream(k.bucket) + "." + k.subject()
}

func todayOwnKeys(machine string) []todayOwnKey {
	return []todayOwnKey{
		{bucket: bus.ListenerStateBucket, key: bus.ListenerLeaseKey(machine)},
		{bucket: bus.LastSeenBucket, key: bus.LastSeenPrefix + "s1"},
		{bucket: bus.RefusalsBucket, key: bus.RefusalPrefix(bus.ListenerDurable(machine)) + "d1.s1", required: true},
	}
}

func (d *todayRig) ownKeyWrites(t *testing.T, conn *rigClient, grant *programGrant, machine string) {
	for _, k := range todayOwnKeys(machine) {
		stream, subject := kvStream(k.bucket), k.subject()
		if k.required {
			require.True(t, grant.admits(subject), "%s's grant refuses its own key %s", machine, subject)
		}
		if !grant.admits(subject) || d.account == natslayout.GlobalAccount && d.holders[stream] != natslayout.GlobalAccount {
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
