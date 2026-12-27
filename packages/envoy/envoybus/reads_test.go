package envoybus

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readRig(t *testing.T) (*Publisher, nats.JetStreamContext) {
	t.Helper()
	_, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "stream-one"}})
	require.NoError(t, err)
	publisher, err := ConnectCommand(t.Name(), []string{url}, noEnvironment, "")
	require.NoError(t, err)
	t.Cleanup(publisher.client.Close)
	return publisher, js
}

func TestKeptLaneReadsKeepTheStoredIdentity(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	ctx := testwait.Context(t)
	const role = "lead-reviewer"
	id := KeptAttemptMsgID("dispatch-42", role, 2)
	other, err := js.Publish(KeptRoleSubject("other"), []byte("other"))
	require.NoError(t, err)
	kept, err := js.Publish(KeptRoleSubject(role), []byte("kept"), nats.MsgId(id))
	require.NoError(t, err)
	stored, err := publisher.NextStoredKeptRole(ctx, role, other.Sequence)
	require.NoError(t, err)
	require.Equal(t, kept.Sequence, stored.Sequence)
	require.Equal(t, id, stored.MsgID)
	require.Equal(t, []byte("kept"), stored.Data)
	require.Equal(t, 2, KeptCopyAttempt(stored.MsgID, "dispatch-42", role))
	_, err = publisher.NextStoredKeptRole(ctx, role, kept.Sequence+1)
	require.ErrorIs(t, err, nats.ErrMsgNotFound)
	cursor, err := publisher.ReadKeptRoleCursor(ctx, role)
	require.NoError(t, err)
	require.Zero(t, cursor)
	identity, err := publisher.StreamID(ctx)
	require.NoError(t, err)
	require.Equal(t, "stream-one", identity)
	state, err := publisher.NotificationStreamInfo(ctx)
	require.NoError(t, err)
	require.Equal(t, kept.Sequence, state.LastSeq)
	missing, err := publisher.NotificationSequenceMissing(ctx, kept.Sequence)
	require.NoError(t, err)
	require.False(t, missing)
}

func TestRoleReadsTellALiveHolderFromAGoneOneAndNoClaim(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	ctx := testwait.Context(t)
	claims, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	sessions, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.SessionBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	put := func(bucket nats.KeyValue, key string, value any) uint64 {
		data, err := json.Marshal(value)
		require.NoError(t, err)
		revision, err := bucket.Put(key, data)
		require.NoError(t, err)
		return revision
	}
	live := put(claims, "live", store.RoleClaim{HolderSessionID: "ses_live"})
	put(claims, "gone", store.RoleClaim{HolderSessionID: "ses_gone"})
	put(sessions, "ses_live", session.SessionEntry{SessionID: "ses_live", MachineID: "host", UpdatedAt: time.Now().UnixMilli()})
	reads := publisher.RoleReads(time.Hour, 2*time.Hour)
	held, err := reads.Resolve(ctx, "live")
	require.NoError(t, err)
	require.Equal(t, RoleLive, held.State)
	require.Equal(t, "ses_live", held.Holder)
	require.Equal(t, live, held.ClaimRevision)
	gone, err := reads.Resolve(ctx, "gone")
	require.NoError(t, err)
	require.Equal(t, RoleLapsed, gone.State)
	require.Equal(t, session.Gone, gone.HolderState)
	unclaimed, err := reads.Resolve(ctx, "nobody")
	require.NoError(t, err)
	require.Equal(t, RoleResolution{State: RoleUnclaimed}, unclaimed)
}

func TestCIRecordReadsAnswerTheStoredBytesOfEverySpelling(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	ctx := testwait.Context(t)
	bucket, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.CIStateBucket, TTL: time.Hour, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	for _, key := range []string{"Acme.Widgets.pr7.abc", "acme.widgets.pr7.abc", "acme.other.pr7.abc"} {
		_, err := bucket.Put(key, []byte("undecoded "+key))
		require.NoError(t, err)
	}
	records, maxAge, err := publisher.CIRecords(true, nil).Head(ctx, "acme", "widgets", "7", "abc")
	require.NoError(t, err)
	require.Equal(t, time.Hour, maxAge)
	found := map[string]string{}
	for _, record := range records {
		require.False(t, record.Created.IsZero())
		found[record.Key] = string(record.Value)
	}
	require.Equal(t, map[string]string{"Acme.Widgets.pr7.abc": "undecoded Acme.Widgets.pr7.abc", "acme.widgets.pr7.abc": "undecoded acme.widgets.pr7.abc"}, found)
	exact, _, err := publisher.CIRecords(false, nil).Head(ctx, "acme", "widgets", "7", "abc")
	require.NoError(t, err)
	require.Len(t, exact, 1)
	require.Equal(t, "acme.widgets.pr7.abc", exact[0].Key)
	absent, _, err := publisher.CIRecords(false, nil).Head(ctx, "acme", "widgets", "8", "abc")
	require.NoError(t, err)
	require.Empty(t, absent)
}

func TestTheCIRecordWatchReadsWhatTheBucketHoldsThenDeliversLaterWrites(t *testing.T) {
	t.Parallel()
	publisher, js := readRig(t)
	bucket, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.CIStateBucket, TTL: time.Hour, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	heldAt, err := bucket.Put("acme.widgets.pr1.before", []byte("before"))
	require.NoError(t, err)
	var held []CIRecordWrite
	stopped := errors.New("the writer stopped the watch")
	attached, writes, ended := make(chan time.Duration, 1), make(chan CIRecordWrite, 1), make(chan error, 1)
	go func() {
		ended <- publisher.WatchCIRecords(testwait.Context(t), func(record CIRecordWrite) error {
			held = append(held, record)
			return nil
		}, func(maxAge time.Duration) error {
			attached <- maxAge
			return nil
		}, func(write CIRecordWrite) error {
			writes <- write
			return stopped
		})
	}()
	require.Equal(t, time.Hour, testwait.Receive(t, "the watch to attach", attached))
	require.Len(t, held, 1, "the watch attached before it had read each record the bucket held")
	require.Equal(t, "acme.widgets.pr1.before", held[0].Key)
	require.Equal(t, []byte("before"), held[0].Value)
	require.Equal(t, heldAt, held[0].Revision)
	require.False(t, held[0].Created.IsZero())
	revision, err := bucket.Put("acme.widgets.pr2.after", []byte("after"))
	require.NoError(t, err)
	write := testwait.Receive(t, "the write after the watch attached", writes)
	require.Equal(t, "acme.widgets.pr2.after", write.Key)
	require.Equal(t, []byte("after"), write.Value)
	require.Equal(t, revision, write.Revision)
	require.ErrorIs(t, testwait.Receive(t, "the watch to end with its writer's error", ended), stopped)
	cancelled, cancel := context.WithCancel(testwait.Context(t))
	dropped := func(CIRecordWrite) error { return nil }
	err = publisher.WatchCIRecords(cancelled, dropped, func(time.Duration) error { cancel(); return nil }, dropped)
	require.NoError(t, err)
	err = publisher.WatchCIRecords(testwait.Context(t), func(CIRecordWrite) error { return stopped }, func(time.Duration) error {
		t.Error("the watch attached although its first read failed")
		return nil
	}, dropped)
	require.ErrorIs(t, err, stopped)
}
