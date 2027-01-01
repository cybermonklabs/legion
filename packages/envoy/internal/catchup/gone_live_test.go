//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestASessionIsGoneOnlyByAPresenceThatCounts(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, row := range []struct {
		name         string
		heard        time.Duration
		absenceKnown bool
		want         mailrules.PresenceFacts
	}{
		{"heard five minutes ago", 5 * time.Minute, true, mailrules.PresenceFacts{Live: true}},
		{"heard five minutes ago, and the service was away", 5 * time.Minute, false, mailrules.PresenceFacts{Live: true}},
		{"heard more than five minutes ago", 5*time.Minute + time.Millisecond, true, mailrules.PresenceFacts{}},
		{"heard more than five minutes ago, and the service was away", 5*time.Minute + time.Millisecond, false, mailrules.PresenceFacts{Unread: true}},
	} {
		at := now.Add(-row.heard)
		heard := presence.Seen{SessionPresence: presence.SessionPresence{Entries: []presence.PresenceEntry{{StoredAt: at}}}, Last: at}
		require.Equal(t, row.want, catchup.PresenceFacts(heard, row.absenceKnown, now), row.name)
	}
	require.Equal(t, mailrules.PresenceFacts{}, catchup.PresenceFacts(presence.Seen{}, true, now))
	require.Equal(t, mailrules.PresenceFacts{Unread: true}, catchup.PresenceFacts(presence.Seen{}, false, now))

	b := startBench(t, benchWith{})
	seen := func(session string) (mailrules.PresenceFacts, time.Time) {
		return b.service.SeenOf(testwait.Context(t), session)
	}
	facts, last := seen("ses_none")
	require.Equal(t, mailrules.PresenceFacts{Unread: true}, facts, "the service itself has not been back for long enough")
	require.Zero(t, last)
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
	require.NoError(t, err)
	_, err = b.js.Publish(testnats.Context(t), "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record)
	require.NoError(t, err)
	facts, last = seen("ses_none")
	require.Equal(t, mailrules.PresenceFacts{}, facts)
	require.Zero(t, last, "a session of which the store knows nothing")

	require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
	facts, heard := seen(benchSession)
	require.Equal(t, mailrules.PresenceFacts{Live: true}, facts)
	require.NotZero(t, heard)
	require.NoError(t, presence.End(testnats.Context(t), b.conn, benchSession, "c1"))
	facts, last = seen(benchSession)
	require.Equal(t, mailrules.PresenceFacts{}, facts, "a stopped process is gone at once")
	require.True(t, last.After(heard), "its end is when it was last heard: %s after %s", last, heard)

	require.NoError(t, b.js.DeleteStream(testnats.Context(t), "KV_"+native.PresenceBucket))
	facts, last = seen(benchSession)
	require.Equal(t, mailrules.PresenceFacts{Unread: true}, facts)
	require.Zero(t, last)
}
