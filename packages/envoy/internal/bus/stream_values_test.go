package bus

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStreamsReadersReturnWhatItStores(t *testing.T) {
	t.Parallel()
	_, kv, api := lonelyBucket(t, "stream_values")
	const stream, keys = "KV_stream_values", "$KV.stream_values."
	put := func(key, value string) uint64 {
		t.Helper()
		seq, err := kv.Put(key, []byte(value))
		require.NoError(t, err)
		return seq
	}
	first := put("mail.b", "first")
	put("other", "outside the filter")
	second := put("mail.a", "second")
	ctx := testwait.Context(t)

	for from, want := range map[uint64]StreamValue{
		first:     {Subject: keys + "mail.b", Seq: first, Data: []byte("first")},
		first + 1: {Subject: keys + "mail.a", Seq: second, Data: []byte("second")},
	} {
		got, err := NextValue(ctx, api, stream, keys+"mail.>", from)
		require.NoError(t, err)
		require.NotZero(t, got.StoredAt)
		want.StoredAt = got.StoredAt
		require.Equal(t, want, got)
	}
	_, err := NextValue(ctx, api, stream, keys+"mail.>", second+1)
	require.ErrorIs(t, err, ErrNoMessage)

	subjects, err := ListSubjects(ctx, api, stream, keys+"mail.>")
	require.NoError(t, err)
	require.Equal(t, []string{keys + "mail.a", keys + "mail.b"}, subjects)
}
