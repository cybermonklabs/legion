package bus

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// restartPath is one path that keeps or restarts a session's consumer, run on the consumer of
// session with filters, returning the start that the restart the path ends in answered.
type restartPath func(t *testing.T, consumers *SessionConsumers, session string, filters []string) SessionConsumerStart

// restartAfterAWholeLossLeftItUnreconciled makes the consumer nats-server v2.15.1 leaves
// unreconciled when a one-copy stream lost every message (L = 0) and the consumer had delivered
// nothing before the loss (M = 0), and requires path to restart it at the stream's first sequence.
//
// The consumer of session is created at N + 1 by Ensure, on a one-copy stream holding N = 20
// messages on a subject it does not follow, and delivers nothing. With the server stopped, the
// stream's first message block is cut to nothing and its index removed, as the loss cuts make a
// whole loss (runLossCut), and the restarted server holds no message, its last sequence 0. The
// server's reconcile of that consumer writes a state that is all 0, which the consumer's file
// store reads as state not loaded yet and writes the old state back over (ackFloor), so the
// consumer still reports an ack floor of N, above the stream's last sequence, while the stream
// carries the identity it had before the loss: its sequences went back (RestartAtFloor).
//
// The stream then stores K = 2 messages on the session's agent subject, at 1 and 2, which the
// consumer as it was would never hand over: its next sequence is N + 1, past the stream's end.
// path must answer the consumer created again at 1, the stream's first sequence, with the server
// reporting that start; the restart's create, asked for N + 1, clamps it there and writes the
// clamp's one WARN line naming the start asked N + 1, the stream's last sequence 2, the stream's
// identity and the start 1 (create); and the consumer must then hand over both messages in stream
// order.
//
// Each call on the session consumers is made under the shared wait's context (testwait.Context),
// not under the bound the code under it arms for a caller with no deadline, and a call that sent
// nothing because the session consumers' client read its connection down (connForRequest) is made
// again once the connection is back (madeAgainOnceBack), as the listener makes it: the client
// reads its connection within ConnLockWait before each request, which a loaded runner can read
// down for a connection that is up, the more so right after the cut's reconnect. The calls path
// makes are its row's own, made in that row's body.
func restartAfterAWholeLossLeftItUnreconciled(t *testing.T, session string, path restartPath) {
	t.Helper()
	srv, uri := testnats.Start(t)
	logs := &capturedLogs{}
	owner, consumers := cutClients(t, uri, slog.New(slog.NewJSONHandler(logs, nil)))
	ctx := testwait.Context(t)
	// before is how many messages the stream holds when the consumer is created (N).
	const before = 20
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}

	for i := range before {
		publishStored(t, owner, contracts.LegacyAgentSubject(session+"_bystander"), fmt.Sprintf("before %02d", i))
	}
	id := streamIDOf(t, consumers)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !start.Created || start.StartSeq != before+1 {
		t.Fatalf("Ensure of a session the stream holds nothing for = %+v, want the consumer created at %d, the sequence after the stream's last", start, before+1)
	}
	// nats-server v2.15.1 reports the floor of a consumer that has acked nothing as the sequence
	// before its start, N.
	waitForAckFloor(t, consumers, session, before)
	waitForAckPending(t, consumers, session, 0)

	ownerBefore, consumersBefore := reconnectsBeforeCut(owner, consumers)
	srv.CutStream(t, Stream, func(int64) int64 { return 0 })
	awaitReconnectsAfterCut(t, owner, consumers, ownerBefore, consumersBefore)
	state := streamStateAfterCut(t, consumers)
	if state.lastSeq != 0 {
		t.Fatalf("the stream's last sequence after the whole block was cut is %d, want 0", state.lastSeq)
	}
	if state.id != id {
		t.Fatalf("the stream's identity after the cut is %q, want %q, the one it carried before: the stream is the one the consumer's floor was counted on", state.id, id)
	}

	held := []uint64{publishStored(t, owner, agent, "held 1"), publishStored(t, owner, agent, "held 2")}
	if held[0] != 1 || held[1] != 2 {
		t.Fatalf("the messages stored after the cut took sequences %v, want 1 and 2", held)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info after the cut: %v", err)
	}
	t.Logf("after the cut, with the stream's last sequence at %d, the server reports the ack floor as stream %d consumer %d, the last delivery as %d, %d awaiting an ack and the start sequence as %d",
		held[1], info.AckFloor.Stream, info.AckFloor.Consumer, info.Delivered.Stream, info.NumAckPending, info.Config.OptStartSeq)
	if info.AckFloor.Stream <= held[1] {
		t.Fatalf("the server reports the consumer's ack floor as %d, want it above the stream's last sequence %d: the consumer this case is for is the one nats-server v2.15.1 leaves unreconciled at the floor %d it had before the loss", info.AckFloor.Stream, held[1], before)
	}

	// The reconcile the restarted server made of the consumer kicked its state file's write.
	waitForStoredState(t, owner, session)
	restarted := path(t, consumers, session, filters)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if want := (SessionConsumerStart{Name: fixedName(t, session), CreatedAt: consumerCreatedAt(t, consumers, session), Created: true, StartSeq: 1, Clamped: true, StreamID: id, AckFloor: 0}); restarted != want {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	if want := (SessionConsumerStart{Name: fixedName(t, session), Created: true, StartSeq: 1, StreamID: id, AckFloor: 0}); restarted != want {
=======
	if want := (SessionConsumerStart{Name: fixedName(t, session), Created: true, StartSeq: 1, Clamped: true, StreamID: id, AckFloor: 0}); restarted != want {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		t.Errorf("the restart of a consumer whose ack floor %d is above the stream's last sequence %d = %+v; want %+v, the consumer created again at the stream's first sequence", info.AckFloor.Stream, held[1], restarted, want)
	}
	requireConsumerStart(t, consumers, session, 1, "the stream's first sequence, where the restart created it again")
	requireOneLine(t, logs, "WARN", clampedStartLine, session, map[string]any{
		"asked_start":     uint64(before + 1),
		"stream_last_seq": held[1],
		"stream_id":       id,
		"consumer_start":  uint64(1),
	})
	pull := pullSession(t, consumers, session)
	for _, seq := range held {
		requireNext(t, pull, seq, "a message the stream stored after the loss, below the consumer's old start; the consumer as the loss left it, its next sequence N + 1, skips it")
	}
}

// A restart at its floor (RestartAtFloor) of the consumer a one-copy stream's whole loss left
// unreconciled restarts it at the stream's first sequence (restartAfterAWholeLossLeftItUnreconciled):
// nothing it delivered awaits an ack, so it would be kept were its next sequence, the floor the
// server reports plus one, not past the stream's end, and the create of the restart that follows
// clamps that next sequence to the stream's first sequence.
func TestRestartAtFloorRestartsAConsumerAWholeLossLeftUnreconciledAtTheStreamsFirstSequence(t *testing.T) {
	t.Parallel()
	restartAfterAWholeLossLeftItUnreconciled(t, "ses_went_back_restarted", func(t *testing.T, consumers *SessionConsumers, session string, filters []string) SessionConsumerStart {
		t.Helper()
		ctx := testwait.Context(t)
		var start SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			start, err = consumers.RestartAtFloor(ctx, session, filters)
			return err
		}); err != nil {
			t.Fatalf("restart at floor: %v", err)
		}
		return start
	})
}

// The relay's keep of the consumer a one-copy stream's whole loss left unreconciled, as the
// consumer list read it (KeepListed), answers not kept, and the restart the relay then runs
// (RestartAtFloor, cmd/listener session_relay.go) restarts it at the stream's first sequence
// (restartAfterAWholeLossLeftItUnreconciled).
func TestKeepListedLeavesAConsumerAWholeLossLeftUnreconciledToARestartAtTheStreamsFirstSequence(t *testing.T) {
	t.Parallel()
	restartAfterAWholeLossLeftItUnreconciled(t, "ses_went_back_listed", func(t *testing.T, consumers *SessionConsumers, session string, filters []string) SessionConsumerStart {
		t.Helper()
		ctx := testwait.Context(t)
		var listed map[string]*jetstream.ConsumerInfo
		if err := madeAgainOnceBack(ctx, func() (err error) {
			listed, err = consumers.ListSessionConsumers(ctx)
			return err
		}); err != nil {
			t.Fatalf("list: %v", err)
		}
		if listed[session] == nil {
			t.Fatalf("the list holds no consumer for %s", session)
		}
		// The relay pulls a consumer KeepListed kept, and restarts one it did not.
		var kept SessionConsumerStart
		var isKept bool
		if err := madeAgainOnceBack(ctx, func() (err error) {
			kept, isKept, err = consumers.KeepListed(ctx, session, filters, listed[session])
			return err
		}); err != nil || isKept {
			t.Fatalf("KeepListed of a consumer whose ack floor %d is above the stream's last sequence = %+v, kept %t, %v; want it not kept, so the relay restarts it", listed[session].AckFloor.Stream, kept, isKept, err)
		}
		var start SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			start, err = consumers.RestartAtFloor(ctx, session, filters)
			return err
		}); err != nil {
			t.Fatalf("restart at floor: %v", err)
		}
		return start
	})
}
