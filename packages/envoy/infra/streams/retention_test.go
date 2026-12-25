package streams_test

import (
	"context"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
)

// unmade answers each stream update as the hub does one it made, and sends the hub none.
type unmade struct{ *natsgo.Conn }

func (u unmade) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.UPDATE.") {
		return &natsgo.Msg{Data: []byte(`{}`)}, nil
	}
	return u.Conn.RequestWithContext(ctx, subject, data)
}

// unread is a hub that answers no read once it has answered an update.
type unread struct {
	*natsgo.Conn
	updated bool
}

func (u *unread) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if u.updated {
		return nil, natsgo.ErrNoResponders
	}
	u.updated = strings.HasPrefix(subject, "$JS.API.STREAM.UPDATE.")
	return u.Conn.RequestWithContext(ctx, subject, data)
}

// A stream at interest retention is set to limits in place under the held grant, by one update that
// changes no other setting and keeps every stored message, and a rerun changes nothing. An absent
// stream is left absent. A change the hub refuses is its error, with the hub's answer in it, and so
// is one the hub answers and does not show when it is read back. A change whose read back fails is
// reported beside that failure.
//
// Controls: an update that sends the row's configuration; a run that trusts the update's answer; one
// that reports no change where the read back fails.
func TestSetRetentionChangesTheRetentionAlone(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	conn := h.connect(t, operatorInbox, nil)
	set := func(retention natsgo.RetentionPolicy) natsgo.StreamInfo {
		t.Helper()
		info, err := h.js.StreamInfo(bus.Stream)
		require.NoError(t, err)
		config := info.Config
		config.Retention, config.MaxBytes = retention, config.MaxBytes/2
		info, err = h.js.UpdateStream(&config)
		require.NoError(t, err)
		h.writes.Take(t)
		return *info
	}
	_, err := h.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: "reader", AckPolicy: natsgo.AckExplicitPolicy, FilterSubject: "notifications.team.>"})
	require.NoError(t, err)
	set(natsgo.InterestPolicy)
	_, err = h.js.Publish("notifications.team.kept", []byte("only the reader wants it"))
	require.NoError(t, err)
	before, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)

	changed, err := streams.SetRetention(t.Context(), unmade{conn}, bus.Stream, natsgo.LimitsPolicy)
	require.ErrorContains(t, err, "Interest")
	require.False(t, changed)
	require.Empty(t, h.writes.Take(t))

	changed, err = streams.LimitsRetention(t.Context(), conn)
	require.NoError(t, err)
	require.True(t, changed)
	after, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	want := before.Config
	want.Retention = natsgo.LimitsPolicy
	require.Equal(t, want, after.Config)
	require.Equal(t, before.State.Msgs, after.State.Msgs)
	require.Len(t, h.writes.Take(t), 1)

	changed, err = streams.LimitsRetention(t.Context(), conn)
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, h.writes.Take(t))

	set(natsgo.InterestPolicy)
	changed, err = streams.LimitsRetention(t.Context(), &unread{Conn: conn})
	require.ErrorIs(t, err, natsgo.ErrNoResponders)
	require.True(t, changed)
	h.writes.Take(t)

	require.NoError(t, h.js.DeleteStream("KV_"+bus.InterestBucket))
	changed, err = streams.SetRetention(t.Context(), conn, "KV_"+bus.InterestBucket, natsgo.LimitsPolicy)
	require.NoError(t, err)
	require.False(t, changed)

	_, err = h.js.AddStream(&natsgo.StreamConfig{Name: "KV_" + bus.InterestBucket, Subjects: []string{"$KV." + bus.InterestBucket + ".>"}, Retention: natsgo.WorkQueuePolicy})
	require.NoError(t, err)
	changed, err = streams.SetRetention(t.Context(), conn, "KV_"+bus.InterestBucket, natsgo.LimitsPolicy)
	var refused *reconcile.APIError
	require.ErrorAs(t, err, &refused)
	require.False(t, changed)
}
