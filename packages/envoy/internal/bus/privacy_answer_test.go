//go:build unix

package bus_test

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestPrivacyAnswerNeverCreatesAMissingBucket(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx := testnats.Context(t)
	entry, err := bus.ReadPrivacyAnswer(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderAbsent, entry.Kind)
	require.Zero(t, entry.Revision)
	for _, previous := range []*uint64{nil, new(uint64)} {
		_, err := bus.WritePrivacyAnswer(ctx, client, bus.PrivacyAnswerRestricted, previous)
		require.Error(t, err)
	}
	_, err = client.JS().StreamInfo("KV_" + bus.PrivacyAnswerBucket)
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
}

// TestAMissingPrivacyAnswerBucketIsUnknownWhereOnlyAnOperatorMakesOne: there, a missing bucket says that a step was left
// out, and not that nothing is private. Control: let readPrivacyAnswer answer LeaderAbsent for it in each setting.
func TestAMissingPrivacyAnswerBucketIsUnknownWhereOnlyAnOperatorMakesOne(t *testing.T) {
	t.Parallel()
	owner := keptClient(t)
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithEnvironment(operatorMade))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	ctx := testnats.Context(t)
	for name, read := range map[string]func(context.Context, *bus.Client) (bus.LeaderEntry, error){
		"under the answer's own prefix": bus.ReadPrivacyAnswer,
		"on the own inbox":              bus.ReadPrivacyAnswerOnOwnInbox,
	} {
		_, err := read(ctx, client)
		require.ErrorIs(t, err, bus.ErrStreamNotMade, name)
		require.True(t, bus.BucketMissing(err), "%s: %v", name, err)
		require.ErrorContains(t, err, bus.RepairTopologyJob.String(), name)
	}
	_, err = owner.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	entry, err := bus.ReadPrivacyAnswer(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderAbsent, entry.Kind)
}

func TestPrivacyAnswerPreservesValuesAndFencesEveryWriteAtItsRevision(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx := testnats.Context(t)
	kv, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	entry, err := bus.ReadPrivacyAnswer(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderAbsent, entry.Kind)
	zero := uint64(0)
	first, err := bus.WritePrivacyAnswer(ctx, client, bus.PrivacyAnswerRestricted, &zero)
	require.NoError(t, err)
	second, err := bus.WritePrivacyAnswer(ctx, client, bus.PrivacyAnswerRestricted, nil)
	require.NoError(t, err)
	require.Greater(t, second, first)
	for _, stale := range []uint64{0, first} {
		_, err := bus.WritePrivacyAnswer(ctx, client, bus.PrivacyAnswerOpen, &stale)
		require.True(t, bus.IsCASConflict(err), "stale revision %d: %v", stale, err)
	}
	third, err := bus.WritePrivacyAnswer(ctx, client, "unparsed answer", &second)
	require.NoError(t, err)
	entry, err = bus.ReadPrivacyAnswer(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderPut, entry.Kind)
	require.Equal(t, third, entry.Revision)
	require.Equal(t, "unparsed answer", string(entry.Value))
	require.NoError(t, kv.Delete(bus.PrivacyAnswerKey))
	entry, err = bus.ReadPrivacyAnswer(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderMarker, entry.Kind)
	require.Greater(t, entry.Revision, third)
	_, err = bus.WritePrivacyAnswer(ctx, client, bus.PrivacyAnswerOpen, &zero)
	require.True(t, bus.IsCASConflict(err), "create after delete: %v", err)
	_, err = bus.WritePrivacyAnswer(ctx, client, bus.PrivacyAnswerOpen, &entry.Revision)
	require.NoError(t, err)
}

func TestAnUnreadableEmptyPrivacyAnswerIsNotAnotherWritersWin(t *testing.T) {
	t.Parallel()
	subject := "$KV." + bus.PrivacyAnswerBucket + "." + bus.PrivacyAnswerKey
	url, _ := testnats.StartRefusingAtZero(t, subject)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	require.NoError(t, err)
	t.Cleanup(client.Close)

	zero := uint64(0)
	revision, err := bus.WritePrivacyAnswer(testnats.Context(t), client, bus.PrivacyAnswerRestricted, &zero)
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
	require.False(t, bus.IsCASConflict(err), "no other writer stored an answer: %v", err)
	require.Zero(t, revision)
}

func TestPrivacyAnswerDistinguishesServerWrittenRecords(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	kv, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	_, err = kv.PutString("source", bus.PrivacyAnswerOpen)
	require.NoError(t, err)
	copied := testnats.ServerCopiesKey(t, client.Connection(), bus.PrivacyAnswerBucket, bus.PrivacyAnswerKey, bus.PrivacyAnswerBucket, "source")
	entry, err := bus.ReadPrivacyAnswer(testnats.Context(t), client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderServerWritten, entry.Kind)
	require.Equal(t, copied, entry.Revision)
	require.True(t, entry.WrittenByServer())
	require.NotEmpty(t, entry.Header)
}

func TestPrivacyAnswerRefusesClientsWithoutAConnection(t *testing.T) {
	t.Parallel()
	for _, client := range []*bus.Client{nil, {}} {
		entry, err := bus.ReadPrivacyAnswer(testnats.Context(t), client)
		require.Error(t, err)
		require.NotEqual(t, bus.LeaderPut, entry.Kind)
		_, err = bus.WritePrivacyAnswer(testnats.Context(t), client, bus.PrivacyAnswerOpen, nil)
		require.Error(t, err)
	}
	client := keptClient(t)
	client.Close()
	_, err := bus.ReadPrivacyAnswer(testnats.Context(t), client)
	require.Error(t, err)
	_, err = bus.WritePrivacyAnswer(testnats.Context(t), client, bus.PrivacyAnswerOpen, nil)
	require.Error(t, err)
}
