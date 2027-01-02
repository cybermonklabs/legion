package bus

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHistoricalMailInventoryRefusesIncompleteBrokerReplies(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, uri := testnats.StartConfig(t, "", nil, true)
	responder, err := nats.Connect(uri)
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	client, err := Connect([]string{uri}, answered(t)...)
	require.NoError(t, err)
	t.Cleanup(client.Close)

	const id = "inventory-generation"
	const currentFilter, priorFilter = "notifications.agent.>", "notifications.dispatch.agent.>"
	const currentSubject, priorSubject = "notifications.agent.ses_current", "notifications.dispatch.agent.ACME.ses_prior"
	const prior, durable = "ses_prior", "s-ses_prior"
	created := time.Now().UTC()
	var omitPriorPage, omitLeader atomic.Bool
	_, err = responder.Subscribe(streamInfoSubject, func(msg *nats.Msg) {
		var request struct {
			Filter string `json:"subjects_filter"`
		}
		if json.Unmarshal(msg.Data, &request) != nil {
			return
		}
		state := map[string]any{"first_seq": 1, "last_seq": 3, "messages": 2, "last_ts": created}
		answer := map[string]any{
			"config": map[string]any{"name": Stream, "metadata": map[string]string{StreamIDMetadataKey: id}},
			"state":  state, "created": created, "cluster": map[string]string{"name": "mail", "leader": "n1"},
		}
		subject := ""
		switch request.Filter {
		case currentFilter:
			subject = currentSubject
		case priorFilter:
			if !omitPriorPage.Load() {
				subject = priorSubject
			}
		}
		if subject != "" {
			state["subjects"] = map[string]uint64{subject: 1}
			answer["total"], answer["offset"], answer["limit"] = 1, 0, 100
		}
		data, _ := json.Marshal(answer)
		_ = msg.Respond(data)
	})
	require.NoError(t, err)
	_, err = responder.Subscribe(consumerAPI("INFO", durable), func(msg *nats.Msg) {
		cluster := map[string]string{"name": "mail"}
		if !omitLeader.Load() {
			cluster["leader"] = "n2"
		}
		position := map[string]uint64{"consumer_seq": 1, "stream_seq": 2}
		data, _ := json.Marshal(map[string]any{
			"stream_name": Stream, "name": durable, "created": created, "cluster": cluster,
			"config":    map[string]any{"durable_name": durable, "ack_policy": "explicit", "deliver_policy": "all", "filter_subject": priorSubject},
			"delivered": position, "ack_floor": position, "num_ack_pending": 0, "num_pending": 0,
		})
		_ = msg.Respond(data)
	})
	require.NoError(t, err)
	require.NoError(t, responder.FlushWithContext(ctx))
	boundary, err := client.HistoricalMailInventoryBoundary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, boundary.Messages)

	t.Run("a missing predecessor page is not an empty page", func(t *testing.T) {
		omitPriorPage.Store(true)
		current, err := client.HistoricalMailSubjects(ctx, boundary, currentFilter)
		require.NoError(t, err)
		require.Equal(t, map[string]uint64{currentSubject: 1}, current)
		_, err = client.HistoricalMailSubjects(ctx, boundary, priorFilter)
		require.ErrorContains(t, err, "omitted the subject count or page offset")
		omitPriorPage.Store(false)
		prior, err := client.HistoricalMailSubjects(ctx, boundary, priorFilter)
		require.NoError(t, err)
		require.Equal(t, map[string]uint64{priorSubject: 1}, prior)
	})
	t.Run("a selected durable without an elected leader proves no floor", func(t *testing.T) {
		omitLeader.Store(true)
		_, err := client.ReadHistoricalMailboxFloor(ctx, id, prior, boundary.LastSequence)
		require.ErrorIs(t, err, ErrNotFromLeader)
		omitLeader.Store(false)
		floor, err := client.ReadHistoricalMailboxFloor(ctx, id, prior, boundary.LastSequence)
		require.NoError(t, err)
		require.Equal(t, "n2", floor.Leader)
		require.EqualValues(t, 2, floor.AckFloor)
		require.True(t, floor.Covers(priorSubject, 2))
	})
}
