package main

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestASessionThatDeregisteredBeforeAWholeLossComesBackAtTheStreamsFirstSequence(t *testing.T) {
	t.Parallel()
	srv, url := testnats.Start(t)
	reconnect := bus.WithPromptReconnect()
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), reconnect)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	options := []bus.ConnectOption{reconnect}
	rig := newSessionConsumerRigWithConnections(t, client, url, url, options, options)
	ctx := testwait.Context(t)
	const sessionID = "ses_went_back_registered"
	agent := contracts.LegacyAgentSubject(sessionID)

	for range 5 {
		rig.store(t, contracts.LegacyAgentSubject("ses_went_back_registered_bystander"))
	}
	streamID := rig.streamID(t)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	var taken []uint64
	for range 3 {
		taken = append(taken, rig.store(t, agent))
	}
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	for _, seq := range taken {
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != seq {
			t.Fatalf("the session's consumer handed over seq %d, %v; want the message stored at %d on its agent subject", msg.StreamSeq, err, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
	}
	pull.Stop()
	resume := taken[len(taken)-1]
	awaitAcked(t, rig.consumers, sessionID, resume)

	awaitSessionConsumerStored(t, client.Conn, sessionID)
	rig.deregisterWithoutWaiting(t, sessionID, "")
	rig.awaitNoConsumer(t, sessionID)
	rig.deps.consumers.deletes.Wait()
	if floor, err := resumeRecordFloor(client, sessionID); err != nil || floor != resume {
		t.Fatalf("the session's resume record after its deregistration holds floor %d, %v; want %d, the last message it acked", floor, err, resume)
	}

	opened := openConnectionNames(t, srv)
	srv.CutStream(t, bus.Stream, func(int64) int64 { return 0 })

	testwait.Eventually(t, "the listener's connections to reconnect and read the stream and the interest bucket", func() bool {
		reopened := openConnectionNames(t, srv)
		for name, count := range opened {
			if reopened[name] < count {
				return false
			}
		}
		if !client.Connected() {
			return false
		}
		if _, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx)); err != nil {
			return false
		}
		if _, err := rig.deps.consumers.consumers.StreamID(ctx); err != nil {
			return false
		}
		if _, err := rig.consumers.StreamID(ctx); err != nil {
			return false
		}
		_, _, err := rig.deps.registry.RefreshAt(ctx, sessionID)
		return err == nil || errors.Is(err, natsgo.ErrKeyNotFound)
	})
	if _, last := rig.streamSeqs(t); last != 0 {
		t.Fatalf("the stream's last sequence after the whole block was cut is %d, want 0", last)
	}
	if id := rig.streamID(t); id != streamID {
		t.Fatalf("the stream's identity after the cut is %q, want %q, the one it carried before: the session's resume point names it", id, streamID)
	}
	if floor, err := resumeRecordFloor(client, sessionID); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the session's resume record after the cut holds floor %d, %v; want none: the loss cut the stream below the record", floor, err)
	}

	held := rig.store(t, agent)
	first, last := rig.streamSeqs(t)
	if held != 1 || first != 1 || last != 1 {
		t.Fatalf("the message stored after the cut took sequence %d, the stream holding %d to %d; want 1, the stream's first and last", held, first, last)
	}

	answer := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, resume))

	if answer.Delivery == nil || answer.Delivery.ConsumerStart != first {
		t.Errorf("answer %s, want consumer_start %d, the stream's first sequence, not %d, the sequence after its last, nor %d, the start its resume point %d asked", answer.raw, first, last+1, resume+1, resume)
	}
	if start := rig.startSeq(t, sessionID); start != first {
		t.Errorf("the consumer of %s starts at %d, want %d, the stream's first sequence", sessionID, start, first)
	}
	rig.requireOneLogLine(t, "WARN", clampedStartLine, sessionID, map[string]any{
		"asked_start":     resume + 1,
		"stream_last_seq": last,
		"stream_id":       streamID,
		"consumer_start":  first,
	})
	again, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the session's consumer after the loss: %v", err)
	}
	defer again.Stop()
	if msg, err := again.Next(ctx); err != nil || msg.StreamSeq != held {
		t.Fatalf("the session's consumer handed over seq %d, %v; want the message stored at %d after the loss: a consumer created past the stream's end, or at the sequence after its last, skips it", msg.StreamSeq, err, held)
	}
}

func resumeRecordFloor(client *bus.Client, sessionID string) (uint64, error) {
	stored, err := client.JS().GetLastMsg(bus.Stream, bus.SessionResumeSubject(sessionID))
	if err != nil {
		return 0, err
	}
	var record bus.SessionResumeRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		return 0, err
	}
	return record.Floor, nil
}

func openConnectionNames(t *testing.T, srv *testnats.Server) map[string]int {
	t.Helper()
	open := map[string]int{}
	for _, connection := range srv.Connections(t) {
		if connection.Stop == nil {
			open[connection.Name]++
		}
	}
	return open
}
