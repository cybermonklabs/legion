package bus

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestRestartAtFloorAfterAOneCopyStreamLostDataDeliversThePendingMessagesAgain(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	owner, consumers := cutClients(t, uri, nil)
	ctx := testwait.Context(t)
	const session = "ses_data_loss"
	const before, acked = 20, 4
	name, _ := SessionConsumerName(session)
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}

	for i := range before {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_data_loss_bystander"), fmt.Sprintf("before %02d", i))
	}
	start, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !start.Created || start.StartSeq != before+1 {
		t.Fatalf("Ensure of a session the stream holds nothing for = %+v, want the consumer created at %d, the sequence after the stream's last", start, before+1)
	}
	var seqs []uint64
	for i := range acked {
		seqs = append(seqs, publishStored(t, owner, agent, fmt.Sprintf("acked %02d", i)))
	}
	pull := pullSession(t, consumers, session)
	for _, seq := range seqs {
		msg := requireNext(t, pull, seq, "the consumer delivers its agent subject's messages in stream order")
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, before+acked)
	info := waitForAckPending(t, consumers, session, 0)
	t.Logf("before the loss the server reports the ack floor as %d, the last delivery as %d and the start sequence as %d",
		info.AckFloor.Stream, info.Delivered.Stream, info.Config.OptStartSeq)

	ownerBefore, consumersBefore := reconnectsBeforeCut(owner, consumers)
	size, kept := srv.CutStream(t, Stream, func(size int64) int64 { return size/2 + 1 })
	t.Logf("cut the stream's first message block from %d bytes to %d and removed the stream's index", size, kept)
	awaitReconnectsAfterCut(t, owner, consumers, ownerBefore, consumersBefore)
	state := streamStateAfterCut(t, consumers)
	lost := state.lastSeq
	t.Logf("after the cut the stream's last sequence is %d, where it was %d", lost, before+acked)
	if lost == 0 || lost > before-2 {
		t.Fatalf("the stream's last sequence after the cut is %d, want 1 to %d: below the consumer's start %d less 2, so a restart there is past the two messages stored next, and above 0, which ackFloor reads as the sequence before the start", lost, before-2, before+1)
	}
	reconcile := fmt.Sprintf("JetStream consumer '$G > %s > %s' delivered sequence %d past last stream sequence of %d", Stream, name, before+acked, lost)
	if log := srv.Log(); !strings.Contains(log, reconcile) {
		var named []string
		for line := range strings.Lines(log) {
			if strings.Contains(line, name) {
				named = append(named, line)
			}
		}
		t.Fatalf("the server logged no %q; want its reconcile of the consumer whose delivered sequence is past the stream's end. Its lines naming %s:\n%s", reconcile, name, strings.Join(named, ""))
	}
	if info, err = consumers.Info(ctx, session); err != nil {
		t.Fatalf("info after the restart: %v", err)
	}
	t.Logf("the server reconciled the consumer: it reports the ack floor as %d, the last delivery as %d, %d awaiting an ack and the start sequence as %d",
		info.AckFloor.Stream, info.Delivered.Stream, info.NumAckPending, info.Config.OptStartSeq)

	held := []uint64{publishStored(t, owner, agent, "held 1"), publishStored(t, owner, agent, "held 2")}
	if held[0] != lost+1 || held[1] != lost+2 {
		t.Fatalf("the messages stored after the cut took sequences %v, want %d and %d, after the stream's last", held, lost+1, lost+2)
	}
	unacked := pullSession(t, consumers, session)
	for _, seq := range held {
		requireNext(t, unacked, seq, "the server's reconcile put the consumer's next sequence after the stream's last, below its start")
	}
	unacked.Stop()
	info = waitForAckPending(t, consumers, session, 2)
	t.Logf("with both awaiting an ack the server reports the ack floor as %d, the last delivery as %d and the start sequence as %d; the floor this package reads from that is %d",
		info.AckFloor.Stream, info.Delivered.Stream, info.Config.OptStartSeq, ackFloor(info))

	waitForStoredState(t, owner, session)
	restarted, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	if !restarted.Created || restarted.StartSeq != lost+1 {
		t.Errorf("RestartAtFloor with both messages awaiting an ack = %+v, want the consumer created again at %d, after the ack floor %d the server reports", restarted, lost+1, lost)
	}
	again := pullSession(t, consumers, session)
	for _, seq := range held {
		requireNext(t, again, seq, "the restart starts after the ack floor the server reports, so both messages awaiting an ack are delivered again")
	}
}
