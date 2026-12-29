//go:build unix

package natscallout

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type streamBackup struct {
	stream        string
	config, state json.RawMessage
	messages      uint64
	data          []byte
}

const snapshotChunk = 4096

func backupStream(t *testing.T, nc *nats.Conn, stream string) (streamBackup, error) {
	t.Helper()
	ctx := testwait.Context(t)
	info, err := nc.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		return streamBackup{}, fmt.Errorf("load stream %s (STREAM.INFO): %w", stream, err)
	}
	var loaded apiAnswer
	if err := json.Unmarshal(info.Data, &loaded); err != nil || loaded.Error != nil {
		return streamBackup{}, fmt.Errorf("load stream %s (STREAM.INFO): %s", stream, info.Data)
	}
	return snapshotStream(t, nc, stream)
}

func snapshotStream(t *testing.T, nc *nats.Conn, stream string) (streamBackup, error) {
	t.Helper()
	ctx := testwait.Context(t)
	inbox := nc.NewRespInbox()
	done := make(chan error, 1)
	var mu sync.Mutex
	var data []byte
	sub, err := nc.Subscribe(inbox, func(msg *nats.Msg) {
		if len(msg.Data) == 0 {
			if status := msg.Header.Get("Status"); status != "" && !strings.Contains(status, "204") {
				done <- fmt.Errorf("the snapshot of %s ended %s %s", stream, status, msg.Header.Get("Description"))
				return
			}
			done <- nil
			return
		}
		if msg.Reply != "" {
			_ = msg.Respond(nil)
		}
		mu.Lock()
		data = append(data, msg.Data...)
		mu.Unlock()
	})
	if err != nil {
		return streamBackup{}, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	request, _ := json.Marshal(map[string]any{"deliver_subject": inbox, "no_consumers": true, "chunk_size": snapshotChunk, "window_size": snapshotChunk})
	reply, err := nc.RequestWithContext(ctx, "$JS.API.STREAM.SNAPSHOT."+stream, request)
	if err != nil {
		return streamBackup{}, fmt.Errorf("snapshot %s (STREAM.SNAPSHOT): %w", stream, err)
	}
	var answer struct {
		apiAnswer
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		return streamBackup{}, fmt.Errorf("snapshot %s (STREAM.SNAPSHOT): %s", stream, reply.Data)
	}
	if err := testwait.Receive(t, "the end of the snapshot of "+stream, done); err != nil {
		return streamBackup{}, err
	}
	var state struct {
		Msgs uint64 `json:"messages"`
	}
	_ = json.Unmarshal(answer.State, &state)
	mu.Lock()
	defer mu.Unlock()
	return streamBackup{stream: stream, config: answer.Config, state: answer.State, messages: state.Msgs, data: data}, nil
}

const restoreChunk = 64 * 1024

func restoreStream(t *testing.T, nc *nats.Conn, b streamBackup) (uint64, error) {
	t.Helper()
	ctx := testwait.Context(t)
	request, _ := json.Marshal(map[string]json.RawMessage{"config": b.config, "state": b.state})
	var started struct {
		apiAnswer
		DeliverSubject string `json:"deliver_subject"`
	}
	err := testwait.UntilPolling(t, 100*time.Millisecond, "the restore of "+b.stream+" to start", func() (error, bool) {
		reply, err := nc.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+b.stream, request)
		if err != nil {
			return fmt.Errorf("restore %s (STREAM.RESTORE): %w", b.stream, err), true
		}
		started.Error = nil
		if err := json.Unmarshal(reply.Data, &started); err == nil && started.Error == nil {
			return nil, true
		}
		return fmt.Errorf("restore %s (STREAM.RESTORE): %s", b.stream, reply.Data), started.Error == nil || started.Error.ErrCode != 10049
	})
	if err != nil {
		return 0, err
	}
	for offset := 0; offset < len(b.data); offset += restoreChunk {
		var ack *nats.Msg
		err := testwait.UntilPolling(t, 50*time.Millisecond, fmt.Sprintf("a listener for the chunk at byte %d of %s", offset, b.stream), func() (error, bool) {
			var err error
			ack, err = nc.RequestWithContext(ctx, started.DeliverSubject, b.data[offset:min(offset+restoreChunk, len(b.data))])
			return err, !errors.Is(err, nats.ErrNoResponders)
		})
		if err != nil {
			return 0, fmt.Errorf("restore %s: the chunk at byte %d to %s: %w", b.stream, offset, started.DeliverSubject, err)
		}
		if len(ack.Data) > 0 {
			return 0, fmt.Errorf("restore %s: the chunk at byte %d: %s", b.stream, offset, ack.Data)
		}
	}
	finished, err := nc.RequestWithContext(ctx, started.DeliverSubject, nil)
	if err != nil {
		return 0, fmt.Errorf("restore %s: the end of the chunks: %w", b.stream, err)
	}
	var created struct {
		apiAnswer
		State struct {
			Msgs uint64 `json:"messages"`
		} `json:"state"`
	}
	if err := json.Unmarshal(finished.Data, &created); err != nil || created.Error != nil {
		return 0, fmt.Errorf("restore %s: the end of the chunks was answered %q", b.stream, finished.Data)
	}
	return created.State.Msgs, nil
}

func TestTheHeldOperatorGetsTheFullList(t *testing.T) {
	t.Parallel()
	r := newOperatorRig(t, nil)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	adminNC, js := r.admin(t)
	r.makeStreams(t, 20, 1024, 0)
	_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "retired-1", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	sessions := kvBucket(bus.SessionBucket)
	created := streamConfig(t, adminNC, sessions)
	measure := map[string]any{"name": "ENVOY_MEASURE", "subjects": []string{"envoy.measure.>"}, "storage": "file", "num_replicas": 1}

	const heldLife = 2 * time.Second
	reader := hourLong(operatorAccount)
	operator := r.connectOperator(t, reader)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, 0), natsgrant.OperatorPhaseReleased)
	snapshot := map[string]any{"deliver_subject": operator.NewRespInbox(), "no_consumers": true, "chunk_size": snapshotChunk}
	operator.refused(t, "$JS.API.STREAM.SNAPSHOT."+sessions, snapshot)

	r.setPhase(t, natsgrant.OperatorPhasePrepare)
	seen := r.decisions.count(operatorName)
	operator.reconnect(t)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhasePrepare)
	operator.refused(t, "$JS.API.STREAM.SNAPSHOT."+sessions, snapshot)
	operator.refused(t, "$JS.API.STREAM.CREATE."+sessions, created)
	operator.refused(t, "$JS.API.STREAM.CREATE.ENVOY_MEASURE", measure)
	operator.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+".retired-1", nil)
	operator.refused(t, "$JS.API.STREAM.LIST", nil)

	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	seen = r.decisions.count(operatorName)
	operator.reconnect(t)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseHeld)

	backup, err := backupStream(t, operator.Conn, sessions)
	require.NoError(t, err, "the held operator's snapshot of %s; the server sent:\n%s", sessions, operator.errs)
	require.EqualValues(t, 20, backup.messages)
	succeeds(t, operator.Conn, "$JS.API.STREAM.CREATE.ENVOY_MEASURE", measure)
	succeeds(t, operator.Conn, "$JS.API.STREAM.DELETE."+sessions, nil)
	createsAfterDelete(t, operator.Conn, "$JS.API.STREAM.CREATE."+sessions, created)
	updated := streamConfig(t, operator.Conn, sessions)
	updated["description"] = "updated under the hold"
	succeeds(t, operator.Conn, "$JS.API.STREAM.UPDATE."+sessions, updated)
	succeeds(t, operator.Conn, "$JS.API.STREAM.DELETE."+sessions, nil)
	restored, err := restoreStream(t, operator.Conn, backup)
	require.NoError(t, err, "the held operator's restore of %s; the server sent:\n%s", sessions, operator.errs)
	require.EqualValues(t, 20, restored)
	r.cluster.AwaitMetaApplied(t)
	info, err := js.StreamInfo(sessions)
	require.NoError(t, err)
	require.EqualValues(t, 20, info.State.Msgs, "the restored %s lost messages", sessions)

	succeeds(t, operator.Conn, "$JS.API.STREAM.LIST", nil)
	var names struct {
		Streams []string `json:"streams"`
	}
	require.NoError(t, json.Unmarshal(succeeds(t, operator.Conn, "$JS.API.STREAM.NAMES", nil).raw, &names))
	require.Contains(t, names.Streams, sessions)
	succeeds(t, operator.Conn, "$JS.API.CONSUMER.LIST."+bus.Stream, nil)
	succeeds(t, operator.Conn, "$JS.API.CONSUMER.DELETE."+bus.Stream+".retired-1", nil)
	awaitConsumerGone(t, adminNC, bus.Stream, "retired-1")

	operator.refused(t, "$JS.API.STREAM.CREATE.KV_other", map[string]any{"name": "KV_other", "subjects": []string{"$KV.other.>"}})
	_, err = js.StreamInfo("KV_other")
	require.ErrorIs(t, err, nats.ErrStreamNotFound, "the held operator created KV_other")
	consumer := map[string]any{"stream_name": bus.Stream, "config": map[string]any{"ack_policy": "explicit"}}
	operator.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream, consumer)
	operator.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+".filtered.notifications.x",
		map[string]any{"stream_name": bus.Stream, "config": map[string]any{"name": "filtered", "filter_subject": "notifications.x", "ack_policy": "explicit"}})

	seen = r.decisions.count(operatorName)
	reader.arm(heldLife)
	operator.reconnect(t)
	short := r.decisions.after(t, operatorName, seen)
	reader.disarm()
	seen = r.decisions.count(operatorName)
	requireOperatorDecision(t, short, natsgrant.OperatorPhaseHeld)
	heldExpiry, life := reader.issued(t, short.token)
	require.Equal(t, heldLife, life,
		"the held user was decided on a token living %s, not %s: its user would expire 10 minutes after its decision, and the connection would not close here", life, heldLife)
	require.False(t, short.Expires.After(heldExpiry),
		"the held user expires at %s, past its token's expiry at %s", short.Expires, heldExpiry)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	drain(operator.reconnected)
	testwait.Receive(t, "the held connection closed and reconnected at its user's expiry", operator.reconnected)
	requireOperatorDecision(t, r.decisions.after(t, operatorName, seen), natsgrant.OperatorPhaseReleased)
	operator.refused(t, "$JS.API.STREAM.LIST", nil)
}

const storeFailed = "error creating store for stream"

func createsAfterDelete(t *testing.T, nc *nats.Conn, subject string, body any) {
	t.Helper()
	testwait.UntilPolling(t, 100*time.Millisecond, subject+" to be answered with no store failure", func() (string, bool) {
		answer := answered(t, nc, subject, body)
		if answer.Error != nil && answer.Error.ErrCode == 10049 && answer.Error.Description == storeFailed {
			t.Logf("%s answered %s; asking again", subject, answer.raw)
			return string(answer.raw), false
		}
		require.Nil(t, answer.Error, "%s was refused: %s", subject, answer.raw)
		return string(answer.raw), true
	})
}

func awaitConsumerGone(t *testing.T, nc *nats.Conn, stream, consumer string) {
	t.Helper()
	testwait.Until(t, "the server's listing of "+stream+"'s consumers to leave out "+consumer, func() (string, bool) {
		msg, err := nc.Request("$JS.API.CONSUMER.NAMES."+stream, nil, pollAsk)
		if err != nil {
			return "no answer: " + err.Error(), false
		}
		var names struct {
			Consumers []string `json:"consumers"`
			Error     *struct {
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &names); err != nil || names.Error != nil {
			return fmt.Sprintf("the listing answered %q", msg.Data), false
		}
		return fmt.Sprint(names.Consumers), !slices.Contains(names.Consumers, consumer)
	})
}

func TestTheBarrierIsAStream(t *testing.T) {
	t.Parallel()
	r := newOperatorRig(t, nil)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	adminNC, js := r.admin(t)
	r.makeStreams(t, 1, 16, 2)
	for _, name := range []string{"session-a", "session-b"} {
		_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
	}
	full := answered(t, adminNC, "$JS.API.CONSUMER.CREATE."+bus.Stream,
		map[string]any{"stream_name": bus.Stream, "config": map[string]any{"ack_policy": "explicit"}})
	require.NotNil(t, full.Error, "an unnamed consumer was created at the consumer cap: %s", full.raw)
	require.Equal(t, 10026, full.Error.ErrCode, "the unnamed create at the cap: %s", full.raw)

	operator := r.connectOperator(t, hourLong(operatorAccount))
	requireOperatorDecision(t, r.decisions.after(t, operatorName, 0), natsgrant.OperatorPhaseHeld)
	barrier := map[string]any{"name": natsgrant.HoldBarrierStream, "subjects": []string{"_ENVOY_HOLD_BARRIER.hold-1"},
		"storage": "memory", "num_replicas": 1, "max_msgs": 1}
	createsStream(t, operator.Conn, "$JS.API.STREAM.CREATE."+natsgrant.HoldBarrierStream, barrier)
	requireStreamListed(t, operator.Conn, natsgrant.HoldBarrierStream)
	succeeds(t, operator.Conn, "$JS.API.STREAM.DELETE."+natsgrant.HoldBarrierStream, nil)
	requireStreamGone(t, js, natsgrant.HoldBarrierStream)

	other := map[string]any{"name": "ENVOY_HOLD_OTHER", "subjects": []string{"_ENVOY_HOLD_OTHER.hold-1"}, "storage": "memory", "num_replicas": 1}
	operator.refused(t, "$JS.API.STREAM.CREATE.ENVOY_HOLD_OTHER", other)
}

func requireStreamListed(t *testing.T, conn *nats.Conn, stream string) {
	t.Helper()
	testwait.Until(t, stream+" listed by STREAM.NAMES", func() (string, bool) {
		msg, err := conn.Request("$JS.API.STREAM.NAMES", nil, pollAsk)
		if err != nil {
			return "no answer: " + err.Error(), false
		}
		var names struct {
			Streams []string `json:"streams"`
		}
		return string(msg.Data), json.Unmarshal(msg.Data, &names) == nil && slices.Contains(names.Streams, stream)
	})
}

func requireStreamGone(t *testing.T, js nats.JetStreamContext, stream string) {
	t.Helper()
	testwait.Until(t, stream+" answered as not found", func() (error, bool) {
		_, err := js.StreamInfo(stream, nats.MaxWait(pollAsk))
		return err, errors.Is(err, nats.ErrStreamNotFound)
	})
}
